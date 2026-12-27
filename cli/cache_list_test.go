package cli

import (
	"context"
	"encoding/json"
	"fmt"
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

// TestCacheHeal_ListRetention — US-16: the heal's retention rule keeps a
// sample with 24 items and discards one with items: [] (the D8 rule) and
// one missing a required field; a scalar sample is judged on required only.
func TestCacheHeal_ListRetention(t *testing.T) {
	sch := cacheListSchema(t)
	full := map[string]any{"items": make([]any, 24)}
	for i := range full["items"].([]any) { //nolint:forcetypeassert // fixture shape
		full["items"].([]any)[i] = map[string]any{"title": "t", "url": "u"} //nolint:forcetypeassert // fixture shape
	}
	if !healRetains(full, sch) {
		t.Error("a 24-item record with required satisfied was not retained")
	}
	if healRetains(map[string]any{"items": []any{}}, sch) {
		t.Error("an empty-items record was retained")
	}
	if healRetains(map[string]any{}, sch) {
		t.Error("a record without the list property was retained")
	}
	scalar, err := extract.ParseSchema([]byte(`{"type":"object","properties":{"title":{"type":"string"}},"required":["title"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if !healRetains(map[string]any{"title": "x"}, scalar) || healRetains(map[string]any{}, scalar) {
		t.Error("scalar retention should follow required only")
	}
}
