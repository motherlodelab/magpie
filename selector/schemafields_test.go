package selector_test

import (
	"slices"
	"testing"

	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/selector"
)

// TestSchemaFields pins selector.SchemaFields after it became a delegate
// of extract.SchemaFields (F-06): the output is byte-identical to the old
// body — sorted top-level property names, nil for a non-object or
// property-less schema — and there is exactly one definition.
func TestSchemaFields(t *testing.T) {
	t.Parallel()
	sch, err := extract.ParseSchema([]byte(`{"type":"object","properties":{"price":{"type":"number"},"name":{"type":"string"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"name", "price"}
	if got := selector.SchemaFields(sch); !slices.Equal(got, want) {
		t.Errorf("SchemaFields = %v, want %v (sorted)", got, want)
	}
	if got, twin := selector.SchemaFields(sch), extract.SchemaFields(sch); !slices.Equal(got, twin) {
		t.Errorf("selector.SchemaFields = %v, extract.SchemaFields = %v: the delegate must agree", got, twin)
	}
	for _, raw := range []string{`{"type":"object"}`, `{"type":"string"}`} {
		bare, err := extract.ParseSchema([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		if got := selector.SchemaFields(bare); got != nil {
			t.Errorf("SchemaFields(%s) = %v, want nil", raw, got)
		}
	}
}
