package selector

import (
	"bytes"
	"encoding/json"

	"github.com/motherlodelab/magpie/extract"

	"github.com/PuerkitoBio/goquery"
)

// Applier serves steady-state pages with 0 LLM calls: one goquery parse per
// page, every field selector applied to the same document.
type Applier struct {
	doc SelectorDoc
	sch *extract.Schema
}

// NewApplier builds an Applier over a cached doc.
func NewApplier(doc SelectorDoc, sch *extract.Schema) *Applier {
	return &Applier{doc: doc, sch: sch}
}

// Apply extracts the record; returns the record plus names of null fields.
func (a *Applier) Apply(html string, sidecar json.RawMessage) (map[string]any, []string) {
	rec := map[string]any{}
	var nulls []string
	gdoc, err := goquery.NewDocumentFromReader(bytes.NewReader([]byte(html)))
	if err != nil {
		nulls = append(nulls, SchemaFields(a.sch)...)
		return rec, nulls
	}
	for _, f := range SchemaFields(a.sch) {
		sel, ok := a.doc.Fields[f]
		if !ok {
			nulls = append(nulls, f) // non-cacheable: caller runs per-page LLM
			continue
		}
		v, found := ExtractFieldValue(gdoc, sidecar, f, sel, a.sch.Hints)
		if !found || v == nil {
			nulls = append(nulls, f)
			continue
		}
		rec[f] = v
	}
	return rec, nulls
}

// Doc returns the underlying selector doc.
func (a *Applier) Doc() SelectorDoc { return a.doc }

// ApplyList extracts one record per container, item fields only (D6).
// nulls names the item fields (as "<arrayprop>.<field>", the Item.Fields
// keys the healer and flushNullRates use) that are null for the PAGE:
// not cached, or missing in >50% of items. Zero containers → every item
// field null (the heal trigger). A doc with no item block → (nil, every
// item field) so the caller heals exactly as for a missing single-record
// field. Apply (the single-record path) is untouched.
func (a *Applier) ApplyList(html string, sidecar json.RawMessage) ([]map[string]any, []string) {
	name, ok := ListProperty(a.sch)
	if !ok {
		return nil, nil
	}
	all := itemFieldKeys(name, ItemFields(a.sch))
	if a.doc.Item == nil {
		return nil, all
	}
	gdoc, err := goquery.NewDocumentFromReader(bytes.NewReader([]byte(html)))
	if err != nil {
		return nil, all
	}
	containers := gdoc.Find(a.doc.Item.Container)
	if containers.Length() == 0 {
		return nil, all
	}
	fields := ItemFields(a.sch)
	recs := make([]map[string]any, 0, containers.Length())
	missing := map[string]int{}
	containers.Each(func(_ int, c *goquery.Selection) {
		rec := map[string]any{}
		for _, f := range fields {
			key := name + "." + f
			sel, cached := a.doc.Item.Fields[key]
			if !cached {
				continue
			}
			v, found := extractFieldValueIn(c, sidecar, key, sel, a.sch.Hints)
			if !found || v == nil {
				missing[key]++
				continue
			}
			rec[f] = v
		}
		recs = append(recs, rec)
	})
	var nulls []string
	for _, key := range all {
		if _, cached := a.doc.Item.Fields[key]; !cached || missing[key]*2 > len(recs) {
			nulls = append(nulls, key)
		}
	}
	return recs, nulls
}

// itemFieldKeys renders item fields as their Item.Fields keys, sorted.
func itemFieldKeys(name string, fields []string) []string {
	out := make([]string, len(fields))
	for i, f := range fields {
		out[i] = name + "." + f
	}
	return out
}
