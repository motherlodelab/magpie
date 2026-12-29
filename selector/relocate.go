package selector

import (
	"context"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/motherlodelab/magpie/extract"

	"github.com/PuerkitoBio/goquery"
)

// ElementFP remembers what the element a cached selector matched looks
// like — structure, not text (the text is exactly what churns in a
// redesign). Persisted per field on SelectorDoc so relocation works in a
// later run, where heals actually fire.
type ElementFP struct {
	Tag         string            `json:"tag"`
	Classes     []string          `json:"classes,omitempty"`
	ID          string            `json:"id,omitempty"`
	Attrs       map[string]string `json:"attrs,omitempty"`
	Parent      string            `json:"parent,omitempty"`
	Grandparent string            `json:"grandparent,omitempty"`
	NumText     bool              `json:"num_text,omitempty"`
}

// fpAttrs is the attribute whitelist shared by fingerprinting and scoring
// (same list emitForSel emits candidate selectors for).
var fpAttrs = []string{"name", "itemprop", "data-testid", "data-test", "data-id"}

var numTextRe = regexp.MustCompile(`^[$€£]?-?\d[\d,.]*%?$`)

// numText reports whether s looks like a bare number (optionally signed,
// currency-prefixed, thousand-separated, percent-suffixed).
func numText(s string) bool { return numTextRe.MatchString(strings.TrimSpace(s)) }

// nodeSig is a compact structural signature: tag#id.class(es), layout
// classes filtered — the same shape emitForSel considers noise.
func nodeSig(s *goquery.Selection) string {
	node := s.Get(0)
	if node == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString(node.Data)
	if id, ok := s.Attr("id"); ok && id != "" {
		b.WriteString("#" + id)
	}
	for _, c := range filteredClasses(s) {
		b.WriteString("." + c)
	}
	return b.String()
}

// filteredClasses returns the node's classes minus layout noise.
func filteredClasses(s *goquery.Selection) []string {
	cls, ok := s.Attr("class")
	if !ok {
		return nil
	}
	var out []string
	for _, c := range strings.Fields(cls) {
		if layoutClassRe.MatchString(c) || c == "clearfix" {
			continue
		}
		out = append(out, c)
	}
	return out
}

// fingerprintSel captures the element sel matches as a fingerprint.
func fingerprintSel(doc *goquery.Document, sel FieldSelector, _ extract.FieldHints) (ElementFP, bool) {
	s := doc.Find(sel.Expr).First()
	if s.Length() == 0 {
		return ElementFP{}, false
	}
	return fingerprintNode(s), true
}

func fingerprintNode(s *goquery.Selection) ElementFP {
	fp := ElementFP{Tag: s.Get(0).Data}
	if id, ok := s.Attr("id"); ok && id != "" {
		fp.ID = id
	}
	fp.Classes = filteredClasses(s)
	for _, a := range fpAttrs {
		if v, ok := s.Attr(a); ok && v != "" {
			if fp.Attrs == nil {
				fp.Attrs = map[string]string{}
			}
			fp.Attrs[a] = v
		}
	}
	if p := s.Parent(); p.Length() > 0 {
		fp.Parent = nodeSig(p)
		if gp := p.Parent(); gp.Length() > 0 {
			fp.Grandparent = nodeSig(gp)
		}
	}
	fp.NumText = numText(s.Text())
	return fp
}

// Relocation scoring (max 14.5, normalized). ponytail: weights calibrated
// by hand against the product-A/B fixtures only — the ceiling is
// synthetic-redesign coverage; retune when a real-world mis-relocation
// shows up (upgrade path: per-component tuning corpus, healthy-field
// proximity anchor for list pages).
const (
	fpMaxScore  = 14.5
	fpThreshold = 0.65
	fpMargin    = 0.08
)

func jaccard(a, b []string) float64 {
	set := make(map[string]bool, len(a))
	for _, s := range a {
		set[s] = true
	}
	inter := 0
	for _, s := range b {
		if set[s] {
			inter++
		}
	}
	union := len(a) + len(b) - inter
	if union == 0 {
		return 0
	}
	return float64(inter) / float64(union)
}

// scoreNode scores one candidate node against a field fingerprint,
// normalized to [0,1]. Pure function.
func scoreNode(n *goquery.Selection, fp ElementFP, field string, hints extract.FieldHints) float64 {
	node := n.Get(0)
	if node == nil {
		return 0
	}
	var score float64
	if node.Data == fp.Tag {
		score += 2
	}
	classes := filteredClasses(n)
	if len(classes) == 0 && len(fp.Classes) == 0 {
		score += 1.5
	} else {
		score += jaccard(classes, fp.Classes) * 3
	}
	if id, ok := n.Attr("id"); ok && id != "" && id == fp.ID {
		score += 1.5
	}
	attrs := map[string]bool{}
	for _, a := range fpAttrs {
		if v, ok := n.Attr(a); ok && v != "" {
			attrs[a] = true
		}
	}
	if len(attrs) == 0 && len(fp.Attrs) == 0 {
		score += 1
	} else if len(attrs) > 0 && len(fp.Attrs) > 0 {
		matched := 0
		for k, v := range fp.Attrs {
			if attrs[k] && n.AttrOr(k, "") == v {
				matched++
			}
		}
		score += float64(matched) / float64(len(fp.Attrs)) * 2
	}
	if p := n.Parent(); p.Length() > 0 && nodeSig(p) == fp.Parent {
		score += 2
	}
	if p := n.Parent(); p.Length() > 0 {
		if gp := p.Parent(); gp.Length() > 0 && nodeSig(gp) == fp.Grandparent {
			score += 1
		}
	}
	text := strings.TrimSpace(n.Text())
	if numText(text) == fp.NumText {
		score += 2
	} else {
		score -= 2
	}
	if _, ok := convertText(field, text, hints); ok {
		score += 1
	} else {
		score -= 1
	}
	if score < 0 {
		score = 0
	}
	return score / fpMaxScore
}

