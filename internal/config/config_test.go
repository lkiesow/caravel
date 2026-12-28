package config

import (
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"
)

// Load reads the process environment, so each case sets exactly the vars it
// cares about and t.Setenv restores them. The assistant vars have no defaults,
// so an unset var really is off.
func TestLoadAssistValidation(t *testing.T) {
	cases := []struct {
		name    string
		env     map[string]string
		wantErr string // substring; empty means the config must load
		check   func(*testing.T, Config)
	}{
		{
			name: "unset is off, and not an error",
			env:  map[string]string{},
			check: func(t *testing.T, c Config) {
				if c.AssistEnabled() {
					t.Error("AssistEnabled() = true with nothing configured")
				}
			},
		},
		{
			name: "url and model together enable it",
			env:  map[string]string{"CARAVEL_LLM_URL": "https://example.invalid/v1", "CARAVEL_LLM_MODEL": "some-model"},
			check: func(t *testing.T, c Config) {
				if !c.AssistEnabled() {
					t.Error("AssistEnabled() = false with url and model set")
				}
			},
		},
		{
			name: "the stub sentinel is a valid url",
			env:  map[string]string{"CARAVEL_LLM_URL": "stub", "CARAVEL_LLM_MODEL": "stub"},
			check: func(t *testing.T, c Config) {
				if c.LLMURL != LLMStub {
					t.Errorf("LLMURL = %q, want %q", c.LLMURL, LLMStub)
				}
			},
		},
		{
			// The half-configured cases are the point of validating at
			// startup: without this the capability reads as on and the
			// feature fails only when somebody presses the button.
			name:    "url without model is refused",
			env:     map[string]string{"CARAVEL_LLM_URL": "https://example.invalid/v1"},
			wantErr: "CARAVEL_LLM_MODEL is empty",
		},
		{
			name:    "model without url is refused",
			env:     map[string]string{"CARAVEL_LLM_MODEL": "some-model"},
			wantErr: "CARAVEL_LLM_URL is empty",
		},
		{
			name: "a known search provider is accepted",
			env: map[string]string{
				"CARAVEL_LLM_URL": "stub", "CARAVEL_LLM_MODEL": "stub",
				"CARAVEL_SEARCH_PROVIDER": "serper", "CARAVEL_SEARCH_KEY": "k",
			},
			check: func(t *testing.T, c Config) {
				if c.SearchProvider != "serper" {
					t.Errorf("SearchProvider = %q", c.SearchProvider)
				}
			},
		},
		{
			name: "brave is a known search provider",
			env: map[string]string{
				"CARAVEL_SEARCH_PROVIDER": "brave", "CARAVEL_SEARCH_KEY": "k",
			},
			check: func(t *testing.T, c Config) {
				if c.SearchProvider != "brave" {
					t.Errorf("SearchProvider = %q", c.SearchProvider)
				}
			},
		},
		{
			name: "an unknown search provider names the valid ones",
			env: map[string]string{
				"CARAVEL_LLM_URL": "stub", "CARAVEL_LLM_MODEL": "stub",
				"CARAVEL_SEARCH_PROVIDER": "altavista",
			},
			wantErr: "must be empty or one of",
		},
		{
			// It used to be refused: nothing else searched the web, so it read
			// as a typo. Stage 21 Milestone 7 gave the image picker the same
			// backend, so this is now an instance with image search and no
			// assistant -- a combination somebody might deliberately want.
			name: "a search provider without an assistant is now accepted",
			env: map[string]string{
				"CARAVEL_SEARCH_PROVIDER": "serper", "CARAVEL_SEARCH_KEY": "k",
			},
			check: func(t *testing.T, c Config) {
				if c.SearchProvider != "serper" || c.LLMURL != "" {
					t.Errorf("SearchProvider = %q, LLMURL = %q", c.SearchProvider, c.LLMURL)
				}
			},
		},
		{
			// Dropped in Milestone 8 along with the searxng implementation:
			// see the backlog entry. A name that is no longer supported must
			// be refused rather than silently ignored.
			name: "a provider that was deferred is not accepted",
			env: map[string]string{
				"CARAVEL_LLM_URL": "stub", "CARAVEL_LLM_MODEL": "stub",
				"CARAVEL_SEARCH_PROVIDER": "searxng",
			},
			wantErr: "must be empty or one of",
		},
		{
			name: "ddgs, which is self-hosted, needs an address",
			env: map[string]string{
				"CARAVEL_LLM_URL": "stub", "CARAVEL_LLM_MODEL": "stub",
				"CARAVEL_SEARCH_PROVIDER": "ddgs",
			},
			wantErr: "needs CARAVEL_SEARCH_URL",
		},
		{
			name: "ddgs with an address is fine",
			env: map[string]string{
				"CARAVEL_LLM_URL": "stub", "CARAVEL_LLM_MODEL": "stub",
				"CARAVEL_SEARCH_PROVIDER": "ddgs", "CARAVEL_SEARCH_URL": "http://localhost:4479",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Cleared explicitly rather than trusting the ambient
			// environment: a developer with CARAVEL_LLM_URL exported would
			// otherwise see different results from CI.
			for _, k := range []string{
				"CARAVEL_LLM_URL", "CARAVEL_LLM_KEY", "CARAVEL_LLM_MODEL",
				"CARAVEL_SEARCH_PROVIDER", "CARAVEL_SEARCH_KEY", "CARAVEL_SEARCH_URL",
			} {
				t.Setenv(k, "")
			}
			for k, v := range tc.env {
				t.Setenv(k, v)
			}

			cfg, err := Load()
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("Load() succeeded, want error containing %q", tc.wantErr)
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("Load() error = %v, want it to contain %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load() = %v, want success", err)
			}
			if tc.check != nil {
				tc.check(t, cfg)
			}
		})
	}
}

