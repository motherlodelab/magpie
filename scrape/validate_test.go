package scrape

import (
	"errors"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/extract"
)

// Characterization: these strings are API surface (CLI exit map + MCP
// clients see them verbatim through Run). Captured from Run's pre-I/O
// validation on 2026-09-17. Change only with a declared message change,
// and update cli/mcp expectations in the same commit.
func TestValidateOptions(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*Options)
		wantErr string // "" = must pass
	}{
		{"defaults pass", func(o *Options) {}, ""},
		{"render empty is auto", func(o *Options) { o.Render = "" }, ""},
		{"render static", func(o *Options) { o.Render = "static" }, ""},
		{"render browser", func(o *Options) { o.Render = "browser" }, ""},
		{"render bogus", func(o *Options) { o.Render = "nope" },
			`scrape: render "nope" must be auto|static|browser`},
		{"format empty", func(o *Options) { o.PageFormat = "" }, ""},
		{"format llm", func(o *Options) { o.PageFormat = "llm" }, ""},
		{"format text", func(o *Options) { o.PageFormat = "text" }, ""},
		{"format json", func(o *Options) { o.PageFormat = "json" }, ""},
		{"format html", func(o *Options) { o.PageFormat = "html" }, ""},
		{"format raw", func(o *Options) { o.PageFormat = "raw" }, ""},
		{"format screenshot", func(o *Options) { o.PageFormat = "screenshot" }, ""},
		{"format tables", func(o *Options) { o.PageFormat = "tables" }, ""},
		{"format links", func(o *Options) { o.PageFormat = "links" }, ""},
		{"format highlights", func(o *Options) { o.PageFormat = "highlights" }, ""},
		{"format bogus", func(o *Options) { o.PageFormat = "xml" },
			`scrape: page format "xml" must be markdown|llm|text|json|html|raw|screenshot|tables|links|highlights`},
		{"screenshot static conflict", func(o *Options) { o.PageFormat = "screenshot"; o.Render = "static" },
			`scrape: page format "screenshot" requires browser rendering (render auto|browser, not static)`},
		{"viewport ok", func(o *Options) { o.PageFormat = "screenshot"; o.Viewport = "1280x800" }, ""},
		{"viewport bogus", func(o *Options) { o.Viewport = "wide" },
			`scrape: viewport "wide" must be WxH (e.g. 1280x800)`},
		{"browser empty", func(o *Options) { o.Browser = "" }, ""},
		{"browser firefox", func(o *Options) { o.Browser = "firefox" }, ""},
		{"browser random", func(o *Options) { o.Browser = "random" }, ""},
		{"browser safari", func(o *Options) { o.Browser = "safari" }, ""},
		{"browser edge", func(o *Options) { o.Browser = "edge" }, ""},
		{"browser ios", func(o *Options) { o.Browser = "ios" }, ""},
		{"browser chrome_android", func(o *Options) { o.Browser = "chrome_android" }, ""},
		{"browser bogus", func(o *Options) { o.Browser = "webkit" },
			`scrape: browser "webkit" must be chrome|firefox|safari|edge|ios|chrome_android|random`},
		{"vertical off", func(o *Options) { o.Vertical = "" }, ""},
		{"vertical auto", func(o *Options) { o.Vertical = "auto" }, ""},
		{"vertical known", func(o *Options) { o.Vertical = "reddit" }, ""},
		{"vertical bogus", func(o *Options) { o.Vertical = "tumblr" },
			`scrape: vertical "tumblr" unknown (see ` + "`magpie vertical --list`" + `)`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var o Options
			tt.mutate(&o)
			err := ValidateOptions(o)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("want nil, got %v", err)
				}
				return
			}
			if err == nil || err.Error() != tt.wantErr {
				t.Fatalf("want %q, got %v", tt.wantErr, err)
			}
			// The typed error is the contract: cli.exitFor maps it to 2.
			var oe *OptionsError
			if !errors.As(err, &oe) {
				t.Fatalf("error %v is not *OptionsError", err)
			}
		})
	}
}

func TestRunNilDBStillFirst(t *testing.T) {
	// nil DB must win over a bad option so the run row is never created
	// for a request that cannot execute.
	_, err := Run(t.Context(), Deps{}, "https://example.com", Options{Render: "nope"})
	if err == nil || err.Error() != "scrape: nil DB" {
		t.Fatalf("want nil-DB error, got %v", err)
	}
}

// --- Phase H: actions + lang validation (append-only rows). ---

