package cli

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/scrape"
)

// catalogListDoc is the fake LLM's record for a catalog page: 24 items.
func catalogListDoc() string {
	var items []map[string]any
	for i := 1; i <= 24; i++ {
		items = append(items, map[string]any{"title": "Widget " + strconv.Itoa(i), "url": "/products/widget-" + strconv.Itoa(i), "price": float64(i) + 19.99})
	}
	raw, _ := json.Marshal(map[string]any{"items": items}) //nolint:errcheck // a map/struct of plain values always marshals
	return string(raw)
}

func catalogSchemaPath(t *testing.T) string {
	t.Helper()
	abs, err := filepath.Abs("../testdata/selector/catalog-schema.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return abs
}

func catalogServer(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("../testdata/selector/catalog-A.html")
	if err != nil {
		t.Fatal(err)
	}
	return newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write(raw) //nolint:errcheck // test server
	}))
}

// TestScrape_ListJSONL — US-12: a list schema under --format jsonl prints
// one {url, extracted} line per item and nothing else (no usage line).
func TestScrape_ListJSONL(t *testing.T) {
	testEnv(t, "cache.db")
	fakeLLM(t, catalogListDoc())
	srv := catalogServer(t)
	out := filepath.Join(t.TempDir(), "r.jsonl")
	if err := runScrape(t.Context(), srv, scrapeOptions{Schema: catalogSchemaPath(t), Format: "jsonl", Out: out, Render: "static", Provider: "openai", Model: "gpt-4o-mini"}); err != nil {
		t.Fatalf("scrape: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(mustRead(t, out))), "\n")
	if len(lines) != 24 {
		t.Fatalf("jsonl lines = %d, want 24 items", len(lines))
	}
	for i, ln := range lines {
		var rec map[string]any
		if err := json.Unmarshal([]byte(ln), &rec); err != nil {
			t.Fatalf("line %d: %v", i, err)
		}
		if _, ok := rec["usage"]; ok || rec["extracted"] == nil || rec["url"] == nil {
			t.Errorf("line %d = %v, want exactly {url, extracted} and no usage", i, rec)
		}
	}
}

// TestScrape_ListJSON — json carries records (24) + record_count: 24.
func TestScrape_ListJSON(t *testing.T) {
	testEnv(t, "cache.db")
	fakeLLM(t, catalogListDoc())
	srv := catalogServer(t)
	out := filepath.Join(t.TempDir(), "r.json")
	if err := runScrape(t.Context(), srv, scrapeOptions{Schema: catalogSchemaPath(t), Format: "json", Out: out, Render: "static", Provider: "openai", Model: "gpt-4o-mini"}); err != nil {
		t.Fatalf("scrape: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(mustRead(t, out), &doc); err != nil {
		t.Fatal(err)
	}
	recs, _ := doc["records"].([]any)
	if len(recs) != 24 || doc["record_count"] != float64(24) {
		t.Errorf("records=%d record_count=%v, want 24/24", len(recs), doc["record_count"])
	}
}

// TestScrape_MarkdownOutCarriesRecords — the markdown envelope struct
// carries the same two keys (a schema run routes to extractedOut, so
// this is pinned at the unit).
func TestScrape_MarkdownOutCarriesRecords(t *testing.T) {
	doc, err := markdownDoc(scrape.Result{URL: "u", Title: "t", Records: []map[string]any{{"title": "Widget 1"}}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(doc, `"records"`) || !strings.Contains(doc, `"record_count": 1`) {
		t.Errorf("markdownOut lacks the list keys: %s", doc)
	}
}

// TestScrape_ScalarJSONLUnchanged — a scalar schema under --format jsonl
// keeps today's indented envelope (the flag is accepted-but-ignored for
// it), byte-identical to the json output.
func TestScrape_ScalarJSONLUnchanged(t *testing.T) {
	testEnv(t, "cache.db")
	fakeLLM(t, `{"name":"Widget","price":12.99}`)
	srv := writeFileSite(t, 1)
	run := func(format string) string {
		out := filepath.Join(t.TempDir(), "r.out")
		if err := runScrape(t.Context(), srv, scrapeOptions{Schema: priceSchema(t), Format: format, Out: out, Render: "static", Provider: "openai", Model: "gpt-4o-mini"}); err != nil {
			t.Fatalf("scrape %s: %v", format, err)
		}
		return string(mustRead(t, out))
	}
	jsonl, js := run("jsonl"), run("json")
	if jsonl != js || !strings.HasPrefix(jsonl, "{\n") {
		t.Errorf("scalar --format jsonl output differs from json (or is not the indented envelope):\n%s\n---\n%s", jsonl, js)
	}
}

// TestScrape_ActionHelpNamesVerbs — the --action help lists the
// pagination verbs (the first test to assert that help string at all).
func TestScrape_ActionHelpNamesVerbs(t *testing.T) {
	resetGlobals()
	root := rootCmd()
	cmd, _, err := root.Find([]string{"scrape"})
	if err != nil {
		t.Fatal(err)
	}
	flag := cmd.Flags().Lookup("action")
	if flag == nil {
		t.Fatal("no --action flag")
	}
	for _, v := range []string{"paginate", "scroll-until-stable", "select", "press", "hover", "wait-idle"} {
		if !strings.Contains(flag.Usage, v) {
			t.Errorf("--action help lacks %q: %s", v, flag.Usage)
		}
	}
}
