package selector_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/motherlodelab/magpie/selector"
)

func sampleValidDoc(engineVersion int) selector.SelectorDoc {
	return selector.SelectorDoc{
		SchemaHash:    "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		Domain:        "shop.example.com",
		SynthesizedAt: "2026-12-29T00:00:00Z",
		SamplesUsed:   3,
		EngineVersion: engineVersion,
		Fields: map[string]selector.FieldSelector{
			"title": {Type: "css", Expr: "h1.product-title", Coerce: "trim", NullRate: 0},
			"price": {Type: "css", Expr: "span.price", Regex: `([0-9]+\.[0-9]{2})`, Coerce: "float", NullRate: 0.05},
			"ean":   {Type: "jsonld", Expr: "$.gtin13", NullRate: 0},
		},
		Fingerprints: map[string]selector.ElementFP{
			"title": {Tag: "h1", Classes: []string{"product-title"}, Parent: "header.hero"},
			"price": {Tag: "span", Classes: []string{"price"}, Attrs: map[string]string{"itemprop": "price"}, NumText: true},
		},
		Item: &selector.ItemSelector{
			Container:   "li.product-card",
			ContainerFP: selector.ElementFP{Tag: "li", Classes: []string{"product-card"}, Attrs: map[string]string{"itemprop": "itemListElement"}},
			Fields: map[string]selector.FieldSelector{
				"items.title": {Type: "css", Expr: "h3.card-title", Coerce: "trim"},
				"items.price": {Type: "css", Expr: "span.card-price", Regex: `\d+\.\d{2}`, Coerce: "float"},
			},
			FieldFPs: map[string]selector.ElementFP{
				"items.title": {Tag: "h3", Classes: []string{"card-title"}, Parent: "li.product-card"},
				"items.price": {Tag: "span", Classes: []string{"card-price"}, NumText: true},
			},
		},
	}
}

func TestPack_ValidateRoundTrip(t *testing.T) {
	t.Parallel()

	entries := []selector.SelectorDoc{sampleValidDoc(3)}
	raw, err := selector.MarshalPack(entries, "0.4.0")
	if err != nil {
		t.Fatalf("MarshalPack: %v", err)
	}

	got, err := selector.ValidatePack(raw)
	if err != nil {
		t.Fatalf("ValidatePack: %v", err)
	}
	if got.PackVersion != selector.PackVersion {
		t.Errorf("PackVersion = %d, want %d", got.PackVersion, selector.PackVersion)
	}
	if got.ExportedAt.IsZero() {
		t.Error("ExportedAt is zero, want non-zero timestamp")
	}
	if got.MagpieVersion != "0.4.0" {
		t.Errorf("MagpieVersion = %q, want %q", got.MagpieVersion, "0.4.0")
	}
	if !reflect.DeepEqual(got.Entries, entries) {
		t.Errorf("Entries round-trip mismatch:\n got: %+v\nwant: %+v", got.Entries, entries)
	}

	// Empty pack marshals entries as [] (not null) and validates cleanly.
	emptyRaw, err := selector.MarshalPack(nil, "")
	if err != nil {
		t.Fatalf("MarshalPack(nil): %v", err)
	}
	if bytes.Contains(emptyRaw, []byte(`"entries": null`)) {
		t.Errorf("empty pack serialized null entries: %s", emptyRaw)
	}
	emptyPack, err := selector.ValidatePack(emptyRaw)
	if err != nil {
		t.Fatalf("ValidatePack(empty): %v", err)
	}
	if len(emptyPack.Entries) != 0 {
		t.Errorf("empty pack entries = %d, want 0", len(emptyPack.Entries))
	}
}

func TestPack_AcceptsEngineVersions1To4(t *testing.T) {
	t.Parallel()

	for _, ver := range []int{1, 2, 3, 4} {
		doc := sampleValidDoc(ver)
		if ver < 3 {
			doc.Item = nil
		}
		raw, err := selector.MarshalPack([]selector.SelectorDoc{doc}, "0.4.0")
		if err != nil {
			t.Fatalf("v%d MarshalPack: %v", ver, err)
		}
		pack, err := selector.ValidatePack(raw)
		if err != nil {
			t.Errorf("engine_version=%d rejected unexpectedly: %v", ver, err)
			continue
		}
		if len(pack.Entries) != 1 || pack.Entries[0].EngineVersion != ver {
			t.Errorf("engine_version=%d decoded as %+v", ver, pack.Entries)
		}
	}

	for _, badVer := range []int{-1, 0, 5, 99} {
		doc := sampleValidDoc(badVer)
		raw, err := selector.MarshalPack([]selector.SelectorDoc{doc}, "0.4.0")
		if err != nil {
			t.Fatalf("bad v%d MarshalPack: %v", badVer, err)
		}
		_, err = selector.ValidatePack(raw)
		if !errors.Is(err, selector.ErrInvalidPack) {
			t.Errorf("engine_version=%d: err = %v, want ErrInvalidPack", badVer, err)
		}
	}
}

