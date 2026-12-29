package selector_test

import (
	"context"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/selector"

	"github.com/PuerkitoBio/goquery"
)

func TestRelocateDocBlind_RenamedClassesZeroTruth(t *testing.T) {
	t.Parallel()
	sch := mustParseTestSchema(t)
	var calls int
	base := synthADoc(t, &calls)
	if calls != 0 {
		t.Fatalf("synthesize made %d propose calls", calls)
	}
	b := loadSelectorFixture(t, "product-B.html")
	healed, ok := selector.RelocateDocBlind([]string{b, b}, base, sch)
	if !ok {
		t.Fatal("RelocateDocBlind declined product-A -> product-B redesign; want success")
	}
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	priceVal, found := selector.ExtractFieldValue(doc, nil, "price", healed.Fields["price"], sch.Hints)
	if !found || selector.CanonicalJSON(priceVal) != selector.CanonicalJSON(12.99) {
		t.Errorf("relocated price = %v (found=%v), want 12.99", priceVal, found)
	}
	titleVal, found := selector.ExtractFieldValue(doc, nil, "title", healed.Fields["title"], sch.Hints)
	if !found || titleVal != testTruth["title"] {
		t.Errorf("relocated title = %v (found=%v), want %v", titleVal, found, testTruth["title"])
	}
	if healed.Fingerprints["price"].Tag == "" {
		t.Error("relocated price fingerprint was not refreshed")
	}
}

func TestRelocateDocBlind_DeclinesBelowThreshold(t *testing.T) {
	t.Parallel()
	sch := mustParseTestSchema(t)
	var calls int
	base := synthADoc(t, &calls)

	unrelated := `<html><body><main><p>Completely unrelated blog post with no product structure.</p></main></body></html>`
	if _, ok := selector.RelocateDocBlind([]string{unrelated, unrelated}, base, sch); ok {
		t.Fatal("RelocateDocBlind succeeded on unrelated HTML; want decline")
	}

	// Ambiguous twin elements within fpMargin must also decline.
	ambiguous := `<html><body><div class="buybox"><span class="x1">12.99</span><span class="x2">19.99</span></div></body></html>`
	if _, ok := selector.RelocateDocBlind([]string{ambiguous, ambiguous}, base, sch); ok {
		t.Fatal("RelocateDocBlind succeeded on ambiguous twins; want decline")
	}
}

func TestRelocateDocBlind_DeclinesSingleSample(t *testing.T) {
	t.Parallel()
	sch := mustParseTestSchema(t)
	var calls int
	base := synthADoc(t, &calls)
	b := loadSelectorFixture(t, "product-B.html")
	if _, ok := selector.RelocateDocBlind([]string{b}, base, sch); ok {
		t.Fatal("RelocateDocBlind succeeded with 1 sample; want decline")
	}
}

func TestRelocateDocBlind_ListContainerAndFields(t *testing.T) {
	t.Parallel()
	rawSchema, err := os.ReadFile("../testdata/selector/catalog-schema.yaml")
	if err != nil {
		t.Fatal(err)
	}
	sch, err := extract.ParseSchema(rawSchema)
	if err != nil {
		t.Fatal(err)
	}
	catA := loadSelectorFixture(t, "catalog-A.html")
	catB := loadSelectorFixture(t, "catalog-B.html")
	items := make([]any, 0, 24)
	for i := 1; i <= 24; i++ {
		p, perr := strconv.ParseFloat(strconv.Itoa(i+19)+".99", 64)
		if perr != nil {
			t.Fatal(perr)
		}
		items = append(items, map[string]any{
			"title": "Widget " + strconv.Itoa(i),
			"url":   "/products/widget-" + strconv.Itoa(i),
			"price": p,
		})
	}
	truth := map[string]any{"items": items}
	base, err := selector.Synthesize(context.Background(), []selector.SynthSample{
		{URL: "http://ex.com/cat1", HTML: catA, Truth: truth},
		{URL: "http://ex.com/cat2", HTML: catA, Truth: truth},
	}, sch, nil, nil)
	if err != nil {
		t.Fatalf("Synthesize(catalog-A): %v", err)
	}
	if base.Item == nil {
		t.Fatal("base.Item is nil after synthesizing catalog-A")
	}

	healed, ok := selector.RelocateDocBlind([]string{catB, catB}, base, sch)
	if !ok {
		t.Fatal("RelocateDocBlind declined catalog-A -> catalog-B; want success")
	}
	if healed.Item == nil || healed.Item.Container == "" {
		t.Fatalf("healed.Item = %+v, want non-empty container", healed.Item)
	}
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(catB))
	if err != nil {
		t.Fatal(err)
	}
	if n := doc.Find(healed.Item.Container).Length(); n != 24 {
		t.Errorf("relocated container %q matched %d items on catalog-B, want 24", healed.Item.Container, n)
	}
}
