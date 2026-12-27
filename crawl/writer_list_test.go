package crawl

import (
	"encoding/csv"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/core"
)

// TestWriter_ListCSVColumns — US-15: a list schema's csv columns are the
// ITEM fields, item required[] first then sorted (title,url,price for the
// catalog schema), one row per item — the array never reaches the csv
// writer, so "flat schemas only" never fires.
func TestWriter_ListCSVColumns(t *testing.T) {
	sch := catalogSchema(t)
	out := filepath.Join(t.TempDir(), "r.csv")
	w, err := newWriter(out, "csv", sch, nil, "run", false)
	if err != nil {
		t.Fatal(err)
	}
	for p := 0; p < 3; p++ {
		for i := 1; i <= 24; i++ {
			n := 24*p + i
			if _, err := w.write(core.PageResult{Task: core.FetchTask{URL: "u"}, Record: map[string]any{"title": "Widget", "url": "/w", "price": float64(n)}}); err != nil {
				t.Fatalf("csv row: %v (flat schemas only must not fire on items)", err)
			}
		}
	}
	if err := w.close(); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }() //nolint:errcheck // read-only
	rows, err := csv.NewReader(f).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if h := strings.Join(rows[0], ","); h != "title,url,price" {
		t.Errorf("header = %q, want title,url,price (item required first, then sorted)", h)
	}
	if len(rows) != 73 {
		t.Errorf("%d rows, want 73 (header + 72 items)", len(rows))
	}
	if w.count() != 72 {
		t.Errorf("count = %d, want 72", w.count())
	}
}
