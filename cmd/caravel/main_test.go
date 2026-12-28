package main

import (
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"testing"
	"testing/fstest"

	"caravel/internal/assist"
	"caravel/internal/config"
	"caravel/internal/httpapi"
	"caravel/internal/wikimedia"
)

// The gap these tests close is narrow and was expensive: internal/httpapi
// proves at length that an Options value is honoured -- TestAssistIsRateLimited
// and TestAssistRefusesWhenAllSlotsAreBusy both build a server from Options and
// watch the limits bite -- and internal/config proves the environment is parsed
// into a Config. Nothing proved the step between them, so two settings went
// missing for six stages while both halves stayed green.

func TestServerOptionsCarriesTheAssistLimits(t *testing.T) {
	// Deliberately values that are neither the defaults nor zero: passing the
	// default would make a dropped field indistinguishable from a set one.
	cfg := config.Config{AssistRateLimit: 11, AssistMaxConcurrent: 3}

	opts := serverOptions(cfg, httpapi.Options{})

	if opts.AssistRateLimit != 11 {
		t.Errorf("AssistRateLimit = %d, want 11", opts.AssistRateLimit)
	}
	if opts.AssistMaxConcurrent != 3 {
		t.Errorf("AssistMaxConcurrent = %d, want 3", opts.AssistMaxConcurrent)
	}
	if opts.AssistRateLimit == httpapi.DefaultAssistRateLimit {
		t.Error("AssistRateLimit happens to equal the default, which would make this test unable to fail")
	}
	if opts.AssistMaxConcurrent == httpapi.DefaultAssistMaxConcurrent {
		t.Error("AssistMaxConcurrent happens to equal the default, which would make this test unable to fail")
	}
}

// An unset limit stays zero rather than being defaulted here, because NewServer
// is what turns zero into the default (assistRateLimit / assistMaxConcurrent).
// Defaulting in both places would work today and diverge the day one of them
// changes.
func TestServerOptionsLeavesUnsetAssistLimitsAtZero(t *testing.T) {
	opts := serverOptions(config.Config{}, httpapi.Options{})

	if opts.AssistRateLimit != 0 || opts.AssistMaxConcurrent != 0 {
		t.Errorf("unset limits = %d/%d, want 0/0 so NewServer applies the defaults",
			opts.AssistRateLimit, opts.AssistMaxConcurrent)
	}
}

func TestServerOptionsCarriesTheRestOfTheConfiguration(t *testing.T) {
	proxies := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	cfg := config.Config{
		WebDir:          "web",
		TrustedProxies:  proxies,
		BaseURL:         "https://caravel.example",
		MetricsToken:    "0123456789abcdef",
		MapStyleURL:     "https://tiles.example/styles/day",
		MapStyleDarkURL: "https://tiles.example/styles/night",
	}

	opts := serverOptions(cfg, httpapi.Options{})

	// NoCache is derived, not copied: serving assets live from disk is the
	// whole reason not to let the browser keep them.
	if !opts.NoCache {
		t.Error("NoCache = false with CARAVEL_WEB_DIR set, want true")
	}
	if len(opts.TrustedProxies) != 1 || opts.TrustedProxies[0] != proxies[0] {
		t.Errorf("TrustedProxies = %v, want %v", opts.TrustedProxies, proxies)
	}
	if opts.BaseURL != cfg.BaseURL {
		t.Errorf("BaseURL = %q, want %q", opts.BaseURL, cfg.BaseURL)
	}
	if opts.MetricsToken != cfg.MetricsToken {
		t.Errorf("MetricsToken = %q, want %q", opts.MetricsToken, cfg.MetricsToken)
	}
	if opts.MapStyle.URL != cfg.MapStyleURL {
		t.Errorf("MapStyle.URL = %q, want %q", opts.MapStyle.URL, cfg.MapStyleURL)
	}
	if opts.MapStyle.DarkURL != cfg.MapStyleDarkURL {
		t.Errorf("MapStyle.DarkURL = %q, want %q", opts.MapStyle.DarkURL, cfg.MapStyleDarkURL)
	}
}

