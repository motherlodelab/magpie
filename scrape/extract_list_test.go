package scrape

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/selector"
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

type multiSnapshotStub struct {
	pages []fetch.PageSnapshot
}

func (m multiSnapshotStub) Fetch(_ context.Context, req fetch.FetchRequest) (*fetch.FetchResponse, error) {
	h := make(http.Header)
	h.Set("Content-Type", "text/html; charset=utf-8")
	last := m.pages[len(m.pages)-1]
	return &fetch.FetchResponse{
		URL:        req.URL,
		FinalURL:   req.URL,
		StatusCode: 200,
		Headers:    h,
		HTML:       last.HTML,
		Pages:      m.pages,
	}, nil
}

func TestCachedNestedSingleList_PopulatesRecordsAndPages(t *testing.T) {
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
        variants:
          type: array
          items:
            type: object
            properties:
              sku: {type: string}
            required: [sku]
      required: [name, variants]
required: [products]
`))
	if err != nil {
		t.Fatal(err)
	}

	page1 := `<html><head><title>Catalog Page 1</title></head><body><main>
		<p>Browse our full hardware catalog with detailed product variants and SKUs below.</p>
		<div class="prod"><h2 class="pname">Hammer</h2><ul><li class="var"><span class="sku">HM-1</span></li></ul></div>
	</main></body></html>`
	page2 := `<html><head><title>Catalog Page 2</title></head><body><main>
		<p>Browse our full hardware catalog with detailed product variants and SKUs below.</p>
		<div class="prod"><h2 class="pname">Wrench</h2><ul><li class="var"><span class="sku">WR-2</span></li></ul></div>
	</main></body></html>`

	doc := selector.SelectorDoc{
		SchemaHash:    selector.SchemaHash(sch),
		Domain:        "shop.example",
		EngineVersion: 4,
		Items: map[string]*selector.ItemSelector{
			"products": {
				Container: ".prod",
				Fields: map[string]selector.FieldSelector{
					"products.name": {Type: "css", Expr: ".pname"},
				},
				SubItems: map[string]*selector.ItemSelector{
					"variants": {
						Container: ".var",
						Fields: map[string]selector.FieldSelector{
							"products.variants.sku": {Type: "css", Expr: ".sku"},
						},
					},
				},
			},
		},
	}
	docBytes, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}

	db := openTestDB(t)
	if err := db.PutSelectors("shop.example", selector.SchemaHash(sch), string(docBytes), 2); err != nil {
		t.Fatalf("PutSelectors: %v", err)
	}

	res, err := Run(t.Context(), Deps{
		DB: db,
		Fetcher: multiSnapshotStub{pages: []fetch.PageSnapshot{
			{URL: "https://shop.example/catalog?p=1", HTML: []byte(page1)},
			{URL: "https://shop.example/catalog?p=2", HTML: []byte(page2)},
		}},
		APIKeyFor: func(string) string { return "sk-test" },
		ExtractorFor: func(_, _, _ string, _ *extract.Schema, _ string) (extract.Extractor, error) {
			return &stubVisionExtractor{}, nil
		},
	}, "https://shop.example/catalog", Options{
		Schema:   sch,
		Render:   "static",
		Provider: "openai",
		Model:    "gpt-4o-mini",
		UseCache: true,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.FromCache {
		t.Fatalf("FromCache = false, want true")
	}
	if res.Pages != 2 {
		t.Errorf("Pages = %d, want 2", res.Pages)
	}
	if len(res.Records) != 2 {
		t.Fatalf("len(Records) = %d, want 2 (got %#v)", len(res.Records), res.Records)
	}
	if res.Records[0]["name"] != "Hammer" || res.Records[1]["name"] != "Wrench" {
		t.Errorf("Records = %#v, want Hammer and Wrench", res.Records)
	}
}
