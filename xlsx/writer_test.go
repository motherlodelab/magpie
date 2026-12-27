package xlsx

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"strconv"
	"strings"
	"testing"
)

// reader is the in-test xlsx reader (1A plan §4): unzip, find the one
// sheet, and return its cells by row. Hermetic — the live "opens cleanly"
// check (openpyxl, LibreOffice, DuckDB read_xlsx) is an operator smoke.

type cell struct {
	ref, typ, text string // typ: "" (number), "inlineStr", "b"
}

type reader struct {
	names []string // every zip entry, in order
	rows  [][]cell
}

func readXLSX(t *testing.T, b []byte) reader {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatalf("zip: %v", err)
	}
	var r reader
	for _, f := range zr.File {
		r.names = append(r.names, f.Name)
		if f.Name != "xl/worksheets/sheet1.xml" {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		dec := xml.NewDecoder(rc)
		var cur []cell
		var c cell
		inT := false
		for {
			tok, err := dec.Token()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatalf("sheet xml: %v", err)
			}
			switch e := tok.(type) {
			case xml.StartElement:
				switch e.Name.Local {
				case "row":
					cur = nil
				case "c":
					c = cell{}
					for _, a := range e.Attr {
						if a.Name.Local == "r" {
							c.ref = a.Value
						}
						if a.Name.Local == "t" {
							c.typ = a.Value
						}
					}
				case "t", "v":
					inT = true
				}
			case xml.CharData:
				if inT {
					c.text += string(e)
				}
			case xml.EndElement:
				switch e.Name.Local {
				case "t", "v":
					inT = false
				case "c":
					cur = append(cur, c)
				case "row":
					r.rows = append(r.rows, cur)
				}
			}
		}
	}
	return r
}

func (r reader) values(row int) []string {
	var out []string
	for _, c := range r.rows[row] {
		out = append(out, c.text)
	}
	return out
}

func TestXLSX_RoundTripCells(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	w, err := New(&buf, []string{"title", "note"})
	if err != nil {
		t.Fatal(err)
	}
	rows := [][]any{
		{"Widget “Pro”", "quotes, <tags> & amps"},
		{"日本語", "tab\there"},
		{"plain", "line one\nline two"},
	}
	for _, r := range rows {
		if err := w.Write(r); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	got := readXLSX(t, buf.Bytes())
	if len(got.rows) != 4 {
		t.Fatalf("rows = %d, want 4 (header + 3)", len(got.rows))
	}
	if h := got.values(0); strings.Join(h, "|") != "title|note" {
		t.Errorf("header = %v", h)
	}
	for i, want := range rows {
		v := got.values(i + 1)
		for j, wv := range want {
			if v[j] != wv.(string) {
				t.Errorf("row %d col %d = %q, want %q", i+1, j, v[j], wv)
			}
		}
	}
	if got.rows[1][0].ref != "A2" || got.rows[3][1].ref != "B4" {
		t.Errorf("cell refs wrong: %v %v", got.rows[1][0].ref, got.rows[3][1].ref)
	}
	for _, c := range got.rows[1] {
		if c.typ != "inlineStr" {
			t.Errorf("string cell %s typed %q, want inlineStr", c.ref, c.typ)
		}
	}
}

func TestXLSX_FormulaDefused(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	w, err := New(&buf, []string{"v", "n"})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Write([]any{"=cmd()", 19.99}); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"+1", "-1", "@x", "\tx", "+cmd|' /C calc'!A0"} {
		if err := w.Write([]any{s, nil}); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	got := readXLSX(t, buf.Bytes())
	if v := got.values(1)[0]; v != "'=cmd()" {
		t.Errorf("=cmd() → %q, want '=cmd()", v)
	}
	for i, s := range []string{"+1", "-1", "@x", "\tx", "+cmd|' /C calc'!A0"} {
		if v := got.values(i + 2)[0]; v != "'"+s {
			t.Errorf("%q → %q, want %q", s, v, "'"+s)
		}
	}
	// Vacuity guard: the number is a NUMBER cell (no defusing, no quote).
	c := got.rows[1][1]
	if c.typ != "" || c.text != "19.99" {
		t.Errorf("numeric cell = {typ %q text %q}, want a bare number 19.99", c.typ, c.text)
	}
}

func TestXLSX_ControlCharsStripped(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	w, err := New(&buf, []string{"a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Write([]any{"x\x00y\x01z", "ok"}); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	got := readXLSX(t, buf.Bytes())
	if v := got.values(1); strings.Join(v, "|") != "xyz|ok" {
		t.Errorf("cells = %q, want NUL/SOH stripped and the row intact", v)
	}
}

func TestXLSX_Structure(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	w, err := New(&buf, []string{"a"})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Write([]any{"x"}); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	got := readXLSX(t, buf.Bytes())
	joined := strings.Join(got.names, ",")
	for _, want := range []string{"[Content_Types].xml", "_rels/.rels", "xl/workbook.xml", "xl/worksheets/sheet1.xml"} {
		if !strings.Contains(joined, want) {
			t.Errorf("zip lacks %s (entries: %s)", want, joined)
		}
	}
	if strings.Contains(joined, "sharedStrings") {
		t.Errorf("a shared-strings table is present; inline strings are the contract (%s)", joined)
	}
	if n := strings.Count(joined, "worksheets/sheet"); n != 1 {
		t.Errorf("%d sheets, want exactly one", n)
	}
}

func TestXLSX_TypesAndEmpty(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	w, err := New(&buf, []string{"i", "f", "s", "b", "e"})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Write([]any{int64(42), 3.5, "txt", true, nil}); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	got := readXLSX(t, buf.Bytes())
	row := got.rows[1]
	if len(row) != 4 { // nil cell omitted
		t.Fatalf("cells = %d, want 4 (nil omitted)", len(row))
	}
	if row[0].typ != "" || row[0].text != "42" || row[1].typ != "" || row[1].text != "3.5" {
		t.Errorf("int/float cells = %+v %+v, want bare numbers 42 and 3.5", row[0], row[1])
	}
	if row[3].typ != "b" || row[3].text != "1" {
		t.Errorf("bool cell = %+v, want t=b v=1", row[3])
	}
	if row[2].ref != "C2" || row[3].ref != "D2" {
		t.Errorf("refs shifted by the nil? %s %s", row[2].ref, row[3].ref)
	}
	if strconv.Itoa(len(got.rows)) != "2" {
		t.Errorf("rows = %d", len(got.rows))
	}
}

// TestXLSX_CloseWithoutRowWritesNothing: the lazy contract the crawl --out
// relies on — a writer closed before any data row has produced no bytes.
func TestXLSX_CloseWithoutRowWritesNothing(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	w, err := New(&buf, []string{"a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	if buf.Len() != 0 {
		t.Fatalf("New wrote %d bytes; nothing may reach the sink before the first row", buf.Len())
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if buf.Len() != 0 {
		t.Errorf("Close without a row wrote %d bytes, want 0", buf.Len())
	}
}