// The guard-rail overrides. A typo here is the kind of thing that silently
// does nothing for a week, so an unparseable value is a startup error naming
// the variable rather than a quiet fallback to the default.
func TestLoadAssistLimits(t *testing.T) {
	limitVars := []string{
		"CARAVEL_ASSIST_TIMEOUT", "CARAVEL_ASSIST_ANSWER_TIMEOUT",
		"CARAVEL_ASSIST_MAX_TURNS", "CARAVEL_ASSIST_MAX_TOOL_CALLS",
		"CARAVEL_ASSIST_MAX_TOKENS", "CARAVEL_ASSIST_ANSWER_RESERVE",
		"CARAVEL_ASSIST_RATE_LIMIT",
	}
	clear := func(t *testing.T) {
		for _, k := range limitVars {
			t.Setenv(k, "")
		}
	}

	t.Run("unset leaves zero, which means use the default", func(t *testing.T) {
		clear(t)
		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if cfg.AssistMaxTokens != 0 || cfg.AssistTimeout != 0 || cfg.AssistRateLimit != 0 {
			t.Errorf("unset limits are not zero: %+v", cfg)
		}
	})

	t.Run("values are parsed", func(t *testing.T) {
		clear(t)
		t.Setenv("CARAVEL_ASSIST_TIMEOUT", "90s")
		t.Setenv("CARAVEL_ASSIST_ANSWER_TIMEOUT", "2m")
		t.Setenv("CARAVEL_ASSIST_MAX_TURNS", "5")
		t.Setenv("CARAVEL_ASSIST_MAX_TOOL_CALLS", "8")
		t.Setenv("CARAVEL_ASSIST_MAX_TOKENS", "50000")
		t.Setenv("CARAVEL_ASSIST_ANSWER_RESERVE", "8000")
		t.Setenv("CARAVEL_ASSIST_RATE_LIMIT", "3")

		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if cfg.AssistTimeout != 90*time.Second {
			t.Errorf("AssistTimeout = %v", cfg.AssistTimeout)
		}
		if cfg.AssistAnswerTimeout != 2*time.Minute {
			t.Errorf("AssistAnswerTimeout = %v", cfg.AssistAnswerTimeout)
		}
		if cfg.AssistMaxTurns != 5 || cfg.AssistMaxToolCalls != 8 {
			t.Errorf("turns/tools = %d/%d", cfg.AssistMaxTurns, cfg.AssistMaxToolCalls)
		}
		if cfg.AssistMaxTokens != 50000 || cfg.AssistAnswerReserve != 8000 {
			t.Errorf("tokens/reserve = %d/%d", cfg.AssistMaxTokens, cfg.AssistAnswerReserve)
		}
		if cfg.AssistRateLimit != 3 {
			t.Errorf("AssistRateLimit = %d", cfg.AssistRateLimit)
		}
	})

	t.Run("a bad value names its variable", func(t *testing.T) {
		for _, tc := range []struct{ key, value, want string }{
			// The letter O for a zero: the exact typo that would otherwise
			// look like the setting simply had no effect.
			{"CARAVEL_ASSIST_MAX_TOKENS", "12O000", "CARAVEL_ASSIST_MAX_TOKENS"},
			{"CARAVEL_ASSIST_MAX_TURNS", "lots", "CARAVEL_ASSIST_MAX_TURNS"},
			{"CARAVEL_ASSIST_MAX_TURNS", "-1", "must not be negative"},
			{"CARAVEL_ASSIST_TIMEOUT", "2 minutes", "CARAVEL_ASSIST_TIMEOUT"},
			{"CARAVEL_ASSIST_TIMEOUT", "120", "duration such as"},
		} {
			t.Run(tc.key+"="+tc.value, func(t *testing.T) {
				clear(t)
				t.Setenv(tc.key, tc.value)
				_, err := Load()
				if err == nil {
					t.Fatalf("Load accepted %s=%q", tc.key, tc.value)
				}
				if !strings.Contains(err.Error(), tc.want) {
					t.Errorf("error = %v, want it to mention %q", err, tc.want)
				}
			})
		}
	})

	t.Run("several bad values are all reported", func(t *testing.T) {
		// Fixing one typo, restarting, and finding another is a poor way to
		// spend an afternoon.
		clear(t)
		t.Setenv("CARAVEL_ASSIST_MAX_TURNS", "nope")
		t.Setenv("CARAVEL_ASSIST_TIMEOUT", "also nope")
		_, err := Load()
		if err == nil {
			t.Fatal("Load accepted two bad values")
		}
		if !strings.Contains(err.Error(), "MAX_TURNS") || !strings.Contains(err.Error(), "TIMEOUT") {
			t.Errorf("error = %v, want both variables named", err)
		}
	})
}

