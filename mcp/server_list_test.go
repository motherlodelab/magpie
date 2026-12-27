package mcp_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/extract"
	magpiemcp "github.com/motherlodelab/magpie/mcp"
	"github.com/motherlodelab/magpie/scrape"
	"github.com/motherlodelab/magpie/store"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// --- list fixtures over MCP ---

// listMCPServer is testMCPServer over any extract.Extractor (the list
// fake embeds the counter but is not a *fakeExtractor).
func listMCPServer(t *testing.T, db *store.DB, ex extract.Extractor) *sdk.Server {
	t.Helper()
	return magpiemcp.NewServer(magpiemcp.Deps{
		DB: db,
		ScrapeDeps: scrape.Deps{
			DB: db,
			ExtractorFor: func(_, _, _ string, _ *extract.Schema, _ string) (extract.Extractor, error) {
				return ex, nil
			},
			APIKeyFor: func(string) string { return "test-key" },
		},
		DefaultProvider: "fake",
		DefaultModel:    "fake",
	})
}

// resText renders a tool result's first text block (error results carry
// their message there).
func resText(res *sdk.CallToolResult) string {
	if len(res.Content) == 0 {
		return ""
	}
	if tc, ok := res.Content[0].(*sdk.TextContent); ok {
		return tc.Text
	}
	return fmt.Sprint(res.Content[0])
}

// listFX returns the page's 24 catalog items, read back from the page
// markdown's first "Widget N" (the pages are shifted by 24 per page).
type listFX struct{ fakeExtractor }

var fxWidget = regexp.MustCompile(`Widget (\d+)`)

func (f *listFX) Extract(ctx context.Context, in extract.ExtractInput) (extract.ExtractResult, error) {
	res, err := f.fakeExtractor.Extract(ctx, in)
	if err != nil {
		return res, err
	}
	m := fxWidget.FindStringSubmatch(in.Markdown)
	if m == nil {
		return res, nil
	}
	first, _ := strconv.Atoi(m[1]) //nolint:errcheck // the regex guarantees digits
	items := make([]any, 24)
	for i := range items {
		n := first + i
		items[i] = map[string]any{"title": fmt.Sprintf("Widget %d", n), "url": fmt.Sprintf("/products/widget-%d", n), "price": float64(n) + 19.99}
	}
	rec := map[string]any{"items": items}
	res.Record = rec
	return res, nil
}

var (
	fxTitle = regexp.MustCompile(`Widget (\d+)`)
	fxURL   = regexp.MustCompile(`/products/widget-(\d+)`)
	fxPrice = regexp.MustCompile(`>(\d+\.\d\d)</span>`)
	fxNav   = regexp.MustCompile(`<nav><a href="/home">.*?</nav>`)
)

// catalogShift renumbers a catalog fixture by offset.
func catalogShift(html string, offset int) string {
	html = fxTitle.ReplaceAllStringFunc(html, func(m string) string {
		n, _ := strconv.Atoi(strings.TrimPrefix(m, "Widget ")) //nolint:errcheck // the regex guarantees digits
		return "Widget " + strconv.Itoa(n+offset)
	})
	html = fxURL.ReplaceAllStringFunc(html, func(m string) string {
		n, _ := strconv.Atoi(strings.TrimPrefix(m, "/products/widget-")) //nolint:errcheck // the regex guarantees digits
		return "/products/widget-" + strconv.Itoa(n+offset)
	})
	return fxPrice.ReplaceAllStringFunc(html, func(m string) string {
		v, _ := strconv.ParseFloat(strings.TrimSuffix(strings.TrimPrefix(m, ">"), "</span>"), 64) //nolint:errcheck // the regex guarantees a decimal
		return ">" + fmt.Sprintf("%.2f", v+float64(offset)) + "</span>"
	})
}