// The embedded-assets case, which is what a released instance runs.
func TestServerOptionsWithoutAWebDirLetsTheBrowserCache(t *testing.T) {
	if serverOptions(config.Config{}, httpapi.Options{}).NoCache {
		t.Error("NoCache = true with no CARAVEL_WEB_DIR, want false")
	}
}

// serverOptions only fills in the configured half; it must not disturb the
// collaborators main has already constructed and put in the same value.
func TestServerOptionsLeavesTheCollaboratorsAlone(t *testing.T) {
	webFS := fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("<!doctype html>")}}

	opts := serverOptions(config.Config{}, httpapi.Options{WebFS: webFS})

	if opts.WebFS == nil {
		t.Fatal("WebFS was dropped")
	}
	if _, err := opts.WebFS.Open("index.html"); err != nil {
		t.Errorf("WebFS no longer serves the file it was given: %v", err)
	}
}

// The image fetcher may reach a stub's fixture host only while that stub is in
// use, and no other loopback address even then.
func TestServerOptionsOpensFetchingToStubsOnly(t *testing.T) {
	assistStub := "http://" + assist.StubAddr() + "/cover.png"
	wikiStub := wikimedia.StubImageURL()
	const other = "http://127.0.0.1:1/cover.png"

	cases := []struct {
		name        string
		cfg         config.Config
		allow, deny []string
	}{
		{"nothing stubbed", config.Config{LLMURL: "https://llm.example"}, nil, []string{assistStub, wikiStub, other}},
		{"assistant", config.Config{LLMURL: config.LLMStub}, []string{assistStub}, []string{wikiStub, other}},
		{"wikimedia", config.Config{WikimediaURL: wikimedia.StubURL}, []string{wikiStub}, []string{assistStub, other}},
		{"search", config.Config{SearchProvider: "stub"}, []string{wikiStub}, []string{assistStub, other}},
	}
	for _, tc := range cases {
		policy := serverOptions(tc.cfg, httpapi.Options{}).FetchPolicy
		check := func(target string, want bool) {
			u, err := url.Parse(target)
			if err != nil {
				t.Fatal(err)
			}
			if err := policy.Guard(u); (err == nil) != want {
				t.Errorf("%s: Guard(%s) = %v, want allowed = %t", tc.name, target, err, want)
			}
		}
		for _, target := range tc.allow {
			check(target, true)
		}
		for _, target := range tc.deny {
			check(target, false)
		}
	}
}

// The setting has to reach both halves: the server fetches images and map
// links, the assistant fetches pages.
func TestBlockedNetworksReachEveryFetcher(t *testing.T) {
	networks := []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}
	cfg := config.Config{FetchBlockedNetworks: networks}

	policy := serverOptions(cfg, httpapi.Options{}).FetchPolicy
	if err := policy.Guard(&url.URL{Scheme: "http", Host: "203.0.113.7"}); err == nil {
		t.Error("the server may fetch from a blocked network")
	}
	if err := policy.Guard(&url.URL{Scheme: "http", Host: "198.51.100.7"}); err != nil {
		t.Errorf("an address outside the blocked network was refused: %v", err)
	}
	if got := assistOptions(cfg, assist.Options{}).BlockedNetworks; !slices.Equal(got, networks) {
		t.Errorf("assist BlockedNetworks = %v, want %v", got, networks)
	}
}

func TestHTTPServerTimeouts(t *testing.T) {
	srv := newHTTPServer(":0", http.NotFoundHandler())

	if srv.ReadHeaderTimeout <= 0 {
		t.Error("no ReadHeaderTimeout: a client that never finishes its headers is kept forever")
	}
	if srv.IdleTimeout <= 0 {
		t.Error("no IdleTimeout: an unused connection is kept forever")
	}
	if srv.ReadTimeout != 0 || srv.WriteTimeout != 0 {
		t.Error("ReadTimeout or WriteTimeout is set, which cuts off large uploads and the assistant's event stream")
	}
}
