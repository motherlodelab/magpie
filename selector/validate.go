package selector

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/motherlodelab/magpie/extract"

	"github.com/PuerkitoBio/goquery"
)

// SynthSample is one validated sample page: raw HTML + sidecar + the
// direct-LLM ground truth record (logged Purpose:"synth" by the caller).
type SynthSample struct {
	URL     string
	HTML    string
	Sidecar json.RawMessage
	Truth   map[string]any
}

// FieldSelector is one cached field extractor (§4.4 doc format).
type FieldSelector struct {
	Type     string  `json:"type"` // css | jsonld
	Expr     string  `json:"expr"`
	Regex    string  `json:"regex,omitempty"`
	Coerce   string  `json:"coerce,omitempty"`
	NullRate float64 `json:"null_rate"`
}

// ItemSelector is the cached list path (D3): the repeating container plus
// the per-item field selectors, each keyed "<arrayprop>.<field>" and
// resolved INSIDE a container. FieldFPs is kept in sync with Fields (same
// key set) for relocation. SubItems holds depth-2 nested array-of-objects
// selectors keyed by sub-property name (EngineVersion 4).
type ItemSelector struct {
	Container   string                   `json:"container"`
	ContainerFP ElementFP                `json:"container_fp"`
	Fields      map[string]FieldSelector `json:"fields"`
	FieldFPs    map[string]ElementFP     `json:"field_fps"`
	SubItems    map[string]*ItemSelector `json:"sub_items,omitempty"`
}

// SelectorDoc is the cached §4.4 document. EngineVersion 3 added Item;
// EngineVersion 4 added Items (multi-array) and ItemSelector.SubItems (depth-2).
// v1–v3 docs load unchanged.
type SelectorDoc struct {
	SchemaHash    string                   `json:"schema_hash"`
	Domain        string                   `json:"domain"`
	Fields        map[string]FieldSelector `json:"fields"`
	Fingerprints  map[string]ElementFP     `json:"fingerprints,omitempty"`
	SynthesizedAt string                   `json:"synthesized_at"`
	SamplesUsed   int                      `json:"samples_used"`
	EngineVersion int                      `json:"engine_version"`
	Item          *ItemSelector            `json:"item,omitempty"`
	Items         map[string]*ItemSelector `json:"items,omitempty"`
}

