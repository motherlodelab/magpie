package scrape

// Probe behavior beyond the recommendation: robots/sitemap collection over
// a real origin (D1's three-request ceiling), the selector-cache section
// (D2), determinism of the JSON contract, and the unreachable / typed-
// challenge / bad-URL edges.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/motherlodelab/magpie/fetch"
)

// TestProbe_RobotsSitemap drives the site signals over a real httptest
// origin through the real static fetcher: robots allowed / delayed /
// disallowed / unreachable, sitemap present / index / missing / malformed
// — and D1's three-request ceiling.
func TestProbe_RobotsSitemap(t *testing.T) {
	robotsAllow := string(fixture(t, "crawl", "robots-allow.txt"))
	robotsDelay := string(fixture(t, "crawl", "robots-delay.txt"))
	robotsDeny := string(fixture(t, "crawl", "robots-deny.txt"))
	page := `<html><head><title>P</title></head><body><p>` + strings.Repeat("server rendered prose ", 20) + `</p></body></html>`
	urlset := `<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">` +
		`<url><loc>/a</loc></url><url><loc>/b</loc></url><url><loc>/c</loc></url></urlset>`
	index := `<sitemapindex><sitemap><loc>/c1.xml</loc></sitemap><sitemap><loc>/c2.xml</loc></sitemap></sitemapindex>`

	// sitemapPath is the one path that serves sitemap ("" = none);
	// declaredIn adds a robots.txt Sitemap: line naming a path.
	type site struct {
		robots      string // "" → 503
		sitemap     string
		sitemapPath string
		declaredIn  string
	}
	newSite := func(t *testing.T, s site) (*httptest.Server, *[]string) {
		t.Helper()
		var mu sync.Mutex
		var reqs []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			reqs = append(reqs, r.Method+" "+r.URL.Path)
			mu.Unlock()
			switch r.URL.Path {
			case "/page", "/private/x":
				w.Header().Set("Content-Type", "text/html")
				_, _ = w.Write([]byte(page)) //nolint:errcheck // httptest local
			case "/robots.txt":
				if s.robots == "" {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				body := s.robots
				if s.declaredIn != "" {
					body += fmt.Sprintf("Sitemap: http://%s%s\n", r.Host, s.declaredIn)
				}
				_, _ = w.Write([]byte(body)) //nolint:errcheck // httptest local
			case "/sitemap.xml", "/sitemap-index.xml":
				if s.sitemap == "" || r.URL.Path != s.sitemapPath {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				w.Header().Set("Content-Type", "application/xml")
				_, _ = w.Write([]byte(s.sitemap)) //nolint:errcheck // httptest local
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(srv.Close)
		return srv, &reqs
	}
	const three = "page + robots.txt + sitemap.xml"

	t.Run("allowed, no sitemap, three requests", func(t *testing.T) {
		srv, reqs := newSite(t, site{robots: robotsAllow})
		r, err := Probe(t.Context(), Deps{}, srv.URL+"/page")
		if err != nil {
			t.Fatal(err)
		}
		if r.Robots == nil || *r.Robots != (ProbeRobots{Allowed: true, Fetched: true}) {
			t.Errorf("robots = %+v", r.Robots)
		}
		if r.Sitemap == nil || r.Sitemap.Present || r.Sitemap.URLs != nil {
			t.Errorf("sitemap = %+v, want {present:false}", r.Sitemap)
		}
		if got := *reqs; len(got) != 3 {
			t.Errorf("requests = %v, want exactly three (%s)", got, three)
		}
		if strings.Contains(r.Recommendation.Reason, "robots") {
			t.Errorf("allowed robots still warned: %q", r.Recommendation.Reason)
		}
	})
	t.Run("crawl-delay", func(t *testing.T) {
		srv, _ := newSite(t, site{robots: robotsDelay})
		r, err := Probe(t.Context(), Deps{}, srv.URL+"/page")
		if err != nil {
			t.Fatal(err)
		}
		if r.Robots == nil || !r.Robots.Allowed || r.Robots.CrawlDelayMS != 2000 {
			t.Errorf("robots = %+v, want allowed with 2000ms delay", r.Robots)
		}
	})
	t.Run("disallowed path", func(t *testing.T) {
		srv, _ := newSite(t, site{robots: robotsDeny})
		r, err := Probe(t.Context(), Deps{}, srv.URL+"/private/x")
		if err != nil {
			t.Fatal(err)
		}
		if r.Robots == nil || *r.Robots != (ProbeRobots{Allowed: false, Fetched: true}) {
			t.Errorf("robots = %+v, want fetched+disallowed", r.Robots)
		}
		if !strings.HasSuffix(r.Recommendation.Reason, "; "+robotsWarning) {
			t.Errorf("reason %q lacks the robots warning", r.Recommendation.Reason)
		}
	})
	t.Run("unreachable robots", func(t *testing.T) {
		srv, _ := newSite(t, site{})
		r, err := Probe(t.Context(), Deps{}, srv.URL+"/page")
		if err != nil {
			t.Fatal(err)
		}
		if r.Robots == nil || *r.Robots != (ProbeRobots{Allowed: false, Fetched: false}) {
			t.Errorf("robots = %+v, want unreachable (RFC 9309: disallow)", r.Robots)
		}
		if !strings.HasSuffix(r.Recommendation.Reason, "; "+robotsWarning) {
			t.Errorf("reason %q lacks the robots warning", r.Recommendation.Reason)
		}
	})
	t.Run("robots-declared sitemap", func(t *testing.T) {
		srv, reqs := newSite(t, site{robots: robotsAllow, sitemap: urlset, sitemapPath: "/sitemap-index.xml", declaredIn: "/sitemap-index.xml"})
		r, err := Probe(t.Context(), Deps{}, srv.URL+"/page")
		if err != nil {
			t.Fatal(err)
		}
		if r.Sitemap == nil || !r.Sitemap.Present || len(r.Sitemap.URLs) != 3 || r.Sitemap.URLs[0] != srv.URL+"/a" {
			t.Errorf("sitemap = %+v, want 3 absolutized urls", r.Sitemap)
		}
		if got := *reqs; len(got) != 3 || got[2] != "GET /sitemap-index.xml" {
			t.Errorf("requests = %v, want the declared sitemap and nothing else", got)
		}
		if raw, merr := json.Marshal(r.Sitemap); merr != nil || strings.Contains(string(raw), "truncated") {
			t.Errorf("small sitemap json = %s (%v), want no truncated key", raw, merr)
		}
	})
	t.Run("huge sitemap is capped like map", func(t *testing.T) {
		var b strings.Builder
		b.WriteString(`<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">`)
		for i := 0; i < maxProbeSitemapURLs+500; i++ {
			fmt.Fprintf(&b, "<url><loc>/p%d</loc></url>", i)
		}
		b.WriteString(`</urlset>`)
		srv, _ := newSite(t, site{robots: robotsAllow, sitemap: b.String(), sitemapPath: "/sitemap.xml"})
		r, err := Probe(t.Context(), Deps{}, srv.URL+"/page")
		if err != nil {
			t.Fatal(err)
		}
		if r.Sitemap == nil || !r.Sitemap.Present || len(r.Sitemap.URLs) != maxProbeSitemapURLs || !r.Sitemap.Truncated {
			t.Fatalf("sitemap = %+v, want %d urls + truncated", r.Sitemap, maxProbeSitemapURLs)
		}
		raw, merr := json.Marshal(r.Sitemap)
		if merr != nil || !strings.Contains(string(raw), `"truncated":true`) {
			t.Errorf("json = %s (%v), want truncated:true", raw, merr)
		}
	})
	t.Run("sitemap index lists children without following", func(t *testing.T) {
		srv, reqs := newSite(t, site{robots: robotsAllow, sitemap: index, sitemapPath: "/sitemap.xml"})
		r, err := Probe(t.Context(), Deps{}, srv.URL+"/page")
		if err != nil {
			t.Fatal(err)
		}
		if r.Sitemap == nil || !r.Sitemap.Present || len(r.Sitemap.URLs) != 2 || r.Sitemap.URLs[1] != srv.URL+"/c2.xml" {
			t.Errorf("sitemap = %+v, want the two children", r.Sitemap)
		}
		if got := *reqs; len(got) != 3 {
			t.Errorf("requests = %v, want three (children must not be followed)", got)
		}
	})
	t.Run("declared sitemap missing", func(t *testing.T) {
		srv, _ := newSite(t, site{robots: robotsAllow, declaredIn: "/sitemap-index.xml"})
		r, err := Probe(t.Context(), Deps{}, srv.URL+"/page")
		if err != nil {
			t.Fatal(err)
		}
		if r.Sitemap == nil || r.Sitemap.Present {
			t.Errorf("sitemap = %+v, want {present:false}", r.Sitemap)
		}
	})
	t.Run("malformed sitemap is unknown, never fatal", func(t *testing.T) {
		srv, _ := newSite(t, site{robots: robotsAllow, sitemap: "<not xml", sitemapPath: "/sitemap.xml"})
		r, err := Probe(t.Context(), Deps{}, srv.URL+"/page")
		if err != nil {
			t.Fatal(err)
		}
		if r.Sitemap != nil {
			t.Errorf("sitemap = %+v, want a nil section", r.Sitemap)
		}
		if r.Recommendation.Strategy != "static" {
			t.Errorf("strategy = %q, probe must still complete", r.Recommendation.Strategy)
		}
	})
	t.Run("file url has no site sections", func(t *testing.T) {
		f := newProbeFake()
		f.serve("file:///tmp/page.html", 200, []byte(page), "text/html")
		r, err := Probe(t.Context(), Deps{Fetcher: f}, "file:///tmp/page.html")
		if err != nil {
			t.Fatal(err)
		}
		if r.Robots != nil || r.Sitemap != nil {
			t.Errorf("file probe produced site sections: %+v %+v", r.Robots, r.Sitemap)
		}
		if got := f.requests(); len(got) != 1 {
			t.Errorf("requests = %v, want only the page", got)
		}
	})
}

// TestProbe_CacheSection: nil DB omits the section; a populated cache
// mirrors ListSelectors (row count + sorted field names).
func TestProbe_CacheSection(t *testing.T) {
	const u = "https://shop.example/widget"
	db := probeDB(t)
	f := pageAt(t, "clean", "article.html", u, 200)
	put := func(hash, fields string) {
		t.Helper()
		doc := `{"schema_hash":"` + hash + `","domain":"shop.example","fields":` + fields + `,"synthesized_at":"2026-01-01T00:00:00Z","samples_used":3,"engine_version":1}`
		if err := db.PutSelectors("shop.example", hash, doc, 3); err != nil {
			t.Fatalf("PutSelectors: %v", err)
		}
	}
	before, err := Probe(t.Context(), Deps{DB: db, Fetcher: f}, u)
	if err != nil {
		t.Fatal(err)
	}
	if before.SelectorCache == nil || before.SelectorCache.SchemaRows != 0 || before.Recommendation.Strategy != "static" {
		t.Errorf("empty cache: %+v / %s", before.SelectorCache, before.Recommendation.Strategy)
	}
	put("h1", `{"title":{"type":"css","expr":"title"},"price":{"type":"css","expr":".p"}}`)
	put("h2", `{"title":{"type":"css","expr":"h1"},"sku":{"type":"css","expr":"[data-sku]"}}`)
	after, err := Probe(t.Context(), Deps{DB: db, Fetcher: f}, u)
	if err != nil {
		t.Fatal(err)
	}
	if after.SelectorCache == nil || after.SelectorCache.Domain != "shop.example" || after.SelectorCache.SchemaRows != 2 {
		t.Errorf("cache = %+v, want shop.example with 2 rows", after.SelectorCache)
	}
	if want := []string{"price", "sku", "title"}; !slices.Equal(after.SelectorCache.Fields, want) {
		t.Errorf("fields = %v, want sorted union %v", after.SelectorCache.Fields, want)
	}
	if entries, err := db.ListSelectors("shop.example"); err != nil || len(entries) != after.SelectorCache.SchemaRows {
		t.Errorf("ListSelectors = %d (%v), mismatch with report %d", len(entries), err, after.SelectorCache.SchemaRows)
	}
	if after.Recommendation.Strategy != "schema" {
		t.Errorf("strategy = %q, want schema once the domain has cached selectors", after.Recommendation.Strategy)
	}
}

// TestProbe_NeverWritesRunRow — D2: a probe is not a run, even with a DB
// and a populated selector cache.
func TestProbe_NeverWritesRunRow(t *testing.T) {
	db := probeDB(t)
	if err := db.PutSelectors("fixture.example", "h", `{"schema_hash":"h","domain":"fixture.example","fields":{"title":{"type":"css","expr":"title"}},"synthesized_at":"2026-01-01T00:00:00Z","samples_used":3,"engine_version":1}`, 3); err != nil {
		t.Fatal(err)
	}
	before := runCount(t, db)
	f := pageAt(t, "challenge", "cloudflare.html", "https://fixture.example/page", 403)
	if _, err := Probe(t.Context(), Deps{DB: db, Fetcher: f}, "https://fixture.example/page"); err != nil {
		t.Fatal(err)
	}
	if after := runCount(t, db); after != before {
		t.Errorf("run_history rows: %d before, %d after — a probe must not BeginRun", before, after)
	}
}

// TestProbe_DeterministicJSON: two probes of the same fixture marshal
// byte-identically once Ms is zeroed (the MCP/CLI JSON contract).
func TestProbe_DeterministicJSON(t *testing.T) {
	const u = "https://fixture.example/page"
	db := probeDB(t)
	run := func() []byte {
		f := pageAt(t, "clean", "product.html", u, 200)
		r, err := Probe(t.Context(), Deps{DB: db, Fetcher: f}, u)
		if err != nil {
			t.Fatal(err)
		}
		r.Ms = 0
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	a, b := run(), run()
	if !bytes.Equal(a, b) {
		t.Errorf("two probes differ:\n%s\n%s", a, b)
	}
	var shaped map[string]any
	if err := json.Unmarshal(a, &shaped); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"url", "final_url", "content_type", "status_code", "bytes", "ms", "quality", "challenge", "js", "islands", "og", "verticals", "robots", "sitemap", "selector_cache", "recommendation"} {
		if _, ok := shaped[k]; !ok {
			t.Errorf("json lacks %q: %s", k, a)
		}
	}
	if _, ok := shaped["recommendation"].(map[string]any)["command"]; !ok {
		t.Errorf("recommendation lacks command: %s", a)
	}
}

// TestProbe_Unreachable: a transport failure is rule 1 — the report is
// still a report (CLI prints it, exit 1), and no robots/sitemap requests
// are spent on a dead host.
func TestProbe_Unreachable(t *testing.T) {
	const u = "https://dead.example/page"
	f := newProbeFake()
	f.errs[u] = errors.New("dial tcp 127.0.0.1:1: connection refused")
	r, err := Probe(t.Context(), Deps{Fetcher: f}, u)
	if err != nil {
		t.Fatalf("an unreachable host must report, not error: %v", err)
	}
	if r.Recommendation.Strategy != "unreachable" || r.Recommendation.Reason != "fetch failed: dial tcp 127.0.0.1:1: connection refused" || r.Recommendation.Command != "" {
		t.Errorf("recommendation = %+v", r.Recommendation)
	}
	if r.Robots != nil || r.Sitemap != nil || r.StatusCode != 0 || r.FinalURL != "" {
		t.Errorf("unreachable report carries site sections: robots=%+v sitemap=%+v status=%d final=%q", r.Robots, r.Sitemap, r.StatusCode, r.FinalURL)
	}
	if got := f.requests(); len(got) != 1 {
		t.Errorf("requests = %v, want only the main fetch", got)
	}
}

// TestProbe_ChallengeErrorIsFinding: the static fetcher raises a typed
// ChallengeError (not a response) once a challenge survives its retry —
// that is rule 2 (a browser finding), never rule 1, and the host is
// reachable so the site sections are still collected.
func TestProbe_ChallengeErrorIsFinding(t *testing.T) {
	const u = "https://blocked.example/page"
	f := newProbeFake()
	f.errs[u] = &fetch.ChallengeError{Vendor: "datadome", StatusCode: 403, URL: u}
	f.serve("https://blocked.example/robots.txt", 200, []byte("User-agent: *\nDisallow:\n"), "text/plain")
	r, err := Probe(t.Context(), Deps{Fetcher: f}, u)
	if err != nil {
		t.Fatal(err)
	}
	if r.Challenge != "datadome" || r.StatusCode != 403 || r.Recommendation.Strategy != "browser" || r.Recommendation.Reason != "bot challenge (datadome)" {
		t.Errorf("challenge probe = challenge %q status %d rec %+v", r.Challenge, r.StatusCode, r.Recommendation)
	}
	if r.Robots == nil || !r.Robots.Fetched {
		t.Errorf("robots = %+v, want the site section collected", r.Robots)
	}
}

// TestProbe_BadURL: a non-http(s)/file URL is a pre-I/O OptionsError
// (CLI exit 2 via the existing arm) — nothing is fetched.
func TestProbe_BadURL(t *testing.T) {
	for _, bad := range []string{"not a url", "ftp://x.example/f", "example.com/page", "", "https://"} {
		f := newProbeFake()
		_, err := Probe(t.Context(), Deps{Fetcher: f}, bad)
		var oe *OptionsError
		if !errors.As(err, &oe) {
			t.Errorf("Probe(%q) err = %v, want *OptionsError", bad, err)
		}
		// The CLI's pre-I/O gate must be the same check.
		if verr := ValidateProbeURL(bad); !errors.As(verr, &oe) {
			t.Errorf("ValidateProbeURL(%q) err = %v, want the OptionsError Probe returns", bad, verr)
		}
		if n := len(f.requests()); n != 0 {
			t.Errorf("Probe(%q) made %d requests before validation", bad, n)
		}
	}
}
