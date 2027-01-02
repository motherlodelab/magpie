package selector_test

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/selector"
)

const multiNestedSchemaYAML = `
type: object
properties:
  store_name:
    type: string
  products:
    type: array
    items:
      type: object
      properties:
        name:
          type: string
        variants:
          type: array
          items:
            type: object
            properties:
              sku:
                type: string
              price:
                type: number
                x-magpie:
                  coerce: float
  categories:
    type: array
    items:
      type: object
      properties:
        title:
          type: string
`

const nestedHTML1 = `<html><body>
<h1 class="store-title">Magpie Shop</h1>
<div class="products">
  <article class="product-card">
    <h2 class="prod-name">Widget</h2>
    <ul class="variants">
      <li class="variant-row"><span class="v-sku">W-SM</span><span class="v-price">10.50</span></li>
      <li class="variant-row"><span class="v-sku">W-LG</span><span class="v-price">15.00</span></li>
    </ul>
  </article>
  <article class="product-card">
    <h2 class="prod-name">Gadget</h2>
    <ul class="variants">
      <li class="variant-row"><span class="v-sku">G-01</span><span class="v-price">29.99</span></li>
    </ul>
  </article>
</div>
<nav class="cats">
  <a class="cat-link"><span class="cat-title">Hardware</span></a>
  <a class="cat-link"><span class="cat-title">Accessories</span></a>
</nav>
</body></html>`

const nestedHTML2 = `<html><body>
<h1 class="store-title">Magpie Outlet</h1>
<div class="products">
  <article class="product-card">
    <h2 class="prod-name">Sprocket</h2>
    <ul class="variants">
      <li class="variant-row"><span class="v-sku">S-1</span><span class="v-price">5.25</span></li>
      <li class="variant-row"><span class="v-sku">S-2</span><span class="v-price">8.75</span></li>
    </ul>
  </article>
</div>
<nav class="cats">
  <a class="cat-link"><span class="cat-title">Clearance</span></a>
  <a class="cat-link"><span class="cat-title">Bundles</span></a>
  <a class="cat-link"><span class="cat-title">Refurbished</span></a>
</nav>
</body></html>`

func mustParseSchema(t *testing.T, yml string) *extract.Schema {
	t.Helper()
	sch, err := extract.ParseSchema([]byte(yml))
	if err != nil {
		t.Fatalf("ParseSchema: %v", err)
	}
	return sch
}

func TestSelectorV4_MultiArrayAndNested_SynthApply(t *testing.T) {
	t.Parallel()
	sch := mustParseSchema(t, multiNestedSchemaYAML)

	listProps := selector.ListProperties(sch)
	if !slices.Equal(listProps, []string{"categories", "products"}) {
		t.Fatalf("ListProperties = %v, want [categories products]", listProps)
	}
	if fields := selector.ItemFieldsFor(sch, "products.variants"); !slices.Equal(fields, []string{"price", "sku"}) {
		t.Fatalf("ItemFieldsFor(products.variants) = %v, want [price sku]", fields)
	}

	samples := []selector.SynthSample{
		{
			URL:  "https://shop.example/p1",
			HTML: nestedHTML1,
			Truth: map[string]any{
				"store_name": "Magpie Shop",
				"products": []any{
					map[string]any{
						"name": "Widget",
						"variants": []any{
							map[string]any{"sku": "W-SM", "price": 10.5},
							map[string]any{"sku": "W-LG", "price": 15.0},
						},
					},
					map[string]any{
						"name": "Gadget",
						"variants": []any{
							map[string]any{"sku": "G-01", "price": 29.99},
						},
					},
				},
				"categories": []any{
					map[string]any{"title": "Hardware"},
					map[string]any{"title": "Accessories"},
				},
			},
		},
		{
			URL:  "https://shop.example/p2",
			HTML: nestedHTML2,
			Truth: map[string]any{
				"store_name": "Magpie Outlet",
				"products": []any{
					map[string]any{
						"name": "Sprocket",
						"variants": []any{
							map[string]any{"sku": "S-1", "price": 5.25},
							map[string]any{"sku": "S-2", "price": 8.75},
						},
					},
				},
				"categories": []any{
					map[string]any{"title": "Clearance"},
					map[string]any{"title": "Bundles"},
					map[string]any{"title": "Refurbished"},
				},
			},
		},
	}

	doc, err := selector.Synthesize(t.Context(), samples, sch, nil, nil)
	if err != nil {
		t.Fatalf("Synthesize: %v", err)
	}
	if doc.EngineVersion != 4 {
		t.Fatalf("EngineVersion = %d, want 4", doc.EngineVersion)
	}
	if doc.Items == nil || doc.Items["products"] == nil || doc.Items["categories"] == nil {
		t.Fatalf("doc.Items missing expected keys: %+v", doc.Items)
	}
	if doc.Items["products"].SubItems == nil || doc.Items["products"].SubItems["variants"] == nil {
		t.Fatalf("doc.Items[products].SubItems[variants] missing: %+v", doc.Items["products"])
	}

	applier := selector.NewApplier(doc, sch)
	got, missing := applier.ApplyAll(nestedHTML1, nil)
	if len(missing) != 0 {
		t.Fatalf("ApplyAll missing = %v, want none", missing)
	}
	if got["store_name"] != "Magpie Shop" {
		t.Errorf("store_name = %v, want Magpie Shop", got["store_name"])
	}
	prods, ok := got["products"].([]any)
	if !ok || len(prods) != 2 {
		t.Fatalf("products = %#v, want 2 items", got["products"])
	}
	p0 := prods[0].(map[string]any)
	if p0["name"] != "Widget" {
		t.Errorf("products[0].name = %v, want Widget", p0["name"])
	}
	vars0, ok := p0["variants"].([]any)
	if !ok || len(vars0) != 2 {
		t.Fatalf("products[0].variants = %#v, want 2 variants", p0["variants"])
	}
	v0 := vars0[0].(map[string]any)
	if v0["sku"] != "W-SM" || v0["price"] != 10.5 {
		t.Errorf("products[0].variants[0] = %#v, want sku=W-SM price=10.5", v0)
	}
	cats, ok := got["categories"].([]any)
	if !ok || len(cats) != 2 {
		t.Fatalf("categories = %#v, want 2 categories", got["categories"])
	}
	if cats[1].(map[string]any)["title"] != "Accessories" {
		t.Errorf("categories[1].title = %v, want Accessories", cats[1])
	}
}

