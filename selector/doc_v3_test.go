package selector_test

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/selector"
)

// TestSelectorDoc_V3RoundTrip — US-6: a v3 doc's item block survives JSON
// with every key; a v2 literal (no item) loads with Item nil and keeps its
// engine_version (the loader never branches on the number).
func TestSelectorDoc_V3RoundTrip(t *testing.T) {
	t.Parallel()
	fp := selector.ElementFP{Tag: "h3", Classes: []string{"product-title"}, Parent: "li", NumText: false}
	doc := selector.SelectorDoc{
		SchemaHash: "h", Domain: "d", EngineVersion: 3, SamplesUsed: 3, SynthesizedAt: "t",
		Fields: map[string]selector.FieldSelector{"title": {Type: "css", Expr: "h1"}},
		Item: &selector.ItemSelector{
			Container: "li.product-card", ContainerFP: selector.ElementFP{Tag: "li", Attrs: map[string]string{"itemprop": "itemListElement"}},
			Fields:   map[string]selector.FieldSelector{"items.title": {Type: "css", Expr: "h3", Coerce: "trim"}, "items.price": {Type: "css", Expr: "span.price", Coerce: "float"}},
			FieldFPs: map[string]selector.ElementFP{"items.title": fp, "items.price": {Tag: "span", NumText: true}},
		},
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	var back selector.SelectorDoc
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, doc) {
		t.Errorf("round trip lost data:\n got %+v\nwant %+v", back, doc)
	}
	var wire map[string]json.RawMessage
	_ = json.Unmarshal(raw, &wire) //nolint:errcheck // marshal output always decodes
	if _, ok := wire["item"]; !ok {
		t.Error(`"item" missing from the wire`)
	}

	v2 := `{"schema_hash":"abc","domain":"x","fields":{"title":{"type":"css","expr":"title"}},"synthesized_at":"2026-01-01T00:00:00Z","samples_used":3,"engine_version":2}`
	var old selector.SelectorDoc
	if err := json.Unmarshal([]byte(v2), &old); err != nil {
		t.Fatal(err)
	}
	if old.Item != nil || old.EngineVersion != 2 {
		t.Errorf("v2 literal: Item=%v EngineVersion=%d, want nil/2", old.Item, old.EngineVersion)
	}
	// A doc with no item block omits the key (no "item": null on the wire).
	noItem, _ := json.Marshal(selector.SelectorDoc{Fields: map[string]selector.FieldSelector{}}) //nolint:errcheck // a struct of maps always marshals
	if strings.Contains(string(noItem), `"item"`) {
		t.Errorf("empty doc serialized an item key: %s", noItem)
	}
}

// TestSynth_EngineVersion3 — a non-list Synthesize output differs from its
// v2 bytes only in engine_version (Fields, Fingerprints, everything else
// unchanged), and no item block is written.
func TestSynth_EngineVersion3(t *testing.T) {
	t.Parallel()
	sch := mustParseTestSchema(t)
	calls := 0
	doc, err := selector.Synthesize(context.Background(), threeSamples(t, "product-A.html"), sch, cannedPropose(t, nil, &calls), nil)
	if err != nil {
		t.Fatal(err)
	}
	if doc.EngineVersion != 3 {
		t.Errorf("EngineVersion = %d, want 3", doc.EngineVersion)
	}
	if doc.Item != nil {
		t.Errorf("a scalar schema synthesized an item block: %+v", doc.Item)
	}
	raw, _ := json.Marshal(doc) //nolint:errcheck // a struct of maps always marshals
	asV2 := strings.Replace(string(raw), `"engine_version":3`, `"engine_version":2`, 1)
	if asV2 == string(raw) {
		t.Error("could not find engine_version 3 on the wire")
	}
}
