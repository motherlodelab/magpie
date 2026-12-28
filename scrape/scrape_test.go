package scrape_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/crawl"
	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/scrape"
	"github.com/motherlodelab/magpie/selector"
	"github.com/motherlodelab/magpie/store"
)

type fakeExtractor struct {
	mu     sync.Mutex
	calls  int
	script map[string]any
	err    error
}

func (f *fakeExtractor) Name() string { return "fake" }

func (f *fakeExtractor) Extract(ctx context.Context, in extract.ExtractInput) (extract.ExtractResult, error) {
	if err := ctx.Err(); err != nil {
		return extract.ExtractResult{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.err != nil {
		return extract.ExtractResult{}, f.err
	}
	raw, merr := json.Marshal(f.script)
	if merr != nil {
		return extract.ExtractResult{}, merr
	}
	return extract.ExtractResult{Record: f.script, Raw: raw, Provider: "fake", Model: "fake", Attempts: 1}, nil
}

func (f *fakeExtractor) total() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

const scrapeHTML = `<html><head><title>Widget</title></head><body><h1>Widget</h1>` +
	`<p>Plenty of honest descriptive prose keeps the static renderer in charge without any browser escalation at all.</p>` +
	`<p>A second paragraph of harmless filler text pushes visible length safely past the two-hundred character threshold.</p>` +
	`</body></html>`

func scrapeOrigin(t *testing.T, body string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(body)) //nolint:errcheck // httptest local; short write unactionable
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func openScrapeDB(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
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

func testSchema(t *testing.T) *extract.Schema {
	t.Helper()
	sch, err := extract.ParseSchema([]byte(`{"type":"object","properties":{"title":{"type":"string"}},"required":["title"]}`))
	if err != nil {
		t.Fatalf("ParseSchema: %v", err)
	}
	return sch
}

func fakeDeps(db *store.DB, fx *fakeExtractor, key string) scrape.Deps {
	return scrape.Deps{
		DB: db,
		ExtractorFor: func(_, _, _ string, _ *extract.Schema, _ string) (extract.Extractor, error) {
			return fx, nil
		},
		APIKeyFor: func(string) string { return key },
	}
}

func TestRun_MarkdownOnly(t *testing.T) {
	fx := &fakeExtractor{script: map[string]any{"title": "Widget"}}
	db := openScrapeDB(t)
	res, err := scrape.Run(context.Background(), fakeDeps(db, fx, ""), scrapeOrigin(t, scrapeHTML), scrape.Options{Render: "static"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Markdown == "" {
		t.Error("markdown-only Run returned empty markdown")
	}
	if res.Record != nil {
		t.Errorf("markdown-only Run record = %v, want nil", res.Record)
	}
	if got := fx.total(); got != 0 {
		t.Errorf("markdown-only Run made %d extractor calls, want 0", got)
	}
}

func TestRun_Schema(t *testing.T) {
	fx := &fakeExtractor{script: map[string]any{"title": "Widget"}}
	db := openScrapeDB(t)
	res, err := scrape.Run(context.Background(), fakeDeps(db, fx, "test-key"), scrapeOrigin(t, scrapeHTML), scrape.Options{
		Schema: testSchema(t), Render: "static", Provider: "fake", UseCache: true,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Record["title"] != "Widget" {
		t.Errorf("record = %v, want title Widget", res.Record)
	}
	if got := fx.total(); got != 1 {
		t.Errorf("schema Run made %d extractor calls, want 1", got)
	}
}

func TestRun_MissingKey(t *testing.T) {
	fx := &fakeExtractor{script: map[string]any{"title": "Widget"}}
	db := openScrapeDB(t)
	_, err := scrape.Run(context.Background(), fakeDeps(db, fx, ""), scrapeOrigin(t, scrapeHTML), scrape.Options{
		Schema: testSchema(t), Render: "static", Provider: "openai",
	})
	if !errors.Is(err, scrape.ErrMissingKey) {
		t.Errorf("err = %v, want ErrMissingKey", err)
	}
}

func TestRun_CostCeiling(t *testing.T) {
	fx := &fakeExtractor{script: map[string]any{"title": "Widget"}}
	db := openScrapeDB(t)
	_, err := scrape.Run(context.Background(), fakeDeps(db, fx, "test-key"), scrapeOrigin(t, scrapeHTML), scrape.Options{
		Schema: testSchema(t), Render: "static", Provider: "openai", MaxCost: 1e-9,
	})
	if !errors.Is(err, crawl.ErrCostCeiling) {
		t.Errorf("err = %v, want ErrCostCeiling", err)
	}
}

// TestRun_ExtractFailKeepsPage — QA S9: an extraction that fails after a
// clean fetch returns the page (no Record) with its error, so a surface
// can show what was already paid for in time.
func TestRun_ExtractFailKeepsPage(t *testing.T) {
	ok := &fakeExtractor{script: map[string]any{"title": "Widget"}}
	noExtractor := func(db *store.DB) scrape.Deps {
		d := fakeDeps(db, ok, "test-key")
		d.ExtractorFor = func(_, _, _ string, _ *extract.Schema, _ string) (extract.Extractor, error) {
			return nil, errors.New("extract: unknown provider")
		}
		return d
	}
	for _, c := range []struct {
		name string
		deps func(*store.DB) scrape.Deps
		o    scrape.Options
	}{
		{"missing key", func(db *store.DB) scrape.Deps { return fakeDeps(db, ok, "") }, scrape.Options{Provider: "openai"}},
		{"extractor", noExtractor, scrape.Options{Provider: "openai"}},
		{"cost ceiling", func(db *store.DB) scrape.Deps { return fakeDeps(db, ok, "test-key") }, scrape.Options{Provider: "openai", MaxCost: 1e-9}},
		{"401", func(db *store.DB) scrape.Deps {
			return fakeDeps(db, &fakeExtractor{err: errors.New("provider: 401 unauthorized")}, "test-key")
		}, scrape.Options{Provider: "openai"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.o.Schema, c.o.Render = testSchema(t), "static"
			res, err := scrape.Run(context.Background(), c.deps(openScrapeDB(t)), scrapeOrigin(t, scrapeHTML), c.o)
			if err == nil {
				t.Fatal("err = nil, want the extraction failure")
			}
			if res.RunID == "" || res.Title != "Widget" || strings.TrimSpace(res.Markdown) == "" || res.Record != nil {
				t.Errorf("res = run %q title %q md %d chars record %v; want the page kept, no record (err %v)",
					res.RunID, res.Title, len(res.Markdown), res.Record, err)
			}
		})
	}
}

// blockingPage answers nothing until its client gives up; hit closes once
// the request arrived, so a test can cancel exactly mid-fetch.
func blockingPage(t *testing.T) (srv *httptest.Server, hit <-chan struct{}) {
	t.Helper()
	h := make(chan struct{})
	var once sync.Once
	srv = httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(h) })
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second): // ceiling: a cancel that never arrives fails the test, not the suite
		}
	}))
	t.Cleanup(srv.Close)
	return srv, h
}

