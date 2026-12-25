package scrape

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/store"
)

// probeFake serves canned responses by exact URL; anything else (robots.txt,
// sitemap.xml, a vertical's sub-fetches) is a bare 404 unless a substring
// rule says otherwise. Every request is recorded in order.
type probeFake struct {
	mu     sync.Mutex
	served map[string]fetch.FetchResponse
	subs   map[string][]byte // longest matching URL substring wins
	errs   map[string]error
	reqs   []string
}

func newProbeFake() *probeFake {
	return &probeFake{served: map[string]fetch.FetchResponse{}, subs: map[string][]byte{}, errs: map[string]error{}}
}

func (f *probeFake) serve(u string, status int, body []byte, ct string) {
	h := http.Header{}
	if ct != "" {
		h.Set("Content-Type", ct)
	}
	f.served[u] = fetch.FetchResponse{FinalURL: u, StatusCode: status, HTML: body, Headers: h}
}

func (f *probeFake) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.reqs...)
}

func (f *probeFake) Fetch(_ context.Context, req fetch.FetchRequest) (*fetch.FetchResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, req.URL)
	if e, ok := f.errs[req.URL]; ok {
		return nil, e
	}
	if r, ok := f.served[req.URL]; ok {
		r.URL = req.URL
		return &r, nil
	}
	best, bestLen := "", -1
	for sub := range f.subs {
		if strings.Contains(req.URL, sub) && len(sub) > bestLen {
			best, bestLen = sub, len(sub)
		}
	}
	if bestLen >= 0 {
		return &fetch.FetchResponse{URL: req.URL, FinalURL: req.URL, StatusCode: 200, HTML: f.subs[best], Headers: http.Header{}}, nil
	}
	return &fetch.FetchResponse{URL: req.URL, FinalURL: req.URL, StatusCode: 404, Headers: http.Header{}}, nil
}
func (f *probeFake) CanHandle(fetch.FetchRequest) bool { return true }
func (f *probeFake) Close() error                      { return nil }

