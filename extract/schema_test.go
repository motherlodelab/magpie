package extract

import (
	"errors"
	"strings"
	"testing"
)

const listSchemaYAML = `
type: object
required: [items]
properties:
  title:
    type: string
    x-magpie:
      css_hint: h1
  items:
    type: array
    x-magpie:
      item_selector: li.product-card
      dedup_key: url
    items:
      type: object
      required: [title, url]
      properties:
        title:
          type: string
        price:
          type: number
          x-magpie:
            coerce: float
        url:
          type: string
          x-magpie:
            css_hint: a.product-link
`

func mustParse(t *testing.T, yaml string) *Schema {
	t.Helper()
	sch, err := ParseSchema([]byte(yaml))
	if err != nil {
		t.Fatalf("ParseSchema: %v", err)
	}
	return sch
}

// TestParseHints_ItemsWalk — US-4: x-magpie hints on item fields reach
// the engine under "<arrayprop>.<field>"; the array property's own
// item_selector / dedup_key land on the two scalars; top-level hints are
// unchanged (regression); a misplaced item_selector names its path.
func TestParseHints_ItemsWalk(t *testing.T) {
	t.Parallel()
	sch := mustParse(t, listSchemaYAML)
	if got := sch.Hints.Coerce["items.price"]; got != "float" {
		t.Errorf("Coerce[items.price] = %q, want float (parseHints never walked items before)", got)
	}
	if got := sch.Hints.CSSHint["items.url"]; got != "a.product-link" {
		t.Errorf("CSSHint[items.url] = %q, want a.product-link", got)
	}
	if got := sch.Hints.CSSHint["title"]; got != "h1" {
		t.Errorf("top-level CSSHint[title] = %q, want h1 (regression)", got)
	}
	if sch.Hints.ItemSelector != "li.product-card" || sch.Hints.DedupKey != "url" {
		t.Errorf("ItemSelector/DedupKey = %q/%q, want li.product-card/url", sch.Hints.ItemSelector, sch.Hints.DedupKey)
	}

	_, err := ParseSchema([]byte("type: object\nproperties:\n  title:\n    type: string\n    x-magpie:\n      item_selector: h1\n"))
	if err == nil || !strings.Contains(err.Error(), "x-magpie.item_selector must sit on the array property at /properties/title") {
		t.Errorf("misplaced item_selector err = %v, want it to name the path", err)
	}
}

// TestValidateListShape — US-3: the ONE list-shape predicate. A bare
// top-level array gets the wrap-it message; two arrays of objects get the
// count; a D1-shaped or scalar-only schema passes; nil is a no-op.
func TestValidateListShape(t *testing.T) {
	t.Parallel()
	bare := mustParse(t, "type: array\nitems:\n  type: object\n  properties:\n    a: {type: string}\n")
	err := ValidateListShape(bare)
	const wantWrap = `extract: a list schema must wrap the array in an object property, e.g. {"type":"object","properties":{"items":{"type":"array","items":{…}}}}`
	if err == nil || err.Error() != wantWrap {
		t.Errorf("bare array err = %v, want %q", err, wantWrap)
	}
	if !errors.Is(err, ErrListShape) {
		t.Error("bare array error does not wrap ErrListShape")
	}
	two := mustParse(t, "type: object\nproperties:\n  a: {type: array, items: {type: object, properties: {x: {type: string}}}}\n  b: {type: array, items: {type: object, properties: {y: {type: string}}}}\n")
	if err := ValidateListShape(two); err != nil {
		t.Errorf("two arrays err = %v, want nil (multi-array schemas allowed)", err)
	}
	if err := ValidateListShape(mustParse(t, listSchemaYAML)); err != nil {
		t.Errorf("D1-shaped schema: %v", err)
	}
	if err := ValidateListShape(mustParse(t, "type: object\nproperties:\n  title: {type: string}\n")); err != nil {
		t.Errorf("scalar-only schema: %v", err)
	}
	if err := ValidateListShape(nil); err != nil {
		t.Errorf("nil schema: %v (corpus crawls carry one)", err)
	}
	// An array of scalars is not a list property: neither rejection applies.
	if err := ValidateListShape(mustParse(t, "type: object\nproperties:\n  tags: {type: array, items: {type: string}}\n")); err != nil {
		t.Errorf("array of scalars: %v", err)
	}
}

