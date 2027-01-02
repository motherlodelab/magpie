package selector

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/motherlodelab/magpie/extract"

	"github.com/PuerkitoBio/goquery"
)

// RelocateDocBlind deterministically relocates a cached SelectorDoc across
// fresh HTML samples without LLM ground truth — zero LLM calls. It reuses
// ElementFP, scoreNode, pickBest, emitForSel, and instanceAgnosticFP.
// Requires at least 2 HTML samples and returns (SelectorDoc{}, false) on
// any missing fingerprint, below-threshold score, or ambiguity so callers
// can fall back cleanly to LLM healing.
func RelocateDocBlind(htmlSamples []string, old SelectorDoc, sch *extract.Schema) (SelectorDoc, bool) {
	if len(htmlSamples) < 2 || sch == nil {
		return SelectorDoc{}, false
	}
	docs := make([]*goquery.Document, 0, len(htmlSamples))
	for _, raw := range htmlSamples {
		d, err := goquery.NewDocumentFromReader(strings.NewReader(raw))
		if err != nil {
			continue
		}
		docs = append(docs, d)
	}
	if len(docs) < 2 {
		return SelectorDoc{}, false
	}

	hasCSSField := false
	for _, sel := range old.Fields {
		if sel.Type == "css" {
			hasCSSField = true
			break
		}
	}
	hasItem := (old.Item != nil && old.Item.Container != "") || len(old.Items) > 0
	if !hasCSSField && !hasItem {
		return SelectorDoc{}, false
	}

	newDoc := SelectorDoc{
		Domain:        old.Domain,
		SchemaHash:    SchemaHash(sch),
		Fields:        map[string]FieldSelector{},
		Fingerprints:  map[string]ElementFP{},
		SynthesizedAt: time.Now().UTC().Format(time.RFC3339),
		SamplesUsed:   len(docs),
		EngineVersion: 4,
	}

	fieldNames := make([]string, 0, len(old.Fields))
	for f := range old.Fields {
		fieldNames = append(fieldNames, f)
	}
	sort.Strings(fieldNames)

	for _, field := range fieldNames {
		sel := old.Fields[field]
		if sel.Type != "css" {
			newDoc.Fields[field] = sel
			if fp, ok := old.Fingerprints[field]; ok && fp.Tag != "" {
				newDoc.Fingerprints[field] = fp
			}
			continue
		}
		// Keep still-healthy selectors intact and refresh their fingerprint.
		if blindFieldHealthy(docs, field, sel, sch) {
			newDoc.Fields[field] = sel
			if fp, ok := fingerprintSel(docs[len(docs)-1], sel, sch.Hints); ok {
				newDoc.Fingerprints[field] = fp
			} else if fp, ok := old.Fingerprints[field]; ok && fp.Tag != "" {
				newDoc.Fingerprints[field] = fp
			}
			continue
		}
		relocated, newFP, ok := relocateFieldBlind(docs, field, old.Fingerprints[field], sch)
		if !ok {
			return SelectorDoc{}, false
		}
		newDoc.Fields[field] = relocated
		newDoc.Fingerprints[field] = newFP
	}

	if len(old.Items) > 0 {
		names := make([]string, 0, len(old.Items))
		for k := range old.Items {
			names = append(names, k)
		}
		sort.Strings(names)
		newDoc.Items = map[string]*ItemSelector{}
		for _, k := range names {
			if old.Items[k] == nil {
				continue
			}
			item, ok := relocateItemBlind(docs, *old.Items[k], sch)
			if !ok {
				return SelectorDoc{}, false
			}
			newDoc.Items[k] = &item
		}
		if len(newDoc.Items) == 1 {
			if single, ok := ListProperty(sch); ok && newDoc.Items[single] != nil {
				newDoc.Item = newDoc.Items[single]
			}
		}
	} else if old.Item != nil && old.Item.Container != "" {
		item, ok := relocateItemBlind(docs, *old.Item, sch)
		if !ok {
			return SelectorDoc{}, false
		}
		newDoc.Item = &item
		if single, ok := ListProperty(sch); ok {
			newDoc.Items = map[string]*ItemSelector{single: &item}
		}
	}
	return newDoc, true
}

