package crawl

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/motherlodelab/magpie/core"
	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/selector"
)

// domainState holds per-domain cache/heal runtime. mu serializes the
// extract workers sharing a domain (doc map + healer + flush counter).
type domainState struct {
	mu          sync.Mutex
	doc         selector.SelectorDoc
	loaded      bool
	healer      *selector.Healer
	cachedPages int // pages served from cache since last null-rate flush
}

// tryRelocate is the zero-LLM heal middle step: for each triggered field
// with a persisted fingerprint, re-find the element on retained new-
// template samples and validate against truth already paid for. Returns
// the fields still needing synthesis.
func (c *crawlContext) tryRelocate(st *domainState, domain string, triggered []string) []string {
	samples := st.healer.Samples()
	if len(samples) == 0 {
		return triggered
	}
	// The list branch runs BEFORE the fingerprint guard: a pure list doc
	// has no top-level Fields/Fingerprints at all.
	if len(st.doc.Items) > 0 {
		listProps := selector.ListProperties(c.opts.Schema)
		relocatedAll := true
		updated := make(map[string]*selector.ItemSelector, len(st.doc.Items))
		for _, lp := range listProps {
			oldIt := st.doc.Items[lp]
			if oldIt == nil {
				relocatedAll = false
				break
			}
			item, ok := selector.RelocateItemsFor(samples, *oldIt, lp, c.opts.Schema)
			if !ok {
				relocatedAll = false
				break
			}
			updated[lp] = &item
		}
		if relocatedAll && len(updated) > 0 {
			st.doc.Items = updated
			if len(listProps) == 1 {
				st.doc.Item = updated[listProps[0]]
			}
			c.persistDoc(st, domain, len(samples))
			c.recordHeal(domain, "")
			if !core.JSONLogging() {
				fmt.Fprintln(os.Stderr, "warning: selector: list container relocated without LLM")
			}
			return c.withoutItemKeys(triggered)
		}
		return triggered
	}
	if st.doc.Item != nil {
		if item, ok := selector.RelocateItems(samples, *st.doc.Item, c.opts.Schema); ok {
			st.doc.Item = &item
			c.persistDoc(st, domain, len(samples))
			c.recordHeal(domain, "")
			if !core.JSONLogging() {
				fmt.Fprintln(os.Stderr, "warning: selector: list container relocated without LLM")
			}
			return c.withoutItemKeys(triggered)
		}
		return triggered
	}
	if len(st.doc.Fingerprints) == 0 {
		return triggered
	}
	changed := false
	remaining := triggered[:0]
	for _, f := range triggered {
		sel, ok := st.doc.Fields[f]
		fp, fpOK := st.doc.Fingerprints[f]
		if !ok || !fpOK || sel.Type != "css" || c.opts.Schema.Hints.Multiple[f] {
			remaining = append(remaining, f)
			continue
		}
		newSel, newFP, ok := selector.Relocate(samples, f, sel, fp, c.opts.Schema)
		if !ok {
			remaining = append(remaining, f)
			continue
		}
		if st.doc.Fingerprints == nil {
			st.doc.Fingerprints = map[string]selector.ElementFP{}
		}
		st.doc.Fields[f] = newSel
		st.doc.Fingerprints[f] = newFP
		changed = true
		if !core.JSONLogging() {
			fmt.Fprintf(os.Stderr, "warning: selector: field %q relocated without LLM\n", f)
		}
	}
	if changed {
		c.persistDoc(st, domain, len(samples))
		c.recordHeal(domain, "")
	}
	return remaining
}

// persistDoc writes the live doc back to the cache (warn-only).
func (c *crawlContext) persistDoc(st *domainState, domain string, samples int) {
	if raw, err := json.Marshal(st.doc); err == nil {
		if perr := c.db.PutSelectors(domain, c.schemaHash, string(raw), samples); perr != nil {
			fmt.Fprintf(os.Stderr, "warning: cache selectors: %v\n", perr)
		}
	}
}

// withoutItemKeys drops every list property's item keys ("<name>.<field>")
// from a triggered list — a relocated/rebuilt item block healed them all.
func (c *crawlContext) withoutItemKeys(triggered []string) []string {
	listProps := selector.ListProperties(c.opts.Schema)
	if len(listProps) == 0 {
		return triggered
	}
	var out []string
	for _, k := range triggered {
		isItem := false
		for _, name := range listProps {
			if strings.HasPrefix(k, name+".") {
				isItem = true
				break
			}
		}
		if !isItem {
			out = append(out, k)
		}
	}
	return out
}

