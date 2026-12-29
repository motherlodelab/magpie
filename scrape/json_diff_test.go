package scrape_test

import (
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/scrape"
)

func TestJSONDiff_SemanticChanges(t *testing.T) {
	t.Parallel()

	t.Run("added key", func(t *testing.T) {
		t.Parallel()
		d, err := scrape.DiffJSON(`{"a":1}`, `{"a":1,"b":2}`)
		if err != nil {
			t.Fatal(err)
		}
		if d.Empty() || len(d.AddedKeys) != 1 || d.AddedKeys[0] != "b" {
			t.Errorf("diff = %+v, want AddedKeys=[b]", d)
		}
	})

	t.Run("removed key", func(t *testing.T) {
		t.Parallel()
		d, err := scrape.DiffJSON(`{"a":1,"b":2}`, `{"a":1}`)
		if err != nil {
			t.Fatal(err)
		}
		if d.Empty() || len(d.RemovedKeys) != 1 || d.RemovedKeys[0] != "b" {
			t.Errorf("diff = %+v, want RemovedKeys=[b]", d)
		}
	})

	t.Run("changed scalar", func(t *testing.T) {
		t.Parallel()
		d, err := scrape.DiffJSON(`{"price":10}`, `{"price":12}`)
		if err != nil {
			t.Fatal(err)
		}
		if d.Empty() || len(d.ChangedKeys) != 1 || d.ChangedKeys[0] != "price" {
			t.Errorf("diff = %+v, want ChangedKeys=[price]", d)
		}
	})

	t.Run("array grew with new 10-K", func(t *testing.T) {
		t.Parallel()
		prev := `[{"form":"10-K","filingDate":"2025-11-01"}]`
		cur := `[{"form":"10-K","filingDate":"2025-11-01"},{"form":"10-K","filingDate":"2026-11-01"}]`
		d, err := scrape.DiffJSON(prev, cur)
		if err != nil {
			t.Fatal(err)
		}
		if d.Empty() || len(d.ArrayGrew) != 1 || d.ArrayGrew[0].AddedCount != 1 {
			t.Fatalf("diff = %+v, want ArrayGrew with AddedCount=1", d)
		}
		if !strings.Contains(d.Summary, "2026-11-01") {
			t.Errorf("summary = %q, want 2026-11-01", d.Summary)
		}
	})

	t.Run("reordered keys only is unchanged", func(t *testing.T) {
		t.Parallel()
		d, err := scrape.DiffJSON(`{"b":2,"a":1}`, `{"a":1,"b":2}`)
		if err != nil {
			t.Fatal(err)
		}
		if !d.Empty() {
			t.Errorf("reordered keys produced non-empty diff: %+v", d)
		}
	})
}
