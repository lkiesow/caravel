package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	webassets "caravel"
	"caravel/internal/assist"
	"caravel/internal/auth"
	"caravel/internal/buildinfo"
	"caravel/internal/config"
	"caravel/internal/db"
	"caravel/internal/geocode"
	"caravel/internal/httpapi"
	"caravel/internal/metrics"
	"caravel/internal/safefetch"
	"caravel/internal/storagefs"
	"caravel/internal/websearch"
	"caravel/internal/wikimedia"
)

// health is the container's HEALTHCHECK, and the reason it lives in this binary
// rather than in a shell command: the image is distroless, so there is no curl,
// no wget and no shell to run them from. `caravel -health` asks the server on
// this host whether it is up, which is exactly what an external check would do.
//
// Deliberately does not go through config.Load: a health check that fails
// because some unrelated variable is malformed would report the wrong thing,
// and the only setting it needs is the port.
func health() int {
	port := os.Getenv("CARAVEL_PORT")
	if port == "" {
		port = "8080"
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get("http://127.0.0.1:" + port + "/api/health")
	if err != nil {
		fmt.Fprintf(os.Stderr, "health: %v\n", err)
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// /api/health answers 503 when the database ping fails, which is a
		// server that is listening but cannot serve - unhealthy, not healthy.
		fmt.Fprintf(os.Stderr, "health: HTTP %d\n", resp.StatusCode)
		return 1
	}
	return 0
}

func main() {
	healthOnly := flag.Bool("health", false, "check whether the server on this host is healthy, then exit (used by the container HEALTHCHECK)")
	flag.Parse()
	if *healthOnly {
		os.Exit(health())
	}

	cfg, err := config.Load()
	if err != nil {
		// Before the logger exists, and deliberately: a configuration failure
		// includes a malformed CARAVEL_LOG_LEVEL, so there is nothing to
		// install yet and stderr is the only honest place for this.
		fmt.Fprintf(os.Stderr, "config: %v\n", err)
		os.Exit(1)
	}

	// Installed as the default so every package can reach it with slog.Default
	// rather than being handed a logger through five constructors. See
	// setupLogging for what the two settings do.
	setupLogging(cfg)

	if err := os.MkdirAll(cfg.UploadDir, 0o755); err != nil {
		fatal("create upload dir", err)
	}

	dbConn, err := db.Open(cfg.DBDriver, cfg.DBDSN)
	if err != nil {
		fatal("db", err)
	}
	defer dbConn.Close()

	store, err := db.NewStore(cfg.DBDriver, dbConn)
	if err != nil {
		fatal("store", err)
	}
	authService := auth.NewService(store)
	var blob storagefs.Blob = storagefs.NewLocalFS(cfg.UploadDir)

	// One geocoder, shared: /api/geocode proxies through it and the assistant
	// resolves proposed addresses with it. Nil when unconfigured, which
	// disables both.
	geocoder := geocode.New(cfg.GeocoderURL)

	// One web-search backend, shared: the assistant researches with it and
	// the image picker searches with it. Built here rather than inside
	// assist.New because since Stage 21 Milestone 7 it has two consumers and
	// is no longer the assistant's private dependency -- an instance may
	// configure a search provider with no LLM at all.
	searcher, err := websearch.New(cfg.SearchProvider, cfg.SearchKey, cfg.SearchURL)
	if err != nil {
		fatal("search", err)
	}

	// Wikipedia needs no configuration and no key, which is what makes the
	// image picker work on a stock instance.
	wiki := wikimedia.New(cfg.WikimediaURL)

	// Nil when unconfigured, which is not an error: it means the operator did
	// not turn the assistant on. See internal/assist.
	assistant, err := assist.New(assistOptions(cfg, assist.Options{
		Searcher: searcher,
		Geocoder: geocoder,
	}))
	if err != nil {
		fatal("assist", err)
	}
	// Logged rather than left implicit: these bound what the instance can
	// spend, and "what is this server actually running with" should be
	// answerable from the log rather than by reading a running process's
	// environment.
	if a, ok := assistant.(*assist.Agent); ok {
		rate := cfg.AssistRateLimit
		if rate <= 0 {
			rate = httpapi.DefaultAssistRateLimit
		}
		concurrent := cfg.AssistMaxConcurrent
		if concurrent <= 0 {
			concurrent = httpapi.DefaultAssistMaxConcurrent
		}
		slog.Info("assist enabled",
			"limits", a.Limits().String(),
			"rate_per_min_per_ip", rate,
			"max_concurrent", concurrent,
			"search", cfg.SearchProvider)
	}

	go sweepExpiredSessionsPeriodically(store)

	// Built only when a token is set, so an instance without one carries no
	// instrumentation at all. The blob store is wrapped here, before the
	// server is handed it, so every upload path is measured by construction.
	var m *metrics.Metrics
	if cfg.MetricsToken != "" {
		m = metrics.New(dbConn, store)
		blob = m.InstrumentBlob(blob)
	}

	webFS := httpapi.WebFS(webassets.FS(), cfg.WebDir)
	server := httpapi.NewServer(serverOptions(cfg, httpapi.Options{
		DB:        dbConn,
		Store:     store,
		Auth:      authService,
		Blob:      blob,
		WebFS:     webFS,
		Geocoder:  geocoder,
		Assist:    assistant,
		Wikimedia: wiki,
		Searcher:  searcher,
		Metrics:   m,
	}))

	slog.Info("caravel listening",
		"version", buildinfo.Version,
		"port", cfg.Port,
		"db", cfg.DBDriver,
		"assist", assistant != nil,
		// Reported separately from "assist" because since Milestone 7 the two
		// are separable: the image picker works with no LLM, and its
		// Wikipedia half works with nothing configured at all. What is worth
		// logging is therefore the half that *is* conditional -- whether the
		// configured search backend can also search for images.
		"image_search_web", webImageSearch(searcher),
		"metrics", m != nil)
	if err := newHTTPServer(":"+cfg.Port, server).ListenAndServe(); err != nil {
		fatal("server", err)
	}
}

// newHTTPServer sets the connection timeouts, which http.ListenAndServe leaves
// off: without them a client can hold a connection open forever.
//
// ReadTimeout and WriteTimeout are left out on purpose. Each is one fixed limit
// for every request, so the first would cut off large uploads and the second
// large downloads and the assistant's event stream. Slow request bodies are
// handled in httpapi instead, see limitSlowBodies there.
func newHTTPServer(addr string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		// Longer than the two minutes for which Caddy keeps an idle connection
		// to its backend. The proxy should be the one to close it, or it may
		// send a request just as the connection goes away.
		IdleTimeout: 3 * time.Minute,
	}
}