func TestPack_RejectsBadCSSAndOversize(t *testing.T) {
	t.Parallel()

	marshalDoc := func(t *testing.T, doc selector.SelectorDoc) []byte {
		t.Helper()
		raw, err := selector.MarshalPack([]selector.SelectorDoc{doc}, "0.4.0")
		if err != nil {
			t.Fatalf("MarshalPack: %v", err)
		}
		return raw
	}

	badFieldCSS := sampleValidDoc(3)
	badFieldCSS.Fields["title"] = selector.FieldSelector{Type: "css", Expr: "div[unclosed"}

	emptyCSSExpr := sampleValidDoc(3)
	emptyCSSExpr.Fields["title"] = selector.FieldSelector{Type: "css", Expr: ""}

	badFieldRegex := sampleValidDoc(3)
	badFieldRegex.Fields["price"] = selector.FieldSelector{Type: "css", Expr: "span.price", Regex: "[unclosed"}

	badFieldType := sampleValidDoc(3)
	badFieldType.Fields["title"] = selector.FieldSelector{Type: "xpath", Expr: "//h1"}

	emptyJSONLD := sampleValidDoc(3)
	emptyJSONLD.Fields["ean"] = selector.FieldSelector{Type: "jsonld", Expr: ""}

	badContainerCSS := sampleValidDoc(3)
	badContainerCSS.Item.Container = ">>>invalid"

	emptyContainerCSS := sampleValidDoc(3)
	emptyContainerCSS.Item.Container = ""

	badItemFieldCSS := sampleValidDoc(3)
	badItemFieldCSS.Item.Fields["items.title"] = selector.FieldSelector{Type: "css", Expr: "h3:nth-child(bad)"}

	badItemFieldRegex := sampleValidDoc(3)
	badItemFieldRegex.Item.Fields["items.price"] = selector.FieldSelector{Type: "css", Expr: "span.card-price", Regex: "(unclosed"}

	emptyDomain := sampleValidDoc(3)
	emptyDomain.Domain = ""

	emptyHash := sampleValidDoc(3)
	emptyHash.SchemaHash = ""

	wrongPackVer, _ := json.Marshal(selector.Pack{PackVersion: 2, Entries: []selector.SelectorDoc{sampleValidDoc(3)}}) //nolint:errcheck // plain struct always marshals
	zeroPackVer, _ := json.Marshal(selector.Pack{PackVersion: 0, Entries: []selector.SelectorDoc{sampleValidDoc(3)}})  //nolint:errcheck // plain struct always marshals

	oversize := make([]byte, selector.MaxPackBytes+1)
	for i := range oversize {
		oversize[i] = ' '
	}

	cases := []struct {
		name string
		data []byte
	}{
		{"empty bytes", nil},
		{"corrupt json", []byte(`{"pack_version":1,"entries":[`)},
		{"wrong pack_version 2", wrongPackVer},
		{"wrong pack_version 0", zeroPackVer},
		{"oversize", oversize},
		{"empty domain", marshalDoc(t, emptyDomain)},
		{"empty schema_hash", marshalDoc(t, emptyHash)},
		{"bad field css", marshalDoc(t, badFieldCSS)},
		{"empty css expr", marshalDoc(t, emptyCSSExpr)},
		{"bad field regex", marshalDoc(t, badFieldRegex)},
		{"unsupported field type", marshalDoc(t, badFieldType)},
		{"empty jsonld expr", marshalDoc(t, emptyJSONLD)},
		{"bad item container css", marshalDoc(t, badContainerCSS)},
		{"empty item container css", marshalDoc(t, emptyContainerCSS)},
		{"bad item field css", marshalDoc(t, badItemFieldCSS)},
		{"bad item field regex", marshalDoc(t, badItemFieldRegex)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := selector.ValidatePack(tc.data); !errors.Is(err, selector.ErrInvalidPack) {
				t.Errorf("ValidatePack(%s): err = %v, want ErrInvalidPack", tc.name, err)
			}
		})
	}
}
