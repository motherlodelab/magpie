package selector

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/extract"

	"github.com/PuerkitoBio/goquery"
)

// maxTrimBytes caps the item-field proposal payload (MaxTokens in chars/4).
const maxTrimBytes = clean.MaxTokens * 4

// The list path of Synthesize (D4): a schema with one array-of-objects
// property synthesizes a CONTAINER selector (the repeating element) plus
// per-item field selectors resolved INSIDE each container. Count
// agreement is the structural signal for repetition; per-item canonical
// equality is the truth check. Split from synth.go at that seam.

// listSample is a usable sample: its truth carries a non-empty []any of
// objects under the list property, and the page parsed.
type listSample struct {
	s     SynthSample
	doc   *goquery.Document
	items []map[string]any
}

// synthesizeItems builds the Item block for a single-list schema, or nil when no
// repeating container validates (per-page LLM, never silently cached).
func synthesizeItems(ctx context.Context, samples []SynthSample, sch *extract.Schema, propose ProposeFunc) (*ItemSelector, error) {
	name, ok := ListProperty(sch)
	if !ok {
		return nil, nil
	}
	return synthesizeItemsFor(ctx, samples, sch, name, propose)
}

// synthesizeItemsFor builds the ItemSelector (including depth-2 SubItems) for
// one top-level array-of-objects property.
func synthesizeItemsFor(ctx context.Context, samples []SynthSample, sch *extract.Schema, name string, propose ProposeFunc) (*ItemSelector, error) {
	allFields := ItemFieldsFor(sch, name)
	if len(allFields) == 0 {
		return nil, nil
	}
	subProps := SubListProperties(sch, name)
	subSet := make(map[string]bool, len(subProps))
	for _, sp := range subProps {
		subSet[sp] = true
	}
	var fields []string
	for _, f := range allFields {
		if !subSet[f] {
			fields = append(fields, f)
		}
	}

	var us []listSample
	for _, s := range samples {
		arr, ok := s.Truth[name].([]any)
		if !ok || len(arr) == 0 {
			continue
		}
		items := make([]map[string]any, 0, len(arr))
		for _, e := range arr {
			if m, ok := e.(map[string]any); ok {
				items = append(items, m)
			}
		}
		if len(items) == 0 {
			continue
		}
		doc, err := goquery.NewDocumentFromReader(strings.NewReader(s.HTML))
		if err != nil {
			continue
		}
		us = append(us, listSample{s: s, doc: doc, items: items})
	}
	if len(us) == 0 {
		warnf("selector: list property %q: no sample carries items; per-page LLM extraction (not cached)", name)
		return nil, nil
	}

	// 1. The container: the hint first, else the emitForDoc enumeration of
	//    ancestors above nodes holding an item-field needle (deepest first).
	var cands []string
	seen := map[string]bool{}
	add := func(c string) {
		if !seen[c] {
			seen[c] = true
			cands = append(cands, c)
		}
	}
	itemHint := sch.Hints.ItemSelectors[name]
	if itemHint == "" && len(ListProperties(sch)) == 1 {
		itemHint = sch.Hints.ItemSelector
	}
	if itemHint != "" {
		add(itemHint)
	}
	for _, u := range us {
		for _, f := range fields {
			nd, ok := truthNeedle(u.items[0][f])
			if !ok {
				continue
			}
			for _, c := range emitForDoc(u.doc, nd) {
				add(c)
			}
		}
		// If all fields are nested arrays (or to help find containers), also seed from sub-item needles.
		if len(fields) == 0 {
			for _, sp := range subProps {
				subArr, _ := u.items[0][sp].([]any)
				if len(subArr) == 0 {
					continue
				}
				if subObj, ok := subArr[0].(map[string]any); ok {
					for _, sf := range ItemFieldsFor(sch, name+"."+sp) {
						if nd, ok := truthNeedle(subObj[sf]); ok {
							for _, c := range emitForDoc(u.doc, nd) {
								add(c)
							}
						}
					}
				}
			}
		}
	}
	// Count agreement alone is not enough: an inner element (the h3) can
	// repeat 24× too, and scoped to it the sibling fields are unreachable.
	// The container is the first count-agreeing candidate under which EVERY
	// item field resolves per item (and every sub-list has a matching
	// sub-container when sub-lists exist); the first count-agreeing one is
	// the fallback (its misses go to propose).
	var container, bestContainer string
	bestScore := -1
	for _, c := range cands {
		countOK := true
		for _, u := range us {
			if u.doc.Find(c).Length() != len(u.items) {
				countOK = false
				break
			}
		}
		if !countOK {
			continue
		}
		matched := 0
		for _, f := range fields {
			key := name + "." + f
			if hint, ok := sch.Hints.CSSHint[key]; ok && hint != "" {
				sel := FieldSelector{Type: "css", Expr: hint, Regex: sch.Hints.Regex[key], Coerce: sch.Hints.Coerce[key]}
				if itemFieldAgreement(us, c, key, f, sel, sch) >= need(len(us)) {
					matched++
					continue
				}
			}
			if _, ok := heuristicItemField(us, c, name, f, key, sch); ok {
				matched++
			}
		}
		subMatched := 0
		for _, sp := range subProps {
			if subContainerFor(us, c, name, sp, sch) != "" {
				subMatched++
			}
		}
		total := matched + subMatched
		if total > bestScore {
			bestScore = total
			bestContainer = c
		}
		if matched == len(fields) && subMatched == len(subProps) {
			container = c
			break
		}
	}
	if container == "" {
		container = bestContainer
	}
	if container == "" {
		if itemHint != "" {
			warnf("item_selector %q for list property %q failed count agreement; no repeating container found; per-page LLM extraction (not cached)", itemHint, name)
		} else {
			warnf("selector: list property %q: no repeating container with count agreement; per-page LLM extraction (not cached)", name)
		}
		return nil, nil
	}

	// 2. Item fields: css_hint first (mirroring synth.go), then emitForSel
	//    candidates over the nodes inside the first container holding the
	//    first item's needle, validated scoped and per item across every sample.
	item := &ItemSelector{Container: container, Fields: map[string]FieldSelector{}, FieldFPs: map[string]ElementFP{}}
	var missing []string
	for _, f := range fields {
		key := name + "." + f
		if hint, ok := sch.Hints.CSSHint[key]; ok && hint != "" {
			sel := FieldSelector{Type: "css", Expr: hint, Regex: sch.Hints.Regex[key], Coerce: sch.Hints.Coerce[key]}
			if itemFieldAgreement(us, container, key, f, sel, sch) >= need(len(us)) {
				item.Fields[key] = sel
				continue
			}
			warnf("css_hint %q for item field %q failed validation; falling through to heuristic", hint, key)
		}
		if sel, ok := heuristicItemField(us, container, name, f, key, sch); ok {
			item.Fields[key] = sel
			continue
		}
		missing = append(missing, f)
	}
	// 3. LLM proposal, last resort — fields named "<arrayprop>.<field>",
	//    the first container's trimmed HTML as the payload.
	if len(missing) > 0 {
		names := make([]string, len(missing))
		for i, f := range missing {
			names[i] = name + "." + f
		}
		if propose == nil {
			warnf("selector: item fields %v have no validating selector and no proposer; non-cacheable", names)
		} else {
			got, err := propose(ctx, names, trimmedContainer(us[0].doc.Find(container).First()))
			if err != nil {
				return nil, fmt.Errorf("selector: propose: %w", err)
			}
			for _, f := range missing {
				key := name + "." + f
				sel := FieldSelector{Type: "css", Expr: got[key], Regex: sch.Hints.Regex[key], Coerce: sch.Hints.Coerce[key]}
				if sel.Expr == "" {
					continue
				}
				if itemFieldAgreement(us, container, key, f, sel, sch) >= need(len(us)) {
					item.Fields[key] = sel
				}
			}
		}
	}
	// 4. Fingerprints from the first container on the newest sample where
	//    the container hits.
	for i := len(us) - 1; i >= 0; i-- {
		first := us[i].doc.Find(container).First()
		if first.Length() == 0 {
			continue
		}
		item.ContainerFP = instanceAgnosticFP(us[i].doc.Find(container))
		for key, sel := range item.Fields {
			if n := first.Find(sel.Expr).First(); n.Length() > 0 {
				item.FieldFPs[key] = fingerprintNode(n)
			}
		}
		break
	}
	var nonCacheable []string
	for _, f := range fields {
		if _, ok := item.Fields[name+"."+f]; !ok {
			nonCacheable = append(nonCacheable, f)
		}
	}
	if len(nonCacheable) > 0 {
		warnf("selector: item fields %v below agreement threshold; per-page LLM fill (not cached)", nonCacheable)
	}

	// 5. Depth-2 nested array-of-objects properties (SubItems).
	for _, sp := range subProps {
		subItem, err := synthesizeSubItems(ctx, us, container, name, sp, sch, propose)
		if err != nil {
			return nil, err
		}
		if subItem != nil {
			if item.SubItems == nil {
				item.SubItems = map[string]*ItemSelector{}
			}
			item.SubItems[sp] = subItem
		}
	}
	return item, nil
}

