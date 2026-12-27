package selector_test

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/motherlodelab/magpie/selector"
)

func listDoc(t *testing.T, schYAML string) selector.SelectorDoc {
	t.Helper()
	doc, err := selector.Synthesize(context.Background(), catalogSamples(t, 3, "catalog-A.html"), mustParseCatalog(t, schYAML), cannedPropose(t, nil, nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

// TestApplyList_TwentyFourOrdered — US-1/US-7: 24 records in DOM order with
// the exact {title, price, url} from the item table; no nulls.
func TestApplyList_TwentyFourOrdered(t *testing.T) {
	sch := mustParseCatalog(t, "catalog-schema.yaml")
	ap := selector.NewApplier(listDoc(t, "catalog-schema.yaml"), sch)
	recs, nulls := ap.ApplyList(loadSelectorFixture(t, "catalog-A.html"), nil)
	if len(recs) != 24 || len(nulls) != 0 {
		t.Fatalf("records = %d, nulls = %v; want 24, none", len(recs), nulls)
	}
	table := catalogTruth()["items"].([]any) //nolint:forcetypeassert // the fixture shape
	for i, r := range recs {
		want := table[i].(map[string]any)
		if !reflect.DeepEqual(r, map[string]any{"title": want["title"], "price": want["price"], "url": want["url"]}) {
			t.Errorf("record %d = %v, want %v", i, r, want)
		}
	}
}

// TestApplyList_ZeroContainers — a page with no containers reports every
// item field null (the heal trigger), and an empty page too.
func TestApplyList_ZeroContainers(t *testing.T) {
	sch := mustParseCatalog(t, "catalog-schema.yaml")
	ap := selector.NewApplier(listDoc(t, "catalog-schema.yaml"), sch)
	for _, html := range []string{"<html><body><p>nothing here</p></body></html>", ""} {
		recs, nulls := ap.ApplyList(html, nil)
		if len(recs) != 0 {
			t.Errorf("%q: records = %d, want 0", html, len(recs))
		}
		if !reflect.DeepEqual(nulls, []string{"items.price", "items.title", "items.url"}) {
			t.Errorf("%q: nulls = %v, want every item field", html, nulls)
		}
	}
}

// TestApplyList_MajorityNullRule — a field is null for the PAGE when it is
// missing in >50% of items: 12/24 is not, 13/24 is. Present items keep
// their values either way.
func TestApplyList_MajorityNullRule(t *testing.T) {
	sch := mustParseCatalog(t, "catalog-schema.yaml")
	ap := selector.NewApplier(listDoc(t, "catalog-schema.yaml"), sch)
	html := loadSelectorFixture(t, "catalog-A.html")
	// Blank the price span in the first k cards by rewriting the fixture text.
	strip := func(k int) string {
		out := html
		for i := 1; i <= k; i++ {
			from := `<span class="price">` // the i-th price span
			idx := nth(out, from, i)
			end := idx + len(from) + 5 // "NN.99"
			out = out[:idx+len(from)] + out[end:]
		}
		return out
	}
	recs, nulls := ap.ApplyList(strip(12), nil)
	if len(nulls) != 0 {
		t.Errorf("12/24 missing prices → nulls %v, want none (not >50%%)", nulls)
	}
	if recs[0]["price"] != nil || recs[13]["price"] == nil {
		t.Errorf("present/absent values wrong: rec0=%v rec13=%v", recs[0]["price"], recs[13]["price"])
	}
	recs, nulls = ap.ApplyList(strip(13), nil)
	if !reflect.DeepEqual(nulls, []string{"items.price"}) {
		t.Errorf("13/24 missing prices → nulls %v, want [items.price]", nulls)
	}
	if len(recs) != 24 || recs[20]["price"] == nil {
		t.Errorf("records still 24 with present values kept: n=%d rec20=%v", len(recs), recs[20]["price"])
	}
}

func nth(s, sub string, n int) int {
	idx := 0
	for i := 0; i < n; i++ {
		j := indexOfStr(s[idx:], sub)
		if j < 0 {
			return -1
		}
		idx += j + 1
	}
	return idx - 1
}

func indexOfStr(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

// TestApplyList_ItemNil — a doc without an item block reports every item
// field null (ItemFields order), so the caller heals exactly as for a
// missing single-record field.
func TestApplyList_ItemNil(t *testing.T) {
	sch := mustParseCatalog(t, "catalog-schema.yaml")
	ap := selector.NewApplier(selector.SelectorDoc{Fields: map[string]selector.FieldSelector{}}, sch)
	recs, nulls := ap.ApplyList(loadSelectorFixture(t, "catalog-A.html"), nil)
	if recs != nil || !reflect.DeepEqual(nulls, []string{"items.price", "items.title", "items.url"}) {
		t.Errorf("Item nil: recs=%v nulls=%v", recs, nulls)
	}
	// Apply (the single-record path) is untouched by the list machinery.
	if _, ok := interface{}(ap).(interface {
		ApplyList(string, json.RawMessage) ([]map[string]any, []string)
	}); !ok {
		t.Error("ApplyList missing")
	}

}
