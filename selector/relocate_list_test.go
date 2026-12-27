package selector_test

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/PuerkitoBio/goquery"

	"github.com/motherlodelab/magpie/selector"
)

// catalogABSamples: A-doc samples are synthesized first; the relocation
// gets only B samples (the old container selects 0 there → all fresh).
func catalogABSamples(t *testing.T, n int, bName string) []selector.SynthSample {
	t.Helper()
	return catalogSamples(t, n, bName)
}

func synthCatalogADoc(t *testing.T) selector.SelectorDoc {
	t.Helper()
	doc, err := selector.Synthesize(context.Background(), catalogSamples(t, 3, "catalog-A.html"), mustParseCatalog(t, "catalog-schema.yaml"), cannedPropose(t, nil, nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

func assertRelocatedOnB(t *testing.T, item selector.ItemSelector, samples []selector.SynthSample) {
	t.Helper()
	for _, s := range samples {
		doc, err := goquery.NewDocumentFromReader(strings.NewReader(s.HTML))
		if err != nil {
			t.Fatal(err)
		}
		if n := doc.Find(item.Container).Length(); n != 24 {
			t.Errorf("relocated container %q selects %d on a fresh sample, want 24", item.Container, n)
		}
		ap := selector.NewApplier(selector.SelectorDoc{Item: &item}, mustParseCatalog(t, "catalog-schema.yaml"))
		recs, nulls := ap.ApplyList(s.HTML, nil)
		if len(nulls) != 0 || len(recs) != 24 {
			t.Errorf("relocated doc on B: %d recs nulls %v", len(recs), nulls)
			continue
		}
		want := s.Truth["items"].([]any) //nolint:forcetypeassert // fixture shape
		for i, w := range want {
			if !reflect.DeepEqual(recs[i], w) {
				t.Errorf("relocated record %d = %v, want %v", i, recs[i], w)
				break
			}
		}
	}
}

// TestRelocateItems_CatalogRename — US-2: the A-doc relocates onto the B
// redesign (class renamed, itemprop + wrapper kept): container + all
// three item fields, per-item values equal truth, no LLM.
func TestRelocateItems_CatalogRename(t *testing.T) {
	base := synthCatalogADoc(t)
	if base.Item == nil {
		t.Fatal("A-doc has no item block")
	}
	samples := catalogABSamples(t, 2, "catalog-B.html")
	item, ok := selector.RelocateItems(samples, *base.Item, mustParseCatalog(t, "catalog-schema.yaml"))
	if !ok {
		t.Fatal("RelocateItems declined the real catalog-B redesign")
	}
	if item.Container == base.Item.Container {
		t.Errorf("container unchanged (%q) — nothing relocated", item.Container)
	}
	assertRelocatedOnB(t, item, samples)
	if !sameKeys(item.Fields, item.FieldFPs) || len(item.Fields) != 3 {
		t.Errorf("relocated Fields/FieldFPs out of sync or incomplete: %v / %v", itemKeys(item.Fields), itemKeys(item.FieldFPs))
	}
	// The relocated container FP is instance-agnostic: itemprop survives
	// (shared), no per-card attr, no ID.
	if item.ContainerFP.ID != "" || item.ContainerFP.Attrs["itemprop"] != "itemListElement" {
		t.Errorf("ContainerFP = %+v, want ID \"\" and the shared itemprop", item.ContainerFP)
	}
}

// TestRelocateItems_Declines — US-18: one fresh sample is not enough; a
// variant that renames every class AND drops itemprop AND renames the
// wrapper falls below threshold (9/14.5 and lower). Vacuity guard: the real
// catalog-B relocates (above).
func TestRelocateItems_Declines(t *testing.T) {
	base := synthCatalogADoc(t)
	sch := mustParseCatalog(t, "catalog-schema.yaml")
	if _, ok := selector.RelocateItems(catalogABSamples(t, 1, "catalog-B.html"), *base.Item, sch); ok {
		t.Error("relocated from a single fresh sample; ≥2 are required")
	}
	hard := strings.NewReplacer("itemListElement", "", `class="item-tile"`, `class="tile"`, "tile-name", "n", "cost", "c", "tile-link", "l", `id="products"`, `id="grid"`, `class="catalog"`, `class="listing"`).Replace(loadSelectorFixture(t, "catalog-B.html"))
	samples := catalogSamples(t, 3, "catalog-A.html")
	for i := range samples {
		samples[i].HTML = hard
	}
	if _, ok := selector.RelocateItems(samples, *base.Item, sch); ok {
		t.Error("relocated onto a redesign with no class, attribute or wrapper in common — below threshold, must decline (fail-visible: LLM re-synthesis)")
	}
}

// TestRelocateItems_TwoLists — two 24-item lists on the page: no selector
// selects exactly 24 of the right ones by count alone, so relocation
// declines rather than guessing.
func TestRelocateItems_TwoLists(t *testing.T) {
	base := synthCatalogADoc(t)
	b := loadSelectorFixture(t, "catalog-B.html")
	// Duplicate the <ul> under a second wrapper: every candidate now selects 48.
	two := strings.Replace(b, "</section>\n", "</section>\n<section class=\"catalog\"><ul id=\"products2\">\n"+strings.Split(strings.Split(b, `<ul id="products">`)[1], "</ul>")[0]+"</ul>\n</section>\n", 1)
	samples := catalogSamples(t, 3, "catalog-A.html")
	for i := range samples {
		samples[i].HTML = two
	}
	if _, ok := selector.RelocateItems(samples, *base.Item, mustParseCatalog(t, "catalog-schema.yaml")); ok {
		t.Error("relocated onto a page with two 24-item lists; must decline")
	}
}
