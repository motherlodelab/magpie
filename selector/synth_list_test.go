package selector_test

import (
	"context"
	"sort"
	"strings"
	"testing"

	"github.com/PuerkitoBio/goquery"

	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/selector"
)

func synthList(t *testing.T, samples []selector.SynthSample, schYAML string, calls *int) (selector.SelectorDoc, string) {
	t.Helper()
	var stderr string
	var doc selector.SelectorDoc
	var err error
	stderr = captureStderr(t, func() {
		doc, err = selector.Synthesize(context.Background(), samples, mustParseCatalog(t, schYAML), cannedPropose(t, nil, calls), nil)
	})
	if err != nil {
		t.Fatalf("Synthesize: %v", err)
	}
	return doc, stderr
}

func itemKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func assertCatalogDoc(t *testing.T, doc selector.SelectorDoc) {
	t.Helper()
	if doc.Item == nil {
		t.Fatal("Item is nil — the list path did not synthesize")
	}
	for _, f := range []string{"items.title", "items.price", "items.url"} {
		if _, ok := doc.Item.Fields[f]; !ok {
			t.Errorf("item field %q not cached; have %v", f, itemKeys(doc.Item.Fields))
		}
	}
	if !sameKeys(doc.Item.Fields, doc.Item.FieldFPs) {
		t.Errorf("Item.Fields %v and Item.FieldFPs %v keys differ (map-sync invariant)", itemKeys(doc.Item.Fields), itemKeys(doc.Item.FieldFPs))
	}
	for _, name := range []string{"catalog-A.html"} {
		d, err := goquery.NewDocumentFromReader(strings.NewReader(loadSelectorFixture(t, name)))
		if err != nil {
			t.Fatal(err)
		}
		if n := d.Find(doc.Item.Container).Length(); n != 24 {
			t.Errorf("Container %q selects %d on %s, want 24", doc.Item.Container, n, name)
		}
	}
	if doc.Item.ContainerFP.Tag != "li" {
		t.Errorf("ContainerFP.Tag = %q, want li", doc.Item.ContainerFP.Tag)
	}
}

func sameKeys(a map[string]selector.FieldSelector, b map[string]selector.ElementFP) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if _, ok := b[k]; !ok {
			return false
		}
	}
	return true
}

// TestSynthList_HeuristicContainer — US-1/US-2: with NO item_selector the
// container is found by count agreement (24 on every sample) and the three
// item fields by scoped per-item agreement — zero propose calls.
func TestSynthList_HeuristicContainer(t *testing.T) {
	calls := 0
	doc, _ := synthList(t, catalogSamples(t, 3, "catalog-A.html"), "catalog-schema.yaml", &calls)
	assertCatalogDoc(t, doc)
	if calls != 0 {
		t.Errorf("propose called %d×; the happy path must be free", calls)
	}
	// Field values check out per item through ApplyList (LIST.7 proves it in
	// full; here the doc's selectors must at least hit 24 scoped nodes).
	d, _ := goquery.NewDocumentFromReader(strings.NewReader(loadSelectorFixture(t, "catalog-A.html"))) //nolint:errcheck // the fixture parses everywhere else
	for k, sel := range doc.Item.Fields {
		if n := d.Find(doc.Item.Container).First().Find(sel.Expr).Length(); n == 0 {
			t.Errorf("%s expr %q finds nothing inside the first container", k, sel.Expr)
		}
	}
	if doc.Item.Fields["items.price"].Coerce != "float" {
		t.Errorf("items.price coerce = %q, want float (the item hint reached the engine)", doc.Item.Fields["items.price"].Coerce)
	}
}

// TestSynthList_HintWins — an item_selector hint is the container.
func TestSynthList_HintWins(t *testing.T) {
	calls := 0
	doc, _ := synthList(t, catalogSamples(t, 3, "catalog-A.html"), "catalog-schema-hint.yaml", &calls)
	assertCatalogDoc(t, doc)
	if doc.Item.Container != "li.product-card" {
		t.Errorf("Container = %q, want the hint li.product-card", doc.Item.Container)
	}
}

