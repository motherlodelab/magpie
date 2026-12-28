package clean_test

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/clean"
)

func buildBudgetZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buf.Bytes()
}

func TestCleanXLSX_RejectsDuplicateSheetTargets(t *testing.T) {
	t.Parallel()
	raw := buildBudgetZip(t, map[string]string{
		"xl/workbook.xml": `<?xml version="1.0"?><workbook xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets>` +
			`<sheet name="S1" sheetId="1" r:id="rId1"/><sheet name="S2" sheetId="2" r:id="rId2"/>` +
			`</sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<?xml version="1.0"?><Relationships>` +
			`<Relationship Id="rId1" Target="worksheets/sheet1.xml"/>` +
			`<Relationship Id="rId2" Target="worksheets/sheet1.xml"/>` +
			`</Relationships>`,
		"xl/worksheets/sheet1.xml": `<?xml version="1.0"?><worksheet><sheetData><row r="1"><c r="A1" t="inlineStr"><is><t>ok</t></is></c></row></sheetData></worksheet>`,
	})
	_, err := clean.Clean(t.Context(), clean.RawPage{
		HTML:        raw,
		URL:         "https://example.com/dup.xlsx",
		ContentType: "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	})
	if err == nil || !strings.Contains(err.Error(), "duplicate sheet target") {
		t.Fatalf("err = %v, want duplicate sheet target error", err)
	}
}

func TestCleanXLSX_RejectsTooManySheets(t *testing.T) {
	t.Parallel()
	var wb strings.Builder
	wb.WriteString(`<?xml version="1.0"?><workbook xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets>`)
	for i := 1; i <= 105; i++ {
		fmt.Fprintf(&wb, `<sheet name="S%d" sheetId="%d" r:id="rId%d"/>`, i, i, i)
	}
	wb.WriteString(`</sheets></workbook>`)
	raw := buildBudgetZip(t, map[string]string{
		"xl/workbook.xml": wb.String(),
	})
	_, err := clean.Clean(t.Context(), clean.RawPage{
		HTML:        raw,
		URL:         "https://example.com/many.xlsx",
		ContentType: "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	})
	if err == nil || !strings.Contains(err.Error(), "too many sheets") {
		t.Fatalf("err = %v, want too many sheets error", err)
	}
}

func TestCleanXLSX_CumulativeDecompressionBudget(t *testing.T) {
	t.Parallel()
	// Two 30 MiB highly compressible sheet XMLs (tiny zip, 60 MiB uncompressed > 50 MiB total archive budget).
	bigSheet := `<?xml version="1.0"?><worksheet><sheetData><row r="1"><c r="A1" t="inlineStr"><is><t>` +
		strings.Repeat("A", 30<<20) +
		`</t></is></c></row></sheetData></worksheet>`
	raw := buildBudgetZip(t, map[string]string{
		"xl/workbook.xml": `<?xml version="1.0"?><workbook xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets>` +
			`<sheet name="S1" sheetId="1" r:id="rId1"/><sheet name="S2" sheetId="2" r:id="rId2"/>` +
			`</sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<?xml version="1.0"?><Relationships>` +
			`<Relationship Id="rId1" Target="worksheets/sheet1.xml"/>` +
			`<Relationship Id="rId2" Target="worksheets/sheet2.xml"/>` +
			`</Relationships>`,
		"xl/worksheets/sheet1.xml": bigSheet,
		"xl/worksheets/sheet2.xml": bigSheet,
	})
	_, err := clean.Clean(t.Context(), clean.RawPage{
		HTML:        raw,
		URL:         "https://example.com/bomb.xlsx",
		ContentType: "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	})
	if err == nil || !strings.Contains(err.Error(), "decompression limit") {
		t.Fatalf("err = %v, want decompression limit error", err)
	}
}

func TestRenderJSON_TablesOmitEmpty(t *testing.T) {
	t.Parallel()
	noTable := clean.CleanedPage{Title: "Plain", Markdown: "Hello", FinalURL: "https://example.com/"}
	rawNo, err := clean.Render(noTable, "json")
	if err != nil {
		t.Fatal(err)
	}
	var envNo map[string]any
	if err := json.Unmarshal([]byte(rawNo), &envNo); err != nil {
		t.Fatal(err)
	}
	if _, has := envNo["tables"]; has {
		t.Errorf("table-free page JSON unexpectedly included tables key")
	}

	withTable := noTable
	withTable.Tables = []clean.Table{{Headers: []string{"A"}, Rows: [][]string{{"1"}}}}
	rawYes, err := clean.Render(withTable, "json")
	if err != nil {
		t.Fatal(err)
	}
	var envYes map[string]any
	if err := json.Unmarshal([]byte(rawYes), &envYes); err != nil {
		t.Fatal(err)
	}
	if _, has := envYes["tables"]; !has {
		t.Errorf("table-bearing page JSON omitted tables key")
	}
}