func TestValidateOptions_Actions(t *testing.T) {
	t.Run("actions with static rejected", func(t *testing.T) {
		err := ValidateOptions(Options{Actions: []string{"click #x"}, Render: "static"})
		var oe *OptionsError
		if !errors.As(err, &oe) {
			t.Fatalf("err = %v, want *OptionsError", err)
		}
		for _, want := range []string{"actions", "static"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("err %q missing %q", err, want)
			}
		}
	})
	t.Run("actions with auto and browser pass", func(t *testing.T) {
		for _, render := range []string{"", "auto", "browser"} {
			if err := ValidateOptions(Options{Actions: []string{"click #x", "wait 30000"}, Render: render}); err != nil {
				t.Errorf("render %q: %v", render, err)
			}
		}
	})
	t.Run("malformed DSL surfaces pre-I/O with verb and line", func(t *testing.T) {
		err := ValidateOptions(Options{Actions: []string{"click #ok", "frobnicate #x"}})
		var oe *OptionsError
		if !errors.As(err, &oe) {
			t.Fatalf("err = %v, want *OptionsError (from ValidateOptions, not the rod path)", err)
		}
		for _, want := range []string{"line 2", "frobnicate"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("err %q missing %q", err, want)
			}
		}
	})
	t.Run("wait cap surfaces as OptionsError", func(t *testing.T) {
		if err := ValidateOptions(Options{Actions: []string{"wait 99999"}}); err == nil || !strings.Contains(err.Error(), "30000") {
			t.Errorf("err = %v, want the 30000 ms cap named", err)
		}
	})
	t.Run("screenshot format plus actions pass", func(t *testing.T) {
		// One browser session: actions run, then the capture (final step).
		if err := ValidateOptions(Options{PageFormat: "screenshot", Actions: []string{"click #consent"}}); err != nil {
			t.Errorf("screenshot+actions: %v", err)
		}
	})
}

// TestValidateOptions_LangControlChars — H.7 gate test 2: the lang value
// crosses into a raw HTTP header, so a CRLF there is header injection.
// Rejected pre-I/O (zero bytes on the wire), message names the rule.
func TestValidateOptions_LangControlChars(t *testing.T) {
	err := ValidateOptions(Options{Lang: "en\r\nX-Evil: 1"})
	var oe *OptionsError
	if !errors.As(err, &oe) {
		t.Fatalf("err = %v, want *OptionsError", err)
	}
	for _, want := range []string{"lang", "control characters"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err %q missing %q", err, want)
		}
	}
	// BCP47-realistic values must never be rejected (passthrough, no
	// grammar policing).
	for _, ok := range []string{"en", "fr-CA,fr;q=0.9", "en-US,en;q=0.9,es;q=0.8"} {
		if err := ValidateOptions(Options{Lang: ok}); err != nil {
			t.Errorf("lang %q: %v", ok, err)
		}
	}
	// Same check alongside other options (profile + lang is a common combo).
	if err := ValidateOptions(Options{Profile: "chrome", Lang: "fr-CA,fr;q=0.9"}); err != nil {
		t.Errorf("profile+lang: %v", err)
	}
}

// TestValidateOptions_HeaderControlChars — M0a: a run header crosses
// into a raw HTTP header line, so CRLF there is header injection.
// Same contract as Lang: rejected pre-I/O (zero bytes on the wire),
// message names the offending 1-based header index.
func TestValidateOptions_HeaderControlChars(t *testing.T) {
	for _, bad := range []string{"X-A: v\r\nX-Evil: 1", "X\r-A: v", "X-A: v\x00", "\n: v"} {
		err := ValidateOptions(Options{Headers: []string{bad}})
		var oe *OptionsError
		if !errors.As(err, &oe) {
			t.Fatalf("header %q: err = %v, want *OptionsError", bad, err)
		}
		for _, want := range []string{"header", "control characters"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("header %q: err %q missing %q", bad, err, want)
			}
		}
	}
	// The index names the offending header, not the first.
	err := ValidateOptions(Options{Headers: []string{"X-Ok: 1", "X-Bad: v\n"}})
	if err == nil || !strings.Contains(err.Error(), "header 2") {
		t.Errorf("err = %v, want header index 2 named", err)
	}
	// Shape: a header line without "Name: value" is rejected too.
	for _, bad := range []string{": novalue", "NoColonAtAll", "   : v"} {
		err := ValidateOptions(Options{Headers: []string{bad}})
		var oe *OptionsError
		if !errors.As(err, &oe) || !strings.Contains(err.Error(), "Name: value") {
			t.Errorf("header %q: err = %v, want shape error", bad, err)
		}
	}
	// Real auth headers must pass; combos with other options stay valid.
	for _, ok := range [][]string{
		{"Authorization: Bearer x"},
		{"X-CSRF-Token: a:b c"},
		{"Authorization: Bearer x", "X-Request-Id: 42"},
	} {
		if err := ValidateOptions(Options{Profile: "chrome", Headers: ok}); err != nil {
			t.Errorf("headers %v: %v", ok, err)
		}
	}
}