// TestSynthList_BadHintFallsThrough — a hint that fails count agreement is
// ignored and the heuristic finds the container.
func TestSynthList_BadHintFallsThrough(t *testing.T) {
	sch := mustParseCatalog(t, "catalog-schema-hint.yaml")
	sch.Hints.ItemSelector = "li.nope"
	calls := 0
	var doc selector.SelectorDoc
	var err error
	_ = captureStderr(t, func() {
		doc, err = selector.Synthesize(context.Background(), catalogSamples(t, 3, "catalog-A.html"), sch, cannedPropose(t, nil, &calls), nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	assertCatalogDoc(t, doc)
}

// TestSynthList_EmptyItemsSkipped — a sample whose items are empty is
// unusable and skipped; the rest carry. All-empty → Item nil + one warning.
func TestSynthList_EmptyItemsSkipped(t *testing.T) {
	samples := catalogSamples(t, 3, "catalog-A.html")
	samples[1].Truth = map[string]any{"items": []any{}}
	calls := 0
	doc, _ := synthList(t, samples, "catalog-schema.yaml", &calls)
	assertCatalogDoc(t, doc)
	if doc.SamplesUsed != 3 {
		t.Errorf("SamplesUsed = %d, want 3 (the doc records the samples it was given)", doc.SamplesUsed)
	}
	for i := range samples {
		samples[i].Truth = map[string]any{"items": []any{}}
	}
	doc, stderr := synthList(t, samples, "catalog-schema.yaml", &calls)
	if doc.Item != nil {
		t.Errorf("all-empty items synthesized an item block: %+v", doc.Item)
	}
	if n := strings.Count(stderr, "warning:"); n != 1 {
		t.Errorf("%d warning lines, want exactly one:\n%s", n, stderr)
	}
}

// TestSynthList_TopLevelScalarsStaySingleRecord — a list schema with a
// scalar property keeps it on the single-record path; the array property
// never enters Fields (it used to cost a wasted propose call).
func TestSynthList_TopLevelScalarsStaySingleRecord(t *testing.T) {
	samples := catalogSamples(t, 3, "catalog-A.html")
	for i := range samples {
		samples[i].Truth["title"] = "Widget catalog" //nolint:staticcheck // the key exists on the sample's map
	}
	// The catalog schema plus a top-level title property.
	withTitle := strings.Replace(loadSelectorFixture(t, "catalog-schema.yaml"), "properties:\n  items:", "properties:\n  title:\n    type: string\n  items:", 1)
	sch, err := extract.ParseSchema([]byte(withTitle))
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	var doc selector.SelectorDoc
	_ = captureStderr(t, func() {
		doc, err = selector.Synthesize(context.Background(), samples, sch, cannedPropose(t, nil, &calls), nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := doc.Fields["title"]; !ok {
		t.Errorf("top-level title not cached on the single-record path: %v", doc.Fields)
	}
	if _, ok := doc.Fields["items"]; ok {
		t.Error("the array property leaked into the single-record Fields map")
	}
	assertCatalogDoc(t, doc)
}

func TestSynthList_ItemCSSHintWins(t *testing.T) {
	t.Parallel()
	html := `<html><body><section>
		<article class="card"><div class="meta"><span>SKU-1</span></div><div class="price-box"><span>12.50</span></div></article>
		<article class="card"><div class="meta"><span>SKU-2</span></div><div class="price-box"><span>25.00</span></div></article>
	</section></body></html>`
	schJSON := `{
		"type": "object",
		"properties": {
			"items": {
				"type": "array",
				"x-magpie": {"item_selector": "article.card"},
				"items": {
					"type": "object",
					"properties": {
						"price": {"type": "number", "x-magpie": {"css_hint": ".price-box > span", "coerce": "float"}}
					}
				}
			}
		}
	}`
	sch, err := extract.ParseSchema([]byte(schJSON))
	if err != nil {
		t.Fatal(err)
	}
	truth := map[string]any{
		"items": []any{
			map[string]any{"price": 12.5},
			map[string]any{"price": 25.0},
		},
	}
	samples := []selector.SynthSample{{HTML: html, Truth: truth}, {HTML: html, Truth: truth}}
	doc, err := selector.Synthesize(context.Background(), samples, sch, nil, nil)
	if err != nil {
		t.Fatalf("Synthesize: %v", err)
	}
	if doc.Item == nil {
		t.Fatal("Item is nil")
	}
	if got := doc.Item.Fields["items.price"].Expr; got != ".price-box > span" {
		t.Errorf("items.price expr = %q, want %q", got, ".price-box > span")
	}
}

func TestValidateHints(t *testing.T) {
	t.Parallel()
	good, err := extract.ParseSchema([]byte(`{"type":"object","properties":{"title":{"type":"string","x-magpie":{"css_hint":"h1.title"}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := selector.ValidateHints(good); err != nil {
		t.Errorf("ValidateHints(good) = %v, want nil", err)
	}
	bad, err := extract.ParseSchema([]byte(`{"type":"object","properties":{"title":{"type":"string","x-magpie":{"css_hint":"a["}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := selector.ValidateHints(bad); err == nil {
		t.Error("ValidateHints(bad) = nil, want error")
	}
}
