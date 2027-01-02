package extract

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"
)

// FieldHints carries parsed x-magpie extensions per JSON-pointer field path.
// Item-field hints are keyed "<arrayprop>.<field>" (and "<arrayprop>.<subprop>.<field>"
// for depth-2 nested arrays). ItemSelectors and DedupKeys carry all array paths;
// legacy ItemSelector and DedupKey remain populated for single-list schemas.
type FieldHints struct {
	Coerce     map[string]string // field path -> coerce kind
	CSSHint    map[string]string
	Regex      map[string]string
	JSONLDPath map[string]string
	Trim       map[string]bool
	Multiple   map[string]bool
	// ItemSelector is the legacy scalar x-magpie.item_selector for a
	// single-list schema; DedupKey its x-magpie.dedup_key field name.
	ItemSelector  string
	DedupKey      string
	ItemSelectors map[string]string // array path -> item_selector
	DedupKeys     map[string]string // array path -> dedup_key
}

// Schema bundles the compiled validator with its hints.
type Schema struct {
	Raw       any                `json:"raw,omitempty"`
	Validator *jsonschema.Schema `json:"-"`
	Hints     FieldHints         `json:"hints,omitempty"`
}

// LoadSchema loads YAML or JSON draft 2020-12, compiles, parses x-magpie.
func LoadSchema(path string) (*Schema, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("extract: read schema %s: %w", path, err)
	}
	return ParseSchema(data)
}