// TestValidateOptions_CaptureXHR — Phase J: bad regexps surface pre-I/O
// (exit 2), and capture-xhr with render=static is rejected with the
// house wording (mirrors screenshot/actions).
func TestValidateOptions_CaptureXHR(t *testing.T) {
	t.Run("bad regexp surfaces pre-I/O", func(t *testing.T) {
		err := ValidateOptions(Options{CaptureXHR: []string{"/ok/", "[bad"}})
		var oe *OptionsError
		if !errors.As(err, &oe) {
			t.Fatalf("err = %v, want *OptionsError", err)
		}
		if !strings.Contains(err.Error(), `"[bad"`) {
			t.Errorf("err %q missing the bad pattern", err)
		}
	})
	t.Run("static rejected", func(t *testing.T) {
		err := ValidateOptions(Options{CaptureXHR: []string{"/api/"}, Render: "static"})
		var oe *OptionsError
		if !errors.As(err, &oe) {
			t.Fatalf("err = %v, want *OptionsError", err)
		}
		for _, want := range []string{"capture-xhr", "static"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("err %q missing %q", err, want)
			}
		}
	})
	t.Run("auto and browser pass", func(t *testing.T) {
		for _, render := range []string{"", "auto", "browser"} {
			if err := ValidateOptions(Options{CaptureXHR: []string{"/api/"}, Render: render}); err != nil {
				t.Errorf("render %q: %v", render, err)
			}
		}
	})
}

// TestValidateOptions_SuggestAPIStaticRejected — --suggest-api mirrors
// capture-xhr's browser gating: render=static is rejected pre-I/O with
// the house wording (the exact string is API surface, crossed by the CLI
// exit map and MCP clients); auto and browser pass, and plain static
// without the flag is untouched (the vacuity guards).
func TestValidateOptions_SuggestAPIStaticRejected(t *testing.T) {
	err := ValidateOptions(Options{SuggestAPI: true, Render: "static"})
	var oe *OptionsError
	if !errors.As(err, &oe) {
		t.Fatalf("err = %v, want *OptionsError", err)
	}
	const want = "scrape: suggest-api requires browser rendering (render auto|browser, not static)"
	if err.Error() != want {
		t.Errorf("err = %q, want %q", err.Error(), want)
	}
	for _, render := range []string{"", "auto", "browser"} {
		if err := ValidateOptions(Options{SuggestAPI: true, Render: render}); err != nil {
			t.Errorf("render %q: %v", render, err)
		}
	}
	if err := ValidateOptions(Options{Render: "static"}); err != nil {
		t.Errorf("static without the flag: %v", err)
	}
}

// TestValidateOptions_BlockAssetsStaticRejected — F-12: --block-assets is
// browser-only, rejected under static like the other browser-only flags,
// with the house message; accepted under every other render.
func TestValidateOptions_BlockAssetsStaticRejected(t *testing.T) {
	err := ValidateOptions(Options{BlockAssets: true, Render: "static"})
	var oe *OptionsError
	if !errors.As(err, &oe) {
		t.Fatalf("err = %v, want *OptionsError", err)
	}
	const want = "scrape: block-assets requires browser rendering (render auto|browser, not static)"
	if err.Error() != want {
		t.Errorf("err = %q, want %q", err.Error(), want)
	}
	for _, render := range []string{"", "auto", "browser"} {
		if err := ValidateOptions(Options{BlockAssets: true, Render: render}); err != nil {
			t.Errorf("render %q: %v", render, err)
		}
	}
}

// TestValidateOptions_CDP — Phase J: the endpoint must be an absolute
// ws/wss/http(s) URL; the error text is redacted (no userinfo).
func TestValidateOptions_CDP(t *testing.T) {
	for _, cdp := range []string{"ws://b:9222", "wss://farm.example/x", "http://127.0.0.1:9222", "https://b.example"} {
		if err := ValidateOptions(Options{CDP: cdp}); err != nil {
			t.Errorf("CDP %q: %v", cdp, err)
		}
	}
	for _, cdp := range []string{"ftp://b:9222", "not a url", "b:9222"} {
		err := ValidateOptions(Options{CDP: cdp})
		var oe *OptionsError
		if !errors.As(err, &oe) {
			t.Errorf("CDP %q: err = %v, want *OptionsError", cdp, err)
		}
	}
	// Credentials never surface, even in the rejection.
	err := ValidateOptions(Options{CDP: "ftp://user:pass@b:9222"})
	if err == nil || strings.Contains(err.Error(), "user:pass") {
		t.Errorf("err = %v, want rejection without leaked credentials", err)
	}
}

