package selector

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/extract"

	"github.com/andybalholm/cascadia"
)

func mustMarshalPack(f *testing.F, entries []SelectorDoc, version string) []byte {
	f.Helper()
	raw, err := MarshalPack(entries, version)
	if err != nil {
		f.Fatal(err)
	}
	return raw
}

func FuzzValidatePack(f *testing.F) {
	v1Pack := mustMarshalPack(f, []SelectorDoc{{
		Domain:        "example.com",
		SchemaHash:    "abc123",
		EngineVersion: 1,
		Fields: map[string]FieldSelector{
			"title": {Type: "css", Expr: "h1.title"},
			"price": {Type: "css", Expr: ".price", Regex: `[0-9]+\.[0-9]{2}`},
		},
	}}, "0.7.1")
	v2Pack := mustMarshalPack(f, []SelectorDoc{{
		Domain:        "shop.example.com",
		SchemaHash:    "def456",
		EngineVersion: 2,
		Fields: map[string]FieldSelector{
			"name": {Type: "jsonld", Expr: "name"},
			"sku":  {Type: "css", Expr: "[data-sku]"},
		},
	}}, "0.7.1")
	v3Pack := mustMarshalPack(f, []SelectorDoc{{
		Domain:        "list.example.com",
		SchemaHash:    "ghi789",
		EngineVersion: 3,
		Fields:        map[string]FieldSelector{},
		Item: &ItemSelector{
			Container: "ul.items > li",
			Fields: map[string]FieldSelector{
				"items.title": {Type: "css", Expr: "a.name"},
				"items.price": {Type: "css", Expr: "span.price", Regex: `\d+`},
			},
		},
	}}, "0.7.1")

	seeds := [][]byte{
		v1Pack,
		v2Pack,
		v3Pack,
		[]byte(``),
		[]byte(`{`),
		[]byte(`null`),
		[]byte(`[]`),
		[]byte(`{"pack_version":99,"entries":[]}`),
		[]byte(`{"pack_version":1,"entries":[{"domain":"ex.com","schema_hash":"h","engine_version":0,"fields":{}}]}`),
		[]byte(`{"pack_version":1,"entries":[{"domain":"ex.com","schema_hash":"h","engine_version":4,"fields":{}}]}`),
		[]byte(`{"pack_version":1,"entries":[{"domain":"","schema_hash":"h","engine_version":2,"fields":{}}]}`),
		[]byte(`{"pack_version":1,"entries":[{"domain":"ex.com","schema_hash":"","engine_version":2,"fields":{}}]}`),
		[]byte(`{"pack_version":1,"entries":[{"domain":"ex.com","schema_hash":"h","engine_version":2,"fields":{"a":{"type":"css","expr":"a["}}}]}`),
		[]byte(`{"pack_version":1,"entries":[{"domain":"ex.com","schema_hash":"h","engine_version":2,"fields":{"a":{"type":"css","expr":":::"}}}]}`),
		[]byte(`{"pack_version":1,"entries":[{"domain":"ex.com","schema_hash":"h","engine_version":2,"fields":{"a":{"type":"css","expr":"div","regex":"[unclosed"}}}]}`),
		[]byte(`{"pack_version":1,"entries":[{"domain":"ex.com","schema_hash":"h","engine_version":2,"fields":{"a":{"type":"css","expr":"div","regex":"(a+)+$"}}}]}`),
		[]byte(`{"pack_version":1,"entries":[{"domain":"ex.com","schema_hash":"h","engine_version":2,"fields":{"a":{"type":"xpath","expr":"//div"}}}]}`),
		[]byte(`{"pack_version":1,"entries":[{"domain":"ex.com","schema_hash":"h","engine_version":3,"item":{"container":"a[","fields":{}}}]}`),
	}
	for _, s := range seeds {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		pack, err := ValidatePack(data)
		if err != nil {
			return
		}
		if pack.PackVersion != PackVersion {
			t.Fatalf("accepted pack_version %d, want %d", pack.PackVersion, PackVersion)
		}
		for i, doc := range pack.Entries {
			if strings.TrimSpace(doc.Domain) == "" || strings.TrimSpace(doc.SchemaHash) == "" {
				t.Fatalf("entry %d accepted with empty domain or schema_hash", i)
			}
			if doc.EngineVersion < minEngineVersion || doc.EngineVersion > maxEngineVersion {
				t.Fatalf("entry %d accepted with engine_version %d", i, doc.EngineVersion)
			}
			for name, sel := range doc.Fields {
				if (sel.Type == "css" || (sel.Type == "" && sel.Expr != "")) && sel.Expr != "" {
					if _, cerr := cascadia.Compile(sel.Expr); cerr != nil {
						t.Fatalf("entry %d field %q accepted invalid CSS %q: %v", i, name, sel.Expr, cerr)
					}
				}
				if sel.Regex != "" {
					if _, rerr := regexp.Compile(sel.Regex); rerr != nil {
						t.Fatalf("entry %d field %q accepted invalid regex %q: %v", i, name, sel.Regex, rerr)
					}
				}
			}
			if doc.Item != nil {
				if _, cerr := cascadia.Compile(doc.Item.Container); cerr != nil {
					t.Fatalf("entry %d accepted invalid item.container %q: %v", i, doc.Item.Container, cerr)
				}
			}
		}
	})
}

