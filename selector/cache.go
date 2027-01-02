package selector

import (
	"bytes"
	"encoding/json"
	"sort"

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
	itemSel := a.itemSelectorFor(name)
	if itemSel == nil {
		return nil, all
	}
	gdoc, err := goquery.NewDocumentFromReader(bytes.NewReader([]byte(html)))
	if err != nil {
		return nil, all
	}
	containers := gdoc.Find(itemSel.Container)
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
			sel, cached := itemSel.Fields[key]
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
		if _, cached := itemSel.Fields[key]; !cached || missing[key]*2 > len(recs) {
			nulls = append(nulls, key)
		}
	}
	return recs, nulls
}

// itemSelectorFor resolves the cached ItemSelector for a top-level list
// property, supporting both v4 doc.Items and v3 legacy doc.Item.
func (a *Applier) itemSelectorFor(prop string) *ItemSelector {
	if a.doc.Items != nil {
		if sel, ok := a.doc.Items[prop]; ok && sel != nil {
			return sel
		}
	}
	if a.doc.Item != nil {
		if single, ok := ListProperty(a.sch); ok && single == prop {
			return a.doc.Item
		}
	}
	return nil
}

// ApplyAll extracts top-level scalars, all top-level array-of-objects
// properties, and any depth-2 nested SubItems in a single goquery parse.
// Returns the merged record object plus sorted dot-paths of any missing or
// uncached fields (e.g. "title", "products.name", "products.variants.sku")
// for targeted per-field LLM fallback.
func (a *Applier) ApplyAll(html string, sidecar json.RawMessage) (map[string]any, []string) {
	rec := map[string]any{}
	missSet := map[string]bool{}
	addMissing := func(path string) { missSet[path] = true }

	listProps := ListProperties(a.sch)
	listSet := make(map[string]bool, len(listProps))
	for _, lp := range listProps {
		listSet[lp] = true
	}

	gdoc, err := goquery.NewDocumentFromReader(bytes.NewReader([]byte(html)))
	if err != nil {
		for _, f := range SchemaFields(a.sch) {
			if !listSet[f] {
				addMissing(f)
			}
		}
		for _, lp := range listProps {
			for _, k := range allLeafItemKeys(a.sch, lp) {
				addMissing(k)
			}
		}
		return rec, sortedKeys(missSet)
	}

	// 1. Top-level scalar fields.
	for _, f := range SchemaFields(a.sch) {
		if listSet[f] {
			continue
		}
		sel, ok := a.doc.Fields[f]
		if !ok {
			addMissing(f)
			continue
		}
		v, found := ExtractFieldValue(gdoc, sidecar, f, sel, a.sch.Hints)
		if !found || v == nil {
			addMissing(f)
			continue
		}
		rec[f] = v
	}

	// 2. Every top-level array-of-objects property (and depth-2 SubItems).
	for _, lp := range listProps {
		itemSel := a.itemSelectorFor(lp)
		if itemSel == nil {
			for _, k := range allLeafItemKeys(a.sch, lp) {
				addMissing(k)
			}
			continue
		}
		containers := gdoc.Find(itemSel.Container)
		if containers.Length() == 0 {
			for _, k := range allLeafItemKeys(a.sch, lp) {
				addMissing(k)
			}
			continue
		}

		subProps := SubListProperties(a.sch, lp)
		subSet := make(map[string]bool, len(subProps))
		for _, sp := range subProps {
			subSet[sp] = true
		}
		var scalarFields []string
		for _, f := range ItemFieldsFor(a.sch, lp) {
			if !subSet[f] {
				scalarFields = append(scalarFields, f)
			}
		}

		arr := make([]any, 0, containers.Length())
		fieldMiss := map[string]int{}
		subFieldMiss := map[string]int{}
		subItemTotals := map[string]int{}
		subEmptyParents := map[string]int{}

		containers.Each(func(_ int, c *goquery.Selection) {
			itemRec := map[string]any{}
			for _, f := range scalarFields {
				key := lp + "." + f
				sel, cached := itemSel.Fields[key]
				if !cached {
					continue
				}
				v, found := extractFieldValueIn(c, sidecar, key, sel, a.sch.Hints)
				if !found || v == nil {
					fieldMiss[key]++
					continue
				}
				itemRec[f] = v
			}
			for _, sp := range subProps {
				subPath := lp + "." + sp
				var subSel *ItemSelector
				if itemSel.SubItems != nil {
					subSel = itemSel.SubItems[sp]
				}
				if subSel == nil {
					continue
				}
				subConts := c.Find(subSel.Container)
				if subConts.Length() == 0 {
					subEmptyParents[subPath]++
					itemRec[sp] = []any{}
					continue
				}
				subFields := ItemFieldsFor(a.sch, subPath)
				subArr := make([]any, 0, subConts.Length())
				subConts.Each(func(_ int, sc *goquery.Selection) {
					subRec := map[string]any{}
					subItemTotals[subPath]++
					for _, sf := range subFields {
						key := subPath + "." + sf
						sel, cached := subSel.Fields[key]
						if !cached {
							continue
						}
						v, found := extractFieldValueIn(sc, sidecar, key, sel, a.sch.Hints)
						if !found || v == nil {
							subFieldMiss[key]++
							continue
						}
						subRec[sf] = v
					}
					subArr = append(subArr, subRec)
				})
				itemRec[sp] = subArr
			}
			arr = append(arr, itemRec)
		})

		rec[lp] = arr

		for _, f := range scalarFields {
			key := lp + "." + f
			if _, cached := itemSel.Fields[key]; !cached || fieldMiss[key]*2 > len(arr) {
				addMissing(key)
			}
		}
		for _, sp := range subProps {
			subPath := lp + "." + sp
			subFields := ItemFieldsFor(a.sch, subPath)
			var subSel *ItemSelector
			if itemSel.SubItems != nil {
				subSel = itemSel.SubItems[sp]
			}
			if subSel == nil || subEmptyParents[subPath]*2 > len(arr) {
				for _, sf := range subFields {
					addMissing(subPath + "." + sf)
				}
				continue
			}
			totalSub := subItemTotals[subPath]
			for _, sf := range subFields {
				key := subPath + "." + sf
				if _, cached := subSel.Fields[key]; !cached || (totalSub > 0 && subFieldMiss[key]*2 > totalSub) {
					addMissing(key)
				}
			}
		}
	}

	out := sortedKeys(missSet)
	sort.Strings(out)
	return rec, out
}

func allLeafItemKeys(sch *extract.Schema, lp string) []string {
	subProps := SubListProperties(sch, lp)
	subSet := make(map[string]bool, len(subProps))
	for _, sp := range subProps {
		subSet[sp] = true
	}
	var out []string
	for _, f := range ItemFieldsFor(sch, lp) {
		if !subSet[f] {
			out = append(out, lp+"."+f)
		}
	}
	for _, sp := range subProps {
		subPath := lp + "." + sp
		for _, sf := range ItemFieldsFor(sch, subPath) {
			out = append(out, subPath+"."+sf)
		}
	}
	sort.Strings(out)
	return out
}

// itemFieldKeys renders item fields as their Item.Fields keys, sorted.
func itemFieldKeys(name string, fields []string) []string {
	out := make([]string, len(fields))
	for i, f := range fields {
		out[i] = name + "." + f
	}
	return out
}