// Relocate re-finds field's element on new-template samples by fingerprint
// similarity and validates the replacement selector against ground truth
// already retained in the samples — zero LLM calls. Declines (false)
// whenever anything is missing or ambiguous; declining is normal control
// flow, never an error.
func Relocate(samples []SynthSample, field string, old FieldSelector, fp ElementFP, sch *extract.Schema) (FieldSelector, ElementFP, bool) {
	if old.Type != "css" || old.Expr == "" || fp.Tag == "" {
		return FieldSelector{}, ElementFP{}, false
	}
	type usable struct {
		sample SynthSample
		doc    *goquery.Document
		node   *goquery.Selection
	}
	var fresh []usable
	for _, s := range samples {
		if v, present := s.Truth[field]; !present || v == nil {
			continue
		}
		doc, err := goquery.NewDocumentFromReader(strings.NewReader(s.HTML))
		if err != nil {
			continue
		}
		if _, hit := ExtractFieldValue(doc, s.Sidecar, field, old, sch.Hints); hit {
			continue // old template still serves here — nothing to relocate
		}
		bestNode, ok := pickBest(func() *goquery.Selection { return doc.Find("*") }, fp, field, sch.Hints, fpThreshold)
		if !ok {
			continue // no confident match on this sample
		}
		fresh = append(fresh, usable{sample: s, doc: doc, node: bestNode})
	}
	if len(fresh) < 2 {
		return FieldSelector{}, ElementFP{}, false
	}
	freshSamples := make([]SynthSample, len(fresh))
	for i, u := range fresh {
		freshSamples[i] = u.sample
	}
	seen := map[string]bool{}
	var cands []string
	for _, u := range fresh {
		for _, c := range emitForSel(u.node) {
			if !seen[c] {
				seen[c] = true
				cands = append(cands, c)
			}
		}
	}
	for _, c := range cands {
		sel := FieldSelector{Type: "css", Expr: c,
			Regex: sch.Hints.Regex[field], Coerce: sch.Hints.Coerce[field]}
		if hits, _ := FieldAgreement(freshSamples, field, sel, sch); hits < need(len(freshSamples)) {
			continue
		}
		agrees := true
		for _, u := range fresh { // FieldAgreement counts both-null as a hit — demand real values
			if v, hit := ExtractFieldValue(u.doc, u.sample.Sidecar, field, sel, sch.Hints); !hit || v == nil {
				agrees = false
				break
			}
		}
		if !agrees {
			continue
		}
		newFP, ok := fingerprintSel(fresh[len(fresh)-1].doc, sel, sch.Hints)
		if !ok {
			continue
		}
		return sel, newFP, true
	}
	return FieldSelector{}, ElementFP{}, false
}

// pickBest scores every node enum yields against fp and returns the best
// one when it clears threshold AND the single-field ambiguity margin
// (best − second). Relocate enumerates the document; RelocateItems the
// inside of a relocated container.
func pickBest(enum func() *goquery.Selection, fp ElementFP, field string, hints extract.FieldHints, threshold float64) (*goquery.Selection, bool) {
	best, second := -1.0, -1.0
	var bestNode *goquery.Selection
	enum().Each(func(_ int, n *goquery.Selection) {
		sc := scoreNode(n, fp, field, hints)
		switch {
		case sc > best:
			second = best
			best = sc
			bestNode = n
		case sc > second:
			second = sc
		}
	})
	return bestNode, bestNode != nil && best >= threshold && best-second >= fpMargin
}

// itemFieldThreshold is the scoped item-field pass's floor. Lower than
// fpThreshold on purpose: inside a container that already relocated at
// 0.65, a field whose class was renamed and that carries no attributes
// scores tag 2 + attrs 1 + grandparent 1 + numText 2 + convert 1 =
// 7/14.5 = 0.48 (its parent is the renamed container, its class is gone),
// while a WRONG child of the same container scores ≤ 5/14.5 = 0.35. The
// margin still separates them; the threshold only has to admit the
// renamed field. (Spec amendment to D7(4): "same threshold" cannot pass
// US-2 with attribute-less item fields.)
const itemFieldThreshold = 0.45