const fuzzSingleSchemaYAML = `$schema: "https://json-schema.org/draft/2020-12/schema"
type: object
properties:
  title:
    type: string
  price:
    type: number
    x-magpie: { coerce: "eur_decimal" }
`

const fuzzListSchemaYAML = `$schema: "https://json-schema.org/draft/2020-12/schema"
type: object
properties:
  items:
    type: array
    items:
      type: object
      properties:
        title:
          type: string
        price:
          type: string
`

func FuzzSelectorApply(f *testing.F) {
	singleSch, err := extract.ParseSchema([]byte(fuzzSingleSchemaYAML))
	if err != nil {
		f.Fatal(err)
	}
	listSch, err := extract.ParseSchema([]byte(fuzzListSchemaYAML))
	if err != nil {
		f.Fatal(err)
	}

	validSinglePack := mustMarshalPack(f, []SelectorDoc{{
		Domain:        "example.com",
		SchemaHash:    SchemaHash(singleSch),
		EngineVersion: 2,
		Fields: map[string]FieldSelector{
			"title": {Type: "css", Expr: "h1"},
			"price": {Type: "css", Expr: ".price"},
		},
	}}, "0.7.1")
	validListPack := mustMarshalPack(f, []SelectorDoc{{
		Domain:        "example.com",
		SchemaHash:    SchemaHash(listSch),
		EngineVersion: 3,
		Item: &ItemSelector{
			Container: "ul > li",
			Fields: map[string]FieldSelector{
				"items.title": {Type: "css", Expr: "a"},
				"items.price": {Type: "css", Expr: "span"},
			},
		},
	}}, "0.7.1")

	f.Add(`<html><body><h1>Widget</h1><span class="price">12,99 €</span></body></html>`, validSinglePack)
	f.Add(`<html><body><ul><li><a>One</a><span>$1</span></li><li><a>Two</a><span>$2</span></li></ul></body></html>`, validListPack)
	f.Add(`<div><p><span>unclosed`, validSinglePack)
	f.Add(`<<<>>>`, []byte(`{"entries":[{"fields":{"title":{"type":"css","expr":"a["}}}]}`))
	f.Add(``, []byte(`not-json`))

	f.Fuzz(func(t *testing.T, html string, packJSON []byte) {
		// Cap input size so fuzz iterations stay fast and bounded in memory.
		if len(html) > 128<<10 || len(packJSON) > 128<<10 {
			return
		}
		var pack Pack
		if err := json.Unmarshal(packJSON, &pack); err != nil {
			// Also exercise applying a fallback doc directly against arbitrary HTML.
			doc := SelectorDoc{
				Domain:        "fuzz.local",
				SchemaHash:    SchemaHash(singleSch),
				EngineVersion: 2,
				Fields: map[string]FieldSelector{
					"title": {Type: "css", Expr: "h1"},
					"price": {Type: "css", Expr: ".price"},
				},
			}
			NewApplier(doc, singleSch).Apply(html, nil)
			return
		}
		for _, doc := range pack.Entries {
			NewApplier(doc, singleSch).Apply(html, nil)
			NewApplier(doc, listSch).ApplyList(html, nil)
		}
	})
}