// serverOptions fills in everything the HTTP server takes from configuration,
// on top of the collaborators main has already built.
//
// A function rather than a literal inside main so that it can be tested. Every
// assignment here is a place a configured value can quietly fail to arrive,
// and two of them did: AssistRateLimit and AssistMaxConcurrent were parsed,
// range-checked, documented, sampled in .env.sample and reported at startup
// from Stage 21 until Stage 27, and never passed on -- so the server ran on
// the defaults while the log confidently named the operator numbers. Nothing
// caught it because main is not callable from a test and every test built its
// own Options. This is the seam that makes config-reaches-Options assertable.
func serverOptions(cfg config.Config, opts httpapi.Options) httpapi.Options {
	// Serving the web assets live from disk means the browser must keep none
	// of them: they change under the running process.
	opts.NoCache = cfg.WebDir != ""
	// Empty when the operator set CARAVEL_TRUSTED_PROXIES=none, which is the
	// documented way to trust nothing.
	opts.TrustedProxies = cfg.TrustedProxies
	// Empty is the normal case: the origin is then derived per request.
	opts.BaseURL = cfg.BaseURL
	// The token rather than the instrumentation: main builds Metrics, since
	// it needs the database and the store, and passes it in the literal.
	opts.MetricsToken = cfg.MetricsToken
	// Zero means "left alone" for both, and NewServer turns exactly that into
	// DefaultAssistRateLimit and DefaultAssistMaxConcurrent -- so the raw
	// configured value belongs here, not a pre-defaulted one. The startup log
	// above defaults the same way, which is what makes the two agree.
	opts.AssistRateLimit = cfg.AssistRateLimit
	opts.AssistMaxConcurrent = cfg.AssistMaxConcurrent
	opts.FetchPolicy = fetchPolicy(cfg)
	opts.MapStyle = httpapi.MapStyleSettings{
		URL:     cfg.MapStyleURL,
		DarkURL: cfg.MapStyleDarkURL,
	}
	return opts
}