type subListPair struct {
	sampleIdx int
	parentEl  *goquery.Selection
	sidecar   []byte
	subItems  []map[string]any
}

func buildSubListPairs(us []listSample, parentContainer, subProp string) []subListPair {
	var pairs []subListPair
	for si, u := range us {
		conts := u.doc.Find(parentContainer)
		if conts.Length() != len(u.items) {
			continue
		}
		for i, it := range u.items {
			arr, ok := it[subProp].([]any)
			if !ok || len(arr) == 0 {
				continue
			}
			subItems := make([]map[string]any, 0, len(arr))
			for _, e := range arr {
				if m, ok := e.(map[string]any); ok {
					subItems = append(subItems, m)
				}
			}
			if len(subItems) == 0 {
				continue
			}
			pairs = append(pairs, subListPair{
				sampleIdx: si,
				parentEl:  conts.Eq(i),
				sidecar:   u.s.Sidecar,
				subItems:  subItems,
			})
		}
	}
	return pairs
}

func emitForScope(scope *goquery.Selection, needle string) []string {
	var nodes []candNode
	scope.Find("*").Each(func(_ int, s *goquery.Selection) {
		if !strings.Contains(s.Text(), needle) {
			return
		}
		nodes = append(nodes, candNode{sel: s, depth: s.Parents().Length()})
	})
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].depth > nodes[j].depth })
	scopeNode := scope.Get(0)
	var out []string
	seen := map[string]bool{}
	for _, nd := range nodes {
		s := nd.sel
		for up := 0; up <= 4 && s.Length() > 0; up++ {
			if s.Get(0) == scopeNode {
				break
			}
			for _, c := range emitForSel(s) {
				if !seen[c] {
					seen[c] = true
					out = append(out, c)
				}
			}
			s = s.Parent()
		}
	}
	return out
}