// TestResolveCDP — flag wins over MAGPIE_CDP_URL; env applies when the
// flag is empty (MAGPIE_PROXY pattern).
func TestResolveCDP(t *testing.T) {
	t.Setenv("MAGPIE_CDP_URL", "ws://env-host:9222")
	if got := resolveCDP(Options{CDP: "ws://flag-host:9222"}); got != "ws://flag-host:9222" {
		t.Errorf("flag lost to env: %q", got)
	}
	if got := resolveCDP(Options{}); got != "ws://env-host:9222" {
		t.Errorf("env fallback not applied: %q", got)
	}
	t.Setenv("MAGPIE_CDP_URL", "")
	if got := resolveCDP(Options{}); got != "" {
		t.Errorf("empty env must stay empty: %q", got)
	}
}

// TestValidate_ListShape — US-3: the shared predicate at the scrape edge.
// A bare top-level array gets the D1 message under scrape's prefix as an
// *OptionsError (0 fetches — Run validates first); two arrays of objects
// too; a D1-shaped or scalar-only schema passes (vacuity guard).
func TestValidate_ListShape(t *testing.T) {
	parse := func(j string) *extract.Schema {
		t.Helper()
		sch, err := extract.ParseSchema([]byte(j))
		if err != nil {
			t.Fatal(err)
		}
		return sch
	}
	bare := ValidateOptions(Options{Schema: parse(`{"type":"array","items":{"type":"object","properties":{"a":{"type":"string"}}}}`)})
	var oe *OptionsError
	if !errors.As(bare, &oe) {
		t.Fatalf("bare array: err = %v, want *OptionsError", bare)
	}
	const want = `scrape: extract: a list schema must wrap the array in an object property, e.g. {"type":"object","properties":{"items":{"type":"array","items":{…}}}}`
	if bare.Error() != want {
		t.Errorf("bare array err = %q, want %q", bare.Error(), want)
	}
	two := ValidateOptions(Options{Schema: parse(`{"type":"object","properties":{"a":{"type":"array","items":{"type":"object","properties":{"x":{"type":"string"}}}},"b":{"type":"array","items":{"type":"object","properties":{"y":{"type":"string"}}}}}}`)})
	if two != nil {
		t.Errorf("two arrays err = %v, want nil (multi-array schemas allowed)", two)
	}
	depth3 := ValidateOptions(Options{Schema: parse(`{"type":"object","properties":{"a":{"type":"array","items":{"type":"object","properties":{"b":{"type":"array","items":{"type":"object","properties":{"c":{"type":"array","items":{"type":"object","properties":{"x":{"type":"string"}}}}}}}}}}}}`)})
	if !errors.As(depth3, &oe) || !strings.Contains(depth3.Error(), "scrape: extract: nested list depth exceeds maximum of 2") {
		t.Errorf("depth-3 err = %v, want *OptionsError for nested list depth", depth3)
	}
	for _, j := range []string{
		`{"type":"object","required":["items"],"properties":{"items":{"type":"array","items":{"type":"object","properties":{"a":{"type":"string"}}}}}}`,
		`{"type":"object","properties":{"title":{"type":"string"}}}`,
	} {
		if err := ValidateOptions(Options{Schema: parse(j)}); err != nil {
			t.Errorf("schema %s: %v, want it to pass", j, err)
		}
	}
	if err := ValidateOptions(Options{}); err != nil {
		t.Errorf("partial Options (nil schema): %v — crawl/batch's subset calls must keep working", err)
	}
}

func TestValidateOptions_Scope(t *testing.T) {
	t.Run("valid include and exclude pass", func(t *testing.T) {
		if err := ValidateOptions(Options{Scope: clean.Scope{
			Include: []string{"#price-box", "main .card"},
			Exclude: []string{"header .timestamp", "#ad-banner"},
		}}); err != nil {
			t.Fatalf("valid scope rejected: %v", err)
		}
	})
	t.Run("bad include selector is OptionsError", func(t *testing.T) {
		err := ValidateOptions(Options{Scope: clean.Scope{Include: []string{"a["}}})
		var oe *OptionsError
		if !errors.As(err, &oe) {
			t.Fatalf("err = %v, want *OptionsError", err)
		}
		for _, want := range []string{"scrape:", "include", "a["} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("err %q missing %q", err, want)
			}
		}
	})
	t.Run("bad exclude selector is OptionsError", func(t *testing.T) {
		err := ValidateOptions(Options{Scope: clean.Scope{Exclude: []string{"div["}}})
		var oe *OptionsError
		if !errors.As(err, &oe) {
			t.Fatalf("err = %v, want *OptionsError", err)
		}
		for _, want := range []string{"scrape:", "exclude", "div["} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("err %q missing %q", err, want)
			}
		}
	})
}
