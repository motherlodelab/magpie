package benchmarks

import (
	"context"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/PuerkitoBio/goquery"

	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/selector"
)

// runHealSuite exercises selector fingerprint relocation on mutated HTML pairs
// with a hard 0-LLM-call counter. Returns (recovered, total, llmCalls).
func runHealSuite(t testing.TB) (int, int, int) {
	t.Helper()
	llmCalls := 0
	propose := func(_ context.Context, _ []string, _ string) (map[string]string, error) {
		llmCalls++
		return nil, fmt.Errorf("unexpected LLM call during 0-LLM benchmark heal")
	}

	total := 3
	recovered := 0

	// Case 1: product-A -> product-B (price element ID renamed #price -> #cost-now)
	if runSingleFieldHeal(t,
		"testdata/selector/product-A.html",
		"testdata/selector/product-B.html",
		`$schema: "https://json-schema.org/draft/2020-12/schema"
type: object
additionalProperties: false
required: [price, ean]
properties:
  price: {type: number, x-magpie: {coerce: "eur_decimal"}}
  ean: {type: string}
`,
		map[string]any{"price": 12.99, "ean": "4001234567890"},
		"price",
		12.99,
		propose,
	) {
		recovered++
	}

	// Case 2: catalog-A -> catalog-B (list container & item field classes renamed)
	if runCatalogListHeal(t, propose) {
		recovered++
	}

	// Case 3: heal-listing-A -> heal-listing-B (anonymized kit price ID renamed #offer-price -> #sale-amount)
	if runSingleFieldHeal(t,
		"testdata/benchmarks/heal-listing-A.html",
		"testdata/benchmarks/heal-listing-B.html",
		`$schema: "https://json-schema.org/draft/2020-12/schema"
type: object
additionalProperties: false
required: [price, sku]
properties:
  price: {type: number, x-magpie: {coerce: "eur_decimal"}}
  sku: {type: string}
`,
		map[string]any{"price": 84.5, "sku": "CSK-400-EU"},
		"price",
		84.5,
		propose,
	) {
		recovered++
	}

	return recovered, total, llmCalls
}

func runSingleFieldHeal(
	t testing.TB,
	oldPath, newPath, schemaYAML string,
	truth map[string]any,
	field string,
	wantVal any,
	propose selector.ProposeFunc,
) bool {
	t.Helper()
	sch, err := extract.ParseSchema([]byte(schemaYAML))
	if err != nil {
		t.Fatalf("parse heal schema: %v", err)
	}
	oldHTML := string(loadFixture(t, oldPath))
	newHTML := string(loadFixture(t, newPath))

	baseSamples := []selector.SynthSample{
		{URL: "https://example.com/old/1", HTML: oldHTML, Truth: truth},
		{URL: "https://example.com/old/2", HTML: oldHTML, Truth: truth},
		{URL: "https://example.com/old/3", HTML: oldHTML, Truth: truth},
	}
	base, err := selector.Synthesize(context.Background(), baseSamples, sch, propose, nil)
	if err != nil {
		t.Errorf("Synthesize %s: %v", oldPath, err)
		return false
	}
	fp, ok := base.Fingerprints[field]
	if !ok {
		t.Errorf("Synthesize %s: missing fingerprint for %s", oldPath, field)
		return false
	}

	mixed := []selector.SynthSample{
		{URL: "https://example.com/old/1", HTML: oldHTML, Truth: truth},
		{URL: "https://example.com/old/2", HTML: oldHTML, Truth: truth},
		{URL: "https://example.com/new/1", HTML: newHTML, Truth: truth},
		{URL: "https://example.com/new/2", HTML: newHTML, Truth: truth},
	}
	relocated, _, ok := selector.Relocate(mixed, field, base.Fields[field], fp, sch)
	if !ok {
		t.Errorf("Relocate %s -> %s declined", oldPath, newPath)
		return false
	}
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(newHTML))
	if err != nil {
		t.Fatalf("parse %s: %v", newPath, err)
	}
	got, found := selector.ExtractFieldValue(doc, nil, field, relocated, sch.Hints)
	if !found || selector.CanonicalJSON(got) != selector.CanonicalJSON(wantVal) {
		t.Errorf("relocated %q on %s got (%v, found=%v), want %v", relocated.Expr, newPath, got, found, wantVal)
		return false
	}
	return true
}

func runCatalogListHeal(t testing.TB, propose selector.ProposeFunc) bool {
	t.Helper()
	sch, err := extract.ParseSchema(loadFixture(t, "testdata/selector/catalog-schema.yaml"))
	if err != nil {
		t.Fatalf("parse catalog schema: %v", err)
	}
	oldHTML := string(loadFixture(t, "testdata/selector/catalog-A.html"))
	newHTML := string(loadFixture(t, "testdata/selector/catalog-B.html"))

	items := make([]any, 0, 24)
	for i := 1; i <= 24; i++ {
		price, _ := strconv.ParseFloat(fmt.Sprintf("%.2f", float64(i)+19.99), 64) //nolint:errcheck // "%.2f" always parses
		items = append(items, map[string]any{
			"title": fmt.Sprintf("Widget %d", i),
			"price": price,
			"url":   fmt.Sprintf("/products/widget-%d", i),
		})
	}
	truth := map[string]any{"items": items}

	baseSamples := []selector.SynthSample{
		{URL: "https://example.com/cat/a1", HTML: oldHTML, Truth: truth},
		{URL: "https://example.com/cat/a2", HTML: oldHTML, Truth: truth},
		{URL: "https://example.com/cat/a3", HTML: oldHTML, Truth: truth},
	}
	base, err := selector.Synthesize(context.Background(), baseSamples, sch, propose, nil)
	if err != nil {
		t.Errorf("Synthesize catalog-A: %v", err)
		return false
	}
	if base.Item == nil {
		t.Errorf("Synthesize catalog-A: missing Item block")
		return false
	}

	newSamples := []selector.SynthSample{
		{URL: "https://example.com/cat/b1", HTML: newHTML, Truth: truth},
		{URL: "https://example.com/cat/b2", HTML: newHTML, Truth: truth},
	}
	relocated, ok := selector.RelocateItems(newSamples, *base.Item, sch)
	if !ok {
		t.Errorf("RelocateItems catalog-A -> catalog-B declined")
		return false
	}
	ap := selector.NewApplier(selector.SelectorDoc{Item: &relocated}, sch)
	recs, nulls := ap.ApplyList(newHTML, nil)
	if len(nulls) != 0 || len(recs) != 24 {
		t.Errorf("ApplyList relocated catalog-B: recs=%d nulls=%v", len(recs), nulls)
		return false
	}
	for i, want := range items {
		if !reflect.DeepEqual(recs[i], want) {
			t.Errorf("catalog-B record %d = %v, want %v", i, recs[i], want)
			return false
		}
	}
	return true
}
