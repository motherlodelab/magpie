package mcp_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/fetch"
	magpiemcp "github.com/motherlodelab/magpie/mcp"
	"github.com/motherlodelab/magpie/scrape"
)

// recordingFetcher notes the persona (TLS fingerprint) of every request —
// proof that an MCP field reached the fetcher.
type recordingFetcher struct {
	mu    sync.Mutex
	brows []string
}

func (f *recordingFetcher) Fetch(_ context.Context, req fetch.FetchRequest) (*fetch.FetchResponse, error) {
	f.mu.Lock()
	f.brows = append(f.brows, req.Browser)
	f.mu.Unlock()
	return &fetch.FetchResponse{URL: req.URL, FinalURL: req.URL, StatusCode: 200,
		HTML: []byte(`<html><body><h1>Widget</h1><p>` + strings.Repeat("honest descriptive prose ", 20) + `</p></body></html>`)}, nil
}
func (f *recordingFetcher) CanHandle(fetch.FetchRequest) bool { return true }
func (f *recordingFetcher) Close() error                      { return nil }

// TestBatch_BrowserReachesFetcher — US-1: MCP batch's new `browser` field
// rides every per-URL fetch (the pre-existing CLI/MCP gap).
func TestBatch_BrowserReachesFetcher(t *testing.T) {
	rf := &recordingFetcher{}
	db := openMCPDB(t)
	srv := magpiemcp.NewServer(magpiemcp.Deps{
		DB: db,
		ScrapeDeps: scrape.Deps{
			DB:        db,
			Fetcher:   rf,
			APIKeyFor: func(string) string { return "k" },
			ExtractorFor: func(_, _, _ string, _ *extract.Schema, _ string) (extract.Extractor, error) {
				return &fakeExtractor{script: map[string]any{"title": "T"}}, nil
			},
		},
		DefaultProvider: "fake", DefaultModel: "fake",
	})
	cs := dialInMemory(t, srv, nil)
	res := callTool(t, cs, "batch", map[string]any{"urls": []string{"https://a.example/", "https://b.example/"}, "browser": "firefox", "lang": "de-DE"}, "")
	out := decodeOut(t, res)
	results, _ := out["results"].([]any)
	if len(results) != 2 {
		t.Fatalf("results = %d, want 2", len(results))
	}
	rf.mu.Lock()
	brows := append([]string(nil), rf.brows...)
	rf.mu.Unlock() // released before the next call, or its fetch would deadlock
	if len(brows) != 2 || brows[0] != "firefox" || brows[1] != "firefox" {
		t.Errorf("fetcher saw personas %v, want firefox on both", brows)
	}
	// String-coerced scalar fields land too (the flex shadow).
	res = callTool(t, cs, "batch", map[string]any{"urls": "https://c.example/", "schema": `{"type":"object","properties":{"title":{"type":"string"}}}`}, "")
	if res.IsError {
		t.Errorf("string-coerced schema rejected: %s", resText(res))
	}
}

// TestCrawlSite_VerticalExtracts — US-1: crawl_site with `vertical` runs
// the typed extractor for the pages; records is the item/page count.
func TestCrawlSite_VerticalExtracts(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><head><title>a</title><script type="application/ld+json">{"@type":"Article","headline":"MCP headline"}</script></head><body><p>` + strings.Repeat("honest descriptive prose ", 20) + `</p></body></html>`)) //nolint:errcheck // httptest local
	}))
	t.Cleanup(srv.Close)
	fx := &fakeExtractor{script: map[string]any{"x": 1}}
	db := openMCPDB(t)
	cs := dialInMemory(t, testMCPServer(t, db, fx), nil)
	res := callTool(t, cs, "crawl_site", map[string]any{"url": srv.URL + "/", "vertical": "article", "max_pages": 1}, "")
	out := decodeOut(t, res)
	if out["records"] != float64(1) || fx.total() != 0 {
		t.Errorf("records=%v LLM calls=%d, want 1 record at 0 LLM (the vertical)", out["records"], fx.total())
	}
	// Pre-I/O rejections cross the boundary as tool errors, 0 extractor calls.
	res = callTool(t, cs, "crawl_site", map[string]any{"url": srv.URL + "/", "vertical": "amazon_product"}, "")
	if !res.IsError || !strings.Contains(resText(res), "does not handle URL") {
		t.Errorf("vertical mismatch: %s", resText(res))
	}
	res = callTool(t, cs, "crawl_site", map[string]any{"url": srv.URL + "/", "render": "static", "actions": []string{"click #x"}}, "")
	if !res.IsError || !strings.Contains(resText(res), "actions require browser rendering") {
		t.Errorf("static + actions: %s", resText(res))
	}
	res = callTool(t, cs, "crawl_site", map[string]any{"url": srv.URL + "/", "actions": []string{"screenshot /etc/passwd"}}, "")
	if !res.IsError || !strings.Contains(resText(res), "CLI-only") {
		t.Errorf("screenshot action crossed the MCP boundary: %s", resText(res))
	}
	if fx.total() != 0 {
		t.Errorf("extractor called %d× on rejected runs", fx.total())
	}
}
