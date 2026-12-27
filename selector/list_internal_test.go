package selector

import (
	"testing"

	"github.com/motherlodelab/magpie/extract"
)

func mustParseInternal(t *testing.T, yaml string) *extract.Schema {
	t.Helper()
	sch, err := extract.ParseSchema([]byte(yaml))
	if err != nil {
		t.Fatalf("ParseSchema: %v", err)
	}
	return sch
}

// TestListProperty_ItemFields — the ONLY list-detection home: D1 shape →
// (name, true) with sorted item fields; scalar-only and array-of-scalars
// → ("", false).
func TestListProperty_ItemFields(t *testing.T) {
	t.Parallel()
	sch := mustParseInternal(t, `
type: object
properties:
  items:
    type: array
    items:
      type: object
      properties:
        url: {type: string}
        title: {type: string}
        price: {type: number}
`)
	name, ok := ListProperty(sch)
	if !ok || name != "items" {
		t.Fatalf("ListProperty = (%q, %v), want (items, true)", name, ok)
	}
	got := ItemFields(sch)
	if len(got) != 3 || got[0] != "price" || got[1] != "title" || got[2] != "url" {
		t.Errorf("ItemFields = %v, want [price title url] sorted", got)
	}
	for _, y := range []string{
		"type: object\nproperties:\n  title: {type: string}\n",
		"type: object\nproperties:\n  tags: {type: array, items: {type: string}}\n",
	} {
		if name, ok := ListProperty(mustParseInternal(t, y)); ok {
			t.Errorf("ListProperty(%s) = (%q, true), want not a list", y, name)
		}
	}
	if ItemFields(mustParseInternal(t, "type: object\nproperties:\n  title: {type: string}\n")) != nil {
		t.Error("ItemFields on a scalar schema should be nil")
	}
}
