package httpapi

import (
	"database/sql"
	"io/fs"
	"mime"
	"net/http"
	"net/netip"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"caravel/internal/assist"
	"caravel/internal/auth"
	"caravel/internal/buildinfo"
	"caravel/internal/db"
	"caravel/internal/geocode"
	"caravel/internal/metrics"
	"caravel/internal/safefetch"
	"caravel/internal/storagefs"
	"caravel/internal/webbundle"
	"caravel/internal/websearch"
	"caravel/internal/wikimedia"
)

func init() {
	// Go's mime package has neither extension in its builtin table, so
	// http.FileServer would fall back to the system /etc/mime.types - and
	// serve manifest.webmanifest as text/plain if that file is missing or has
	// no entry for it.
	//
	// The webmanifest line is load-bearing: no /etc/mime.types anywhere lists
	// that extension. The woff2 line is belt and braces, and worth being honest
	// about: it was added in Stage 18 Milestone 1 on the theory that the
	// container would lack /etc/mime.types, and Milestone 7 disproved that -
	// gcr.io/distroless/static ships the file, woff2 line included, and the
	// image serves font/woff2 with this line removed. It stays because it makes
	// the served type a property of this program rather than of whatever base
	// image someone builds on (a scratch image has no such file), but nothing
	// currently depends on it.
	_ = mime.AddExtensionType(".webmanifest", "application/manifest+json")
	_ = mime.AddExtensionType(".woff2", "font/woff2")
}

type Server struct {
	DB      *sql.DB
	Store   db.Store
	Auth    *auth.Service
	Blob    storagefs.Blob
	WebFS   http.FileSystem // static assets (embedded, or a live directory in dev)
	NoCache bool            // true when serving from a live directory (dev mode)
	// TrustedProxies are the networks whose X-Forwarded-For is believed. See
	// clientIP, and config.DefaultTrustedProxies for what fills this normally.
	TrustedProxies []netip.Prefix
	// BaseURL pins the public origin for the shell social tags, scheme and
	// host with no trailing slash. Empty derives it per request. See
	// requestOrigin.
	BaseURL string
	// assetETags maps a URL path to the strong ETag of the file it serves,
	// hashed once at startup. Nil in dev, where NoCache says not to keep
	// anything and the files change under the process anyway.
	assetETags assetETagMap
	// bundle is the minified, content-hashed build of the frontend, made once
	// at startup. Nil in dev, which serves the source live, and nil when the
	// build failed -- the source is then served unbundled, as it always was.
	bundle *webbundle.Bundle
	// assetDirVersions maps a directory ("/fonts") to the hash of the files
	// directly in it, and assetURLs maps each file in a versioned directory to
	// its /v/<hash>/ URL. Nil in dev. See buildAssetVersions.
	assetDirVersions map[string]string
	assetURLs        map[string]string
	// Geocoder resolves place names to coordinates for /api/geocode. Nil
	// means address search is switched off: the endpoint reports that plainly
	// and the client hides the control. Shared with Assist below, which
	// resolves the addresses the model proposes through the same client.
	Geocoder *geocode.Client
	// Assist proposes location metadata via an LLM. Nil means the feature is
	// not configured, which is the only off switch: the route answers 501,
	// /auth/me reports the capability as absent and the client hides the
	// control. Same shape as GeocoderURL above.
	Assist assist.Assistant
	// Wikimedia backs the Wikipedia half of the image picker. Never nil in
	// production -- it needs no configuration and no key, which is what makes
	// "Search for an image" work on a stock instance. Nil switches that half
	// off, which is what a test that wants no outbound calls does.
	Wikimedia *wikimedia.Client
	// ImageSearch is the *optional* other half: the configured search backend,
	// when it can search for images. Nil when none is configured, or when the
	// one that is cannot (Ollama Cloud has no images endpoint).
	ImageSearch websearch.ImageSearcher
	// images fetches pictures from URLs that users and web pages supply. See
	// Options.FetchPolicy for where it may go; map links use the same policy.
	images      *imageFetcher
	fetchPolicy safefetch.Policy
	// assistSlots is a counting semaphore over in-flight assist runs; see
	// DefaultAssistMaxConcurrent. A buffered channel rather than a mutex and
	// a counter, so the non-blocking "is there room" question is one select.
	assistSlots        chan struct{}
	LoginLimiter       *rateLimiter
	GeocodeLimiter     *rateLimiter
	AssistLimiter      *rateLimiter
	ImageSearchLimiter *rateLimiter
	// MapStyle is what /api/map/config hands the frontend, already resolved
	// against the defaults, so nothing downstream has to ask "is this the
	// configured value or the fallback".
	MapStyle MapStyleSettings
	// Metrics is the Prometheus instrumentation, nil when metrics are off;
	// MetricsToken is the bearer token GET /metrics demands. See handleMetrics.
	Metrics      *metrics.Metrics
	MetricsToken string
	// bodyGrace is defaultBodyGrace, except in tests that cannot wait that
	// long. See limitSlowBodies.
	bodyGrace time.Duration
	router    chi.Router
}