func subContainerFor(us []listSample, parentContainer, parentProp, subProp string, sch *extract.Schema) string {
	subPath := parentProp + "." + subProp
	subFields := ItemFieldsFor(sch, subPath)
	pairs := buildSubListPairs(us, parentContainer, subProp)
	if len(pairs) == 0 {
		return ""
	}
	var cands []string
	seen := map[string]bool{}
	add := func(c string) {
		if c != "" && !seen[c] {
			seen[c] = true
			cands = append(cands, c)
		}
	}
	add(sch.Hints.ItemSelectors[subPath])
	for _, p := range pairs {
		for _, sf := range subFields {
			if nd, ok := truthNeedle(p.subItems[0][sf]); ok {
				for _, c := range emitForScope(p.parentEl, nd) {
					add(c)
				}
			}
		}
	}
	var bestContainer string
	bestScore := -1
	for _, c := range cands {
		countOK := true
		for _, p := range pairs {
			if p.parentEl.Find(c).Length() != len(p.subItems) {
				countOK = false
				break
			}
		}
		if !countOK {
			continue
		}
		matched := 0
		for _, sf := range subFields {
			key := subPath + "." + sf
			if hint, ok := sch.Hints.CSSHint[key]; ok && hint != "" {
				sel := FieldSelector{Type: "css", Expr: hint, Regex: sch.Hints.Regex[key], Coerce: sch.Hints.Coerce[key]}
				if subItemFieldAgreement(pairs, c, key, sf, sel, sch) == len(pairs) {
					matched++
					continue
				}
			}
			if _, ok := heuristicSubItemField(pairs, c, sf, key, sch); ok {
				matched++
			}
		}
		if matched > bestScore {
			bestScore = matched
			bestContainer = c
		}
		if matched == len(subFields) {
			return c
		}
	}
	return bestContainer
}

