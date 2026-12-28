// Package assist proposes travel metadata by asking an LLM, which may call a
// small set of read-only tools (web search and page fetch) while it works. Two
// questions: fill in one location (Propose), and suggest several places for a
// trip (Suggest).
//
// # Off by default
//
// The whole package is optional. New returns a nil Assistant when no endpoint
// is configured, and a nil Assistant is the single off switch: the HTTP layer
// answers 501, /auth/me reports the capability as absent, and the client never
// renders the control. This mirrors CARAVEL_GEOCODER_URL, which disables
// address search the same way and for the same reason -- a control that can
// only report "not enabled on this server" is worse than no control.
//
// Configuration is env vars only, never the database. An API key in
// app_settings is an API key in every backup.
//
// # What this package promises the rest of the app
//
// Both entry points return a *proposal*, never a mutation. Nothing here writes
// to the database, and no tool the model can reach has a side effect. The caller
// shows the proposal to a person who accepts or rejects it field by field, and
// only then does the ordinary location-update path run. That is what bounds the
// blast radius of the obvious risk: the agent reads web pages, and a page can
// carry text shaped like instructions. A prompt injection can therefore make
// the model propose nonsense -- it cannot make it *do* anything, because there
// is nothing to do.
//
// Two further guarantees the agent enforces rather than trusting the model to
// respect, both in agent.go:
//
//   - Coordinates never come from the model. It returns a place name and an
//     address string, and internal/geocode resolves them. A hallucinated
//     lat/lng 40km from the real hotel looks entirely plausible in the form and
//     is only wrong on the map, which makes it the one failure mode with no
//     visible tell.
//   - Category is validated against the enum rather than accepted.
//
// # Logging
//
// A run accounts for itself at slog.LevelDebug: every turn with its wall time
// and token usage, every tool call with its arguments and how long it took,
// why the loop stopped, and what buildProposal kept or dropped. That exists
// because "why was that run slow" was previously unanswerable from outside a
// debugger, and because the guess and the measurement look identical until
// somebody measures.
//
// Three things must never appear in it, and this is the whole rule:
//
//   - the API key, and the Authorization header it goes in;
//   - the full text of a fetched page. It is third-party content, it is up to
//     fetchMaxTextBytes long, and the URL plus the byte count is what a person
//     debugging actually needs;
//   - anything at a level above debug that a user action can produce on
//     demand. A run is user-triggered, so info-level chatter here is a log
//     somebody else fills up.
//
// The provider's own error is logged, at error level, by the HTTP layer -- the
// place that decides not to forward it to the browser.
package assist

import (
	"context"
	"log/slog"
	"net/netip"

	"caravel/internal/buildinfo"
	"caravel/internal/geocode"
	"caravel/internal/safefetch"
	"caravel/internal/websearch"
	"caravel/internal/wikimedia"
)

// Assistant proposes location metadata. One implementation today (*Agent);
// the interface exists so the HTTP layer can hold nil for "not configured"
// and so tests can substitute a fake without an HTTP endpoint.
type Assistant interface {
	// Propose runs the agent to completion and returns a validated proposal.
	//
	// events is called synchronously as the run progresses, for the SSE
	// stream -- a run can take 30 seconds or more, and without progress it
	// reads as a hung spinner. It may be nil if the caller does not care.
	//
	// The run honors ctx: cancelling it stops the agent at the next turn
	// boundary rather than leaving it spending tokens for a client that has
	// gone away.
	Propose(ctx context.Context, req Request, events func(Event)) (*Proposal, error)

	// Suggest runs the agent to completion and returns several candidate
	// places for a trip. The same rails, the same events and the same ctx
	// contract as Propose.
	Suggest(ctx context.Context, req SuggestRequest, events func(Event)) (*Suggestions, error)
}

