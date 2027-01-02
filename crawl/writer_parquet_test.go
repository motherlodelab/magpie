package crawl

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/core"
	"github.com/motherlodelab/magpie/extract"
	"github.com/parquet-go/parquet-go"
)

// typedSchema has one column per parquet kind plus an untyped one.
const typedSchema = `{
  "type":"object",
  "properties":{
    "i":{"type":"integer"},"f":{"type":"number"},"s":{"type":"string"},
    "b":{"type":"boolean"},"n":{"type":["string","null"]},"u":{}
  }
}`

func mustTypedSchema(t *testing.T) *extract.Schema {
	t.Helper()
	sch, err := extract.ParseSchema([]byte(typedSchema))
	if err != nil {
		t.Fatal(err)
	}
	return sch
}

// parquetRead reads every row back with parquet-go and renders each value
// as a comparable string ("∅" for NULL) keyed by column name.
func parquetRead(t *testing.T, b []byte) []map[string]string {
	t.Helper()
	r := parquet.NewReader(bytes.NewReader(b))
	fields := r.Schema().Fields() // name + leaf type, in declaration order
	cols := make([]string, len(fields))
	for i, f := range fields {
		cols[i] = f.Name()
	}
	var out []map[string]string
	for {
		rows := make([]parquet.Row, 16)
		n, err := r.ReadRows(rows)
		for _, row := range rows[:n] {
			m := map[string]string{}
			for i, c := range cols {
				v := row[i]
				if v.IsNull() {
					m[c] = "∅"
					continue
				}
				switch fields[i].Type().Kind() {
				case parquet.Boolean:
					if v.Boolean() {
						m[c] = "true"
					} else {
						m[c] = "false"
					}
				case parquet.Int64:
					m[c] = "i:" + itoa(v.Int64())
				case parquet.Double:
					m[c] = "f:" + ftoa(v.Double())
				default:
					m[c] = v.String()
				}
			}
			out = append(out, m)
		}
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatalf("read rows: %v", err)
		}
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func ftoa(f float64) string { return strconv.FormatFloat(f, 'g', -1, 64) }

// TestWriter_ParquetRoundTrip — US-5: int64/float64/string/bool round-trip
// with their parquet types, nulls stay null (an absent key too), a
// "number" column takes an int-valued float, and the schema order is
// csvColumns order.
func TestWriter_ParquetRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	w, err := newWriterTo(&buf, "parquet", mustTypedSchema(t), nil, "run", false)
	if err != nil {
		t.Fatal(err)
	}
	recs := []map[string]any{
		{"i": float64(42), "f": 19.99, "s": "Widget", "b": true, "n": nil, "u": "free"},
		{"i": json.Number("7"), "f": float64(3), "s": "gadget “q”", "b": false, "u": 12.5},
		{"f": -0.125, "s": "", "b": true, "n": "set"},
	}
	for _, r := range recs {
		if _, err := w.write(core.PageResult{Record: r}); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.close(); err != nil {
		t.Fatal(err)
	}
	if w.count() != len(recs) {
		t.Errorf("count = %d, want %d", w.count(), len(recs))
	}
	got := parquetRead(t, buf.Bytes())
	if len(got) != 3 {
		t.Fatalf("read back %d rows, want 3", len(got))
	}
	want := []map[string]string{
		{"i": "i:42", "f": "f:19.99", "s": "Widget", "b": "true", "n": "∅", "u": "free"},
		{"i": "i:7", "f": "f:3", "s": "gadget “q”", "b": "false", "n": "∅", "u": "12.5"},
		{"i": "∅", "f": "f:-0.125", "s": "", "b": "true", "n": "set", "u": "∅"},
	}
	for i, wrow := range want {
		for c, wv := range wrow {
			if got[i][c] != wv {
				t.Errorf("row %d %s = %q, want %q", i, c, got[i][c], wv)
			}
		}
	}
}

// TestWriter_ParquetEmptyAndNested: zero records leave a VALID (empty)
// parquet file at the encoder level; a nested map is refused with the csv
// writer's message shape.
func TestWriter_ParquetEmptyAndNested(t *testing.T) {
	var buf bytes.Buffer
	schema, kinds := parquetSchema(mustTypedSchema(t))
	pw := parquet.NewGenericWriter[any](&buf, schema)
	if err := pw.Close(); err != nil {
		t.Fatalf("close with zero rows: %v", err)
	}
	if len(parquetRead(t, buf.Bytes())) != 0 {
		t.Error("empty file read back rows")
	}
	if len(kinds) == 0 {
		t.Error("no kinds derived")
	}

	w, werr := newWriterTo(io.Discard, "parquet", mustTypedSchema(t), nil, "run", false)
	if werr != nil {
		t.Fatal(werr)
	}
	_, err := w.write(core.PageResult{Record: map[string]any{"s": map[string]any{"x": 1}}})
	if err == nil || !strings.Contains(err.Error(), "crawl: parquet: field \"s\": nested value (flat schemas only)") {
		t.Errorf("nested err = %v, want the flat-schemas message", err)
	}
	if _, err := w.write(core.PageResult{Record: map[string]any{"i": 3.5}}); err == nil || !strings.Contains(err.Error(), "field \"i\"") {
		t.Errorf("non-integer into an integer column err = %v, want a field-named error", err)
	}
}

// TestWriter_FormatsDispatch — both new formats through the --out path:
// xlsx unzips with csvColumns headers and typed cells; parquet reads back;
// an empty run creates no file for either (the row formats' rule).
func TestWriter_FormatsDispatch(t *testing.T) {
	dir := t.TempDir()
	sch := mustTypedSchema(t)
	// xlsx
	xp := dir + "/r.xlsx"
	w, err := newWriter(xp, "xlsx", sch, nil, "run", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []map[string]any{{"i": float64(1), "f": 2.5, "s": "=cmd()", "b": true}, {"s": "plain", "u": nil}} {
		if _, err := w.write(core.PageResult{Record: r}); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.close(); err != nil {
		t.Fatal(err)
	}
	raw := []byte(mustOutRead(t, xp))
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	var sheet string
	for _, f := range zr.File {
		if f.Name == "xl/worksheets/sheet1.xml" {
			rc, err := f.Open()
			if err != nil {
				t.Fatal(err)
			}
			b, err := io.ReadAll(rc)
			if err != nil {
				t.Fatal(err)
			}
			sheet = string(b)
		}
	}
	if !strings.Contains(sheet, `<c r="A1" t="inlineStr"><is><t xml:space="preserve">`+csvColumns(sch)[0]) {
		t.Errorf("header row missing %q in sheet", csvColumns(sch)[0])
	}
	// 2.5 is a NUMBER cell; '=cmd() is an inline string (xml.EscapeText
	// spells the quote &#39;).
	for _, want := range []string{`<v>2.5</v>`, `&#39;=cmd()`} {
		if !strings.Contains(sheet, want) {
			t.Errorf("sheet lacks %s", want)
		}
	}

	// parquet through --out
	pp := dir + "/r.parquet"
	w, err = newWriter(pp, "parquet", sch, nil, "run", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.write(core.PageResult{Record: map[string]any{"i": float64(9), "s": "x"}}); err != nil {
		t.Fatal(err)
	}
	if err := w.close(); err != nil {
		t.Fatal(err)
	}
	if rows := parquetRead(t, []byte(mustOutRead(t, pp))); len(rows) != 1 || rows[0]["s"] != "x" {
		t.Errorf("parquet --out read back %v", rows)
	}

	// empty run: no file for either
	for _, f := range []string{"xlsx", "parquet"} {
		p := dir + "/empty." + f
		w, err := newWriter(p, f, sch, nil, "run", false)
		if err != nil {
			t.Fatal(err)
		}
		if err := w.close(); err != nil {
			t.Errorf("%s close: %v", f, err)
		}
		if _, serr := os.Stat(p); !errors.Is(serr, os.ErrNotExist) {
			t.Errorf("%s: empty run created %s (stat err %v)", f, p, serr)
		}
	}
}

// TestWriter_FormatErrorNamesAllSix pins the one contract at its two sites.
func TestWriter_FormatErrorNamesAllSix(t *testing.T) {
	t.Parallel()
	_, err := newWriterTo(io.Discard, "xml", nil, nil, "run", false)
	const want = `crawl: format "xml" must be jsonl|json|csv|sqlite|xlsx|parquet`
	if err == nil || err.Error() != want {
		t.Errorf("err = %v, want %q", err, want)
	}
}

func TestWriteParquetRecords_FlatAndNestedJSON(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	cols := []string{"url", "count", "active", "meta", "tags"}
	rows := []map[string]any{
		{
			"url":    "https://acme.test",
			"count":  42,
			"active": true,
			"meta":   map[string]any{"plan": "pro", "seats": 5},
			"tags":   []string{"b2b", "saas"},
		},
		{
			"url":    "https://beta.test",
			"count":  nil,
			"active": false,
			"tags":   []any{"oss"},
		},
	}
	if err := WriteParquetRecords(&buf, cols, rows); err != nil {
		t.Fatalf("WriteParquetRecords: %v", err)
	}

	got := parquetRead(t, buf.Bytes())
	if len(got) != 2 {
		t.Fatalf("read back %d rows, want 2", len(got))
	}
	if got[0]["url"] != "https://acme.test" || got[0]["count"] != "42" || got[0]["active"] != "true" {
		t.Errorf("row 0 scalars = %#v", got[0])
	}
	var gotMeta map[string]any
	if err := json.Unmarshal([]byte(got[0]["meta"]), &gotMeta); err != nil {
		t.Fatalf("row 0 meta json %q: %v", got[0]["meta"], err)
	}
	if gotMeta["plan"] != "pro" || gotMeta["seats"] != float64(5) {
		t.Errorf("row 0 meta = %#v", gotMeta)
	}
	if got[0]["tags"] != `["b2b","saas"]` {
		t.Errorf("row 0 tags = %q, want %q", got[0]["tags"], `["b2b","saas"]`)
	}
	if got[1]["url"] != "https://beta.test" || got[1]["count"] != "∅" || got[1]["meta"] != "∅" || got[1]["tags"] != `["oss"]` {
		t.Errorf("row 1 = %#v", got[1])
	}

	if err := WriteParquetRecords(nil, []string{"url"}, rows); err == nil || !strings.Contains(err.Error(), "nil writer") {
		t.Errorf("WriteParquetRecords(nil) = %v, want nil writer error", err)
	}
}