// The map style vars carry no defaults of their own -- internal/httpapi owns
// those -- so what Load has to get right is passing a set value through
// untouched and refusing one that would produce a blank map with no visible
// cause.
//
// This replaced the CARAVEL_TILE_* validation in Stage 30 Milestone 6, when
// raster support was removed outright. The old check was for {z}/{x}/{y}
// placeholders; a style URL has no placeholders, so what is left to check is
// that the browser can resolve it at all.
func TestLoadMapStyleValidation(t *testing.T) {
	const custom = "https://tiles.example.invalid/styles/house"

	cases := []struct {
		name    string
		env     map[string]string
		wantErr string // substring; empty means the config must load
		check   func(*testing.T, Config)
	}{
		{
			name: "unset leaves the defaults to httpapi",
			env:  map[string]string{},
			check: func(t *testing.T, c Config) {
				if c.MapStyleURL != "" || c.MapStyleDarkURL != "" {
					t.Errorf("unset style vars produced %q / %q, want both empty", c.MapStyleURL, c.MapStyleDarkURL)
				}
			},
		},
		{
			name: "a set pair comes through verbatim",
			env: map[string]string{
				"CARAVEL_MAP_STYLE_URL":      custom,
				"CARAVEL_MAP_STYLE_DARK_URL": custom + "-dark",
			},
			check: func(t *testing.T, c Config) {
				if c.MapStyleURL != custom {
					t.Errorf("MapStyleURL = %q, want %q", c.MapStyleURL, custom)
				}
				if c.MapStyleDarkURL != custom+"-dark" {
					t.Errorf("MapStyleDarkURL = %q, want %q", c.MapStyleDarkURL, custom+"-dark")
				}
			},
		},
		{
			// The vendored default is a path, so paths have to stay legal --
			// an operator serving a style from their own origin writes one.
			name: "an absolute path is accepted",
			env:  map[string]string{"CARAVEL_MAP_STYLE_URL": "/styles/house.json"},
			check: func(t *testing.T, c Config) {
				if c.MapStyleURL != "/styles/house.json" {
					t.Errorf("MapStyleURL = %q, want the path unchanged", c.MapStyleURL)
				}
			},
		},
		{
			name:    "something the browser cannot resolve is refused",
			env:     map[string]string{"CARAVEL_MAP_STYLE_URL": "tiles.example.invalid/style.json"},
			wantErr: "must be an absolute path or an http(s) URL",
		},
		{
			// Checked separately from the light one: a dark style that 404s
			// is a map that silently stops following the reader's preference,
			// which is harder to notice than no map at all.
			name:    "and so is a bad dark style",
			env:     map[string]string{"CARAVEL_MAP_STYLE_DARK_URL": "file:///etc/style.json"},
			wantErr: "CARAVEL_MAP_STYLE_DARK_URL",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, k := range []string{"CARAVEL_MAP_STYLE_URL", "CARAVEL_MAP_STYLE_DARK_URL"} {
				t.Setenv(k, "")
			}
			for k, v := range tc.env {
				t.Setenv(k, v)
			}

			cfg, err := Load()
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("Load() succeeded, want error containing %q", tc.wantErr)
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("Load() error = %v, want it to contain %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load() = %v, want success", err)
			}
			if tc.check != nil {
				tc.check(t, cfg)
			}
		})
	}
}