// SchemaHash is hex(SHA-256(json.Marshal(sch.Raw))). json.Marshal sorts map
// keys, and Raw is already the yamlToJSON round-trip, so this is stable.
func SchemaHash(sch *extract.Schema) string {
	raw, err := json.Marshal(sch.Raw)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// SchemaFields returns top-level property names, sorted. A delegate of
// extract.SchemaFields: same name, same signature, one definition (the
// library listing and the draft check read the same list).
func SchemaFields(sch *extract.Schema) []string {
	return extract.SchemaFields(sch)
}

// ListProperties returns all top-level array-of-objects property names,
// sorted. Nil when sch is nil or declares no array-of-objects properties.
func ListProperties(sch *extract.Schema) []string {
	if sch == nil {
		return nil
	}
	obj, ok := sch.Raw.(map[string]any)
	if !ok {
		return nil
	}
	props, _ := obj["properties"].(map[string]any)
	var out []string
	for pname, p := range props {
		if isObjectArrayProp(p) {
			out = append(out, pname)
		}
	}
	sort.Strings(out)
	return out
}

func isObjectArrayProp(p any) bool {
	m, ok := p.(map[string]any)
	if !ok || m["type"] != "array" {
		return false
	}
	item, ok := m["items"].(map[string]any)
	return ok && item["properties"] != nil
}

// ListProperty names the schema's single list property: true ONLY when the
// schema has exactly one top-level array-of-objects property. Multi-array
// callers use ListProperties.
func ListProperty(sch *extract.Schema) (string, bool) {
	props := ListProperties(sch)
	if len(props) != 1 {
		return "", false
	}
	return props[0], true
}

// ItemFields returns the single list property's item property names, sorted —
// nil when the schema is not a single-list schema.
func ItemFields(sch *extract.Schema) []string {
	name, ok := ListProperty(sch)
	if !ok {
		return nil
	}
	return ItemFieldsFor(sch, name)
}

// ItemFieldsFor returns the sorted item property names for an array-of-objects
// property path (e.g. "products" or "products.variants"), or nil if not found.
func ItemFieldsFor(sch *extract.Schema, prop string) []string {
	props := itemPropsMap(sch, prop)
	if props == nil {
		return nil
	}
	return sortedKeysOf(props)
}

// SubListProperties returns the sorted names of nested array-of-objects
// properties inside the given array property's items.properties.
func SubListProperties(sch *extract.Schema, prop string) []string {
	props := itemPropsMap(sch, prop)
	if props == nil {
		return nil
	}
	var out []string
	for name, p := range props {
		if isObjectArrayProp(p) {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

func itemPropsMap(sch *extract.Schema, prop string) map[string]any {
	if sch == nil || prop == "" {
		return nil
	}
	obj, ok := sch.Raw.(map[string]any)
	if !ok {
		return nil
	}
	cur, _ := obj["properties"].(map[string]any)
	for _, seg := range strings.Split(prop, ".") {
		if cur == nil {
			return nil
		}
		m, ok := cur[seg].(map[string]any)
		if !ok || m["type"] != "array" {
			return nil
		}
		item, ok := m["items"].(map[string]any)
		if !ok {
			return nil
		}
		sub, ok := item["properties"].(map[string]any)
		if !ok {
			return nil
		}
		cur = sub
	}
	return cur
}

func sortedKeysOf(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// HasXPathHint reports whether the schema mentions xpath_hint anywhere
// (CSS-only engine: warn once, ignore).
func HasXPathHint(sch *extract.Schema) bool {
	raw, err := json.Marshal(sch.Raw)
	if err != nil {
		return false
	}
	return strings.Contains(string(raw), "xpath_hint")
}

// ExtractFieldValue applies one field selector to an already-parsed document.
// A thin delegate: the page-scoped call is extractFieldValueIn over the
// document's root selection, so the single-record path cannot drift.
func ExtractFieldValue(doc *goquery.Document, sidecar json.RawMessage, field string, sel FieldSelector, hints extract.FieldHints) (any, bool) {
	return extractFieldValueIn(doc.Selection, sidecar, field, sel, hints)
}

// extractFieldValueIn applies one field selector INSIDE a scope — the
// document root for a page-level field, a container for an item field
// (Find never matches the scope node itself).
func extractFieldValueIn(scope *goquery.Selection, sidecar json.RawMessage, field string, sel FieldSelector, hints extract.FieldHints) (any, bool) {
	if sel.Type == "jsonld" || sel.Type == "" {
		if path, ok := hints.JSONLDPath[field]; ok && path != "" {
			v, found := extract.JSONLDWalk(sidecar, path)
			return v, found
		}
		if sel.Type == "jsonld" {
			if v, found := extract.JSONLDWalk(sidecar, sel.Expr); found {
				return v, true
			}
			return nil, false
		}
	}
	if sel.Expr == "" {
		return nil, false
	}
	if hints.Multiple[field] {
		var vals []any
		scope.Find(sel.Expr).Each(func(_ int, s *goquery.Selection) {
			if v, ok := convertText(field, strings.TrimSpace(s.Text()), hints); ok {
				vals = append(vals, v)
			}
		})
		if len(vals) == 0 {
			return nil, false
		}
		return vals, true
	}
	sel2 := scope.Find(sel.Expr).First()
	if sel2.Length() == 0 {
		return nil, false
	}
	return convertText(field, strings.TrimSpace(sel2.Text()), hints)
}

func convertText(field, text string, hints extract.FieldHints) (any, bool) {
	if text == "" {
		return nil, false
	}
	v := any(text)
	if pat, ok := hints.Regex[field]; ok && pat != "" {
		nv, err := extract.ApplyRegex(pat, text)
		if err != nil {
			return nil, false
		}
		text, v = nv, nv
	}
	if kind, ok := hints.Coerce[field]; ok && kind != "" && kind != "regex" {
		nv, err := extract.Coerce(kind, text)
		if err != nil {
			return nil, false
		}
		v = nv
	} else if hints.Trim[field] {
		v = strings.TrimSpace(text)
	}
	return v, true
}

// CanonicalJSON renders a value for ground-truth comparison.
func CanonicalJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%v", v)
	}
	return string(b)
}

// FieldAgreement runs sel against every sample; returns hits/total where a
// hit means extracted-canonical == truth-canonical (both-null counts).
func FieldAgreement(samples []SynthSample, field string, sel FieldSelector, sch *extract.Schema) (int, int) {
	hits := 0
	for _, s := range samples {
		doc, err := goquery.NewDocumentFromReader(bytes.NewReader([]byte(s.HTML)))
		if err != nil {
			continue
		}
		got, ok := ExtractFieldValue(doc, s.Sidecar, field, sel, sch.Hints)
		want, present := s.Truth[field]
		if !ok || got == nil {
			if !present || want == nil {
				hits++ // both null
			}
			continue
		}
		if present && want != nil && CanonicalJSON(got) == CanonicalJSON(want) {
			hits++
		}
	}
	return hits, len(samples)
}

func warnf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "warning: "+format+"\n", args...)
}
