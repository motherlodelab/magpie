package crawl

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/selector"
	"github.com/motherlodelab/magpie/vertical"
)

// articlePage carries an Article JSON-LD block the `article` vertical reads.
func articlePage(headline string) string {
	return `<html><head><title>a</title><script type="application/ld+json">{"@context":"https://schema.org","@type":"Article","headline":"` + headline + `","author":{"@type":"Person","name":"Ada"}}</script></head><body><p>` + strings.Repeat("honest descriptive prose ", 20) + `</p></body></html>`
}

func articleOrigin(t *testing.T, headline string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(articlePage(headline))) //nolint:errcheck // httptest local
	}))
	t.Cleanup(srv.Close)
	return srv
}

func anySchema(t *testing.T) *extract.Schema {
	t.Helper()
	sch, err := extract.ParseSchema([]byte(`{"type":"object","properties":{"headline":{"type":"string"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	return sch
}

// TestCrawlRun_VerticalExplicit — US-1: --vertical <name> extracts through
// the typed extractor with 0 LLM calls; a mismatching URL fails the page
// with ErrURLMismatch (never an LLM fallback).
func TestCrawlRun_VerticalExplicit(t *testing.T) {
	srv := articleOrigin(t, "Hello from the vertical")
	fx := &fakeExtractor{script: map[string]map[string]any{"default": {"headline": "LLM"}}}
	out := filepath.Join(t.TempDir(), "r.jsonl")
	res, err := Run(context.Background(), Options{
		SeedURL: srv.URL + "/", Schema: anySchema(t), Vertical: "article",
		MaxPages: 1, MaxDepth: 0, FetchWorkers: 1, Rate: 1000, SameHost: true, IgnoreRobots: true,
		Format: "jsonl", Out: out, DB: openCrawlDB(t), Extractor: fx,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if fx.total() != 0 {
		t.Errorf("LLM called %d× under a vertical run", fx.total())
	}
	rows := jsonlRows(t, out)
	if res.Records != 1 || len(rows) != 1 {
		t.Fatalf("records = %d, want 1", res.Records)
	}
	ex, _ := rows[0]["extracted"].(map[string]any)
	if ex["headline"] != "Hello from the vertical" || ex["url"] != srv.URL+"/" {
		t.Errorf("record = %v, want the vertical's headline + url", ex)
	}

	// Mismatch: an explicit vertical that does not match the seed fails the
	// run pre-I/O with the typed error (exit 2), never an LLM fallback.
	fx2 := &fakeExtractor{script: map[string]map[string]any{"default": {"x": 1}}}
	_, err = Run(context.Background(), Options{
		SeedURL: srv.URL + "/", Schema: anySchema(t), Vertical: "amazon_product",
		MaxPages: 1, MaxDepth: 0, FetchWorkers: 1, Rate: 1000, SameHost: true, IgnoreRobots: true,
		Format: "jsonl", Out: filepath.Join(t.TempDir(), "r2.jsonl"), DB: openCrawlDB(t), Extractor: fx2,
	})
	if !errors.Is(err, vertical.ErrURLMismatch) {
		t.Errorf("mismatch run err = %v, want ErrURLMismatch pre-I/O", err)
	}
	if fx2.total() != 0 {
		t.Errorf("a mismatched vertical fell back to the LLM (%d calls)", fx2.total())
	}
	_, err = Run(context.Background(), Options{SeedURL: srv.URL, Schema: anySchema(t), Vertical: "nope", DB: openCrawlDB(t), Extractor: fx2})
	if err == nil || !strings.Contains(err.Error(), "unknown") {
		t.Errorf("unknown vertical err = %v, want the lookup error pre-I/O", err)
	}
}

// TestCrawlRun_VerticalAutoNoMatch — vacuity guard: "auto" over a page no
// opt-in vertical claims is a plain crawl — the LLM path, unchanged.
func TestCrawlRun_VerticalAutoNoMatch(t *testing.T) {
	srv := articleOrigin(t, "Plain")
	fx := &fakeExtractor{script: map[string]map[string]any{"default": {"headline": "LLM"}}}
	res, err := Run(context.Background(), Options{
		SeedURL: srv.URL + "/", Schema: anySchema(t), Vertical: "auto",
		MaxPages: 1, MaxDepth: 0, FetchWorkers: 1, Rate: 1000, SameHost: true, IgnoreRobots: true,
		Format: "jsonl", Out: filepath.Join(t.TempDir(), "r.jsonl"), DB: openCrawlDB(t), Extractor: fx,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if fx.count("synth") != 1 || res.Records != 1 {
		t.Errorf("auto with no match: synth=%d records=%d, want the plain crawl (1/1)", fx.count("synth"), res.Records)
	}
}

// TestCrawlRun_ActionsForceBrowser — US-1: any action routes every page
// through the browser seam (called once per page, with the parsed
// actions); render=static + actions is refused before any fetch.
func TestCrawlRun_ActionsForceBrowser(t *testing.T) {
	srv := articleOrigin(t, "Hi")
	var calls atomic.Int32
	old := browserFetch
	browserFetch = func(ctx context.Context, cdp, proxy string, req fetch.FetchRequest, acts []fetch.Action) (*fetch.FetchResponse, error) {
		calls.Add(1)
		if len(acts) != 1 || acts[0].Verb != "click" {
			t.Errorf("browser got actions %v, want one click", acts)
		}
		return &fetch.FetchResponse{URL: req.URL, FinalURL: req.URL, StatusCode: 200, HTML: []byte(articlePage("rendered"))}, nil
	}
	t.Cleanup(func() { browserFetch = old })

	fx := &fakeExtractor{script: map[string]map[string]any{"default": {"headline": "LLM"}}}
	res, err := Run(context.Background(), Options{
		SeedURL: srv.URL + "/", Schema: anySchema(t), Actions: []string{"click #more"},
		MaxPages: 1, MaxDepth: 0, FetchWorkers: 1, Rate: 1000, SameHost: true, IgnoreRobots: true,
		Format: "jsonl", Out: filepath.Join(t.TempDir(), "r.jsonl"), DB: openCrawlDB(t), Extractor: fx,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if calls.Load() != 1 || res.Records != 1 {
		t.Errorf("browser seam called %d×, records %d; want 1/1", calls.Load(), res.Records)
	}
	calls.Store(0)
	_, err = Run(context.Background(), Options{
		SeedURL: srv.URL + "/", Schema: anySchema(t), Actions: []string{"click #more"}, Render: "static",
		MaxPages: 1, MaxDepth: 0, FetchWorkers: 1, Rate: 1000, SameHost: true, IgnoreRobots: true,
		Format: "jsonl", Out: filepath.Join(t.TempDir(), "r.jsonl"), DB: openCrawlDB(t), Extractor: fx,
	})
	if err == nil || !strings.Contains(err.Error(), "actions require browser rendering") {
		t.Errorf("static + actions err = %v, want the pre-I/O rejection", err)
	}
	if calls.Load() != 0 {
		t.Errorf("browser called %d× on a rejected run", calls.Load())
	}
	_, err = Run(context.Background(), Options{SeedURL: srv.URL, Schema: anySchema(t), Actions: []string{"frobnicate #x"}, DB: openCrawlDB(t), Extractor: fx})
	if err == nil || !strings.Contains(err.Error(), "unknown verb") {
		t.Errorf("bad action line err = %v, want the parse error pre-I/O", err)
	}
	_, err = Run(context.Background(), Options{SeedURL: srv.URL, Schema: anySchema(t), Render: "sideways", DB: openCrawlDB(t), Extractor: fx})
	if err == nil || !strings.Contains(err.Error(), "render") {
		t.Errorf("bad render err = %v, want the mode rejection pre-I/O", err)
	}
}

// TestCrawlRun_RenderStaticNoEscalation — render=static keeps a thin page
// on the static path (today's escalation never fires).
func TestCrawlRun_RenderStaticNoEscalation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<html><body><h1>Example Domain</h1><p>Short.</p></body></html>`)) //nolint:errcheck // httptest local
	}))
	t.Cleanup(srv.Close)
	var calls atomic.Int32
	old := browserFetch
	browserFetch = func(ctx context.Context, cdp, proxy string, req fetch.FetchRequest, acts []fetch.Action) (*fetch.FetchResponse, error) {
		calls.Add(1)
		return nil, errors.New("unreachable")
	}
	t.Cleanup(func() { browserFetch = old })
	fx := &fakeExtractor{script: map[string]map[string]any{"default": {"headline": "x"}}}
	if _, err := Run(context.Background(), Options{
		SeedURL: srv.URL + "/", Schema: anySchema(t), Render: "static",
		MaxPages: 1, MaxDepth: 0, FetchWorkers: 1, Rate: 1000, SameHost: true, IgnoreRobots: true,
		Format: "jsonl", Out: filepath.Join(t.TempDir(), "r.jsonl"), DB: openCrawlDB(t), Extractor: fx,
	}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if calls.Load() != 0 {
		t.Errorf("render=static escalated to the browser %d×", calls.Load())
	}
}