// Logging. Both settings follow the same rule as every other one here: a value
// nobody recognises is a startup error naming the variable, not a silent fall
// back to the default. Somebody who wrote "verbose" and got info would
// conclude the flag does nothing.
func TestLogLevelAndFormat(t *testing.T) {
	cases := []struct {
		name    string
		env     map[string]string
		want    slog.Level
		format  string
		wantErr string
	}{
		{name: "unset defaults to info", want: slog.LevelInfo, format: "text"},
		{name: "debug", env: map[string]string{"CARAVEL_LOG_LEVEL": "debug"}, want: slog.LevelDebug, format: "text"},
		{name: "case and space are forgiven", env: map[string]string{"CARAVEL_LOG_LEVEL": " WARN "}, want: slog.LevelWarn, format: "text"},
		{name: "error", env: map[string]string{"CARAVEL_LOG_LEVEL": "error"}, want: slog.LevelError, format: "text"},
		{name: "json format", env: map[string]string{"CARAVEL_LOG_FORMAT": "json"}, want: slog.LevelInfo, format: "json"},
		{
			name:    "an unknown level names the four that work",
			env:     map[string]string{"CARAVEL_LOG_LEVEL": "verbose"},
			wantErr: "CARAVEL_LOG_LEVEL",
		},
		{
			// slog itself accepts this; the app does not, because documenting
			// that syntax buys a level with no name.
			name:    "an offset level is refused",
			env:     map[string]string{"CARAVEL_LOG_LEVEL": "DEBUG+2"},
			wantErr: "CARAVEL_LOG_LEVEL",
		},
		{
			name:    "an unknown format is refused",
			env:     map[string]string{"CARAVEL_LOG_FORMAT": "logfmt"},
			wantErr: "CARAVEL_LOG_FORMAT",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			cfg, err := Load()
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("Load() accepted %v", tc.env)
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Errorf("error = %v, want it to name %s", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.LogLevel != tc.want {
				t.Errorf("LogLevel = %v, want %v", cfg.LogLevel, tc.want)
			}
			if cfg.LogFormat != tc.format {
				t.Errorf("LogFormat = %q, want %q", cfg.LogFormat, tc.format)
			}
		})
	}
}

