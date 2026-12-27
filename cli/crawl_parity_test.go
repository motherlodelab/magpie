package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/spf13/cobra"
)

// articleOriginCLI serves an Article JSON-LD page and records the request
// headers it saw (cookies/headers ride the fetch).
// seenRequest is one request an origin received (path + headers).
type seenRequest struct {
	path string
	h    http.Header
}

func articleOriginCLI(t *testing.T, headline string) (string, func() []seenRequest) {
	t.Helper()
	var mu sync.Mutex
	var seen []seenRequest // robots.txt, then the main page fetch, then the vertical's sub-fetch
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, seenRequest{path: r.URL.Path, h: r.Header.Clone()})
		mu.Unlock()
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><head><title>a</title><script type="application/ld+json">{"@type":"Article","headline":"` + headline + `"}</script></head><body><p>` + strings.Repeat("honest descriptive prose ", 20) + `</p></body></html>`)) //nolint:errcheck // httptest local
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func() []seenRequest {
		mu.Lock()
		defer mu.Unlock()
		return append([]seenRequest(nil), seen...)
	}
}

// TestCrawl_VerticalExplicit — US-1: crawl --vertical <name> extracts
// through the typed extractor (0 LLM: the fake is never reached — the
// record is the vertical's), and a mismatching seed exits 2 with the
// typed error before any fetch.
func TestCrawl_VerticalExplicit(t *testing.T) {
	testEnv(t, "cache.db")
	origin, _ := articleOriginCLI(t, "Crawled headline")
	out := filepath.Join(t.TempDir(), "r.jsonl")
	if err := runCrawl(t.Context(), origin+"/", crawlCLIOptions{Schema: priceSchema(t), Format: "jsonl", Out: out,
		Vertical: "article", MaxPages: 1, MaxDepth: 0, Concurrency: 1, SameHost: true, Rate: 1000, IgnoreRobots: true}); err != nil {
		t.Fatalf("crawl --vertical article: %v", err)
	}
	var rec struct {
		Extracted map[string]any `json:"extracted"`
	}
	if err := json.Unmarshal([]byte(strings.Split(strings.TrimSpace(string(mustRead(t, out))), "\n")[0]), &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Extracted["headline"] != "Crawled headline" {
		t.Errorf("record = %v, want the vertical's headline", rec.Extracted)
	}

	// Mismatch: the seed does not match amazon_product → exit 2 pre-I/O.
	origin2, seen2 := articleOriginCLI(t, "x")
	err := runCrawl(t.Context(), origin2+"/", crawlCLIOptions{Schema: priceSchema(t), Format: "jsonl", Out: filepath.Join(t.TempDir(), "r.jsonl"),
		Vertical: "amazon_product", MaxPages: 1, MaxDepth: 0, Concurrency: 1, SameHost: true, Rate: 1000, IgnoreRobots: true})
	if codeOf(err) != 2 || !strings.Contains(err.Error(), "does not handle URL") {
		t.Errorf("mismatch: exit=%d err=%v, want 2 with ErrURLMismatch", codeOf(err), err)
	}
	if len(seen2()) != 0 {
		t.Error("a fetch happened before the vertical mismatch was rejected")
	}
}

// TestCrawl_VerticalAutoNoMatch — vacuity guard: --vertical auto over a
// page no strict vertical claims is the plain (LLM) crawl, unchanged.
func TestCrawl_VerticalAutoNoMatch(t *testing.T) {
	dbPath := testEnv(t, "cache.db")
	fakeLLM(t, `{"name":"Widget","price":12.99}`)
	seed := writeFileSite(t, 1)
	out := filepath.Join(t.TempDir(), "r.jsonl")
	if err := runCrawl(t.Context(), seed, crawlCLIOptions{Schema: priceSchema(t), Format: "jsonl", Out: out,
		Vertical: "auto", Provider: "openai", Model: "gpt-4o-mini", MaxPages: 1, MaxDepth: 0, Concurrency: 1, SameHost: true, Rate: 1000}); err != nil {
		t.Fatalf("crawl --vertical auto: %v", err)
	}
	rows := strings.Split(strings.TrimSpace(string(mustRead(t, out))), "\n")
	if len(rows) != 1 || !strings.Contains(rows[0], `"price":12.99`) {
		t.Errorf("auto with no match output = %s, want the plain crawl record", rows[0])
	}
	_ = dbPath
}

// TestCrawl_ActionsStaticRejectedPreIO — US-1: --render static with an
// action is a usage error before any I/O (the scrape arm, same message).
func TestCrawl_ActionsStaticRejectedPreIO(t *testing.T) {
	testEnv(t, "cache.db")
	origin, seen := articleOriginCLI(t, "x")
	const want = "scrape: actions require browser rendering (render auto|browser, not static)"
	err := runCrawl(t.Context(), origin+"/", crawlCLIOptions{Schema: priceSchema(t), Format: "jsonl", Out: filepath.Join(t.TempDir(), "r.jsonl"),
		Render: "static", Actions: []string{"click #more"}, MaxPages: 1, MaxDepth: 0, Concurrency: 1, SameHost: true, Rate: 1000, IgnoreRobots: true})
	if codeOf(err) != 2 || err.Error() != want {
		t.Errorf("exit=%d err=%v, want 2 with %q", codeOf(err), err, want)
	}
	if len(seen()) != 0 {
		t.Error("a fetch happened before the static+actions rejection")
	}
	err = runCrawl(t.Context(), origin+"/", crawlCLIOptions{Schema: priceSchema(t), Format: "jsonl", Out: filepath.Join(t.TempDir(), "r.jsonl"),
		Actions: []string{"frobnicate #x"}, MaxPages: 1, MaxDepth: 0, Concurrency: 1, SameHost: true, Rate: 1000, IgnoreRobots: true})
	if codeOf(err) != 2 || !strings.Contains(err.Error(), "unknown verb") {
		t.Errorf("bad action: exit=%d err=%v, want 2 naming the verb", codeOf(err), err)
	}
	if len(seen()) != 0 {
		t.Error("a fetch happened before the action-line rejection")
	}
}

// TestCrawl_AsProfilePrecedence — US-1: --as <profile> fills cookies and
// headers from the saved profile; an explicit --cookies flag wins its
// field; an unknown profile exits 2 listing the known names.
func TestCrawl_AsProfilePrecedence(t *testing.T) {
	testEnv(t, "cache.db")
	withProfileStore(t)
	if err := saveProfiles(map[string]Profile{"shop": {Cookies: "pc=1", Headers: []string{"X-Token: sekrit"}}}); err != nil {
		t.Fatal(err)
	}
	origin, seen := articleOriginCLI(t, "Profiled headline")
	if err := runCrawl(t.Context(), origin+"/", crawlCLIOptions{Schema: priceSchema(t), Format: "jsonl", Out: filepath.Join(t.TempDir(), "r.jsonl"),
		Vertical: "article", AsProfile: "shop", Cookies: "fc=2", MaxPages: 1, MaxDepth: 0, Concurrency: 1, SameHost: true, Rate: 1000, IgnoreRobots: true}); err != nil {
		t.Fatalf("crawl --as shop: %v", err)
	}
	// The MAIN page fetch ("/" — after the credentials-less robots.txt
	// probe) carries the run's credentials; the vertical's own sub-fetch
	// does not — those are authored for the main page.
	var page http.Header
	for _, r := range seen() {
		if r.path == "/" && page == nil {
			page = r.h
		}
	}
	if page == nil {
		t.Fatal("origin never saw the page fetch")
	}
	if got := page.Get("Cookie"); got != "fc=2" {
		t.Errorf("Cookie = %q, want the flag's fc=2 (flag wins the field)", got)
	}
	if got := page.Get("X-Token"); got != "sekrit" {
		t.Errorf("X-Token = %q, want the profile's sekrit (no --header flag given)", got)
	}
	err := runCrawl(t.Context(), origin+"/", crawlCLIOptions{Schema: priceSchema(t), Format: "jsonl", Out: filepath.Join(t.TempDir(), "r.jsonl"),
		AsProfile: "ghost", MaxPages: 1, MaxDepth: 0, Concurrency: 1, SameHost: true, Rate: 1000, IgnoreRobots: true})
	if codeOf(err) != 2 || !strings.Contains(err.Error(), "unknown profile") || !strings.Contains(err.Error(), "shop") {
		t.Errorf("unknown profile: exit=%d err=%v, want 2 listing known names", codeOf(err), err)
	}
}

// TestCrawl_IncludeExcludeStillURLGlobs — US-1 (Hyrum): crawl's
// --include/--exclude are URL globs; a CSS-looking value matches no URL.
func TestCrawl_IncludeExcludeStillURLGlobs(t *testing.T) {
	testEnv(t, "cache.db")
	fakeLLM(t, `{"name":"Widget","price":12.99}`)
	dir := t.TempDir()
	prose := `<p>` + strings.Repeat("honest descriptive prose ", 20) + `</p>`
	page := `<html><body><h1>Widget</h1><span class="price">12.99</span>` + prose + `</body></html>`
	write := func(rel string) {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, rel)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, rel), []byte(page), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("index.html")
	write("products/a.html")
	write("other/b.html")
	seed := "file://" + filepath.Join(dir, "index.html")
	run := func(include string) string {
		out := filepath.Join(t.TempDir(), "r.jsonl")
		err := runCrawl(t.Context(), seed, crawlCLIOptions{Schema: priceSchema(t), Format: "jsonl", Out: out,
			Include: []string{include}, Provider: "openai", Model: "gpt-4o-mini", MaxPages: 10, MaxDepth: 2, Concurrency: 1, SameHost: false, Rate: 1000})
		if err != nil && codeOf(err) != 3 {
			t.Fatalf("--include %q: %v", include, err)
		}
		return string(mustRead(t, out))
	}
	// The seed links only the two pages; glob them in and out.
	_ = os.WriteFile(filepath.Join(dir, "index.html"), []byte(`<html><body><h1>Widget</h1><span class="price">12.99</span><a href="products/a.html">a</a> <a href="other/b.html">b</a>`+prose+`</body></html>`), 0o644) //nolint:errcheck // fixture write
	got := run("**/products/**")
	if !strings.Contains(got, "products/a.html") || strings.Contains(got, "other/b.html") {
		t.Errorf("URL glob include:\n%s", got)
	}
	got = run(".price") // CSS-looking: no URL contains it
	if strings.Contains(got, "products/a.html") || strings.Contains(got, "other/b.html") {
		t.Errorf("a CSS-looking --include let linked pages through:\n%s", got)
	}
}

// TestCrawlFlags_NewParityFlags — the new flags exist on the command.
func TestCrawlFlags_NewParityFlags(t *testing.T) {
	resetGlobals()
	root := rootCmd()
	var crawlCmd *cobra.Command
	for _, c := range root.Commands() {
		if c.Name() == "crawl" {
			crawlCmd = c
			break
		}
	}
	for _, flag := range []string{"vertical", "as", "cookies", "header", "render", "cdp-url", "action", "actions"} {
		if crawlCmd.Flags().Lookup(flag) == nil {
			t.Errorf("crawl is missing --%s", flag)
		}
	}
	// --include/--exclude help still says URL globs (not CSS).
	if h := crawlCmd.Flags().Lookup("include").Usage; !strings.Contains(h, "URL globs") {
		t.Errorf("--include help = %q, want URL globs (Hyrum)", h)
	}
}