func synthesizeSubItems(ctx context.Context, us []listSample, parentContainer, parentProp, subProp string, sch *extract.Schema, propose ProposeFunc) (*ItemSelector, error) {
	subPath := parentProp + "." + subProp
	subFields := ItemFieldsFor(sch, subPath)
	pairs := buildSubListPairs(us, parentContainer, subProp)
	if len(pairs) == 0 {
		return nil, nil
	}
	subContainer := subContainerFor(us, parentContainer, parentProp, subProp, sch)
	if subContainer == "" {
		warnf("selector: nested list %q: no repeating sub-container with count agreement; per-page LLM extraction (not cached)", subPath)
		return nil, nil
	}

	subItem := &ItemSelector{Container: subContainer, Fields: map[string]FieldSelector{}, FieldFPs: map[string]ElementFP{}}
	var missing []string
	for _, sf := range subFields {
		key := subPath + "." + sf
		if hint, ok := sch.Hints.CSSHint[key]; ok && hint != "" {
			sel := FieldSelector{Type: "css", Expr: hint, Regex: sch.Hints.Regex[key], Coerce: sch.Hints.Coerce[key]}
			if subItemFieldAgreement(pairs, subContainer, key, sf, sel, sch) == len(pairs) {
				subItem.Fields[key] = sel
				continue
			}
			warnf("css_hint %q for nested field %q failed validation; falling through to heuristic", hint, key)
		}
		if sel, ok := heuristicSubItemField(pairs, subContainer, sf, key, sch); ok {
			subItem.Fields[key] = sel
			continue
		}
		missing = append(missing, sf)
	}
	if len(missing) > 0 && propose != nil {
		names := make([]string, len(missing))
		for i, sf := range missing {
			names[i] = subPath + "." + sf
		}
		got, err := propose(ctx, names, trimmedContainer(pairs[0].parentEl.Find(subContainer).First()))
		if err != nil {
			return nil, fmt.Errorf("selector: propose: %w", err)
		}
		for _, sf := range missing {
			key := subPath + "." + sf
			sel := FieldSelector{Type: "css", Expr: got[key], Regex: sch.Hints.Regex[key], Coerce: sch.Hints.Coerce[key]}
			if sel.Expr == "" {
				continue
			}
			if subItemFieldAgreement(pairs, subContainer, key, sf, sel, sch) == len(pairs) {
				subItem.Fields[key] = sel
			}
		}
	}

	for i := len(pairs) - 1; i >= 0; i-- {
		conts := pairs[i].parentEl.Find(subContainer)
		first := conts.First()
		if first.Length() == 0 {
			continue
		}
		subItem.ContainerFP = instanceAgnosticFP(conts)
		for key, sel := range subItem.Fields {
			if n := first.Find(sel.Expr).First(); n.Length() > 0 {
				subItem.FieldFPs[key] = fingerprintNode(n)
			}
		}
		break
	}
	return subItem, nil
}

func heuristicSubItemField(pairs []subListPair, subContainer, sf, key string, sch *extract.Schema) (FieldSelector, bool) {
	nd, ok := truthNeedle(pairs[0].subItems[0][sf])
	if !ok {
		return FieldSelector{}, false
	}
	var nodes []*goquery.Selection
	pairs[0].parentEl.Find(subContainer).First().Find("*").Each(func(_ int, s *goquery.Selection) {
		if strings.Contains(s.Text(), nd) {
			nodes = append(nodes, s)
		}
	})
	sort.SliceStable(nodes, func(i, j int) bool { return nodes[i].Parents().Length() > nodes[j].Parents().Length() })
	sel := FieldSelector{Type: "css", Regex: sch.Hints.Regex[key], Coerce: sch.Hints.Coerce[key]}
	seen := map[string]bool{}
	for _, n := range nodes {
		for _, c := range emitForSel(n) {
			if seen[c] {
				continue
			}
			seen[c] = true
			sel.Expr = c
			if subItemFieldAgreement(pairs, subContainer, key, sf, sel, sch) == len(pairs) {
				return sel, true
			}
		}
	}
	return FieldSelector{}, false
}

func subItemFieldAgreement(pairs []subListPair, subContainer, key, sf string, sel FieldSelector, sch *extract.Schema) int {
	hits := 0
	for _, p := range pairs {
		conts := p.parentEl.Find(subContainer)
		if conts.Length() != len(p.subItems) {
			continue
		}
		ok := true
		for i := range p.subItems {
			want := p.subItems[i][sf]
			if want == nil {
				continue
			}
			got, found := extractFieldValueIn(conts.Eq(i), p.sidecar, key, sel, sch.Hints)
			if !found || got == nil || CanonicalJSON(got) != CanonicalJSON(want) {
				ok = false
				break
			}
		}
		if ok {
			hits++
		}
	}
	return hits
}