// TestLoadTrustedProxies covers the default set, replacement rather than
// extension, the "none" sentinel, and a typo naming its variable.
func TestLoadTrustedProxies(t *testing.T) {
	t.Run("unset takes the private ranges", func(t *testing.T) {
		t.Setenv("CARAVEL_TRUSTED_PROXIES", "")
		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if len(cfg.TrustedProxies) != len(DefaultTrustedProxies) {
			t.Fatalf("TrustedProxies = %v, want the %d defaults", cfg.TrustedProxies, len(DefaultTrustedProxies))
		}
		// The property that matters is which addresses it covers, not the
		// order it lists them in.
		for _, tc := range []struct {
			addr string
			want bool
		}{
			{"127.0.0.1", true},
			{"::1", true},
			{"10.1.2.3", true},
			{"172.16.0.1", true},
			{"172.32.0.1", false},
			{"192.168.1.1", true},
			{"169.254.1.1", true},
			{"fd00::1", true},
			{"203.0.113.9", false},
			{"8.8.8.8", false},
			// Tailscale's CGNAT range, deliberately excluded.
			{"100.64.1.1", false},
		} {
			addr := netip.MustParseAddr(tc.addr)
			got := false
			for _, p := range cfg.TrustedProxies {
				if p.Contains(addr) {
					got = true
					break
				}
			}
			if got != tc.want {
				t.Errorf("default set contains %s = %v, want %v", tc.addr, got, tc.want)
			}
		}
	})

	t.Run("a value replaces the defaults rather than extending them", func(t *testing.T) {
		t.Setenv("CARAVEL_TRUSTED_PROXIES", "10.9.0.0/16, 203.0.113.7")
		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if len(cfg.TrustedProxies) != 2 {
			t.Fatalf("TrustedProxies = %v, want exactly the two given", cfg.TrustedProxies)
		}
		if cfg.TrustedProxies[0].String() != "10.9.0.0/16" {
			t.Errorf("first = %v", cfg.TrustedProxies[0])
		}
		// A bare address becomes a single-host prefix.
		if cfg.TrustedProxies[1].String() != "203.0.113.7/32" {
			t.Errorf("second = %v, want a /32", cfg.TrustedProxies[1])
		}
		if cfg.TrustedProxies[0].Contains(netip.MustParseAddr("127.0.0.1")) ||
			cfg.TrustedProxies[1].Contains(netip.MustParseAddr("127.0.0.1")) {
			t.Error("loopback is still trusted after the defaults were replaced")
		}
	})

	t.Run("none empties the set", func(t *testing.T) {
		t.Setenv("CARAVEL_TRUSTED_PROXIES", "none")
		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if len(cfg.TrustedProxies) != 0 {
			t.Errorf("TrustedProxies = %v, want empty", cfg.TrustedProxies)
		}
	})

	t.Run("a bad value names its variable", func(t *testing.T) {
		for _, value := range []string{"10.0.0.0/8, nonsense", "10.0.0.0/33", ","} {
			t.Run(value, func(t *testing.T) {
				t.Setenv("CARAVEL_TRUSTED_PROXIES", value)
				_, err := Load()
				if err == nil {
					t.Fatal("Load accepted a bad value")
				}
				if !strings.Contains(err.Error(), "CARAVEL_TRUSTED_PROXIES") {
					t.Errorf("error does not name the variable: %v", err)
				}
			})
		}
	})
}