// Options are NewServer's dependencies and settings.
//
// A struct rather than positional parameters, as of Stage 14 Milestone 5. The
// signature had reached eight arguments of which four were bare bools and
// strings, so `NewServer(..., false, true, "")` said nothing at either call
// site about which flag was which — and this milestone was removing one of
// them, which is the moment to stop widening it. Whether registration is open
// is deliberately absent: it lives in app_settings, where an admin can change
// it (see settings.go).
type Options struct {
	DB    *sql.DB
	Store db.Store
	Auth  *auth.Service
	Blob  storagefs.Blob
	// WebFS is the static asset tree: the embedded copy, or a live directory
	// in dev.
	WebFS fs.FS
	// NoCache disables asset caching, for serving from a live directory.
	NoCache bool
	// Geocoder backs /api/geocode; nil disables address search.
	Geocoder *geocode.Client
	// Assist is the location-metadata assistant, or nil when unconfigured.
	Assist assist.Assistant
	// Wikimedia backs the Wikipedia half of /api/trips/{id}/image-search.
	Wikimedia *wikimedia.Client
	// Searcher is the configured web-search backend, shared with Assist. The
	// image endpoint uses it only if it also implements websearch.ImageSearcher.
	Searcher websearch.Searcher
	// FetchPolicy is where the server may go for a URL it did not choose: an
	// image added by URL, or a pasted map link. The zero value allows public
	// addresses only. A real instance can only narrow that further; the
	// exceptions are the stubs' loopback fixture hosts, and tests.
	FetchPolicy safefetch.Policy
	// AssistRateLimit is runs per minute per client address. Zero takes
	// defaultAssistRateLimit. This is the only thing bounding how *many* runs
	// happen -- assist.Limits bounds what one run may spend -- so the
	// worst-case cost of an instance is roughly the two multiplied together.
	AssistRateLimit int
	// AssistMaxConcurrent bounds how many runs may be in flight at once. Zero
	// takes DefaultAssistMaxConcurrent.
	AssistMaxConcurrent int
	// TrustedProxies are the networks whose X-Forwarded-For header is trusted
	// when attributing a request to a client address. Nil trusts none, which
	// is what a test wants unless it is testing this; production passes
	// config.DefaultTrustedProxies unless the operator narrowed it.
	TrustedProxies []netip.Prefix
	// MapStyle is the pair of MapLibre styles the browser draws. Zero fields
	// take the defaults below.
	MapStyle MapStyleSettings
	// BaseURL pins the public origin used by the shell social tags. Empty --
	// the usual case, and what a test wants -- derives it from each request.
	BaseURL string
	// Metrics counts requests and serves GET /metrics. Nil -- what a test
	// wants unless it is testing this -- switches both off.
	Metrics *metrics.Metrics
	// MetricsToken is the bearer token /metrics requires. Empty leaves the
	// endpoint answering 404 even when Metrics is set.
	MetricsToken string
}

// DefaultAssistRateLimit is far tighter than the other limiters because the
// budget being protected is different in kind: a login attempt costs a hash
// and a geocode costs somebody else a cheap lookup, but one assist run is a
// multi-turn LLM conversation the instance owner pays for by the token. Six a
// minute is generous for a human filling in a form and ungenerous for anything
// else.
// Exported so the startup log can report the *effective* value rather than
// the configured one, which is zero whenever the operator left it alone.
const DefaultAssistRateLimit = 6