// TestRun_CancelledIsInterrupted — QA S6: a scrape cancelled mid-fetch is
// "interrupted" with no page error, crawl's rule — not a failure.
func TestRun_CancelledIsInterrupted(t *testing.T) {
	db := openScrapeDB(t)
	srv, hit := blockingPage(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { <-hit; cancel() }()
	res, err := scrape.Run(ctx, fakeDeps(db, &fakeExtractor{}, ""), srv.URL+"/", scrape.Options{Render: "static"})
	if err == nil {
		t.Fatal("err = nil, want the cancel")
	}
	row, gerr := db.GetRun(res.RunID)
	if gerr != nil {
		t.Fatalf("GetRun(%q): %v", res.RunID, gerr)
	}
	if row.Status != "interrupted" || row.PagesErr != 0 {
		t.Errorf("row = %s ok %d err %d, want interrupted 0/0", row.Status, row.PagesOK, row.PagesErr)
	}
}

func TestRun_CacheHitZeroCalls(t *testing.T) {
	fx := &fakeExtractor{script: map[string]any{"title": "Widget"}}
	db := openScrapeDB(t)
	sch := testSchema(t)
	origin := scrapeOrigin(t, scrapeHTML)
	u, uerr := url.Parse(origin)
	if uerr != nil {
		t.Fatalf("parse origin: %v", uerr)
	}
	domain := strings.ToLower(u.Host)
	doc, merr := json.Marshal(selector.SelectorDoc{
		SchemaHash: selector.SchemaHash(sch), Domain: domain,
		Fields: map[string]selector.FieldSelector{"title": {Type: "css", Expr: "title"}},
	})
	if merr != nil {
		t.Fatalf("marshal doc: %v", merr)
	}
	if err := db.PutSelectors(domain, selector.SchemaHash(sch), string(doc), 3); err != nil {
		t.Fatalf("PutSelectors: %v", err)
	}
	res, err := scrape.Run(context.Background(), fakeDeps(db, fx, "test-key"), origin, scrape.Options{
		Schema: sch, Render: "static", Provider: "fake", UseCache: true,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.FromCache {
		t.Error("seeded cache Run FromCache = false, want true")
	}
	if got := fx.total(); got != 0 {
		t.Errorf("cache-hit Run made %d extractor calls, want 0", got)
	}
	// UseCache: false bypasses the seeded doc.
	fx2 := &fakeExtractor{script: map[string]any{"title": "Widget"}}
	if _, err := scrape.Run(context.Background(), fakeDeps(db, fx2, "test-key"), origin, scrape.Options{
		Schema: sch, Render: "static", Provider: "fake", UseCache: false,
	}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := fx2.total(); got != 1 {
		t.Errorf("no-cache Run made %d extractor calls, want 1", got)
	}
}

func TestRun_PageFormatLLM(t *testing.T) {
	fx := &fakeExtractor{script: map[string]any{"title": "Widget"}}
	db := openScrapeDB(t)
	res, err := scrape.Run(context.Background(), fakeDeps(db, fx, ""), scrapeOrigin(t, scrapeHTML), scrape.Options{Render: "static", PageFormat: "llm"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !strings.Contains(res.Rendered, "## Links") && !strings.Contains(res.Rendered, "# Widget") {
		t.Errorf("llm Rendered missing envelope:\n%s", res.Rendered)
	}
	if res.Markdown == "" {
		t.Error("Markdown empty despite page format")
	}
}

func TestRun_PageFormatJSON(t *testing.T) {
	fx := &fakeExtractor{script: map[string]any{"title": "Widget"}}
	db := openScrapeDB(t)
	res, err := scrape.Run(context.Background(), fakeDeps(db, fx, ""), scrapeOrigin(t, scrapeHTML), scrape.Options{Render: "static", PageFormat: "json"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(res.Rendered), &doc); err != nil {
		t.Fatalf("rendered json invalid: %v", err)
	}
	for _, k := range []string{"url", "final_url", "title", "markdown", "structured_data", "content", "metadata", "links", "word_count"} {
		if _, ok := doc[k]; !ok {
			t.Errorf("rendered json missing key %q", k)
		}
	}
}

// TestRun_KeepsCleanedPage pins Result.Cleaned: every non-raw format
// renders byte-identical from it, a raw run keeps it too, and it never
// reaches the CLI/MCP JSON.
func TestRun_KeepsCleanedPage(t *testing.T) {
	fx := &fakeExtractor{script: map[string]any{"title": "Widget"}}
	db := openScrapeDB(t)
	origin := scrapeOrigin(t, scrapeHTML)
	for _, f := range []string{"markdown", "llm", "text", "json", "html", "tables"} {
		res, err := scrape.Run(context.Background(), fakeDeps(db, fx, ""), origin, scrape.Options{Render: "static", PageFormat: f})
		if err != nil {
			t.Fatalf("Run %s: %v", f, err)
		}
		got, err := clean.Render(res.Cleaned, f)
		if err != nil {
			t.Fatalf("Render %s: %v", f, err)
		}
		if got != res.Rendered {
			t.Errorf("%s: clean.Render(res.Cleaned) != res.Rendered", f)
		}
	}
	res, err := scrape.Run(context.Background(), fakeDeps(db, fx, ""), origin, scrape.Options{Render: "static", PageFormat: "raw"})
	if err != nil {
		t.Fatalf("Run raw: %v", err)
	}
	if res.Cleaned.Markdown == "" || res.Cleaned.Markdown != res.Markdown {
		t.Errorf("raw run: Cleaned.Markdown = %.40q, want res.Markdown (non-empty)", res.Cleaned.Markdown)
	}
	if res.Cleaned.HTML == "" {
		t.Error("raw run: Cleaned.HTML empty")
	}
	b, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "Cleaned") {
		t.Errorf("Result JSON carries Cleaned: %.80s", b)
	}
}

func TestRun_PageFormatBogus(t *testing.T) {
	fx := &fakeExtractor{script: map[string]any{"title": "Widget"}}
	db := openScrapeDB(t)
	if _, err := scrape.Run(context.Background(), fakeDeps(db, fx, ""), scrapeOrigin(t, scrapeHTML), scrape.Options{Render: "static", PageFormat: "bogus"}); err == nil {
		t.Error("bogus page format: want error")
	}
}

func TestRun_ScopePassthrough(t *testing.T) {
	fx := &fakeExtractor{script: map[string]any{"title": "Widget"}}
	db := openScrapeDB(t)
	shell := `<html><head><title>Shell</title></head><body><nav>nav-text-here</nav><article><h1>Scoped Headline</h1><p>Enough honest prose in the scoped article branch to survive trafilatura extraction cleanly.</p></article></body></html>`
	res, err := scrape.Run(context.Background(), fakeDeps(db, fx, ""), scrapeOrigin(t, shell), scrape.Options{
		Render: "static", Scope: clean.Scope{Include: []string{"article"}},
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !strings.Contains(res.Markdown, "Scoped Headline") {
		t.Errorf("scoped markdown lost article:\n%s", res.Markdown)
	}
	if strings.Contains(res.Markdown, "nav-text-here") {
		t.Errorf("scoped markdown kept nav:\n%s", res.Markdown)
	}
}

func TestRun_ProfileCookiesPassthrough(t *testing.T) {
	var ua, ck string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ua, ck = r.Header.Get("User-Agent"), r.Header.Get("Cookie")
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(scrapeHTML)) //nolint:errcheck // httptest local; short write unactionable
	}))
	t.Cleanup(srv.Close)
	fx := &fakeExtractor{script: map[string]any{"title": "Widget"}}
	db := openScrapeDB(t)
	if _, err := scrape.Run(context.Background(), fakeDeps(db, fx, ""), srv.URL, scrape.Options{Render: "static", Profile: "chrome", Cookies: "a=b"}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !strings.Contains(ua, "Chrome/126") {
		t.Errorf("server saw UA %q, want chrome", ua)
	}
	if ck != "a=b" {
		t.Errorf("server saw Cookie %q, want a=b", ck)
	}
}

func qualityOrigin(t *testing.T, status int, file string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "testdata", "quality", file+".html"))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(status)
		_, _ = w.Write(raw) //nolint:errcheck // httptest local; short write unactionable
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestRun_QualityPassthrough(t *testing.T) {
	fx := &fakeExtractor{script: map[string]any{"title": "Widget"}}
	db := openScrapeDB(t)
	_, err := scrape.Run(context.Background(), fakeDeps(db, fx, "k"), qualityOrigin(t, 403, "challenge-akamai"), scrape.Options{Render: "static"})
	if !errors.Is(err, clean.ErrQuality) {
		t.Fatalf("err = %v, want ErrQuality", err)
	}
	if strings.Contains(err.Error(), "fetch: HTTP") {
		t.Errorf("err %q still carries old non-2xx text", err)
	}
	if !strings.Contains(err.Error(), "access-denied") {
		t.Errorf("err %q lacks issue", err)
	}
}

func TestRun_QualityNoCacheWrite(t *testing.T) {
	fx := &fakeExtractor{script: map[string]any{"title": "Widget"}}
	db := openScrapeDB(t)
	sch := testSchema(t)
	origin := qualityOrigin(t, 403, "challenge-akamai")
	_, err := scrape.Run(context.Background(), fakeDeps(db, fx, "k"), origin, scrape.Options{
		Schema: sch, Render: "static", Provider: "fake", UseCache: true,
	})
	if !errors.Is(err, clean.ErrQuality) {
		t.Fatalf("err = %v, want ErrQuality", err)
	}
	if got := fx.total(); got != 0 {
		t.Errorf("quality failure made %d extractor calls, want 0", got)
	}
	// No selector-cache row for the blocked host.
	u, uerr := url.Parse(origin)
	if uerr != nil {
		t.Fatal(uerr)
	}
	if _, ok, gerr := db.GetSelectors(strings.ToLower(u.Host), selector.SchemaHash(sch)); gerr != nil || ok {
		t.Errorf("GetSelectors = (%v, %v), want not-found", ok, gerr)
	}
}

// TestScrape_LogFetchCounters (Phase D): one markdown-only scrape lands
// exactly one fetch row of the served body's length on the run record.
func TestScrape_LogFetchCounters(t *testing.T) {
	fx := &fakeExtractor{script: map[string]any{"title": "Widget"}}
	db := openScrapeDB(t)
	res, err := scrape.Run(context.Background(), fakeDeps(db, fx, ""), scrapeOrigin(t, scrapeHTML), scrape.Options{Render: "static"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	info, err := db.GetRun(res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if info.FetchPages != 1 {
		t.Errorf("fetch_pages = %d, want 1", info.FetchPages)
	}
	if info.FetchBytes != int64(len(scrapeHTML)) {
		t.Errorf("fetch_bytes = %d, want %d (deterministic fixture)", info.FetchBytes, len(scrapeHTML))
	}
	if info.FetchMs < 0 {
		t.Errorf("fetch_ms = %d, want ≥0", info.FetchMs)
	}
}

// --- Phase G: raw/screenshot formats + typed challenge surfacing. ---

// fakeGatedFetcher serves canned bodies (or errors) per URL — unlike the
// httptest origins this fakes the FETCH seam so ChallengeError and the
// Proxy field can be injected verbatim.
type fakeGatedFetcher struct {
	bodies map[string][]byte
	errs   map[string]error
	proxy  string
}

func (f *fakeGatedFetcher) Fetch(_ context.Context, req fetch.FetchRequest) (*fetch.FetchResponse, error) {
	if err, ok := f.errs[req.URL]; ok {
		return nil, err
	}
	b, ok := f.bodies[req.URL]
	if !ok {
		return nil, fmt.Errorf("fetch: no body for %s", req.URL)
	}
	return &fetch.FetchResponse{
		URL: req.URL, FinalURL: req.URL, StatusCode: 200,
		HTML: b, Headers: http.Header{}, Proxy: f.proxy,
	}, nil
}
func (f *fakeGatedFetcher) CanHandle(fetch.FetchRequest) bool { return true }
func (f *fakeGatedFetcher) Close() error                      { return nil }

// TestScrape_Raw: page-format raw returns the decoded body byte-equal —
// not a markdown rendering of it.
func TestScrape_Raw(t *testing.T) {
	raw := "<html><body><p>**not markdown**</p><p>second paragraph of filler for the quality gate to score as prose.</p><p>a third paragraph of honest descriptive words keeps this page rich enough to classify clean.</p></body></html>"
	url := "https://raw.example/page"
	db := openScrapeDB(t)
	d := fakeDeps(db, &fakeExtractor{}, "")
	d.Fetcher = &fakeGatedFetcher{bodies: map[string][]byte{url: []byte(raw)}}
	res, err := scrape.Run(t.Context(), d, url, scrape.Options{PageFormat: "raw", Render: "static"})
	if err != nil {
		t.Fatalf("Run raw: %v", err)
	}
	if res.Rendered != raw {
		t.Errorf("raw content not byte-equal:\n got %q\nwant %q", res.Rendered, raw)
	}
}

// TestScrape_ChallengeRawTyped: a typed challenge never leaks bytes —
// render=static surfaces the ChallengeError with the vendor named.
func TestScrape_ChallengeRawTyped(t *testing.T) {
	url := "https://blocked.example/page"
	db := openScrapeDB(t)
	d := fakeDeps(db, &fakeExtractor{}, "")
	d.Fetcher = &fakeGatedFetcher{errs: map[string]error{url: &fetch.ChallengeError{Vendor: "cloudflare", StatusCode: 403, URL: url}}}
	_, err := scrape.Run(t.Context(), d, url, scrape.Options{PageFormat: "raw", Render: "static"})
	var ce *fetch.ChallengeError
	if !errors.As(err, &ce) {
		t.Fatalf("err = %v, want *fetch.ChallengeError", err)
	}
	if ce.Vendor != "cloudflare" || !strings.Contains(err.Error(), "cloudflare") {
		t.Errorf("err = %v, want vendor named", err)
	}
}

// TestRun_ErrorCarriesRunID: a failure after BeginRun returns the run id
// (the deferred finish wrote an "error" row the caller can annotate);
// pre-validation failures return no id and leave no row.
func TestRun_ErrorCarriesRunID(t *testing.T) {
	url := "https://blocked.example/page"
	db := openScrapeDB(t)
	d := fakeDeps(db, &fakeExtractor{}, "")
	d.Fetcher = &fakeGatedFetcher{errs: map[string]error{url: &fetch.ChallengeError{Vendor: "cloudflare", StatusCode: 403, URL: url}}}
	res, err := scrape.Run(t.Context(), d, url, scrape.Options{Render: "static"})
	if err == nil || res.RunID == "" {
		t.Fatalf("Run = (%q, %v), want a run id with the error", res.RunID, err)
	}
	runs, lerr := db.ListRuns(0)
	if lerr != nil {
		t.Fatal(lerr)
	}
	if len(runs) != 1 || runs[0].RunID != res.RunID || runs[0].Status != "error" {
		t.Fatalf("runs = %+v, want one error row %s", runs, res.RunID)
	}

	// Pre-validation: nil DB and bad options error before BeginRun.
	if res, err := scrape.Run(t.Context(), scrape.Deps{}, url, scrape.Options{}); err == nil || res.RunID != "" {
		t.Errorf("nil DB = (%q, %v), want error without id", res.RunID, err)
	}
	if res, err := scrape.Run(t.Context(), d, url, scrape.Options{Render: "bogus"}); err == nil || res.RunID != "" {
		t.Errorf("bad options = (%q, %v), want error without id", res.RunID, err)
	}
	if runs, lerr = db.ListRuns(0); lerr != nil || len(runs) != 1 {
		t.Errorf("rows = %d (%v), want 1 (pre-validation must not begin a run)", len(runs), lerr)
	}
}

// TestScrape_ChallengeAutoEscalation: render=auto gets one rod attempt;
// when the browser can't launch in the sandbox the TYPED error stays
// primary (launch noise must never mask the vendor).
func TestScrape_ChallengeAutoEscalation(t *testing.T) {
	url := "https://blocked.example/auto"
	db := openScrapeDB(t)
	d := fakeDeps(db, &fakeExtractor{}, "")
	d.Fetcher = &fakeGatedFetcher{errs: map[string]error{url: &fetch.ChallengeError{Vendor: "datadome", StatusCode: 200, URL: url}}}
	_, err := scrape.Run(t.Context(), d, url, scrape.Options{Render: "auto"})
	var ce *fetch.ChallengeError
	if !errors.As(err, &ce) {
		t.Fatalf("err = %v, want *fetch.ChallengeError", err)
	}
	if !strings.Contains(err.Error(), "datadome") {
		t.Errorf("err = %v, want vendor as primary message", err)
	}
}

// TestScrape_ChallengeProxySurfaced: the run row records the redacted
// proxy that served the page (run_history.proxy contract).
func TestScrape_ChallengeProxySurfaced(t *testing.T) {
	url := "https://proxied.example/page"
	db := openScrapeDB(t)
	d := fakeDeps(db, &fakeExtractor{}, "")
	d.Fetcher = &fakeGatedFetcher{bodies: map[string][]byte{url: []byte(scrapeHTML)}, proxy: "10.0.0.9:3128"}
	res, err := scrape.Run(t.Context(), d, url, scrape.Options{Render: "static"})
	if err != nil {
		t.Fatal(err)
	}
	info, err := db.GetRun(res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if info.Proxy != "10.0.0.9:3128" {
		t.Errorf("run_history.proxy = %q, want 10.0.0.9:3128", info.Proxy)
	}
}

// TestScrape_ScreenshotValidation: screenshot+static is a pre-I/O
// OptionsError (exit 2); the PNG bytes themselves are browser-tier.
func TestScrape_ScreenshotValidation(t *testing.T) {
	err := scrape.ValidateOptions(scrape.Options{PageFormat: "screenshot", Render: "static"})
	var oe *scrape.OptionsError
	if !errors.As(err, &oe) {
		t.Fatalf("err = %v, want *OptionsError", err)
	}
	for _, want := range []string{"screenshot", "static"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want it to name %q", err, want)
		}
	}
	// auto (default) and browser renders are accepted.
	if err := scrape.ValidateOptions(scrape.Options{PageFormat: "screenshot"}); err != nil {
		t.Errorf("screenshot+auto: %v", err)
	}
	// Run with the conflict fails before any I/O (nil DB must NOT win —
	// validation precedes it for format/render combos via Run order).
	_, err = scrape.Run(t.Context(), scrape.Deps{DB: openScrapeDB(t)}, "https://example.com", scrape.Options{PageFormat: "screenshot", Render: "static"})
	if !errors.As(err, &oe) {
		t.Errorf("Run err = %v, want OptionsError", err)
	}
}

// TestRun_HeadersDeliveredStatic — M0a E2E: run headers ride the static
// fetch all the way to the origin, winning over the profile bundle
// (inline echo — scrape_test can't see fetch_test's helpers).
func TestRun_HeadersDeliveredStatic(t *testing.T) {
	var got http.Header
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(scrapeHTML)) //nolint:errcheck // httptest local
	}))
	t.Cleanup(origin.Close)

	db := openScrapeDB(t)
	_, err := scrape.Run(context.Background(), fakeDeps(db, nil, ""), origin.URL, scrape.Options{
		Render:  "static",
		Profile: "chrome",
		Headers: []string{"Authorization: Bearer tok", "Accept-Language: de-DE"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Get("Authorization") != "Bearer tok" {
		t.Errorf("Authorization = %q, want Bearer tok", got.Get("Authorization"))
	}
	if got.Get("Accept-Language") != "de-DE" {
		t.Errorf("Accept-Language = %q, want the run header to beat the profile bundle", got.Get("Accept-Language"))
	}
}

// TestRun_ProxyThreadsToStatic — Batch B: Options.Proxy reaches the
// static fetch E2E. A dead loopback proxy makes every fetch fail (the
// option rode the request); the identical run without it succeeds.
// fakeSOCKS5 is fetch-test-internal, and duplicating it is the exact
// fork this suite forbids — the dead-port pin proves the threading both
// ways without a second proxy fake.
func TestRun_ProxyThreadsToStatic(t *testing.T) {
	origin := scrapeOrigin(t, scrapeHTML)
	db := openScrapeDB(t)

	if _, err := scrape.Run(context.Background(), fakeDeps(db, nil, ""), origin, scrape.Options{
		Render: "static", Proxy: "http://127.0.0.1:1",
	}); err == nil {
		t.Error("scrape through a dead per-run proxy must fail (option never reached the fetch layer?)")
	}
	res, err := scrape.Run(context.Background(), fakeDeps(db, nil, ""), origin, scrape.Options{Render: "static"})
	if err != nil {
		t.Fatalf("same run without Proxy: %v", err)
	}
	if res.Title != "Widget" {
		t.Errorf("title = %q, want the origin page", res.Title)
	}
}

// TestValidateOptions_Proxy — Batch B: bad per-run proxies surface
// pre-I/O as OptionsError (ErrProxyConfig wording family); valid forms
// pass.
func TestValidateOptions_Proxy(t *testing.T) {
	for _, bad := range []string{"ftp://p.example:3128", "host:port", "http://"} {
		err := scrape.ValidateOptions(scrape.Options{Proxy: bad})
		var oe *scrape.OptionsError
		if !errors.As(err, &oe) {
			t.Errorf("Proxy %q: err = %v, want *OptionsError", bad, err)
		}
	}
	for _, good := range []string{"http://proxy.example:3128", "socks5://127.0.0.1:9050", "socks5h://gate.example:1080", "127.0.0.1:3128:user:pass"} {
		if err := scrape.ValidateOptions(scrape.Options{Proxy: good}); err != nil {
			t.Errorf("Proxy %q: %v", good, err)
		}
	}
}

// TestRun_JoinsRun: Options.RunID joins the caller's run — no new History
// row, no finish (the owner's), and the fetch telemetry lands on that row.
func TestRun_JoinsRun(t *testing.T) {
	db := openScrapeDB(t)
	if err := db.BeginRun("owner", "research"); err != nil {
		t.Fatal(err)
	}
	res, err := scrape.Run(context.Background(), scrape.Deps{DB: db, Fetcher: &watchFetcher{body: scrapeHTML}},
		"https://joined.example.com/p", scrape.Options{RunID: "owner"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.RunID != "owner" {
		t.Errorf("RunID = %q, want the joined owner", res.RunID)
	}
	if runs, err := db.ListRuns(0); err != nil || len(runs) != 1 {
		t.Fatalf("ListRuns = %d rows (%v), want only the owner's", len(runs), err)
	}
	info, err := db.GetRun("owner")
	if err != nil {
		t.Fatal(err)
	}
	if info.FetchPages != 1 || info.Status != "running" {
		t.Errorf("owner row = fetch_pages %d, status %q; want 1 and still running", info.FetchPages, info.Status)
	}
}

func TestResult_CleanedCarriesHiddenStripped(t *testing.T) {
	db := openScrapeDB(t)
	hiddenPage := `<html><head><title>Widget</title></head><body><h1>Widget</h1>` +
		`<p>Plenty of honest descriptive prose keeps the static renderer in charge without any browser escalation at all.</p>` +
		`<p>A second paragraph of harmless filler text pushes visible length safely past the two-hundred character threshold.</p>` +
		`<div style="display:none">hidden1</div>` +
		`<span hidden>hidden2</span>` +
		`<!-- comment 1 -->` +
		`<!-- comment 2 -->` +
		`</body></html>`

	res, err := scrape.Run(context.Background(), scrape.Deps{DB: db}, scrapeOrigin(t, hiddenPage), scrape.Options{Render: "static"})
	if err != nil {
		t.Fatalf("Run(hidden): %v", err)
	}
	if res.Cleaned.HiddenStripped != 4 {
		t.Errorf("res.Cleaned.HiddenStripped = %d, want 4", res.Cleaned.HiddenStripped)
	}

	cleanRes, err := scrape.Run(context.Background(), scrape.Deps{DB: db}, scrapeOrigin(t, scrapeHTML), scrape.Options{Render: "static"})
	if err != nil {
		t.Fatalf("Run(clean): %v", err)
	}
	if cleanRes.Cleaned.HiddenStripped != 0 {
		t.Errorf("cleanRes.Cleaned.HiddenStripped = %d, want 0", cleanRes.Cleaned.HiddenStripped)
	}
}

func TestRun_RichDocsZeroLLM(t *testing.T) {
	var docxBuf bytes.Buffer
	zw := zip.NewWriter(&docxBuf)
	w, err := zw.Create("word/document.xml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(`<?xml version="1.0"?><w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body><w:p><w:pPr><w:pStyle w:val="Heading1"/></w:pPr><w:r><w:t>Spec</w:t></w:r></w:p><w:tbl><w:tr><w:tc><w:p><w:r><w:t>K</w:t></w:r></w:p></w:tc><w:tc><w:p><w:r><w:t>V</w:t></w:r></w:p></w:tc></w:tr><w:tr><w:tc><w:p><w:r><w:t>a</w:t></w:r></w:p></w:tc><w:tc><w:p><w:r><w:t>1</w:t></w:r></w:p></w:tc></w:tr></w:tbl></w:body></w:document>`)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/doc.docx":
			w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.wordprocessingml.document")
			_, _ = w.Write(docxBuf.Bytes()) //nolint:errcheck // httptest local fixture
		case "/data.csv":
			w.Header().Set("Content-Type", "text/csv")
			_, _ = w.Write([]byte("Col1,Col2\nx,42\n")) //nolint:errcheck // httptest local fixture
		}
	}))
	t.Cleanup(srv.Close)

	db := openScrapeDB(t)
	buildCalls := 0
	deps := scrape.Deps{
		DB: db,
		ExtractorFor: func(_, _, _ string, _ *extract.Schema, _ string) (extract.Extractor, error) {
			buildCalls++
			return nil, errors.New("unexpected extractor construction")
		},
	}

	resDocx, err := scrape.Run(context.Background(), deps, srv.URL+"/doc.docx", scrape.Options{Render: "auto", PageFormat: "tables"})
	if err != nil {
		t.Fatalf("Run(docx): %v", err)
	}
	if resDocx.Cleaned.DocKind != "docx" || len(resDocx.Cleaned.Tables) != 1 || !strings.Contains(resDocx.Rendered, `"K"`) {
		t.Errorf("docx result = kind=%q tables=%d rendered=%q", resDocx.Cleaned.DocKind, len(resDocx.Cleaned.Tables), resDocx.Rendered)
	}

	resCSV, err := scrape.Run(context.Background(), deps, srv.URL+"/data.csv", scrape.Options{Render: "auto", PageFormat: "tables"})
	if err != nil {
		t.Fatalf("Run(csv): %v", err)
	}
	if resCSV.Cleaned.DocKind != "csv" || len(resCSV.Cleaned.Tables) != 1 || !strings.Contains(resCSV.Rendered, `"Col1"`) {
		t.Errorf("csv result = kind=%q tables=%d rendered=%q", resCSV.Cleaned.DocKind, len(resCSV.Cleaned.Tables), resCSV.Rendered)
	}
	if buildCalls != 0 {
		t.Errorf("ExtractorFor called %d times, want 0", buildCalls)
	}
}
