package crawl

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/motherlodelab/magpie/core"
	"github.com/motherlodelab/magpie/extract"
)

// TestCSV_FormulaCellsDefused — QA C7: scraped text that a spreadsheet
// would run as a formula gets a ' prefix; numbers (and number-shaped
// strings) stay as they are.
func TestCSV_FormulaCellsDefused(t *testing.T) {
	out := filepath.Join(t.TempDir(), "r.csv")
	w, err := newWriter(out, "csv", mustTestSchema(t), nil, "r", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, rec := range []map[string]any{
		{"title": `=HYPERLINK("http://x","y")`, "ean": "-5.00", "price": -3.5},
		{"title": `+cmd|' /C calc'!A0`, "ean": "@SUM(1)", "price": 1.0},
	} {
		if _, err := w.write(core.PageResult{Record: rec}); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.close(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := csv.NewReader(bytes.NewReader(b)).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	col := map[string]int{}
	for i, c := range rows[0] {
		col[c] = i
	}
	for i, want := range []map[string]string{
		{"title": `'=HYPERLINK("http://x","y")`, "ean": "-5.00", "price": "-3.5"},
		{"title": `'+cmd|' /C calc'!A0`, "ean": "'@SUM(1)", "price": "1"},
	} {
		for c, v := range want {
			if got := rows[i+1][col[c]]; got != v {
				t.Errorf("row %d %s = %q, want %q", i+1, c, got, v)
			}
		}
	}
}

func TestCrawlWriters_MultiArrayAndNested(t *testing.T) {
	multiSch, err := extract.ParseSchema([]byte(`
type: object
properties:
  store: {type: string}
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
	multiRec := map[string]any{
		"store": "Magpie",
		"products": []any{
			map[string]any{"name": "Widget", "variants": []any{map[string]any{"sku": "W-1"}}},
		},
		"categories": []any{
			map[string]any{"title": "Tools"},
		},
	}

	// 1. JSONL emits full nested multi-array object verbatim.
	var jlBuf bytes.Buffer
	jw, err := newWriterTo(&jlBuf, "jsonl", multiSch, nil, "r", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := jw.write(core.PageResult{Task: core.FetchTask{URL: "https://ex.com"}, Record: multiRec}); err != nil {
		t.Fatalf("jsonl write: %v", err)
	}
	var env map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(jlBuf.Bytes()), &env); err != nil {
		t.Fatalf("jsonl unmarshal: %v", err)
	}
	ext := env["extracted"].(map[string]any)
	if ext["store"] != "Magpie" || len(ext["products"].([]any)) != 1 || len(ext["categories"].([]any)) != 1 {
		t.Fatalf("jsonl extracted = %#v", ext)
	}

	// 2. CSV serializes multi-array columns as JSON strings (never drops records or errors).
	var csvBuf bytes.Buffer
	cw, err := newWriterTo(&csvBuf, "csv", multiSch, nil, "r", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cw.write(core.PageResult{Record: multiRec}); err != nil {
		t.Fatalf("csv write multi-array: %v", err)
	}
	if err := cw.close(); err != nil {
		t.Fatal(err)
	}
	rows, err := csv.NewReader(&csvBuf).ReadAll()
	if err != nil || len(rows) != 2 {
		t.Fatalf("csv rows = %d, err=%v; want 2", len(rows), err)
	}
	colIdx := map[string]int{}
	for i, c := range rows[0] {
		colIdx[c] = i
	}
	var decodedProds []any
	if err := json.Unmarshal([]byte(rows[1][colIdx["products"]]), &decodedProds); err != nil || len(decodedProds) != 1 {
		t.Errorf("csv products col = %q, err=%v; want 1-item JSON array", rows[1][colIdx["products"]], err)
	}

	// 3. Parquet serializes multi-array columns as JSON strings without dropping records.
	var pqBuf bytes.Buffer
	pw, err := newWriterTo(&pqBuf, "parquet", multiSch, nil, "r", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pw.write(core.PageResult{Record: multiRec}); err != nil {
		t.Fatalf("parquet write multi-array: %v", err)
	}
	if err := pw.close(); err != nil {
		t.Fatal(err)
	}
	pqRows := parquetRead(t, pqBuf.Bytes())
	if len(pqRows) != 1 {
		t.Fatalf("parquet rows = %d, want 1", len(pqRows))
	}
	var pqCats []any
	if err := json.Unmarshal([]byte(pqRows[0]["categories"]), &pqCats); err != nil || len(pqCats) != 1 {
		t.Errorf("parquet categories = %#v, err=%v; want 1-item JSON array", pqRows[0]["categories"], err)
	}

	// 4. Single-list with nested sub-array: explodes products rows and JSON-encodes variants column.
	nestedSingleSch, err := extract.ParseSchema([]byte(`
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
`))
	if err != nil {
		t.Fatal(err)
	}
	var csvNested bytes.Buffer
	cnw, err := newWriterTo(&csvNested, "csv", nestedSingleSch, nil, "r", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cnw.write(core.PageResult{Record: map[string]any{
		"name":     "Widget",
		"variants": []any{map[string]any{"sku": "W-1"}},
	}}); err != nil {
		t.Fatalf("csv write nested single-list item: %v", err)
	}
	if err := cnw.close(); err != nil {
		t.Fatal(err)
	}
	nRows, err := csv.NewReader(&csvNested).ReadAll()
	if err != nil || len(nRows) != 2 {
		t.Fatalf("csv nested single-list rows = %d, err=%v", len(nRows), err)
	}

	// 5. listRetainedAll checks every ListProperty (rejects when any array is empty).
	if !listRetainedAll(multiRec, []string{"categories", "products"}) {
		t.Error("listRetainedAll(full) = false, want true")
	}
	emptySecond := map[string]any{
		"products":   multiRec["products"],
		"categories": []any{},
	}
	if listRetainedAll(emptySecond, []string{"categories", "products"}) {
		t.Error("listRetainedAll(empty categories) = true, want false")
	}
}
