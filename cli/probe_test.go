package cli

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/scrape"
)

var updateGolden = flag.Bool("update", false, "regenerate golden files")

const probePage = `<html><head><title>Widget</title></head><body><h1>Widget</h1>` +
	`<p>Plenty of honest descriptive prose keeps the static renderer in charge without any browser escalation at all.</p>` +
	`<p>A second paragraph of harmless filler text pushes visible length safely past the two-hundred character threshold.</p>` +
	`<p><a href="/a">a</a> <a href="/b">b</a> <a href="/c">c</a></p></body></html>`

// probeOrigin serves /page (and /private/x), /robots.txt and /sitemap.xml
// from one origin; "" robots → none served (404).
func probeOrigin(t *testing.T, status int, page, robots string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/page", "/private/x":
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(page)) //nolint:errcheck // httptest local
		case "/robots.txt":
			if robots == "" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = w.Write([]byte(robots)) //nolint:errcheck // httptest local
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func probeCLI(t *testing.T, rawURL string, o probeOptions) (string, string, error) {
	t.Helper()
	var out, outErr string
	var err error
	out, outErr = captureOutput(t, func() { err = runProbe(t.Context(), rawURL, o) })
	return out, outErr, err
}

func TestProbe_JSONDecodes(t *testing.T) {
	resetGlobals()
	testEnv(t, "cache.db")
	srv := probeOrigin(t, 200, probePage, "User-agent: *\nDisallow:\n")
	out, _, err := probeCLI(t, srv.URL+"/page", probeOptions{JSON: true})
	if err != nil {
		t.Fatalf("probe --json: %v", err)
	}
	var report scrape.ProbeReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("stdout is not a ProbeReport: %v\n%s", err, out)
	}
	if !strings.HasPrefix(report.Recommendation.Command, "magpie scrape ") {
		t.Errorf("command %q does not start with `magpie scrape `", report.Recommendation.Command)
	}
	if report.Recommendation.Strategy != "static" || report.URL != srv.URL+"/page" || report.StatusCode != 200 {
		t.Errorf("report = %s %q status %d, want static on the probed page", report.Recommendation.Strategy, report.URL, report.StatusCode)
	}
	if report.SelectorCache == nil || report.SelectorCache.SchemaRows != 0 {
		t.Errorf("selector_cache = %+v, want the empty cache section (a DB was given)", report.SelectorCache)
	}
	if report.Robots == nil || !report.Robots.Allowed {
		t.Errorf("robots = %+v, want allowed", report.Robots)
	}
}

func TestProbe_HumanOutput(t *testing.T) {
	resetGlobals()
	testEnv(t, "cache.db")
	srv := probeOrigin(t, 200, probePage, "User-agent: *\nDisallow:\n")
	out, _, err := probeCLI(t, srv.URL+"/page", probeOptions{})
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	for _, want := range []string{"status: 200", "quality: ok", "recommendation: static — server-rendered HTML", "command: magpie scrape " + srv.URL + "/page"} {
		if !strings.Contains(out, want) {
			t.Errorf("human output lacks %q:\n%s", want, out)
		}
	}
	if !strings.HasSuffix(strings.TrimSpace(out), "command: magpie scrape "+srv.URL+"/page") {
		t.Errorf("human output must end with the command line:\n%s", out)
	}
}

// TestProbe_HumanGolden pins the human renderer on fixed reports (the
// command runs against a random-port origin, so end-to-end output can't be
// golden-tested; the renderer is the contract).
func TestProbe_HumanGolden(t *testing.T) {
	rich := scrape.ProbeReport{
		URL: "https://www.trustpilot.com/review/acme.com", FinalURL: "https://www.trustpilot.com/review/acme.com",
		ContentType: "text/html; charset=utf-8", StatusCode: 403, Bytes: 48213, Ms: 184,
		Quality: clean.IssueAccessDenied, Challenge: "cloudflare",
		JS:            scrape.ProbeJS{Score: 3, NeedsBrowser: true},
		Islands:       clean.IslandsReport{JSONLDBlocks: 1},
		OG:            true,
		Verticals:     []scrape.ProbeVertical{{Name: "trustpilot"}, {Name: "og", OptIn: true}, {Name: "article", OptIn: true}},
		Robots:        &scrape.ProbeRobots{Allowed: false, Fetched: true},
		Sitemap:       &scrape.ProbeSitemap{Present: true, URLs: []string{"https://www.trustpilot.com/s1.xml", "https://www.trustpilot.com/s2.xml"}},
		SelectorCache: &scrape.ProbeCache{Domain: "www.trustpilot.com", SchemaRows: 2, Fields: []string{"rating", "title"}},
		Recommendation: scrape.ProbeRec{Strategy: scrape.ProbeStrategyBrowser,
			Reason:       "bot challenge (cloudflare); warning: robots.txt disallows this path; magpie refuses without --ignore-robots (exit 5)",
			Command:      "magpie scrape https://www.trustpilot.com/review/acme.com --render browser",
			Alternatives: []string{"--as <profile>"}},
	}
	unreachable := scrape.ProbeReport{URL: "https://dead.example/page?a=1&b=2", Ms: 12,
		Recommendation: scrape.ProbeRec{Strategy: scrape.ProbeStrategyUnreachable, Reason: "fetch failed: dial tcp: connection refused"}}
	// The same report with a sitemap list cut at the cap: the suffix names the
	// ceiling, and the renderer still lists only the first 10 URLs.
	truncated := rich
	urls := make([]string, scrape.MaxProbeSitemapURLs)
	for i := range urls {
		urls[i] = fmt.Sprintf("https://www.trustpilot.com/s%d.xml", i)
	}
	truncated.Sitemap = &scrape.ProbeSitemap{Present: true, URLs: urls, Truncated: true}
	for _, c := range []struct{ name, got string }{{"human", probeHuman(rich)}, {"human-unreachable", probeHuman(unreachable)}, {"human-truncated", probeHuman(truncated)}} {
		path := filepath.Join("..", "testdata", "probe", c.name+".txt")
		if *updateGolden {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(c.got), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("%s: %v (run go test ./cli/ -run TestProbe_HumanGolden -update)", c.name, err)
		}
		if c.got != string(want) {
			t.Errorf("%s: human output drifted from the golden (-update after reviewing):\n--- got\n%s--- want\n%s", c.name, c.got, want)
		}
	}
}