func blindFieldHealthy(docs []*goquery.Document, field string, sel FieldSelector, sch *extract.Schema) bool {
	for _, doc := range docs {
		v, hit := ExtractFieldValue(doc, nil, field, sel, sch.Hints)
		if !hit || v == nil {
			return false
		}
		if s, ok := v.(string); ok && strings.TrimSpace(s) == "" {
			return false
		}
	}
	return true
}

func relocateFieldBlind(docs []*goquery.Document, field string, fp ElementFP, sch *extract.Schema) (FieldSelector, ElementFP, bool) {
	if fp.Tag == "" {
		return FieldSelector{}, ElementFP{}, false
	}
	bestTexts := make([]string, len(docs))
	seen := map[string]bool{}
	var cands []string
	for i, doc := range docs {
		node, ok := pickBest(func() *goquery.Selection { return doc.Find("*") }, fp, field, sch.Hints, fpThreshold)
		if !ok {
			return FieldSelector{}, ElementFP{}, false
		}
		bestTexts[i] = strings.TrimSpace(node.Text())
		for _, c := range emitForSel(node) {
			if !seen[c] {
				seen[c] = true
				cands = append(cands, c)
			}
		}
	}
	for _, c := range cands {
		sel := FieldSelector{Type: "css", Expr: c, Regex: sch.Hints.Regex[field], Coerce: sch.Hints.Coerce[field]}
		valid := true
		for i, doc := range docs {
			v, hit := ExtractFieldValue(doc, nil, field, sel, sch.Hints)
			if !hit || v == nil {
				valid = false
				break
			}
			if s, ok := v.(string); ok && strings.TrimSpace(s) == "" {
				valid = false
				break
			}
			if strings.TrimSpace(doc.Find(c).First().Text()) != bestTexts[i] {
				valid = false
				break
			}
		}
		if !valid {
			continue
		}
		newFP, ok := fingerprintSel(docs[len(docs)-1], sel, sch.Hints)
		if !ok {
			continue
		}
		return sel, newFP, true
	}
	return FieldSelector{}, ElementFP{}, false
}

func relocateItemBlind(docs []*goquery.Document, old ItemSelector, sch *extract.Schema) (ItemSelector, bool) {
	if old.ContainerFP.Tag == "" {
		return ItemSelector{}, false
	}
	keys := make([]string, 0, len(old.Fields))
	for k := range old.Fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	// If old container & all item fields still extract non-empty valid values, keep them.
	if blindItemHealthy(docs, old, keys, sch) {
		kept := ItemSelector{
			Container: old.Container,
			Fields:    map[string]FieldSelector{},
			FieldFPs:  map[string]ElementFP{},
		}
		for _, k := range keys {
			kept.Fields[k] = old.Fields[k]
		}
		last := docs[len(docs)-1].Find(old.Container)
		kept.ContainerFP = instanceAgnosticFP(last)
		first := last.First()
		for _, k := range keys {
			if n := first.Find(kept.Fields[k].Expr).First(); n.Length() > 0 {
				kept.FieldFPs[k] = fingerprintNode(n)
			}
		}
		return kept, true
	}

	seen := map[string]bool{}
	var cands []string
	for _, doc := range docs {
		doc.Find("*").Each(func(_ int, n *goquery.Selection) {
			if scoreNode(n, old.ContainerFP, "", sch.Hints) < fpThreshold {
				return
			}
			for _, c := range emitForSel(n) {
				if !seen[c] {
					seen[c] = true
					cands = append(cands, c)
				}
			}
		})
	}
	for _, c := range cands {
		countOK := true
		for _, doc := range docs {
			if doc.Find(c).Length() < 1 {
				countOK = false
				break
			}
		}
		if !countOK {
			continue
		}
		item := ItemSelector{Container: c, Fields: map[string]FieldSelector{}, FieldFPs: map[string]ElementFP{}}
		all := true
		for _, key := range keys {
			sel, ok := relocateItemFieldBlind(docs, c, key, old.FieldFPs[key], sch)
			if !ok {
				all = false
				break
			}
			item.Fields[key] = sel
		}
		if !all {
			continue
		}
		last := docs[len(docs)-1].Find(c)
		item.ContainerFP = instanceAgnosticFP(last)
		first := last.First()
		for _, key := range keys {
			if n := first.Find(item.Fields[key].Expr).First(); n.Length() > 0 {
				item.FieldFPs[key] = fingerprintNode(n)
			}
		}
		return item, true
	}
	return ItemSelector{}, false
}