// heuristicItemField picks the first emitForSel candidate (over nodes in
// the first container holding the first item's needle) that agrees per
// item on at least need(n) samples.
func heuristicItemField(us []listSample, container, name, f, key string, sch *extract.Schema) (FieldSelector, bool) {
	nd, ok := truthNeedle(us[0].items[0][f])
	if !ok {
		return FieldSelector{}, false
	}
	var nodes []*goquery.Selection
	us[0].doc.Find(container).First().Find("*").Each(func(_ int, s *goquery.Selection) {
		if strings.Contains(s.Text(), nd) {
			nodes = append(nodes, s)
		}
	})
	sort.SliceStable(nodes, func(i, j int) bool { return nodes[i].Parents().Length() > nodes[j].Parents().Length() }) // deepest first
	sel := FieldSelector{Type: "css", Regex: sch.Hints.Regex[key], Coerce: sch.Hints.Coerce[key]}
	seen := map[string]bool{}
	for _, n := range nodes {
		for _, c := range emitForSel(n) {
			if seen[c] {
				continue
			}
			seen[c] = true
			sel.Expr = c
			if itemFieldAgreement(us, container, key, f, sel, sch) >= need(len(us)) {
				return sel, true
			}
		}
	}
	return FieldSelector{}, false
}

// itemFieldAgreement counts the samples on which sel, applied inside every
// container, matches every item's truth (items with null truth are skipped
// — both-null counts, as FieldAgreement does for single records).
func itemFieldAgreement(us []listSample, container, key, f string, sel FieldSelector, sch *extract.Schema) int {
	hits := 0
	for _, u := range us {
		conts := u.doc.Find(container)
		if conts.Length() != len(u.items) {
			continue
		}
		ok := true
		for i := range u.items {
			want := u.items[i][f]
			if want == nil {
				continue
			}
			got, found := extractFieldValueIn(conts.Eq(i), u.s.Sidecar, key, sel, sch.Hints)
			if !found || got == nil || CanonicalJSON(got) != CanonicalJSON(want) {
				ok = false
				break
			}
		}
		if ok {
			hits++
		}
	}
	return hits
}

// trimmedContainer is the proposal payload for item fields: the first
// container's own outer HTML, script/style stripped, under the token cap.
func trimmedContainer(first *goquery.Selection) string {
	clone := first.Clone()
	clone.Find("script, style, noscript").Remove()
	html, err := goquery.OuterHtml(clone)
	if err != nil {
		return ""
	}
	if max := maxTrimBytes; len(html) > max {
		if idx := strings.LastIndex(html[:max], "\n"); idx > max/2 {
			return html[:idx]
		}
		return html[:max]
	}
	return html
}

// SynthesizeItems is synthesizeItems for callers outside the package — the
// crawl's declined-heal path, which must rebuild the item block from ALL
// retained samples (never the single-record Synthesize with item keys).
// Nil when the schema is not a list or no container validates.
func SynthesizeItems(ctx context.Context, samples []SynthSample, sch *extract.Schema, propose ProposeFunc) (*ItemSelector, error) {
	return synthesizeItems(ctx, samples, sch, propose)
}

// SynthesizeItemsFor rebuilds the ItemSelector (including depth-2 SubItems)
// for one named top-level array-of-objects property.
func SynthesizeItemsFor(ctx context.Context, samples []SynthSample, sch *extract.Schema, prop string, propose ProposeFunc) (*ItemSelector, error) {
	return synthesizeItemsFor(ctx, samples, sch, prop, propose)
}

// ValidateHints compiles every CSS selector in sch.Hints (item_selector,
// item_selectors, and every css_hint) via clean.ValidateScope so callers fail
// loudly before I/O or preview rather than letting goquery.Find silently match nothing.
func ValidateHints(sch *extract.Schema) error {
	if sch == nil {
		return nil
	}
	var sels []string
	if sch.Hints.ItemSelector != "" {
		sels = append(sels, sch.Hints.ItemSelector)
	}
	if len(sch.Hints.ItemSelectors) > 0 {
		ik := make([]string, 0, len(sch.Hints.ItemSelectors))
		for k := range sch.Hints.ItemSelectors {
			ik = append(ik, k)
		}
		sort.Strings(ik)
		for _, k := range ik {
			if sel := sch.Hints.ItemSelectors[k]; sel != "" {
				sels = append(sels, sel)
			}
		}
	}
	keys := make([]string, 0, len(sch.Hints.CSSHint))
	for k := range sch.Hints.CSSHint {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if sel := sch.Hints.CSSHint[k]; sel != "" {
			sels = append(sels, sel)
		}
	}
	if len(sels) == 0 {
		return nil
	}
	if err := clean.ValidateScope(clean.Scope{Include: sels}); err != nil {
		return fmt.Errorf("selector: invalid hint: %w", err)
	}
	return nil
}