// DefaultAssistMaxConcurrent bounds runs in flight at once.
//
// The rate limiter above bounds how often runs *start*, per client address.
// This bounds how many are alive across the whole instance, which is the
// number that actually decides the worst-case bill and the worst-case load:
// without it, ten browser tabs are ten simultaneous multi-turn conversations
// against a metered API, and the per-IP limiter does not see them as related.
//
// Four rather than one, because a household or a small group planning
// together should not queue behind each other, and rather than twenty because
// this is a self-hosted app for a handful of people and the failure it guards
// is financial.
const DefaultAssistMaxConcurrent = 4

func NewServer(opts Options) *Server {
	s := &Server{
		DB:             opts.DB,
		Store:          opts.Store,
		Auth:           opts.Auth,
		Blob:           opts.Blob,
		WebFS:          http.FS(opts.WebFS),
		NoCache:        opts.NoCache,
		TrustedProxies: opts.TrustedProxies,
		BaseURL:        opts.BaseURL,
		Geocoder:       opts.Geocoder,
		Assist:         opts.Assist,
		Wikimedia:      opts.Wikimedia,
		images:         newImageFetcher(opts.FetchPolicy),
		fetchPolicy:    opts.FetchPolicy,
		// 20/minute/IP. Higher than login's 10 because a search is a normal,
		// repeated action rather than a credential attempt, and still far
		// under what would embarrass us upstream.
		LoginLimiter:   newRateLimiter(10, time.Minute),
		GeocodeLimiter: newRateLimiter(20, time.Minute),
		AssistLimiter:  newRateLimiter(assistRateLimit(opts.AssistRateLimit), time.Minute),
		// 10/minute/IP. Between the two above on purpose: one search is
		// several upstream calls (up to three to Wikimedia, one to a metered
		// search API) but it is still a person pressing a button, not a run
		// that costs by the token.
		ImageSearchLimiter: newRateLimiter(10, time.Minute),
		assistSlots:        make(chan struct{}, assistMaxConcurrent(opts.AssistMaxConcurrent)),
		MapStyle:           opts.MapStyle.withDefaults(),
		Metrics:            opts.Metrics,
		MetricsToken:       opts.MetricsToken,
		bodyGrace:          defaultBodyGrace,
	}
	// Hashing the asset tree is skipped in dev: the files change under the
	// running process, so a startup snapshot of their hashes would be wrong
	// by the first edit, and NoCache already tells the browser to keep none
	// of it.
	if !opts.NoCache {
		s.assetETags = buildAssetETags(opts.WebFS)
		s.assetDirVersions, s.assetURLs = buildAssetVersions(s.assetETags)
		s.bundle = buildBundle(opts.WebFS, s.assetURLs)
	}
	// The image searcher is the configured backend *if* it can do images --
	// a type assertion rather than a second registry, so a backend that
	// cannot simply contributes nothing and the Wikipedia half carries the
	// feature. See websearch.ImageSearcher.
	if is, ok := opts.Searcher.(websearch.ImageSearcher); ok {
		s.ImageSearch = is
	}
	s.router = s.buildRouter()
	go s.sweepLimitersPeriodically()
	return s
}

func assistRateLimit(configured int) int {
	if configured <= 0 {
		return DefaultAssistRateLimit
	}
	return configured
}

func assistMaxConcurrent(configured int) int {
	if configured <= 0 {
		return DefaultAssistMaxConcurrent
	}
	return configured
}

// acquireAssistSlot takes a slot if one is free, returning a release function.
// Never blocks: a request that waited behind three others would only time out
// further downstream, and refusing lets the client decide whether to retry.
func (s *Server) acquireAssistSlot() (func(), bool) {
	select {
	case s.assistSlots <- struct{}{}:
		var once sync.Once
		return func() { once.Do(func() { <-s.assistSlots }) }, true
	default:
		return nil, false
	}
}

