package scrape

import (
	"testing"

	"github.com/motherlodelab/magpie/extract"
)

func TestHealRetains_MultiArray(t *testing.T) {
	t.Parallel()
	sch, err := extract.ParseSchema([]byte(`
type: object
properties:
  products:
    type: array
    items:
      type: object
      properties:
        name: {type: string}
  categories:
    type: array
    items:
      type: object
      properties:
        title: {type: string}
`))
	if err != nil {
		t.Fatal(err)
	}
	// Both arrays non-empty → retained.
	full := map[string]any{
		"products":   []any{map[string]any{"name": "Widget"}},
		"categories": []any{map[string]any{"title": "Tools"}},
	}
	if !healRetains(full, sch) {
		t.Error("healRetains(full) = false, want true")
	}
	// Second array empty → rejected.
	partial := map[string]any{
		"products":   []any{map[string]any{"name": "Widget"}},
		"categories": []any{},
	}
	if healRetains(partial, sch) {
		t.Error("healRetains(partial with empty categories) = true, want false")
	}
}

func TestMergeMissingFields_NestedSubfield(t *testing.T) {
	t.Parallel()
	cached := map[string]any{
		"store_name": "Deterministic Shop",
		"products": []any{
			map[string]any{
				"name": "Widget",
				"variants": []any{
					map[string]any{"sku": "W-SM"},
					map[string]any{"sku": "W-LG"},
				},
			},
		},
	}
	llmRec := map[string]any{
		"store_name": "LLM Overwrite Should Not Win",
		"products": []any{
			map[string]any{
				"name": "LLM Name Should Not Win",
				"variants": []any{
					map[string]any{"sku": "LLM-SKU", "promo_badge": "HOT"},
					map[string]any{"sku": "LLM-SKU-2", "promo_badge": "NEW"},
				},
			},
		},
	}
	merged := mergeMissingFields(cached, llmRec, []string{"products.variants.promo_badge"})
	if merged["store_name"] != "Deterministic Shop" {
		t.Errorf("store_name = %v, want Deterministic Shop", merged["store_name"])
	}
	p0 := merged["products"].([]any)[0].(map[string]any)
	if p0["name"] != "Widget" {
		t.Errorf("name = %v, want Widget", p0["name"])
	}
	vars := p0["variants"].([]any)
	v0 := vars[0].(map[string]any)
	v1 := vars[1].(map[string]any)
	if v0["sku"] != "W-SM" || v0["promo_badge"] != "HOT" {
		t.Errorf("variants[0] = %#v, want sku=W-SM promo_badge=HOT", v0)
	}
	if v1["sku"] != "W-LG" || v1["promo_badge"] != "NEW" {
		t.Errorf("variants[1] = %#v, want sku=W-LG promo_badge=NEW", v1)
	}
}