func blindItemHealthy(docs []*goquery.Document, old ItemSelector, keys []string, sch *extract.Schema) bool {
	for _, doc := range docs {
		conts := doc.Find(old.Container)
		if conts.Length() < 1 {
			return false
		}
		first := conts.First()
		for _, k := range keys {
			v, hit := extractFieldValueIn(first, nil, k, old.Fields[k], sch.Hints)
			if !hit || v == nil {
				return false
			}
			if s, ok := v.(string); ok && strings.TrimSpace(s) == "" {
				return false
			}
		}
	}
	return true
}

func relocateItemFieldBlind(docs []*goquery.Document, container, key string, fp ElementFP, sch *extract.Schema) (FieldSelector, bool) {
	if fp.Tag == "" {
		return FieldSelector{}, false
	}
	bestTexts := make([]string, len(docs))
	seen := map[string]bool{}
	var cands []string
	for i, doc := range docs {
		first := doc.Find(container).First()
		if first.Length() == 0 {
			return FieldSelector{}, false
		}
		node, ok := pickBest(func() *goquery.Selection { return first.Find("*") }, fp, key, sch.Hints, itemFieldThreshold)
		if !ok {
			return FieldSelector{}, false
		}
		bestTexts[i] = strings.TrimSpace(node.Text())
		for _, c := range emitForSel(node) {
			if !seen[c] {
				seen[c] = true
				cands = append(cands, c)
			}
		}
	}
	for _, c := range cands {
		sel := FieldSelector{Type: "css", Expr: c, Regex: sch.Hints.Regex[key], Coerce: sch.Hints.Coerce[key]}
		valid := true
		for i, doc := range docs {
			first := doc.Find(container).First()
			v, hit := extractFieldValueIn(first, nil, key, sel, sch.Hints)
			if !hit || v == nil {
				valid = false
				break
			}
			if s, ok := v.(string); ok && strings.TrimSpace(s) == "" {
				valid = false
				break
			}
			if strings.TrimSpace(first.Find(c).First().Text()) != bestTexts[i] {
				valid = false
				break
			}
		}
		if valid {
			return sel, true
		}
	}
	return FieldSelector{}, false
}

// NewDeterministicProposer returns a zero-LLM ProposeFunc backed by the
// fingerprints stored in old. For each requested field whose fingerprint
// confidently matches trimmedHTML, it emits the top candidate CSS selector;
// fields without fingerprints or below threshold are omitted.
func NewDeterministicProposer(old SelectorDoc, sch *extract.Schema) ProposeFunc {
	return func(_ context.Context, fields []string, trimmedHTML string) (map[string]string, error) {
		if sch == nil || len(old.Fingerprints) == 0 || len(fields) == 0 {
			return map[string]string{}, nil
		}
		doc, err := goquery.NewDocumentFromReader(strings.NewReader(trimmedHTML))
		if err != nil {
			return map[string]string{}, nil
		}
		out := make(map[string]string, len(fields))
		for _, f := range fields {
			fp, ok := old.Fingerprints[f]
			if !ok || fp.Tag == "" {
				continue
			}
			node, ok := pickBest(func() *goquery.Selection { return doc.Find("*") }, fp, f, sch.Hints, fpThreshold)
			if !ok {
				continue
			}
			if cands := emitForSel(node); len(cands) > 0 {
				out[f] = cands[0]
			}
		}
		return out, nil
	}
}