// TestCrawlRun_PaginationSnapshotsToList — the D10 integration contract:
// a browser fetch that returns Pages yields every snapshot's items through
// the list branch, from the warm cache, with 0 LLM calls.
func TestCrawlRun_PaginationSnapshotsToList(t *testing.T) {
	sch := catalogSchema(t)
	db := openCrawlDB(t)
	a := fixtureHTML(t, "catalog-A.html")
	// The warm list doc, synthesized from the A fixture.
	samples := make([]selector.SynthSample, 3)
	for i := range samples {
		samples[i] = selector.SynthSample{URL: "http://ex.com/", HTML: a, Truth: map[string]any{"items": catalogItemsFrom(0)}}
	}
	doc, err := selector.Synthesize(context.Background(), samples, sch, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(doc) //nolint:errcheck // a struct of maps always marshals
	srv := articleOrigin(t, "unused")
	host := strings.TrimPrefix(srv.URL, "http://")
	if err := db.PutSelectors(host, selectorHash(sch), string(raw), 3); err != nil {
		t.Fatal(err)
	}
	old := browserFetch
	browserFetch = func(ctx context.Context, cdp, proxy string, req fetch.FetchRequest, acts []fetch.Action) (*fetch.FetchResponse, error) {
		if len(acts) != 1 || acts[0].Verb != "paginate" {
			t.Errorf("browser got %v, want the paginate action", acts)
		}
		return &fetch.FetchResponse{URL: req.URL, FinalURL: req.URL, StatusCode: 200, HTML: []byte(shiftCatalog(a, 48)),
			Pages: []fetch.PageSnapshot{{URL: "u/1", HTML: []byte(a)}, {URL: "u/2", HTML: []byte(shiftCatalog(a, 24))}, {URL: "u/3", HTML: []byte(shiftCatalog(a, 48))}}}, nil
	}
	t.Cleanup(func() { browserFetch = old })
	fx := &fakeExtractor{script: map[string]map[string]any{"default": {"items": catalogItemsFrom(0)}}}
	res, err := Run(context.Background(), Options{
		SeedURL: srv.URL + "/", Schema: sch, Actions: []string{"paginate .next"},
		MaxPages: 1, MaxDepth: 0, FetchWorkers: 1, Rate: 1000, SameHost: true, IgnoreRobots: true,
		Format: "jsonl", Out: filepath.Join(t.TempDir(), "r.jsonl"), DB: db, Extractor: fx,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if fx.total() != 0 {
		t.Errorf("warm list crawl with snapshots called the LLM %d×", fx.total())
	}
	if res.Records != 72 || res.Duplicates != 0 {
		t.Errorf("records = %d duplicates = %d, want 72/0 (3 snapshots × 24 distinct items)", res.Records, res.Duplicates)
	}
}