func fixture(t *testing.T, dir, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "testdata", dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// pageAt serves one testdata fixture as the main page at u.
func pageAt(t *testing.T, dir, name, u string, status int) *probeFake {
	t.Helper()
	f := newProbeFake()
	f.serve(u, status, fixture(t, dir, name), "text/html")
	return f
}

func probeDB(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "probe.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	return db
}

func runCount(t *testing.T, db *store.DB) int {
	t.Helper()
	n, err := db.TableCount("run_history")
	if err != nil {
		t.Fatalf("TableCount: %v", err)
	}
	return n
}

func hasAlternative(rec ProbeRec, want string) bool {
	return slices.ContainsFunc(rec.Alternatives, func(a string) bool { return strings.Contains(a, want) })
}

// TestRecommend_Rules pins the pure recommendation function: one row per
// plan §3.3 rule plus the orderings that only a hand-built report can
// isolate. Reason prefixes are verbatim contract.
func TestRecommend_Rules(t *testing.T) {
	const u = "https://example.com/page"
	jsShell := ProbeJS{Score: 4, NeedsBrowser: true}
	rows := []struct {
		name           string
		in             ProbeReport
		strategy       ProbeStrategy
		reason         string // exact
		command        string // exact
		alternatives   []string
		noAlternatives bool
	}{
		{"rule 1 unreachable", ProbeReport{URL: u, fetchErr: errors.New("dial tcp: refused")},
			"unreachable", "fetch failed: dial tcp: refused", "", nil, true},
		{"rule 1 ignores robots and verticals", ProbeReport{URL: u, fetchErr: errors.New("x"), Robots: &ProbeRobots{}, Verticals: []ProbeVertical{{Name: "arxiv"}}},
			"unreachable", "fetch failed: x", "", nil, true},
		// Rule 2: a typed extractor beats any rendering strategy — Run dispatches a
		// strict vertical even when the main page is challenged or thin (API-backed
		// ones fetch their own targets), so the finding rides along as the fallback.
		{"rule 2 strict vertical beats challenge and quality", ProbeReport{URL: u, Challenge: "cloudflare", Quality: clean.IssueAccessDenied, StatusCode: 403, Verticals: []ProbeVertical{{Name: "arxiv"}}},
			"vertical", "zero-LLM extractor arxiv", "magpie scrape " + u + " --vertical arxiv", []string{"bot challenge (cloudflare) — if the extractor fails, retry with --as <profile>"}, false},
		{"rule 2 strict vertical carries an empty page as the fallback", ProbeReport{URL: u, Quality: clean.IssueEmpty, StatusCode: 200, Verticals: []ProbeVertical{{Name: "pypi"}}},
			"vertical", "zero-LLM extractor pypi", "magpie scrape " + u + " --vertical pypi", []string{"empty page (status 200) — if the extractor fails, retry with --suggest-api"}, false},
		{"rule 2 strict vertical beats api, islands and js", ProbeReport{URL: u, Verticals: []ProbeVertical{{Name: "pypi"}}, ContentType: "application/json", JS: ProbeJS{Score: 4, NeedsBrowser: true, Embedded: true}},
			"vertical", "zero-LLM extractor pypi", "magpie scrape " + u + " --vertical pypi", nil, true},
		{"rule 2 lists opt-in matches as alternatives", ProbeReport{URL: u, Verticals: []ProbeVertical{{Name: "arxiv"}, {Name: "og", OptIn: true}, {Name: "article", OptIn: true}}},
			"vertical", "zero-LLM extractor arxiv", "magpie scrape " + u + " --vertical arxiv", []string{"--vertical og (explicit)", "--vertical article (explicit)"}, false},
		// Rule 3: only opt-in matches (no strict extractor) leave the page's own
		// challenge or quality finding in charge.
		{"rule 3 challenge beats opt-in matches", ProbeReport{URL: u, Challenge: "cloudflare", Quality: clean.IssueAccessDenied, StatusCode: 403, Verticals: []ProbeVertical{{Name: "og", OptIn: true}}},
			"browser", "bot challenge (cloudflare)", "magpie scrape " + u + " --render browser", nil, true},
		{"rule 3 access-denied", ProbeReport{URL: u, Quality: clean.IssueAccessDenied, StatusCode: 403},
			"browser", "quality: access-denied", "magpie scrape " + u + " --render browser", nil, true},
		{"rule 3 unavailable", ProbeReport{URL: u, Quality: clean.IssueUnavailable, StatusCode: 503},
			"browser", "quality: unavailable", "magpie scrape " + u + " --render browser", nil, true},
		{"rule 3 login-required lists --as", ProbeReport{URL: u, Quality: clean.IssueLoginRequired, StatusCode: 401},
			"browser", "quality: login-required", "magpie scrape " + u + " --render browser", []string{"--as <profile>"}, false},
		{"rule 3 empty names the status and suggests api", ProbeReport{URL: u, Quality: clean.IssueEmpty, StatusCode: 200},
			"browser", "empty page (status 200)", "magpie scrape " + u + " --render browser", []string{"--suggest-api"}, false},
		{"rule 3 empty 404", ProbeReport{URL: u, Quality: clean.IssueEmpty, StatusCode: 404},
			"browser", "empty page (status 404)", "magpie scrape " + u + " --render browser", nil, false},
		{"rule 4 json content-type beats islands and js", ProbeReport{URL: u, ContentType: "application/json; charset=utf-8", JS: jsShell, Islands: clean.IslandsReport{JSONLDBlocks: 2}},
			"api", "the URL already returns JSON", "magpie scrape " + u + " --render static --page-format json", nil, true},
		{"rule 4 json body without json content-type", ProbeReport{URL: u, ContentType: "text/plain", bodyJSON: true},
			"api", "the URL already returns JSON", "magpie scrape " + u + " --render static --page-format json", nil, true},
		{"rule 5 next_data beats js", ProbeReport{URL: u, JS: ProbeJS{Score: 6, NeedsBrowser: true, Embedded: true}},
			"static", "embedded data island carries the content", "magpie scrape " + u + " --render static", []string{"jsonld_path"}, false},
		{"rule 5 json-ld alone is static even when js scores", ProbeReport{URL: u, JS: jsShell, Islands: clean.IslandsReport{JSONLDBlocks: 1}},
			"static", "embedded data island carries the content", "magpie scrape " + u + " --render static", []string{"jsonld_path"}, false},
		{"rule 6 js shell suggests api", ProbeReport{URL: u, JS: jsShell},
			"browser", "JS-rendered shell", "magpie scrape " + u + " --render browser", []string{"--suggest-api"}, false},
		{"rule 6 beats cached schema", ProbeReport{URL: u, JS: jsShell, SelectorCache: &ProbeCache{SchemaRows: 2}},
			"browser", "JS-rendered shell", "magpie scrape " + u + " --render browser", nil, false},
		{"rule 7 cached selectors", ProbeReport{URL: u, SelectorCache: &ProbeCache{SchemaRows: 1}},
			"schema", "cached selectors on this domain — 0-LLM", "magpie scrape " + u, []string{"--schema <same schema file>"}, false},
		{"rule 8 server-rendered default", ProbeReport{URL: u},
			"static", "server-rendered HTML", "magpie scrape " + u, []string{"--schema"}, false},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			got := recommend(r.in)
			if got.Strategy != r.strategy || got.Reason != r.reason || got.Command != r.command {
				t.Errorf("recommend() = %+v\nwant strategy %q reason %q command %q", got, r.strategy, r.reason, r.command)
			}
			if r.noAlternatives && len(got.Alternatives) != 0 {
				t.Errorf("alternatives = %v, want none", got.Alternatives)
			}
			for _, want := range r.alternatives {
				if !hasAlternative(got, want) {
					t.Errorf("alternatives %v lack %q", got.Alternatives, want)
				}
			}
			if !strings.HasPrefix(got.Command, "magpie scrape ") && got.Strategy != "unreachable" {
				t.Errorf("command %q is not a copy-pasteable scrape", got.Command)
			}
		})
	}
}