// healField re-synthesizes triggered fields only (full template when ≥50%
// broken), merging into the live doc so healthy fields serve throughout.
func (c *crawlContext) healField(ctx context.Context, st *domainState, domain, pageURL, html, md string, sidecar json.RawMessage, triggered []string) {
	// Zero-LLM relocation first; only fields it declines pay for synthesis.
	triggered = c.tryRelocate(st, domain, triggered)
	if len(triggered) == 0 {
		return
	}
	// A declined LIST-doc heal never falls through to the single-record
	// Synthesize (item keys would land in the top-level Fields map): one
	// heal synth for the triggering page, then item blocks are rebuilt
	// from ALL retained samples — replaced, or cleared when nothing
	// validates. Later pages run at 0 LLM.
	if listProps := selector.ListProperties(c.opts.Schema); len(listProps) > 0 && c.hasAnyItemKeys(triggered, listProps) {
		if res, err := c.extractOne(ctx, md, sidecar, "synth", "heal sample: "+pageURL); err == nil {
			if validRequired(res.Record, c.required) && listRetainedAll(res.Record, listProps) {
				st.healer.Retain(selector.SynthSample{URL: pageURL, HTML: html, Sidecar: sidecar, Truth: res.Record})
			}
		}
		itemsMap := map[string]*selector.ItemSelector{}
		anyOK := false
		for _, name := range listProps {
			item, err := selector.SynthesizeItemsFor(ctx, st.healer.Samples(), c.opts.Schema, name, c.opts.Propose)
			if err == nil {
				anyOK = true
				if item != nil {
					itemsMap[name] = item
				}
			}
		}
		if anyOK {
			if len(itemsMap) > 0 {
				st.doc.Items = itemsMap
			} else {
				st.doc.Items = nil
			}
			if len(listProps) == 1 {
				st.doc.Item = itemsMap[listProps[0]] // nil clears a block that no longer validates
			}
			c.recordHeal(domain, pageURL)
		}
		c.persistDoc(st, domain, len(st.healer.Samples()))
		triggered = c.withoutItemKeys(triggered)
		if len(triggered) == 0 {
			return
		}
	}
	// Fresh ground truth on the current (new-template) page.
	if res, err := c.extractOne(ctx, md, sidecar, "synth", "heal sample: "+pageURL); err == nil {
		if validRequired(res.Record, requiredFields(c.opts.Schema)) {
			st.healer.Retain(selector.SynthSample{URL: pageURL, HTML: html, Sidecar: sidecar, Truth: res.Record})
		}
	}
	samples := st.healer.Samples()
	if len(samples) == 0 {
		return
	}
	only := triggered
	if selector.FullResynth(len(st.doc.Fields), len(triggered)) {
		only = nil // ≥50% broken → full redesign
	}
	doc, err := selector.Synthesize(ctx, samples, c.opts.Schema, c.opts.Propose, only)
	if err != nil {
		return
	}
	if only == nil {
		for f, sel := range doc.Fields {
			st.doc.Fields[f] = sel
		}
		for f, fp := range doc.Fingerprints {
			if st.doc.Fingerprints == nil {
				st.doc.Fingerprints = map[string]selector.ElementFP{}
			}
			st.doc.Fingerprints[f] = fp
		}
	} else {
		for _, f := range only {
			if sel, ok := doc.Fields[f]; ok {
				st.doc.Fields[f] = sel
				if fp, ok := doc.Fingerprints[f]; ok { // keep both maps in sync
					if st.doc.Fingerprints == nil {
						st.doc.Fingerprints = map[string]selector.ElementFP{}
					}
					st.doc.Fingerprints[f] = fp
				} else {
					delete(st.doc.Fingerprints, f)
				}
			} else {
				delete(st.doc.Fields, f) // still failing → per-page LLM
				delete(st.doc.Fingerprints, f)
			}
		}
	}
	c.persistDoc(st, domain, len(samples))
	c.recordHeal(domain, pageURL)
}