func TestValidateListShape_MultiArrayAndNested(t *testing.T) {
	t.Parallel()
	// Multi-array top-level schema.
	multi := mustParse(t, `
type: object
properties:
  products:
    type: array
    items:
      type: object
      properties:
        name: {type: string}
        price: {type: number}
  categories:
    type: array
    items:
      type: object
      properties:
        title: {type: string}
`)
	if err := ValidateListShape(multi); err != nil {
		t.Errorf("multi-array schema rejected: %v", err)
	}

	// Depth-2 nested object array + scalar array inside items.
	nested := mustParse(t, `
type: object
properties:
  products:
    type: array
    items:
      type: object
      properties:
        name: {type: string}
        tags:
          type: array
          items: {type: string}
        variants:
          type: array
          items:
            type: object
            properties:
              sku: {type: string}
              price: {type: number}
`)
	if err := ValidateListShape(nested); err != nil {
		t.Errorf("depth-2 nested schema rejected: %v", err)
	}

	// Bare top-level array still rejected.
	bare := mustParse(t, "type: array\nitems:\n  type: object\n  properties:\n    a: {type: string}\n")
	if err := ValidateListShape(bare); !errors.Is(err, ErrListShape) {
		t.Errorf("bare top-level array err = %v, want ErrListShape", err)
	}

	// Depth-3 nested object array rejected with ListShapeError.
	depth3 := mustParse(t, `
type: object
properties:
  a:
    type: array
    items:
      type: object
      properties:
        b:
          type: array
          items:
            type: object
            properties:
              c:
                type: array
                items:
                  type: object
                  properties:
                    x: {type: string}
`)
	err := ValidateListShape(depth3)
	if err == nil {
		t.Fatal("depth-3 nested object array accepted, want ListShapeError")
	}
	var lse *ListShapeError
	if !errors.As(err, &lse) || !errors.Is(err, ErrListShape) {
		t.Errorf("depth-3 err = %T (%v), want *ListShapeError wrapping ErrListShape", err, err)
	}
}

func TestParseHints_NestedItemSelectors(t *testing.T) {
	t.Parallel()
	sch := mustParse(t, `
type: object
properties:
  products:
    type: array
    x-magpie:
      item_selector: div.product
      dedup_key: name
    items:
      type: object
      properties:
        name:
          type: string
          x-magpie:
            css_hint: h2.name
        variants:
          type: array
          x-magpie:
            item_selector: li.variant
            dedup_key: sku
          items:
            type: object
            properties:
              sku:
                type: string
                x-magpie:
                  css_hint: span.sku
              price:
                type: number
                x-magpie:
                  coerce: float
`)
	if got := sch.Hints.ItemSelectors["products"]; got != "div.product" {
		t.Errorf("ItemSelectors[products] = %q, want div.product", got)
	}
	if got := sch.Hints.ItemSelectors["products.variants"]; got != "li.variant" {
		t.Errorf("ItemSelectors[products.variants] = %q, want li.variant", got)
	}
	if got := sch.Hints.DedupKeys["products"]; got != "name" {
		t.Errorf("DedupKeys[products] = %q, want name", got)
	}
	if got := sch.Hints.DedupKeys["products.variants"]; got != "sku" {
		t.Errorf("DedupKeys[products.variants] = %q, want sku", got)
	}
	if got := sch.Hints.CSSHint["products.variants.sku"]; got != "span.sku" {
		t.Errorf("CSSHint[products.variants.sku] = %q, want span.sku", got)
	}
	if got := sch.Hints.Coerce["products.variants.price"]; got != "float" {
		t.Errorf("Coerce[products.variants.price] = %q, want float", got)
	}
	// Single-list schema still populates legacy scalar ItemSelector/DedupKey.
	if sch.Hints.ItemSelector != "div.product" || sch.Hints.DedupKey != "name" {
		t.Errorf("legacy ItemSelector/DedupKey = %q/%q, want div.product/name", sch.Hints.ItemSelector, sch.Hints.DedupKey)
	}
}