func TestSelectorV4_UncacheableSubfield_GracefulFallback(t *testing.T) {
	t.Parallel()
	sch := mustParseSchema(t, `
type: object
properties:
  products:
    type: array
    items:
      type: object
      properties:
        name: {type: string}
        variants:
          type: array
          items:
            type: object
            properties:
              sku: {type: string}
              promo_badge: {type: string}
`)
	// promo_badge is not in the DOM (e.g. JS-obfuscated), so synthesis leaves it uncached.
	samples := []selector.SynthSample{
		{
			URL:  "https://shop.example/1",
			HTML: nestedHTML1,
			Truth: map[string]any{
				"products": []any{
					map[string]any{
						"name": "Widget",
						"variants": []any{
							map[string]any{"sku": "W-SM", "promo_badge": "HOT"},
							map[string]any{"sku": "W-LG", "promo_badge": "NEW"},
						},
					},
					map[string]any{
						"name": "Gadget",
						"variants": []any{
							map[string]any{"sku": "G-01", "promo_badge": "SALE"},
						},
					},
				},
			},
		},
		{
			URL:  "https://shop.example/2",
			HTML: nestedHTML2,
			Truth: map[string]any{
				"products": []any{
					map[string]any{
						"name": "Sprocket",
						"variants": []any{
							map[string]any{"sku": "S-1", "promo_badge": "DEAL"},
							map[string]any{"sku": "S-2", "promo_badge": "TOP"},
						},
					},
				},
			},
		},
	}

	doc, err := selector.Synthesize(t.Context(), samples, sch, nil, nil)
	if err != nil {
		t.Fatalf("Synthesize: %v", err)
	}
	got, missing := selector.NewApplier(doc, sch).ApplyAll(nestedHTML1, nil)
	if !slices.Contains(missing, "products.variants.promo_badge") {
		t.Fatalf("missing = %v, want products.variants.promo_badge", missing)
	}
	// Healthy fields still extracted deterministically.
	prods, ok := got["products"].([]any)
	if !ok || len(prods) != 2 {
		t.Fatalf("products = %#v, want 2", got["products"])
	}
	v0 := prods[0].(map[string]any)["variants"].([]any)[0].(map[string]any)
	if v0["sku"] != "W-SM" {
		t.Errorf("sku = %v, want W-SM", v0["sku"])
	}
}

func TestSelectorV4_BackwardsCompatV3Pack(t *testing.T) {
	t.Parallel()
	sch := mustParseSchema(t, `
type: object
properties:
  categories:
    type: array
    items:
      type: object
      properties:
        title: {type: string}
`)
	// v3 doc JSON has only Item, no Items.
	v3JSON := `{
		"schema_hash": "abc",
		"domain": "shop.example",
		"fields": {},
		"synthesized_at": "2026-12-01T00:00:00Z",
		"samples_used": 2,
		"engine_version": 3,
		"item": {
			"container": "a.cat-link",
			"container_fp": {"tag": "a", "classes": ["cat-link"]},
			"fields": {
				"categories.title": {"type": "css", "expr": "span.cat-title"}
			},
			"field_fps": {}
		}
	}`
	var doc selector.SelectorDoc
	if err := json.Unmarshal([]byte(v3JSON), &doc); err != nil {
		t.Fatalf("unmarshal v3 doc: %v", err)
	}
	applier := selector.NewApplier(doc, sch)

	// Legacy ApplyList still works.
	recs, nulls := applier.ApplyList(nestedHTML1, nil)
	if len(nulls) != 0 || len(recs) != 2 || recs[0]["title"] != "Hardware" {
		t.Fatalf("ApplyList on v3 doc = (%v, %v), want 2 items starting with Hardware", recs, nulls)
	}
	// New ApplyAll also reads v3 doc losslessly.
	got, missing := applier.ApplyAll(nestedHTML1, nil)
	if len(missing) != 0 {
		t.Fatalf("ApplyAll on v3 doc missing = %v, want none", missing)
	}
	cats := got["categories"].([]any)
	if len(cats) != 2 || cats[1].(map[string]any)["title"] != "Accessories" {
		t.Fatalf("ApplyAll categories = %#v, want 2 items", cats)
	}

	// Pack validation accepts both v3 and v4 docs.
	packBytes, err := selector.MarshalPack([]selector.SelectorDoc{doc}, "0.9.0")
	if err != nil {
		t.Fatalf("MarshalPack: %v", err)
	}
	if _, err := selector.ValidatePack(packBytes); err != nil {
		t.Fatalf("ValidatePack(v3): %v", err)
	}
	doc.EngineVersion = 4
	doc.Items = map[string]*selector.ItemSelector{"categories": doc.Item}
	doc.Item = nil
	packV4, err := selector.MarshalPack([]selector.SelectorDoc{doc}, "0.9.0")
	if err != nil {
		t.Fatalf("MarshalPack(v4): %v", err)
	}
	if _, err := selector.ValidatePack(packV4); err != nil {
		t.Fatalf("ValidatePack(v4): %v", err)
	}
}