// TestRecommend_CommandQuoting: a URL with shell metacharacters is quoted
// so the printed command pastes and runs (zsh globbing on `?`, `&`).
func TestRecommend_CommandQuoting(t *testing.T) {
	plain := recommend(ProbeReport{URL: "https://example.com/a/b-1_2.3~x%20y,z=w"})
	if plain.Command != "magpie scrape https://example.com/a/b-1_2.3~x%20y,z=w" {
		t.Errorf("plain url quoted: %q", plain.Command)
	}
	spicy := recommend(ProbeReport{URL: "https://www.youtube.com/watch?v=dQw4w9WgXcQ&t=1"})
	if spicy.Command != "magpie scrape 'https://www.youtube.com/watch?v=dQw4w9WgXcQ&t=1'" {
		t.Errorf("metachar url not quoted: %q", spicy.Command)
	}
}

// TestRecommend_RobotsWarning: Allowed == false appends the warning after
// every strategy's reason; allowed or absent robots never does.
func TestRecommend_RobotsWarning(t *testing.T) {
	bases := []ProbeReport{
		{URL: "https://example.com/a"},
		{URL: "https://example.com/a", Quality: clean.IssueAccessDenied, StatusCode: 403},
		{URL: "https://example.com/a", Verticals: []ProbeVertical{{Name: "arxiv"}}},
		{URL: "https://example.com/a", ContentType: "application/json"},
		{URL: "https://example.com/a", SelectorCache: &ProbeCache{SchemaRows: 1}},
	}
	for i, base := range bases {
		disallowed := base
		disallowed.Robots = &ProbeRobots{Allowed: false, Fetched: true}
		got := recommend(disallowed)
		if !strings.HasSuffix(got.Reason, "; "+robotsWarning) {
			t.Errorf("base %d: reason %q does not end with the robots warning", i, got.Reason)
		}
		base.Robots = &ProbeRobots{Allowed: true, Fetched: true}
		if got := recommend(base); strings.Contains(got.Reason, "robots") {
			t.Errorf("base %d: allowed robots still warned: %q", i, got.Reason)
		}
	}
}