// assistOptions fills in everything the assistant takes from configuration. A
// function for the same reason serverOptions is one: to be testable.
func assistOptions(cfg config.Config, opts assist.Options) assist.Options {
	opts.LLMURL = cfg.LLMURL
	opts.LLMKey = cfg.LLMKey
	opts.LLMModel = cfg.LLMModel
	// The same endpoint the image picker uses, so an instance pinned to a
	// mirror is pinned for both.
	opts.WikimediaURL = cfg.WikimediaURL
	opts.BlockedNetworks = cfg.FetchBlockedNetworks
	opts.Limits = assist.Limits{
		RunDuration:   cfg.AssistTimeout,
		AnswerTimeout: cfg.AssistAnswerTimeout,
		MaxTurns:      cfg.AssistMaxTurns,
		MaxToolCalls:  cfg.AssistMaxToolCalls,
		MaxTokens:     cfg.AssistMaxTokens,
		AnswerReserve: cfg.AssistAnswerReserve,
	}
	return opts
}

// fetchPolicy is where the server may go for a URL that a user or a web page
// supplied: public addresses only, minus the networks the operator blocked,
// plus the fixture hosts of whichever stubs are in use. Those serve their
// pictures from loopback, and without the exception the UI suite could never
// see an image being saved.
func fetchPolicy(cfg config.Config) safefetch.Policy {
	var fixtures []string
	if cfg.LLMURL == config.LLMStub {
		fixtures = append(fixtures, assist.StubAddr())
	}
	// The stub web search borrows its picture from the stub encyclopaedia.
	if strings.TrimSpace(cfg.WikimediaURL) == wikimedia.StubURL || cfg.SearchProvider == "stub" {
		fixtures = append(fixtures, wikimedia.StubAddr())
	}
	return safefetch.Allowing(fixtures...).Blocking(cfg.FetchBlockedNetworks)
}

// webImageSearch names the backend behind the web half of the image picker,
// or says why there is none. A string rather than a bool because "configured
// but cannot do images" is the answer an operator is most likely to be
// surprised by, and it is invisible in a true/false.
func webImageSearch(searcher websearch.Searcher) string {
	if searcher == nil {
		return "none"
	}
	if _, ok := searcher.(websearch.ImageSearcher); !ok {
		return searcher.Name() + " (no image search)"
	}
	return searcher.Name()
}

// setupLogging installs the process-wide logger.
//
// Text by default because a self-hosted instance's log is read by a person in
// journalctl or `docker logs`, where one line per record beats a wall of JSON.
// CARAVEL_LOG_FORMAT=json is there for anyone shipping to something that
// parses.
//
// The level is what makes the assistant's run trace reachable: at info the
// server says what it is doing, at debug internal/assist accounts for every
// turn, every tool call and where the time went. See the note on logging in
// that package for what must never appear in it.
func setupLogging(cfg config.Config) {
	opts := &slog.HandlerOptions{Level: cfg.LogLevel}
	var handler slog.Handler
	if cfg.LogFormat == "json" {
		handler = slog.NewJSONHandler(os.Stderr, opts)
	} else {
		handler = slog.NewTextHandler(os.Stderr, opts)
	}
	slog.SetDefault(slog.New(handler))
}

// fatal replaces log.Fatalf: the same "say why and stop", through the logger
// the operator configured rather than around it.
func fatal(what string, err error) {
	slog.Error("caravel: cannot start", "at", what, "err", err)
	os.Exit(1)
}

// sweepExpiredSessionsPeriodically deletes expired session rows so the
// table doesn't grow unbounded on a long-running instance. Sessions already
// stop authenticating once expired (see auth.Service.ValidateSession); this
// is just cleanup.
func sweepExpiredSessionsPeriodically(store db.Store) {
	ticker := time.NewTicker(1 * time.Hour)
	defer ticker.Stop()
	for range ticker.C {
		if err := store.DeleteExpiredSessions(context.Background(), time.Now().UTC()); err != nil {
			slog.Warn("session sweep failed", "err", err)
		}
	}
}
