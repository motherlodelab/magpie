package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/selector"
	"github.com/motherlodelab/magpie/store"
)

func cacheListSchema(t *testing.T) *extract.Schema {
	t.Helper()
	raw, err := os.ReadFile("../testdata/selector/catalog-schema.yaml")
	if err != nil {
		t.Fatal(err)
	}
	sch, err := extract.ParseSchema(raw)
	if err != nil {
		t.Fatal(err)
	}
	return sch
}

func cacheCatalogDoc(t *testing.T) selector.SelectorDoc {
	t.Helper()
	html := readFileT(t, "../testdata/selector/catalog-A.html")
	truth := map[string]any{"items": []any{}}
	items := truth["items"].([]any)
	for i := 1; i <= 24; i++ {
		// The price the page TEXT parses to (float64(i)+19.99 is not it for i ≥ 13).
		p, _ := strconv.ParseFloat(fmt.Sprintf("%.2f", float64(i)+19.99), 64) //nolint:errcheck // fixture: "%.2f" always parses
		items = append(items, map[string]any{"title": "Widget " + strconv.Itoa(i), "url": "/products/widget-" + strconv.Itoa(i), "price": p})
	}
	truth["items"] = items
	samples := make([]selector.SynthSample, 3)
	for i := range samples {
		samples[i] = selector.SynthSample{URL: "http://catalog.example/", HTML: html, Truth: truth}
	}
	doc, err := selector.Synthesize(context.Background(), samples, cacheListSchema(t), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	// A persisted item-field null rate, as flushNullRates would write it.
	for k, sel := range doc.Item.Fields {
		sel.NullRate = 0.25
		doc.Item.Fields[k] = sel
	}
	return doc
}

func readFileT(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestCacheInspect_ItemBlock — US-16: inspect prints the item block with
// its container, its item fields, and their persisted null rates.
func TestCacheInspect_ItemBlock(t *testing.T) {
	dbPath := testEnv(t, "cache.db")
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	doc := cacheCatalogDoc(t)
	raw, _ := json.Marshal(doc) //nolint:errcheck // a map/struct of plain values always marshals
	if err := db.PutSelectors("catalog.example", selector.SchemaHash(cacheListSchema(t)), string(raw), 3); err != nil {
		t.Fatal(err)
	}
	resetGlobals()
	root := rootCmd()
	stdout, _ := captureOutput(t, func() {
		root.SetArgs([]string{"cache", "inspect", "--domain", "catalog.example"})
		_ = root.Execute() //nolint:errcheck // output is what is asserted
	})
	_ = db.Close() //nolint:errcheck // read-only; close unactionable
	for _, want := range []string{"item: container=", "fields=[items.price items.title items.url]", "item_field=items.price", "null_rate=0.25"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("inspect output lacks %q:\n%s", want, stdout)
		}
	}
}

// TestCacheCmd_HealErrorFinishesRun verifies that a failing `cache heal`
// (including exit-3 ErrHealTooFew) finishes its run_history row as "error"
// rather than leaving it stuck in "running".
func TestCacheCmd_HealErrorFinishesRun(t *testing.T) {
	dbPath := testEnv(t, "cache.db")
	fakeLLM(t, `{"name":"Widget","price":12.99}`)
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(crawlPageHTML())) //nolint:errcheck // httptest local
	})
	srv := newTestServer(t, mux)
	host := strings.TrimPrefix(srv, "http://")
	resetGlobals()
	root := rootCmd()
	root.SetArgs([]string{"cache", "heal", "--domain", host, "--schema", priceSchema(t), "--seed-url", srv + "/only", "--provider", "openai", "--model", "gpt-4o-mini"})
	var code int
	captureOutput(t, func() {
		var err error
		code, err = executeFor(root)
		if err == nil {
			t.Error("expected heal failure on 1-sample site")
		}
	})
	if code != 3 {
		t.Errorf("exit code = %d, want 3", code)
	}
	db := mustOpenDB(t, dbPath)
	runs, err := db.ListRuns(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 || runs[0].Status != "error" {
		t.Errorf("run_history = %+v, want 1 row with status \"error\"", runs)
	}
}