// instanceAgnosticFP fingerprints a REPEATING container: the first
// instance's structure with ID cleared and Attrs kept only where every
// instance carries the same value (shared itemprop survives, per-card
// data-ids drop). Synthesis stores it; relocation scores against it.
func instanceAgnosticFP(containers *goquery.Selection) ElementFP {
	fp := fingerprintNode(containers.First())
	fp.ID = ""
	for a, v := range fp.Attrs {
		shared := true
		containers.Each(func(_ int, c *goquery.Selection) {
			if c.AttrOr(a, "") != v {
				shared = false
			}
		})
		if !shared {
			delete(fp.Attrs, a)
		}
	}
	return fp
}

// RelocateItems re-finds a list doc's container and item fields on new-
// template samples by fingerprint similarity, validating against the item
// truth already retained — zero LLM calls. Container-first (D7): every
// node scoring ≥ fpThreshold against the container FP (field name empty —
// a hinted item-field name would fail the convertText term) seeds
// candidate selectors; one survives iff it selects exactly N nodes on
// EVERY fresh sample (≥2); then each item field is relocated inside the
// first container and validated per item. Declines (false) on any
// ambiguity — normal control flow, never an error.
func RelocateItems(samples []SynthSample, old ItemSelector, sch *extract.Schema) (ItemSelector, bool) {
	name, ok := ListProperty(sch)
	if !ok || old.Container == "" || old.ContainerFP.Tag == "" {
		return ItemSelector{}, false
	}
	var fresh []listSample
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
		if doc.Find(old.Container).Length() == len(items) {
			continue // the old container still serves here — nothing to relocate
		}
		fresh = append(fresh, listSample{s: s, doc: doc, items: items})
	}
	if len(fresh) < 2 {
		return ItemSelector{}, false
	}
	// (2)+(3) the container.
	seen := map[string]bool{}
	var cands []string
	for _, u := range fresh {
		u.doc.Find("*").Each(func(_ int, n *goquery.Selection) {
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
	keys := make([]string, 0, len(old.Fields))
	for k := range old.Fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, c := range cands {
		countOK := true
		for _, u := range fresh {
			if u.doc.Find(c).Length() != len(u.items) {
				countOK = false
				break
			}
		}
		if !countOK {
			continue
		}
		// (4)+(5) every item field, relocated inside the first container and
		// validated per item on every fresh sample.
		item := ItemSelector{Container: c, Fields: map[string]FieldSelector{}, FieldFPs: map[string]ElementFP{}}
		all := true
		for _, key := range keys {
			sel, ok := relocateItemField(fresh, c, name, key, old.FieldFPs[key], sch)
			if !ok {
				all = false
				break
			}
			item.Fields[key] = sel
		}
		if !all {
			continue
		}
		last := fresh[len(fresh)-1].doc.Find(c)
		item.ContainerFP = instanceAgnosticFP(last)
		first := last.First()
		for key, sel := range item.Fields {
			if n := first.Find(sel.Expr).First(); n.Length() > 0 {
				item.FieldFPs[key] = fingerprintNode(n)
			}
		}
		return item, true
	}
	return ItemSelector{}, false
}

// relocateItemField is Relocate for one item field, scoped: the best node
// inside each fresh sample's first container (same scoring and margin,
// the item threshold), then the first emitForSel candidate that matches
// every item's truth on every fresh sample.
func relocateItemField(fresh []listSample, container, name, key string, fp ElementFP, sch *extract.Schema) (FieldSelector, bool) {
	if fp.Tag == "" {
		return FieldSelector{}, false
	}
	field := strings.TrimPrefix(key, name+".")
	seen := map[string]bool{}
	var cands []string
	for _, u := range fresh {
		first := u.doc.Find(container).First()
		if first.Length() == 0 {
			return FieldSelector{}, false
		}
		node, ok := pickBest(func() *goquery.Selection { return first.Find("*") }, fp, key, sch.Hints, itemFieldThreshold)
		if !ok {
			return FieldSelector{}, false
		}
		for _, c := range emitForSel(node) {
			if !seen[c] {
				seen[c] = true
				cands = append(cands, c)
			}
		}
	}
	for _, c := range cands {
		sel := FieldSelector{Type: "css", Expr: c, Regex: sch.Hints.Regex[key], Coerce: sch.Hints.Coerce[key]}
		if itemFieldAgreement(fresh, container, key, field, sel, sch) == len(fresh) {
			return sel, true
		}
	}
	return FieldSelector{}, false
}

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
	hasItem := old.Item != nil && old.Item.Container != ""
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
		EngineVersion: 3,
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

	if hasItem {
		item, ok := relocateItemBlind(docs, *old.Item, sch)
		if !ok {
			return SelectorDoc{}, false
		}
		newDoc.Item = &item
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
	bestNodes := make([]*goquery.Selection, len(docs))
	bestTexts := make([]string, len(docs))
	seen := map[string]bool{}
	var cands []string
	for i, doc := range docs {
		node, ok := pickBest(func() *goquery.Selection { return doc.Find("*") }, fp, field, sch.Hints, fpThreshold)
		if !ok {
			return FieldSelector{}, ElementFP{}, false
		}
		bestNodes[i] = node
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