// hasAnyItemKeys reports whether any triggered key belongs to any list property.
func (c *crawlContext) hasAnyItemKeys(triggered, listProps []string) bool {
	for _, k := range triggered {
		for _, name := range listProps {
			if strings.HasPrefix(k, name+".") {
				return true
			}
		}
	}
	return false
}

// listRetained is the single-list retention rule (D8): validRequired AND ≥1 item.
func listRetained(rec map[string]any, name string) bool {
	items, ok := rec[name].([]any)
	return ok && len(items) > 0
}

// listRetainedAll requires ≥1 item for every top-level list property.
func listRetainedAll(rec map[string]any, listProps []string) bool {
	for _, name := range listProps {
		if !listRetained(rec, name) {
			return false
		}
	}
	return true
}

// projectItems turns an LLM record's list property into the page's item
// records — both LLM paths project so the sink and csv see items, never
// the array.
func projectItems(rec map[string]any, name string) []map[string]any {
	arr, ok := rec[name].([]any)
	if !ok {
		return nil
	}
	out := make([]map[string]any, 0, len(arr))
	for _, e := range arr {
		if m, ok := e.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// flushNullRates persists current null rates into fields_json.
// ponytail: a crash loses ≤25 pages of stats (ceiling = slightly stale
// trigger after --resume — self-corrects within 25 pages).
func (c *crawlContext) flushNullRates(st *domainState, domain string) {
	for f, sel := range st.doc.Fields {
		sel.NullRate = st.healer.NullRate(f)
		st.doc.Fields[f] = sel
	}
	if len(st.doc.Items) > 0 {
		for _, it := range st.doc.Items {
			flushItemNullRates(st.healer, it)
		}
	} else if st.doc.Item != nil { // item-field rates persist too (D11)
		flushItemNullRates(st.healer, st.doc.Item)
	}
	c.persistDoc(st, domain, st.doc.SamplesUsed)
}

func flushItemNullRates(h *selector.Healer, it *selector.ItemSelector) {
	if it == nil {
		return
	}
	for f, sel := range it.Fields {
		sel.NullRate = h.NullRate(f)
		it.Fields[f] = sel
	}
	for _, sub := range it.SubItems {
		flushItemNullRates(h, sub)
	}
}

// hasNonCacheable reports whether a cached doc leaves any field to the
// LLM. List-aware: every array property is served by its item block (and
// nested sub-items), top-level scalars by Fields.
func hasNonCacheable(docJSON string, sch *extract.Schema) bool {
	var doc selector.SelectorDoc
	if err := json.Unmarshal([]byte(docJSON), &doc); err != nil {
		return true
	}
	listProps := selector.ListProperties(sch)
	listSet := make(map[string]bool, len(listProps))
	for _, lp := range listProps {
		listSet[lp] = true
		var it *selector.ItemSelector
		if doc.Items != nil {
			it = doc.Items[lp]
		}
		if it == nil && len(listProps) == 1 {
			it = doc.Item
		}
		if it == nil {
			return true
		}
		subProps := selector.SubListProperties(sch, lp)
		subSet := make(map[string]bool, len(subProps))
		for _, sp := range subProps {
			subSet[sp] = true
		}
		for _, f := range selector.ItemFieldsFor(sch, lp) {
			if subSet[f] {
				continue
			}
			if _, ok := it.Fields[lp+"."+f]; !ok {
				return true
			}
		}
		for _, sp := range subProps {
			var sub *selector.ItemSelector
			if it.SubItems != nil {
				sub = it.SubItems[sp]
			}
			if sub == nil {
				return true
			}
			for _, sf := range selector.ItemFieldsFor(sch, lp+"."+sp) {
				if _, ok := sub.Fields[lp+"."+sp+"."+sf]; !ok {
					return true
				}
			}
		}
	}
	for _, f := range selector.SchemaFields(sch) {
		if listSet[f] {
			continue
		}
		if _, ok := doc.Fields[f]; !ok {
			return true
		}
	}
	return false
}

func requiredFields(sch *extract.Schema) []string {
	obj, ok := sch.Raw.(map[string]any)
	if !ok {
		return nil
	}
	req, ok := obj["required"].([]any)
	if !ok {
		return nil
	}
	var out []string
	for _, r := range req {
		if s, ok := r.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func validRequired(rec map[string]any, required []string) bool {
	for _, f := range required {
		if v, ok := rec[f]; !ok || v == nil {
			return false
		}
	}
	return true
}