func TestLoadFetchBlockedNetworks(t *testing.T) {
	const key = "CARAVEL_FETCH_ADDITIONAL_BLOCKED_NETWORKS"

	t.Run("unset adds nothing", func(t *testing.T) {
		t.Setenv(key, "")
		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if len(cfg.FetchBlockedNetworks) != 0 {
			t.Errorf("FetchBlockedNetworks = %v, want empty", cfg.FetchBlockedNetworks)
		}
	})

	t.Run("ranges and single addresses", func(t *testing.T) {
		t.Setenv(key, "203.0.113.0/24, 2001:db8::/32,198.51.100.7")
		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		want := []netip.Prefix{
			netip.MustParsePrefix("203.0.113.0/24"),
			netip.MustParsePrefix("2001:db8::/32"),
			netip.MustParsePrefix("198.51.100.7/32"),
		}
		if !slices.Equal(cfg.FetchBlockedNetworks, want) {
			t.Errorf("FetchBlockedNetworks = %v, want %v", cfg.FetchBlockedNetworks, want)
		}
	})

	// "none" is among them: it means something for CARAVEL_TRUSTED_PROXIES, and
	// here it would suggest that the built-in ranges can be switched off.
	t.Run("a bad value names its variable", func(t *testing.T) {
		for _, value := range []string{"203.0.113.0/24, nonsense", "203.0.113.0/33", ",", "none"} {
			t.Run(value, func(t *testing.T) {
				t.Setenv(key, value)
				_, err := Load()
				if err == nil {
					t.Fatal("Load accepted a bad value")
				}
				if !strings.Contains(err.Error(), key) {
					t.Errorf("error does not name the variable: %v", err)
				}
			})
		}
	})
}

// A mistyped base URL is checked at startup because it fails invisibly
// otherwise: the app works, and only the social card is broken, which nobody
// sees until they paste a link somewhere public.
func TestLoadBaseURL(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		wantErr string // substring; empty means it must load
		want    string
	}{
		{name: "unset means derive it per request", raw: "", want: ""},
		{name: "an origin comes through verbatim", raw: "https://caravel.example", want: "https://caravel.example"},
		{
			// The tags concatenate this with paths that already start with a
			// slash, so a trailing one would produce a double slash.
			name: "a trailing slash is trimmed",
			raw:  "https://caravel.example/",
			want: "https://caravel.example",
		},
		{name: "a port is part of the origin", raw: "http://caravel.example:8080", want: "http://caravel.example:8080"},
		{name: "surrounding whitespace is tolerated", raw: "  https://caravel.example  ", want: "https://caravel.example"},
		{
			// The most likely typo, and the one that produces a URL a scraper
			// cannot fetch while looking entirely reasonable in a compose file.
			name:    "a bare hostname is refused",
			raw:     "caravel.example",
			wantErr: "needs an absolute http or https URL",
		},
		{name: "a non-web scheme is refused", raw: "ftp://caravel.example", wantErr: "needs an absolute http or https URL"},
		{name: "a path is refused rather than silently kept", raw: "https://caravel.example/app", wantErr: "scheme and host only"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CARAVEL_BASE_URL", tc.raw)

			cfg, err := Load()
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("Load() succeeded, want error containing %q", tc.wantErr)
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("Load() error = %v, want it to contain %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load() = %v, want success", err)
			}
			if cfg.BaseURL != tc.want {
				t.Errorf("BaseURL = %q, want %q", cfg.BaseURL, tc.want)
			}
		})
	}
}

func TestMetricsToken(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		wantErr string
		want    string
	}{
		{name: "unset means no metrics", raw: "", want: ""},
		{name: "a long token comes through", raw: "0123456789abcdef0123", want: "0123456789abcdef0123"},
		{
			// A token read from a file into the environment brings its
			// newline along; the scraper's copy will not have one.
			name: "surrounding whitespace is trimmed",
			raw:  " 0123456789abcdef\n",
			want: "0123456789abcdef",
		},
		{name: "a short token is refused", raw: "hunter2", wantErr: "CARAVEL_METRICS_TOKEN"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CARAVEL_METRICS_TOKEN", tc.raw)

			cfg, err := Load()
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("Load() error = %v, want it to contain %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load() = %v, want success", err)
			}
			if cfg.MetricsToken != tc.want {
				t.Errorf("MetricsToken = %q, want %q", cfg.MetricsToken, tc.want)
			}
		})
	}
}