// TestProbe_FixtureSignals runs real fixtures through Probe: the signals
// come from the real DetectChallenge / Classify / ScoreJSRequired, and the
// recommendation is the one the CLI and MCP will print.
func TestProbe_FixtureSignals(t *testing.T) {
	const generic = "https://fixture.example/page"
	nextShell := `<html><head><title>App</title><script id="__NEXT_DATA__" type="application/json">{"props":{"pageProps":{"x":1}}}</script></head><body><div id="root"></div></body></html>`
	jsonldShell := `<html><head><title>Shop</title><script type="application/ld+json">{"@type":"Product","name":"W"}</script></head><body><div id="root"></div></body></html>`
	rows := []struct {
		name         string
		fake         *probeFake
		url          string
		strategy     ProbeStrategy
		reason       string // exact
		check        func(t *testing.T, r ProbeReport)
		alternatives []string
	}{
		{"cloudflare 403", pageAt(t, "challenge", "cloudflare.html", generic, 403), generic, "browser", "bot challenge (cloudflare)",
			func(t *testing.T, r ProbeReport) {
				if r.Challenge != "cloudflare" || r.Quality != clean.IssueAccessDenied || r.StatusCode != 403 {
					t.Errorf("challenge/quality/status = %q/%q/%d", r.Challenge, r.Quality, r.StatusCode)
				}
			}, nil},
		{"awswaf 403", pageAt(t, "challenge", "awswaf.html", generic, 403), generic, "browser", "bot challenge (awswaf)", nil, nil},
		{"datadome 403", pageAt(t, "challenge", "datadome.html", generic, 403), generic, "browser", "bot challenge (datadome)", nil, nil},
		{"hcaptcha 403", pageAt(t, "challenge", "hcaptcha.html", generic, 403), generic, "browser", "bot challenge (hcaptcha)", nil, nil},
		{"turnstile 403", pageAt(t, "challenge", "turnstile.html", generic, 403), generic, "browser", "bot challenge (turnstile)", nil, nil},
		{"akamai 403 is a quality block", pageAt(t, "quality", "challenge-akamai.html", generic, 403), generic, "browser", "quality: access-denied",
			func(t *testing.T, r ProbeReport) {
				if r.Challenge != "" {
					t.Errorf("akamai body typed as challenge %q, want quality only", r.Challenge)
				}
			}, nil},
		{"login wall 401", pageAt(t, "quality", "login-wall.html", generic, 401), generic, "browser", "quality: login-required", nil, []string{"--as <profile>"}},
		{"unavailable 503", pageAt(t, "quality", "unavailable.html", generic, 503), generic, "browser", "quality: unavailable",
			func(t *testing.T, r ProbeReport) {
				if r.Challenge != "" || r.Quality != clean.IssueUnavailable {
					t.Errorf("503 fixture: challenge %q quality %q, want clean unavailable", r.Challenge, r.Quality)
				}
			}, nil},
		{"empty page", pageAt(t, "vertical", "article.html", "https://news.example/post", 200), "https://news.example/post", "browser", "empty page (status 200)",
			func(t *testing.T, r ProbeReport) {
				if r.Quality != clean.IssueEmpty {
					t.Errorf("quality = %q, want empty", r.Quality)
				}
			}, []string{"--suggest-api"}},
		// empty-shell classifies IssueNone through clean.Clean (benchmarks/harness_test.go pins it), so the JS rule — not the empty rule — names it.
		{"empty shell is a js shell", pageAt(t, "quality", "empty-shell.html", generic, 200), generic, "browser", "JS-rendered shell",
			func(t *testing.T, r ProbeReport) {
				if r.Quality != clean.IssueNone || !r.JS.NeedsBrowser || r.JS.Embedded {
					t.Errorf("js = %+v quality %q, want score-escalating shell", r.JS, r.Quality)
				}
			}, []string{"--suggest-api"}},
		{"spa shell", pageAt(t, "clean", "spa-shell.html", generic, 200), generic, "browser", "JS-rendered shell", nil, []string{"--suggest-api"}},
		{"strict vertical with opt-ins listed", pageAt(t, "clean", "article.html", "https://arxiv.org/abs/2401.12345v2", 200), "https://arxiv.org/abs/2401.12345v2", "vertical", "zero-LLM extractor arxiv",
			func(t *testing.T, r ProbeReport) {
				if len(r.Verticals) == 0 || r.Verticals[0] != (ProbeVertical{Name: "arxiv"}) {
					t.Fatalf("verticals = %v, want strict arxiv first", r.Verticals)
				}
				for _, v := range r.Verticals[1:] {
					if !v.OptIn {
						t.Errorf("vertical %v after the strict match is not OptIn", v)
					}
				}
				if !slices.Contains(r.Verticals, ProbeVertical{Name: "og", OptIn: true}) {
					t.Errorf("opt-in og not listed: %v", r.Verticals)
				}
				if r.Recommendation.Command != "magpie scrape https://arxiv.org/abs/2401.12345v2 --vertical arxiv" {
					t.Errorf("command = %q", r.Recommendation.Command)
				}
			}, []string{"--vertical og (explicit)"}},
		{"json content-type", func() *probeFake {
			f := newProbeFake()
			f.serve(generic, 200, []byte(`{"items":[1,2,3]}`), "application/json")
			return f
		}(), generic, "api", "the URL already returns JSON",
			func(t *testing.T, r ProbeReport) {
				if r.ContentType != "application/json" || r.Bytes != len(`{"items":[1,2,3]}`) {
					t.Errorf("content-type/bytes = %q/%d", r.ContentType, r.Bytes)
				}
			}, nil},
		{"json body under text/plain", func() *probeFake {
			f := newProbeFake()
			f.serve(generic, 200, []byte(`{"a":1}`), "text/plain")
			return f
		}(), generic, "api", "the URL already returns JSON", nil, nil},
		{"next_data shell is static", func() *probeFake {
			f := newProbeFake()
			f.serve(generic, 200, []byte(nextShell), "text/html")
			return f
		}(), generic, "static", "embedded data island carries the content",
			func(t *testing.T, r ProbeReport) {
				if !r.JS.Embedded || !r.Islands.NextData || r.Islands.JSONLDBlocks != 0 {
					t.Errorf("islands = %+v js = %+v", r.Islands, r.JS)
				}
				if r.Recommendation.Command != "magpie scrape "+generic+" --render static" {
					t.Errorf("command = %q, want --render static", r.Recommendation.Command)
				}
			}, []string{"jsonld_path"}},
		{"json-ld-only shell is static", func() *probeFake {
			f := newProbeFake()
			f.serve(generic, 200, []byte(jsonldShell), "text/html")
			return f
		}(), generic, "static", "embedded data island carries the content",
			func(t *testing.T, r ProbeReport) {
				if r.JS.Embedded || r.Islands.JSONLDBlocks != 1 || !r.JS.NeedsBrowser {
					t.Errorf("islands = %+v js = %+v, want jsonld-only with a js score", r.Islands, r.JS)
				}
			}, []string{"jsonld_path"}},
		{"server-rendered default", pageAt(t, "clean", "article.html", generic, 200), generic, "static", "server-rendered HTML",
			func(t *testing.T, r ProbeReport) {
				if r.Recommendation.Command != "magpie scrape "+generic {
					t.Errorf("command = %q", r.Recommendation.Command)
				}
				if r.OG {
					t.Errorf("og = true on a page without og:* meta")
				}
			}, []string{"--schema"}},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			got, err := Probe(t.Context(), Deps{Fetcher: r.fake}, r.url)
			if err != nil {
				t.Fatalf("Probe: %v", err)
			}
			if got.Recommendation.Strategy != r.strategy || got.Recommendation.Reason != r.reason {
				t.Fatalf("recommendation = %+v\nwant %s / %q", got.Recommendation, r.strategy, r.reason)
			}
			if got.URL != r.url || got.FinalURL != r.url || got.StatusCode != r.fake.served[r.url].StatusCode {
				t.Errorf("url/final/status = %q/%q/%d", got.URL, got.FinalURL, got.StatusCode)
			}
			if got.Bytes != len(r.fake.served[r.url].HTML) || got.Ms < 0 {
				t.Errorf("bytes/ms = %d/%d", got.Bytes, got.Ms)
			}
			if got.SelectorCache != nil {
				t.Errorf("nil DB still produced a cache section: %+v", got.SelectorCache)
			}
			if got.Verticals == nil {
				t.Errorf("verticals = nil, want a non-nil slice (stable JSON)")
			}
			for _, want := range r.alternatives {
				if !hasAlternative(got.Recommendation, want) {
					t.Errorf("alternatives %v lack %q", got.Recommendation.Alternatives, want)
				}
			}
			if r.check != nil {
				r.check(t, got)
			}
		})
	}
	// Vacuity guard for the og signal.
	withOG := newProbeFake()
	withOG.serve(generic, 200, []byte(`<html><head><title>T</title><meta property="og:site_name" content="Site"><meta property="og:image" content="https://x/i.png"></head><body><p>`+strings.Repeat("honest prose ", 30)+`</p></body></html>`), "text/html")
	if got, err := Probe(t.Context(), Deps{Fetcher: withOG}, generic); err != nil || !got.OG {
		t.Errorf("og page: OG = %v (err %v), want true", got.OG, err)
	}
}
