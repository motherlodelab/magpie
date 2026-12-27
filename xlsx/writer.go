// Package xlsx writes a minimal OOXML spreadsheet (.xlsx) from the stdlib
// alone (archive/zip + encoding/xml): ONE sheet, inline strings, no styles,
// no shared-strings table, no formulas. Rows stream in as they come — the
// zip's entries are written once, the sheet grows record by record.
//
// ponytail: multi-sheet, styles, shared strings and column widths are the
// ceiling; a workbook that needs them wants excelize (rejected at gate
// H1-G3 for its nine requires).
package xlsx

import (
	"archive/zip"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
)

// Writer is one workbook under construction. Nothing reaches the sink
// until the first data row: Write then lays down the fixed package parts
// and the header row before the row itself, so a writer closed without a
// row has written nothing (the crawl --out contract for every row format).
// Close finishes both the sheet and the zip. Not safe for concurrent use
// (the crawl sink owns it).
type Writer struct {
	out    io.Writer
	header []string
	zw     *zip.Writer
	sheet  io.Writer
	row    int
	closed bool
}

// fixedPart is one of the package's static entries.
type fixedPart struct{ name, body string }

const xmlDecl = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n"

var fixedParts = []fixedPart{
	{"[Content_Types].xml", xmlDecl + `<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">` +
		`<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>` +
		`<Default Extension="xml" ContentType="application/xml"/>` +
		`<Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>` +
		`<Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>` +
		`</Types>`},
	{"_rels/.rels", xmlDecl + `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
		`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>` +
		`</Relationships>`},
	{"xl/workbook.xml", xmlDecl + `<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">` +
		`<sheets><sheet name="Sheet1" sheetId="1" r:id="rId1"/></sheets></workbook>`},
	{"xl/_rels/workbook.xml.rels", xmlDecl + `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
		`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/>` +
		`</Relationships>`},
}

const (
	worksheetOpen  = xmlDecl + `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>`
	worksheetClose = `</sheetData></worksheet>`
)

// New records the header; the package is laid down on the first Write.
func New(w io.Writer, header []string) (*Writer, error) {
	return &Writer{out: w, header: header}, nil
}

// start writes the fixed parts, opens the sheet and emits the header row.
func (x *Writer) start() error {
	x.zw = zip.NewWriter(x.out)
	for _, part := range fixedParts {
		f, err := x.zw.Create(part.name)
		if err != nil {
			return err
		}
		if _, err := io.WriteString(f, part.body); err != nil {
			return err
		}
	}
	sh, err := x.zw.Create("xl/worksheets/sheet1.xml")
	if err != nil {
		return err
	}
	if _, err := io.WriteString(sh, worksheetOpen); err != nil {
		return err
	}
	x.sheet = sh
	cells := make([]any, len(x.header))
	for i, h := range x.header {
		cells[i] = h
	}
	return x.write(cells)
}

// Write appends one row. A cell is a string (inline string, formula-
// defused), a bool, a number (float64/float32/int/int64/json.Number → a
// numeric cell), or nil (no cell). Anything else — a map or slice — is an
// error: flat schemas only, the csv writer's rule.
func (x *Writer) Write(cells []any) error {
	if x.closed {
		return errors.New("xlsx: write after close")
	}
	if x.zw == nil {
		if err := x.start(); err != nil {
			return err
		}
	}
	return x.write(cells)
}

// write appends one row to the open sheet.
func (x *Writer) write(cells []any) error {
	x.row++
	var b strings.Builder
	fmt.Fprintf(&b, `<row r="%d">`, x.row)
	for i, v := range cells {
		if v == nil {
			continue
		}
		ref := colName(i) + strconv.Itoa(x.row)
		switch t := v.(type) {
		case string:
			fmt.Fprintf(&b, `<c r="%s" t="inlineStr"><is><t xml:space="preserve">`, ref)
			if err := xml.EscapeText(&b, []byte(stripControl(xlsxCell(t)))); err != nil {
				return err
			}
			b.WriteString(`</t></is></c>`)
		case bool:
			bit := "0"
			if t {
				bit = "1"
			}
			fmt.Fprintf(&b, `<c r="%s" t="b"><v>%s</v></c>`, ref, bit)
		case float64:
			if math.IsNaN(t) || math.IsInf(t, 0) {
				return fmt.Errorf("xlsx: cell %s: non-finite number %v", ref, t)
			}
			fmt.Fprintf(&b, `<c r="%s"><v>%s</v></c>`, ref, strconv.FormatFloat(t, 'g', -1, 64))
		case float32:
			if err := writeFloat(&b, ref, float64(t), 32); err != nil {
				return err
			}
		case int:
			fmt.Fprintf(&b, `<c r="%s"><v>%d</v></c>`, ref, t)
		case int64:
			fmt.Fprintf(&b, `<c r="%s"><v>%d</v></c>`, ref, t)
		case json.Number:
			if _, err := t.Float64(); err != nil {
				return fmt.Errorf("xlsx: cell %s: json.Number %q is not a number", ref, t.String())
			}
			fmt.Fprintf(&b, `<c r="%s"><v>%s</v></c>`, ref, t.String())
		default:
			return fmt.Errorf("xlsx: cell %s: nested value (flat schemas only)", ref)
		}
	}
	b.WriteString(`</row>`)
	_, err := io.WriteString(x.sheet, b.String())
	return err
}

func writeFloat(b *strings.Builder, ref string, f float64, bits int) error {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return fmt.Errorf("xlsx: cell %s: non-finite number %v", ref, f)
	}
	fmt.Fprintf(b, `<c r="%s"><v>%s</v></c>`, ref, strconv.FormatFloat(f, 'g', -1, bits))
	return nil
}

// Close finishes the sheet and the zip — a no-op when no row was ever
// written (nothing was started). Idempotent.
func (x *Writer) Close() error {
	if x.closed {
		return nil
	}
	x.closed = true
	if x.zw == nil {
		return nil
	}
	if _, err := io.WriteString(x.sheet, worksheetClose); err != nil {
		return err
	}
	return x.zw.Close()
}

// xlsxCell defuses spreadsheet formulas in scraped text: a leading
// = + - @ TAB CR gets a ' prefix. Unlike the csv rule there is NO
// number-shaped exception — a real number is a numeric cell here, so a
// STRING that starts with a formula character is suspect by definition
// (and a tool that round-trips the sheet to csv would evaluate it).
func xlsxCell(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}

// stripControl removes the characters XML 1.0 forbids outright (leaving
// tab, newline and carriage return, which EscapeText encodes).
func stripControl(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 && r != '\t' && r != '\n' && r != '\r' {
			return -1
		}
		return r
	}, s)
}

// colName is the spreadsheet column label for a 0-based index: A…Z, AA…
func colName(i int) string {
	var s []byte
	for n := i + 1; n > 0; n = (n - 1) / 26 {
		s = append([]byte{byte('A' + (n-1)%26)}, s...)
	}
	return string(s)
}