func (s *Server) sweepLimitersPeriodically() {
	ticker := time.NewTicker(10 * time.Minute)
	defer ticker.Stop()
	for range ticker.C {
		s.LoginLimiter.sweep()
		s.GeocodeLimiter.sweep()
		s.AssistLimiter.sweep()
		s.ImageSearchLimiter.sweep()
	}
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.router.ServeHTTP(w, r)
}

func (s *Server) buildRouter() chi.Router {
	r := chi.NewRouter()
	// Outermost, which it relies on.
	r.Use(s.limitSlowBodies)
	r.Use(middleware.Logger)
	// Outside Recoverer, so a panic is counted as the 500 it is answered with.
	r.Use(s.Metrics.Middleware)
	r.Use(middleware.Recoverer)
	r.Use(securityHeaders)
	r.Use(middleware.Compress(5))
	r.Use(s.Auth.Middleware)

	r.Route("/api", func(r chi.Router) {
		// Set here rather than inherited from the root: chi hands a parent's
		// NotFound to every subrouter that has none, so without this an
		// unknown API path fell through to serveStatic and got the SPA shell
		// with a 200 -- a client typo that looked like a success. Every
		// nested Route below inherits this one instead. MethodNotAllowed is
		// left as chi's default on purpose: a custom one would lose the Allow
		// header, which chi only sets in its own handler.
		r.NotFound(func(w http.ResponseWriter, r *http.Request) {
			writeError(w, http.StatusNotFound, "not found")
		})

		r.Get("/health", s.handleHealth)

		r.Route("/auth", func(r chi.Router) {
			r.With(s.rateLimitLogin).Post("/register", s.handleRegister)
			r.With(s.rateLimitLogin).Post("/login", s.handleLogin)
			r.Post("/logout", s.handleLogout)
			// Unauthenticated: the login page needs this before anyone has a
			// session. See handleAuthConfig for why publishing it is fine.
			r.Get("/config", s.handleAuthConfig)
			r.With(auth.RequireAuth).Get("/me", s.handleMe)
			// Rate limited like login for the same reason: it takes the current
			// password, so it is another place to guess one.
			r.With(auth.RequireAuth, s.rateLimitLogin).Post("/password", s.handleChangePassword)
		})

		// Not trip-scoped: the Members tab searches for someone who is by
		// definition not on the trip yet. Filtering out people already on it
		// happens on the client, which already has the member list.
		r.With(auth.RequireAuth).Get("/users/search", s.handleSearchUsers)

		// Not trip-scoped: the tile layer is an instance-wide setting, and
		// the same answer serves the trip map, the location view and the
		// coordinate picker. See handleMapConfig.
		r.With(auth.RequireAuth).Get("/map/config", s.handleMapConfig)

		// Not trip-scoped either: it renders the text sitting in the caller's
		// own textarea, so there is nothing to authorize against but the
		// session. See internal/httpapi/markdown.go.
		r.With(auth.RequireAuth).Post("/markdown/preview", s.handleMarkdownPreview)

		// Behind RequireAuth as well as its own limiter: this endpoint spends
		// an external service's quota, so it is not for anonymous callers.
		r.With(auth.RequireAuth, s.rateLimitGeocode).Get("/geocode", s.handleGeocode)
		// The same limiter as the forward direction, deliberately: both spend
		// the same third party's budget, and giving the new one its own bucket
		// would double what one client can ask of them.
		r.With(auth.RequireAuth, s.rateLimitGeocode).Get("/geocode/reverse", s.handleReverseGeocode)
		// Also on the geocode limiter, though it talks to Google rather than to
		// the geocoder: it is the same shape of thing -- an outbound request
		// made on a user keystroke -- and a separate bucket would just double
		// what one client can spend.
		r.With(auth.RequireAuth, s.rateLimitGeocode).Get("/geocode/link", s.handleResolveMapLink)

		// Account administration. requireAdmin sits inside RequireAuth: an
		// anonymous caller gets 401 and a logged-in non-admin 403, which are
		// genuinely different situations for a client to react to.
		r.Route("/admin", func(r chi.Router) {
			r.Use(auth.RequireAuth, requireAdmin)
			r.Get("/users", s.handleAdminListUsers)
			r.Post("/users", s.handleAdminCreateUser)
			r.Patch("/users/{userId}", s.handleAdminUpdateUser)
			r.Post("/users/{userId}/password", s.handleAdminResetPassword)
			r.Delete("/users/{userId}", s.handleAdminDeleteUser)
			r.Put("/settings/open-signup", s.handleAdminSetOpenSignup)
		})

		r.Route("/trips", func(r chi.Router) {
			r.Use(auth.RequireAuth)
			r.Get("/", s.handleListTrips)
			r.Post("/", s.handleCreateTrip)
			r.Route("/{tripId}", func(r chi.Router) {
				r.Get("/", s.handleGetTrip)
				r.Patch("/", s.handleUpdateTrip)
				r.Delete("/", s.handleDeleteTrip)

				r.Get("/locations", s.handleListLocations)
				r.Post("/locations", s.handleCreateLocation)
				// Several locations in one transaction -- see
				// locations_batch.go.
				r.Post("/locations/batch", s.handleCreateLocationsBatch)

				r.Get("/tags", s.handleListTripTags)

				r.Get("/map", s.handleGetTripMap)

				// Editor, not viewer: a viewer could not save the result, and
				// the request may carry the trip title and dates outward to a
				// third party. Its own limiter -- see AssistLimiter.
				r.With(s.rateLimitAssist).Post("/assist/location", s.handleAssistLocation)
				// Plural, and the same limiter: a trip-level run costs more than
				// a single-location one, not less.
				r.With(s.rateLimitAssist).Post("/assist/locations", s.handleAssistSuggest)

				r.Get("/itinerary", s.handleGetItinerary)
				r.Put("/itinerary/days/{date}", s.handleSetItineraryDayNotes)

				// The trip notepad. One document per trip, so there is no
				// collection and no note id -- the trip is the key.
				r.Get("/notes", s.handleGetTripNote)
				r.Put("/notes", s.handleSetTripNote)

				// The trip's additional currencies and their rates. Reading
				// needs only viewer, like the ledger itself: a viewer has to
				// be able to format an amount they are allowed to see.
				// Writing needs editor, matching PATCH /trips/{tripId} --
				// this is a trip setting, not a membership decision.
				r.Get("/currencies", s.handleGetTripCurrencies)
				r.Put("/currencies", s.handleSetTripCurrencies)

				r.Put("/preview-image", s.handleSetTripPreviewImage)
				r.Post("/media", s.handleUploadMedia)
				r.Post("/media/url", s.handleCreateMediaURL)
				// Trip-scoped because it is reached from a trip's editor and
				// authorized as an edit, and behind its own limiter because
				// it spends somebody else's quota. See imagesearch.go.
				r.With(s.rateLimitImageSearch).Get("/image-search", s.handleImageSearch)

				r.Get("/files", s.handleListTripFiles)
				r.Post("/files", s.handleUploadTripFile)

				r.Get("/checklists", s.handleListChecklists)
				r.Post("/checklists", s.handleCreateChecklist)

				// Reading the ledger needs only viewer: everyone on a trip may
				// see what it cost, including someone who cannot change it.
				r.Get("/expenses", s.handleListExpenses)
				r.Post("/expenses", s.handleCreateExpense)

				// Reading the member list needs only viewer: everyone on a
				// trip may see who else is on it. The writes are owner-only,
				// except that handleRemoveMember also serves "leave trip" and
				// so does its own check.
				r.Get("/members", s.handleListMembers)
				r.Post("/members", s.handleAddMember)
				r.Put("/members/{userId}", s.handleSetMemberRole)
				r.Delete("/members/{userId}", s.handleRemoveMember)
			})
		})

		r.Route("/files/{fileId}", func(r chi.Router) {
			r.Use(auth.RequireAuth)
			r.Patch("/", s.handleUpdateFileNote)
			r.Delete("/", s.handleDeleteFile)
			r.Put("/visibility", s.handleSetFileVisibility)
			r.Get("/download", s.handleDownloadFile)
		})

		r.Route("/checklists/{checklistId}", func(r chi.Router) {
			r.Use(auth.RequireAuth)
			r.Patch("/", s.handleRenameChecklist)
			r.Delete("/", s.handleDeleteChecklist)
			r.Put("/visibility", s.handleSetChecklistVisibility)
			// A create, not a mutation of the source, so it sits here rather
			// than under the trip: the id in the path says what to copy.
			r.Post("/duplicate", s.handleDuplicateChecklist)
			r.Post("/items", s.handleCreateChecklistItem)
			r.Patch("/items/{itemId}", s.handleSetChecklistItemChecked)
			// Separate from the PATCH above, which carries `checked`: ticking is
			// a different action from rewording, and one endpoint taking either
			// would make an absent field ambiguous.
			r.Put("/items/{itemId}/text", s.handleUpdateChecklistItemText)
			r.Delete("/items/{itemId}", s.handleDeleteChecklistItem)
		})

		r.Route("/expenses/{expenseId}", func(r chi.Router) {
			r.Use(auth.RequireAuth)
			// No visibility route and no per-field endpoints: an expense is
			// four fields that are edited together, so PATCH carries all of
			// them. See the note on expenseRequest for what an absent payer
			// means, which differs between create and update.
			r.Patch("/", s.handleUpdateExpense)
			r.Delete("/", s.handleDeleteExpense)
		})

		r.Route("/media/{mediaId}", func(r chi.Router) {
			r.Use(auth.RequireAuth)
			r.Get("/file", s.handleServeMedia)
		})

		r.Route("/itinerary/days/{dayId}", func(r chi.Router) {
			r.Use(auth.RequireAuth)
			r.Delete("/", s.handleDeleteItineraryDay)
			r.Post("/entries", s.handleCreateItineraryEntry)
			// PUT on the collection, not PATCH on an entry: reordering is one
			// statement about the whole day, and the body is every entry id in
			// the order they should end up in.
			r.Put("/entries/order", s.handleReorderItineraryEntries)
			// PATCH on the entry, with the target *date* in the body: the path
			// names the day the entry is on now, which is what authorizes the
			// call. See handleMoveItineraryEntry for why a date and not a day
			// id.
			r.Patch("/entries/{entryId}", s.handleMoveItineraryEntry)
			r.Delete("/entries/{entryId}", s.handleDeleteItineraryEntry)
		})

		r.Route("/locations/{locationId}", func(r chi.Router) {
			r.Use(auth.RequireAuth)
			r.Get("/", s.handleGetLocation)
			r.Patch("/", s.handleUpdateLocation)
			r.Delete("/", s.handleDeleteLocation)

			r.Put("/geo", s.handlePutLocationGeo)
			r.Put("/image", s.handleSetLocationImage)

			r.Post("/links", s.handleCreateLocationLink)
			r.Delete("/links/{linkId}", s.handleDeleteLocationLink)

			r.Get("/files", s.handleListLocationFiles)
			r.Post("/files", s.handleUploadLocationFile)
		})
	})

	// Ahead of the static tree because it is not served as a plain file: the
	// build fingerprint is substituted into it, which is what makes a deploy
	// invalidate the worker's cache without anyone editing a constant.
	r.Get("/sw.js", s.handleServiceWorker)

	// Top level rather than under /api, which is the JSON API for the app,
	// and registered even when metrics are off so that the path answers 404
	// instead of falling through to the page shell with a 200.
	r.Get("/metrics", s.handleMetrics)

	fileServer := http.FileServer(s.WebFS)
	r.NotFound(func(w http.ResponseWriter, r *http.Request) {
		s.serveStatic(fileServer, w, r)
	})

	return r
}

type healthResponse struct {
	Status  string `json:"status"`
	Version string `json:"version"`
}

// The version is reported here as well as in the startup banner so a test, a
// deploy script or a person can ask the *running* server what it is, without
// access to its logs — the banner is only visible to whoever started it. This
// endpoint is unauthenticated, so the SHA is public; for a self-hosted app
// whose source is public anyway that is information, not a secret.
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if err := s.DB.PingContext(r.Context()); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, healthResponse{Status: "error", Version: buildinfo.Version})
		return
	}
	writeJSON(w, http.StatusOK, healthResponse{Status: "ok", Version: buildinfo.Version})
}