// SchemaFields returns the schema's top-level property names, sorted —
// nil when the root is not an object or has no properties. One definition
// for the selector engine, the library listing and the draft check
// (selector.SchemaFields delegates here).
func SchemaFields(sch *Schema) []string {
	obj, ok := sch.Raw.(map[string]any)
	if !ok {
		return nil
	}
	props, ok := obj["properties"].(map[string]any)
	if !ok {
		return nil
	}
	var out []string
	for name := range props {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

var errExternalRef = errors.New("magpie doesn't load other files or URLs")

// noExternalRefs refuses every external $ref (D1): a schema is untrusted
// input (desktop renderer, MCP inline schema), and the default loader reads
// local files. Internal "#/..." refs and the draft metaschemas never get here.
type noExternalRefs struct{}

// Load receives the RESOLVED url (a relative ref arrives as file:///<cwd>/…).
func (noExternalRefs) Load(u string) (any, error) {
	return nil, fmt.Errorf("schema $ref %q points outside this schema — %w.\n"+
		"Fix: copy that definition into this schema under \"$defs\" (e.g. \"$defs\": {\"money\": {...}}) "+
		"and point to it with \"$ref\": \"#/$defs/money\"", u, errExternalRef)
}

// ParseSchema parses in-memory schema bytes (YAML or JSON).
func ParseSchema(data []byte) (*Schema, error) {
	var v any
	if err := yaml.Unmarshal(data, &v); err != nil {
		return nil, fmt.Errorf("extract: parse schema: %w", err)
	}
	v = yamlToJSON(v)
	rawJSON, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("extract: marshal schema: %w", err)
	}
	c := jsonschema.NewCompiler()
	c.UseLoader(noExternalRefs{})
	if err := c.AddResource("schema.json", v); err != nil {
		return nil, fmt.Errorf("extract: add schema: %w", err)
	}
	sch, err := c.Compile("schema.json")
	if err != nil {
		// LoadURLError has no Unwrap: surface the refusal alone so its fix
		// line isn't buried under the compiler's "failing loading" wrapper.
		var le *jsonschema.LoadURLError
		if errors.As(err, &le) && errors.Is(le.Err, errExternalRef) {
			return nil, fmt.Errorf("extract: %w", le.Err)
		}
		return nil, fmt.Errorf("extract: compile schema: %w", err)
	}
	s := &Schema{Raw: v, Validator: sch, Hints: FieldHints{
		Coerce: map[string]string{}, CSSHint: map[string]string{},
		Regex: map[string]string{}, JSONLDPath: map[string]string{},
		Trim: map[string]bool{}, Multiple: map[string]bool{},
		ItemSelectors: map[string]string{}, DedupKeys: map[string]string{},
	}}
	if err := s.parseHints(v, ""); err != nil {
		return nil, err
	}
	_ = rawJSON
	return s, nil
}

func yamlToJSON(v any) any {
	switch t := v.(type) {
	case map[string]any:
		m := make(map[string]any, len(t))
		for k, e := range t {
			m[k] = yamlToJSON(e)
		}
		return m
	case []any:
		for i, e := range t {
			t[i] = yamlToJSON(e)
		}
		return t
	default:
		return v
	}
}

var knownCoerce = map[string]bool{
	"int": true, "float": true, "eur_decimal": true,
	"iso_date": true, "bool": true, "trim": true, "regex": true,
}

func (s *Schema) parseHints(node any, path string) error {
	obj, ok := node.(map[string]any)
	if !ok {
		return nil
	}
	field := strings.TrimPrefix(path, "/properties/")
	isArray := obj["type"] == "array"
	if xg, ok := obj["x-magpie"].(map[string]any); ok {
		if str, ok := xg["coerce"].(string); ok && str != "" {
			if !knownCoerce[str] {
				return fmt.Errorf("extract: unknown x-magpie.coerce %q at %s", str, path)
			}
			s.Hints.Coerce[field] = str
		}
		if str, ok := xg["css_hint"].(string); ok {
			s.Hints.CSSHint[field] = str
		}
		if str, ok := xg["regex"].(string); ok {
			s.Hints.Regex[field] = str
		}
		if str, ok := xg["jsonld_path"].(string); ok {
			s.Hints.JSONLDPath[field] = str
		}
		if b, ok := xg["trim"].(bool); ok && b {
			s.Hints.Trim[field] = true
		}
		if b, ok := xg["multiple"].(bool); ok && b {
			s.Hints.Multiple[field] = true
		}
		if str, ok := xg["item_selector"].(string); ok {
			if !isArray {
				return fmt.Errorf("extract: x-magpie.item_selector must sit on the array property at %s", path)
			}
			s.Hints.ItemSelectors[field] = str
			if s.Hints.ItemSelector == "" {
				s.Hints.ItemSelector = str
			}
		}
		if str, ok := xg["dedup_key"].(string); ok && isArray {
			s.Hints.DedupKeys[field] = str
			if s.Hints.DedupKey == "" {
				s.Hints.DedupKey = str
			}
		}
	}
	if props, ok := obj["properties"].(map[string]any); ok {
		for name, sub := range props {
			if err := s.parseHints(sub, path+"/properties/"+name); err != nil {
				return err
			}
		}
	}
	// The list walk: an array-of-objects property's item hints land under
	// "<arrayprop>.<field>" (and depth-2 nested arrays under
	// "<arrayprop>.<subprop>.<field>") so scoped extraction can look them up
	// by the same key a top-level field uses.
	if isArray {
		if item, ok := obj["items"].(map[string]any); ok {
			if props, ok := item["properties"].(map[string]any); ok {
				for name, sub := range props {
					if err := s.parseItemHints(sub, field+"."+name, path+"/items/properties/"+name, 1); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

// parseItemHints records one item field's x-magpie block under key,
// recursing into nested array-of-objects properties up to depth 2.
func (s *Schema) parseItemHints(node any, key, path string, depth int) error {
	obj, ok := node.(map[string]any)
	if !ok {
		return nil
	}
	isArray := obj["type"] == "array"
	if xg, ok := obj["x-magpie"].(map[string]any); ok {
		if str, ok := xg["coerce"].(string); ok && str != "" {
			if !knownCoerce[str] {
				return fmt.Errorf("extract: unknown x-magpie.coerce %q at %s", str, path)
			}
			s.Hints.Coerce[key] = str
		}
		if str, ok := xg["css_hint"].(string); ok {
			s.Hints.CSSHint[key] = str
		}
		if str, ok := xg["regex"].(string); ok {
			s.Hints.Regex[key] = str
		}
		if str, ok := xg["jsonld_path"].(string); ok {
			s.Hints.JSONLDPath[key] = str
		}
		if b, ok := xg["trim"].(bool); ok && b {
			s.Hints.Trim[key] = true
		}
		if b, ok := xg["multiple"].(bool); ok && b {
			s.Hints.Multiple[key] = true
		}
		if str, ok := xg["item_selector"].(string); ok {
			if !isArray {
				return fmt.Errorf("extract: x-magpie.item_selector must sit on the array property at %s", path)
			}
			s.Hints.ItemSelectors[key] = str
		} else if _, exists := xg["item_selector"]; exists && !isArray {
			return fmt.Errorf("extract: x-magpie.item_selector must sit on the array property at %s", path)
		}
		if str, ok := xg["dedup_key"].(string); ok && isArray {
			s.Hints.DedupKeys[key] = str
		}
	}
	if isArray && depth < 2 {
		if item, ok := obj["items"].(map[string]any); ok {
			if props, ok := item["properties"].(map[string]any); ok {
				for name, sub := range props {
					if err := s.parseItemHints(sub, key+"."+name, path+"/items/properties/"+name, depth+1); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

// ErrListShape marks a mis-shaped list schema, rejected pre-I/O at both
// edges (scrape.ValidateOptions and crawl's newCrawlContext) → exit 2.
// errors.Is matches it; the message is the D1 text verbatim (it crosses
// the MCP boundary to agents).
var ErrListShape = errors.New("extract: list schema shape")

// ListShapeError carries one exact shape message and matches ErrListShape.
type ListShapeError struct{ msg string }

func (e *ListShapeError) Error() string   { return e.msg }
func (e *ListShapeError) Is(t error) bool { return t == ErrListShape }

// ValidateListShape rejects bare top-level arrays (must be wrapped in an
// object property) and nested object arrays deeper than depth 2
// (e.g. a[].b[].c[]). Multiple top-level arrays of objects, depth-2 nested
// object arrays, and scalar arrays pass; nil is a no-op (corpus crawls).
func ValidateListShape(sch *Schema) error {
	if sch == nil {
		return nil
	}
	obj, ok := sch.Raw.(map[string]any)
	if !ok {
		return nil
	}
	if obj["type"] == "array" {
		return &ListShapeError{"extract: a list schema must wrap the array in an object property, e.g. {\"type\":\"object\",\"properties\":{\"items\":{\"type\":\"array\",\"items\":{…}}}}"}
	}
	props, _ := obj["properties"].(map[string]any)
	return checkListDepth(props, 0, "")
}

func checkListDepth(props map[string]any, depth int, prefix string) error {
	if len(props) == 0 {
		return nil
	}
	names := make([]string, 0, len(props))
	for name := range props {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		m, ok := props[name].(map[string]any)
		if !ok || m["type"] != "array" {
			continue
		}
		item, ok := m["items"].(map[string]any)
		if !ok {
			continue
		}
		subProps, ok := item["properties"].(map[string]any)
		if !ok || subProps == nil {
			continue // scalar array
		}
		path := name
		if prefix != "" {
			path = prefix + "." + name
		}
		nextDepth := depth + 1
		if nextDepth >= 3 {
			return &ListShapeError{fmt.Sprintf("extract: nested list depth exceeds maximum of 2 at %s", path)}
		}
		if err := checkListDepth(subProps, nextDepth, path); err != nil {
			return err
		}
	}
	return nil
}

// Validate checks doc bytes against the schema. Returns the raw error
// (a *jsonschema.ValidationError) so the repair loop can embed err.Error()
// verbatim — v6 renders "- at '/price': got string, want number".
func (s *Schema) Validate(doc []byte) error {
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(doc))
	if err != nil {
		return fmt.Errorf("extract: parse output: %w", err)
	}
	if err := s.Validator.Validate(inst); err != nil {
		return err
	}
	return nil
}

// JSONLDWalk resolves a minimal $.a.b.0.c path against sidecar JSON.
func JSONLDWalk(sidecar json.RawMessage, path string) (any, bool) {
	if len(sidecar) == 0 || !strings.HasPrefix(path, "$.") {
		return nil, false
	}
	var v any
	if err := json.Unmarshal(sidecar, &v); err != nil {
		return nil, false
	}
	// If sidecar is an array of blocks, search each.
	cands := []any{v}
	if arr, ok := v.([]any); ok {
		cands = arr
	}
	for _, c := range cands {
		if out, ok := walkOne(c, strings.Split(strings.TrimPrefix(path, "$."), ".")); ok {
			return out, true
		}
	}
	return nil, false
}

func walkOne(v any, parts []string) (any, bool) {
	for _, p := range parts {
		switch t := v.(type) {
		case map[string]any:
			nv, ok := t[p]
			if !ok {
				return nil, false
			}
			v = nv
		case []any:
			i, err := strconv.Atoi(p)
			if err != nil || i < 0 || i >= len(t) {
				return nil, false
			}
			v = t[i]
		default:
			return nil, false
		}
	}
	return v, true
}