// catalogOrigin3 serves a 3-page catalog: "/" links /p2, /p3; each page
// carries the next 24 widgets. The fixture's own nav is stripped.
func catalogOrigin3(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("../testdata/selector/catalog-A.html")
	if err != nil {
		t.Fatal(err)
	}
	base := strings.Replace(fxNav.ReplaceAllString(string(raw), ""), `<a href="/privacy">Privacy</a>`, "", 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		page := 1
		_, _ = fmt.Sscanf(r.URL.Path, "/p%d", &page) //nolint:errcheck // "/" and other paths leave page 1
		html := catalogShift(base, 24*(page-1))
		if r.URL.Path == "/" {
			html = strings.Replace(html, "</body>", `<nav class="pager"><a href="/p2">p2</a> <a href="/p3">p3</a></nav></body>`, 1)
		}
		_, _ = w.Write([]byte(html)) //nolint:errcheck // test server
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

func listSchemaArg() map[string]any {
	return map[string]any{
		"type": "object", "required": []any{"items"},
		"properties": map[string]any{
			"items": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type": "object", "required": []any{"title", "url"},
					"properties": map[string]any{
						"title": map[string]any{"type": "string"},
						"price": map[string]any{"type": "number", "x-magpie": map[string]any{"coerce": "float"}},
						"url":   map[string]any{"type": "string"},
					},
				},
			},
		},
	}
}

// TestScrapeURL_List — US-13: scrape_url returns records (24) + pages (1).
func TestScrapeURL_List(t *testing.T) {
	fx := &listFX{fakeExtractor{script: map[string]any{"items": []any{}}}}
	db := openMCPDB(t)
	cs := dialInMemory(t, listMCPServer(t, db, fx), nil)
	origin := catalogOrigin3(t)
	res := callTool(t, cs, "scrape_url", map[string]any{"url": origin + "/", "schema": listSchemaArg(), "render": "static"}, "")
	out := decodeOut(t, res)
	recs, _ := out["records"].([]any)
	if len(recs) != 24 {
		t.Errorf("records = %d, want 24", len(recs))
	}
	if out["pages"] != float64(1) {
		t.Errorf("pages = %v, want 1", out["pages"])
	}
	if len(recs) > 0 {
		if r, _ := recs[0].(map[string]any); r["title"] != "Widget 1" {
			t.Errorf("first record = %v", recs[0])
		}
	}
}

// TestCrawlSite_RecordsAreItems — US-13: a fresh crawl_site reports the
// ITEM count (72 over 3 pages), pages_crawled 3.
func TestCrawlSite_RecordsAreItems(t *testing.T) {
	fx := &listFX{fakeExtractor{script: map[string]any{"items": []any{}}}}
	db := openMCPDB(t)
	cs := dialInMemory(t, listMCPServer(t, db, fx), nil)
	origin := catalogOrigin3(t)
	res := callTool(t, cs, "crawl_site", map[string]any{"url": origin + "/", "schema": listSchemaArg(), "max_pages": 3, "same_host": true}, "")
	out := decodeOut(t, res)
	if out["records"] != float64(72) {
		t.Errorf("records = %v, want 72 items (not pages)", out["records"])
	}
	if out["pages_crawled"] != float64(3) {
		t.Errorf("pages_crawled = %v, want 3", out["pages_crawled"])
	}
	if _, ok := out["duplicates"]; ok {
		t.Errorf("duplicates present (%v) with no repeats; omitempty must hide it", out["duplicates"])
	}
	runID, _ := out["run_id"].(string)

	// The run_id poll path keeps records == pages (the run row stores no
	// item count) — pinned, with the jsonschema text naming both.
	res2 := callTool(t, cs, "crawl_site", map[string]any{"run_id": runID}, "")
	out2 := decodeOut(t, res2)
	if out2["records"] != float64(3) || out2["status"] != "finished" {
		t.Errorf("poll: records=%v status=%v, want records == pages_ok == 3", out2["records"], out2["status"])
	}
}

// TestCrawlSite_ListShapeRejected — US-3 at the MCP edge: a bare-array
// inline schema is a tool error naming the D1 message; 0 extractor calls.
func TestCrawlSite_ListShapeRejected(t *testing.T) {
	fx := &listFX{fakeExtractor{script: map[string]any{"items": []any{}}}}
	db := openMCPDB(t)
	cs := dialInMemory(t, listMCPServer(t, db, fx), nil)
	origin := catalogOrigin3(t)
	res := callTool(t, cs, "crawl_site", map[string]any{
		"url": origin + "/", "max_pages": 3,
		"schema": map[string]any{"type": "array", "items": map[string]any{"type": "object", "properties": map[string]any{"a": map[string]any{"type": "string"}}}},
	}, "")
	if !res.IsError {
		t.Fatal("bare-array schema was accepted")
	}
	if !strings.Contains(resText(res), "a list schema must wrap the array in an object property") {
		t.Errorf("tool error lacks the D1 message: %s", resText(res))
	}
	if fx.total() != 0 {
		t.Errorf("extractor called %d× on a rejected schema", fx.total())
	}
}