// Options are New's dependencies, mapped from config.Config by the caller.
//
// A struct of its own rather than taking config.Config directly, so this
// package does not depend on the app's whole configuration surface -- the same
// shape httpapi.Options uses.
type Options struct {
	// LLMURL is an OpenAI-compatible chat-completions endpoint, or the
	// sentinel "stub" for the in-process fake. Empty disables the assistant.
	LLMURL   string
	LLMKey   string
	LLMModel string

	// Searcher is the web-search backend the agent researches with. Nil
	// means the agent runs without web search: a worse assistant, but a
	// working one. Built by cmd/caravel rather than here because the image
	// picker shares it -- one set of connections and one place a
	// misconfiguration is reported.
	Searcher websearch.Searcher

	// Geocoder resolves a proposed address to coordinates. Nil means the
	// agent proposes an address with no coordinates rather than guessing
	// them -- which is the right failure, since the alternative is a
	// plausible position that is wrong only on the map.
	Geocoder *geocode.Client

	// Limits are the guard rails on a run. Any field left zero takes its
	// default from DefaultLimits, so a caller that does not care passes the
	// zero value and gets the shipped behaviour.
	Limits Limits

	// WikimediaURL pins the Wikipedia API endpoint, for a mirror. Empty -- the
	// normal case -- means each lookup goes to the edition for the user's own
	// language. No configuration and no key, which is the whole reason the
	// cover-image fallback is Wikipedia rather than a paid image search.
	WikimediaURL string

	// BlockedNetworks are networks the page fetcher must refuse besides the
	// ones that are never public. See safefetch.Policy.Blocking.
	BlockedNetworks []netip.Prefix

	// Logger receives the run trace. Nil means slog.Default, which is what the
	// server passes -- the field exists for tests, which need to read the
	// records back rather than watch them go to stderr.
	Logger *slog.Logger
}

// LLMStub is the CARAVEL_LLM_URL sentinel selecting the in-process fake
// provider rather than a real endpoint. Duplicated from config rather than
// imported, so this package does not depend on the app's configuration
// package for one string.
const LLMStub = "stub"

// New builds the assistant, or returns nil if it is not configured.
//
// A nil Assistant and a nil error is a success: it means the operator did not
// turn this on. Callers must check for nil rather than assuming a non-nil
// result, which is why the doc comment says so twice.
func New(opts Options) (Assistant, error) {
	if opts.LLMURL == "" {
		return nil, nil
	}

	var p provider
	// The stub answers with URLs on a loopback fixture host it starts itself,
	// so the fetcher it is paired with has to be allowed to reach exactly that
	// one address -- and nothing else, including every other loopback address.
	// See stub_fixture.go for what this buys and what it costs.
	policy := safefetch.PublicOnly()
	if opts.LLMURL == LLMStub {
		p = newStubProvider()
		policy = safefetch.Allowing(startStubFixture().addr)
	} else {
		p = newHTTPProvider(opts.LLMURL, opts.LLMKey, opts.LLMModel)
	}

	fetcher := newFetcherWithPolicy(policy.Blocking(opts.BlockedNetworks))

	search := opts.Searcher

	// Defaults filled and the combination checked here rather than at first
	// use, so a nonsensical setting is a startup failure naming the problem
	// instead of a run that behaves strangely once somebody presses the
	// button.
	limits := opts.Limits.withDefaults()
	if err := limits.validate(); err != nil {
		return nil, err
	}

	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}

	return &Agent{
		opts:      opts,
		provider:  p,
		search:    search,
		fetcher:   fetcher,
		geocoder:  opts.Geocoder,
		wikimedia: wikimedia.New(opts.WikimediaURL),
		limits:    limits,
		logger:    logger,
	}, nil
}

// Agent is the open-ended tool-calling loop. Milestone 4 fills in Propose.
type Agent struct {
	opts      Options
	provider  provider
	search    websearch.Searcher
	fetcher   *pageFetcher
	geocoder  *geocode.Client
	wikimedia *wikimedia.Client
	limits    Limits
	// logger is slog.Default unless Options names one. A field rather than a
	// call to slog.Default at each site so a test can hand in a handler over a
	// buffer and read back exactly what a run emitted.
	logger *slog.Logger
}

// Limits reports the effective guard rails, for the startup log.
func (a *Agent) Limits() Limits { return a.limits }

// assistUserAgent identifies our outbound requests to the sites the agent
// reads. Naming ourselves is the polite half of scraping and the useful half
// of being blocked: an operator who sees this in their logs can tell what it
// is and complain to the right project.
func assistUserAgent() string {
	return "Caravel/" + buildinfo.Version + " (self-hosted trip planner; +assistant)"
}