// TestProbe_ExitCodes — D5: every completed probe exits 0 (blocked,
// challenged and robots-disallowed are findings); only rule 1 exits 1;
// usage exits 2 before any I/O.
func TestProbe_ExitCodes(t *testing.T) {
	t.Run("challenge is a finding, exit 0", func(t *testing.T) {
		resetGlobals()
		testEnv(t, "cache.db")
		raw, err := os.ReadFile("../testdata/challenge/cloudflare.html")
		if err != nil {
			t.Fatal(err)
		}
		srv := probeOrigin(t, http.StatusForbidden, string(raw), "")
		out, _, err := probeCLI(t, srv.URL+"/page", probeOptions{})
		if codeOf(err) != 0 {
			t.Fatalf("challenge probe exit = %d (err=%v), want 0", codeOf(err), err)
		}
		if !strings.Contains(out, "challenge: cloudflare") || !strings.Contains(out, "recommendation: browser — bot challenge (cloudflare)") {
			t.Errorf("challenge probe output lacks the finding:\n%s", out)
		}
	})
	t.Run("robots-disallowed is a finding, exit 0", func(t *testing.T) {
		resetGlobals()
		testEnv(t, "cache.db")
		srv := probeOrigin(t, 200, probePage, "User-agent: *\nDisallow: /private\n")
		out, _, err := probeCLI(t, srv.URL+"/private/x", probeOptions{})
		if codeOf(err) != 0 {
			t.Fatalf("robots-disallowed probe exit = %d (err=%v), want 0", codeOf(err), err)
		}
		if !strings.Contains(out, "allowed: false") || !strings.Contains(out, "--ignore-robots (exit 5)") {
			t.Errorf("robots-disallowed probe output lacks the finding:\n%s", out)
		}
	})
	t.Run("transport failure exits 1 after printing the report", func(t *testing.T) {
		resetGlobals()
		testEnv(t, "cache.db")
		srv := httptest.NewServer(http.NotFoundHandler())
		url := srv.URL + "/page"
		srv.Close()
		out, _, err := probeCLI(t, url, probeOptions{JSON: true})
		if codeOf(err) != 1 {
			t.Fatalf("closed-server probe exit = %d (err=%v), want 1", codeOf(err), err)
		}
		var report scrape.ProbeReport
		if jerr := json.Unmarshal([]byte(out), &report); jerr != nil || report.Recommendation.Strategy != "unreachable" {
			t.Errorf("stdout is not an unreachable report (err=%v):\n%s", jerr, out)
		}
		// exitFor prints this message at the process edge; the error carries it.
		if !strings.Contains(err.Error(), "fetch failed:") {
			t.Errorf("exit-1 error lacks the reason: %v", err)
		}
	})
	t.Run("bad url exits 2 before any I/O", func(t *testing.T) {
		resetGlobals()
		dbPath := testEnv(t, "cache.db")
		for _, bad := range []string{"not a url", "ftp://x.example/f", "example.com"} {
			_, _, err := probeCLI(t, bad, probeOptions{})
			if codeOf(err) != 2 {
				t.Errorf("probe %q exit = %d (err=%v), want 2", bad, codeOf(err), err)
			}
		}
		if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
			t.Errorf("a usage error created the cache DB %s", dbPath)
		}
	})
	t.Run("two args exit 2", func(t *testing.T) {
		resetGlobals()
		testEnv(t, "cache.db")
		root := rootCmd()
		var buf bytes.Buffer
		root.SetOut(&buf)
		root.SetErr(&buf)
		root.SetArgs([]string{"probe", "https://a.example/", "https://b.example/"})
		err := root.Execute()
		if codeOf(err) != 2 {
			t.Errorf("probe with two args exit = %d (err=%v), want 2", codeOf(err), err)
		}
	})
}

// TestProbe_CommandRegistered: `probe <url> [--json]` is on the root and
// completes its one flag.
func TestProbe_CommandRegistered(t *testing.T) {
	resetGlobals()
	var usage string
	for _, c := range rootCmd().Commands() {
		if c.Name() == "probe" {
			usage = c.UsageString()
			if c.Flags().Lookup("json") == nil {
				t.Error("probe lacks --json")
			}
		}
	}
	if !strings.Contains(usage, "probe <url>") {
		t.Errorf("probe usage = %q", usage)
	}
	if items, _ := runComplete(t, "probe", "--"); !strings.Contains(strings.Join(items, " "), "--json") {
		t.Errorf("__complete probe -- = %v, want --json", items)
	}
}
