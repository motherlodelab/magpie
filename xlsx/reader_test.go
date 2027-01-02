package xlsx

import (
	"archive/zip"
	"bytes"
	"strings"
	"testing"
)

func buildTestXLSX(t *testing.T, parts map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range parts {
		f, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		if _, err := f.Write([]byte(body)); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	return buf.Bytes()
}

func TestReadSheets_PreservesRawWhitespaceBlankRowsAndMultiSheet(t *testing.T) {
	t.Parallel()

	// Workbook with 2 sheets:
	// - "Leads":
	//   row 0 (r=1): shared strings ["company", "url", "notes"]
	//   row 1 (r=2): ["Acme", "https://acme.test", "line1\n  line2"] (multiline + leading spaces)
	//   row 2 (r=3): explicit blank row (<row r="3"/>)
	//   row 3 (r=4): sparse columns A4="Beta", C4="  padded  " (B4 missing -> "")
	//   row 4 (r=5): implicit blank row (r=5 omitted, jumps to r=6)
	//   row 5 (r=6): numeric & boolean cells A6=42, B6=true, C6=inlineStr "  keep\tspaces "
	// - "Archive":
	//   row 0 (r=1): ["id", "status"]
	//   row 1 (r=2): ["1", "done"]
	data := buildTestXLSX(t, map[string]string{
		"[Content_Types].xml": xmlDecl + `<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">` +
			`<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>` +
			`<Default Extension="xml" ContentType="application/xml"/>` +
			`</Types>`,
		"xl/workbook.xml": xmlDecl + `<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">` +
			`<sheets>` +
			`<sheet name="Leads" sheetId="1" r:id="rId1"/>` +
			`<sheet name="Archive" sheetId="2" r:id="rId2"/>` +
			`</sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": xmlDecl + `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
			`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/>` +
			`<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="/xl/worksheets/sheet2.xml"/>` +
			`</Relationships>`,
		"xl/sharedStrings.xml": xmlDecl + `<sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">` +
			`<si><t>company</t></si>` +
			`<si><t>url</t></si>` +
			`<si><t>notes</t></si>` +
			`<si><t xml:space="preserve">line1&#10;  line2</t></si>` +
			`<si><t xml:space="preserve">  padded  </t></si>` +
			`</sst>`,
		"xl/worksheets/sheet1.xml": xmlDecl + `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>` +
			`<row r="1"><c r="A1" t="s"><v>0</v></c><c r="B1" t="s"><v>1</v></c><c r="C1" t="s"><v>2</v></c></row>` +
			`<row r="2"><c r="A2" t="inlineStr"><is><t>Acme</t></is></c><c r="B2" t="inlineStr"><is><t>https://acme.test</t></is></c><c r="C2" t="s"><v>3</v></c></row>` +
			`<row r="3"/>` +
			`<row r="4"><c r="A4" t="inlineStr"><is><t>Beta</t></is></c><c r="C4" t="s"><v>4</v></c></row>` +
			`<row r="6"><c r="A6"><v>42</v></c><c r="B6" t="b"><v>1</v></c><c r="C6" t="inlineStr"><is><t xml:space="preserve">  keep&#9;spaces </t></is></c></row>` +
			`</sheetData></worksheet>`,
		"xl/worksheets/sheet2.xml": xmlDecl + `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>` +
			`<row r="1"><c r="A1" t="inlineStr"><is><t>id</t></is></c><c r="B1" t="inlineStr"><is><t>status</t></is></c></row>` +
			`<row r="2"><c r="A2"><v>1</v></c><c r="B2" t="inlineStr"><is><t>done</t></is></c></row>` +
			`</sheetData></worksheet>`,
	})

	sheets, err := ReadSheets(data)
	if err != nil {
		t.Fatalf("ReadSheets: %v", err)
	}
	if len(sheets) != 2 {
		t.Fatalf("len(sheets) = %d, want 2", len(sheets))
	}
	if sheets[0].Name != "Leads" || sheets[1].Name != "Archive" {
		t.Fatalf("sheet names = [%q, %q], want [Leads, Archive]", sheets[0].Name, sheets[1].Name)
	}

	wantLeads := [][]string{
		{"company", "url", "notes"},
		{"Acme", "https://acme.test", "line1\n  line2"},
		{"", "", ""},
		{"Beta", "", "  padded  "},
		{"", "", ""},
		{"42", "TRUE", "  keep\tspaces "},
	}
	if len(sheets[0].Rows) != len(wantLeads) {
		t.Fatalf("Leads rows = %d, want %d (%#v)", len(sheets[0].Rows), len(wantLeads), sheets[0].Rows)
	}
	for r, wantRow := range wantLeads {
		gotRow := sheets[0].Rows[r]
		if len(gotRow) != len(wantRow) {
			t.Fatalf("Leads row %d len = %d (%#v), want %d", r, len(gotRow), gotRow, len(wantRow))
		}
		for c, wantVal := range wantRow {
			if gotRow[c] != wantVal {
				t.Errorf("Leads[%d][%d] = %q, want %q", r, c, gotRow[c], wantVal)
			}
		}
	}

	wantArchive := [][]string{
		{"id", "status"},
		{"1", "done"},
	}
	if len(sheets[1].Rows) != len(wantArchive) {
		t.Fatalf("Archive rows = %d, want %d", len(sheets[1].Rows), len(wantArchive))
	}
	for r, wantRow := range wantArchive {
		for c, wantVal := range wantRow {
			if sheets[1].Rows[r][c] != wantVal {
				t.Errorf("Archive[%d][%d] = %q, want %q", r, c, sheets[1].Rows[r][c], wantVal)
			}
		}
	}

	// Also verify Writer -> ReadSheets round-trip preserves literal whitespace.
	var wb bytes.Buffer
	w, err := New(&wb, []string{"col1", "col2"})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Write([]any{"line1\n  line2", nil}); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	rt, err := ReadSheets(wb.Bytes())
	if err != nil {
		t.Fatalf("ReadSheets(Writer output): %v", err)
	}
	if len(rt) != 1 || rt[0].Name != "Sheet1" || len(rt[0].Rows) != 2 {
		t.Fatalf("round-trip sheets = %#v", rt)
	}
	if rt[0].Rows[1][0] != "line1\n  line2" || rt[0].Rows[1][1] != "" {
		t.Errorf("round-trip row 1 = %#v, want [\"line1\\n  line2\", \"\"]", rt[0].Rows[1])
	}

	// Zip-bomb rejection: >50 MiB decompressed payload must be rejected loudly.
	bombPayload := strings.Repeat("A", (51 << 20))
	bomb := buildTestXLSX(t, map[string]string{
		"xl/workbook.xml": xmlDecl + `<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">` +
			`<sheets><sheet name="Bomb" sheetId="1" r:id="rId1"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": xmlDecl + `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
			`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/>` +
			`</Relationships>`,
		"xl/worksheets/sheet1.xml": xmlDecl + `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>` +
			`<row r="1"><c r="A1" t="inlineStr"><is><t>` + bombPayload + `</t></is></c></row>` +
			`</sheetData></worksheet>`,
	})
	if _, err := ReadSheets(bomb); err == nil || !strings.Contains(err.Error(), "decompression limit") {
		t.Errorf("zip-bomb err = %v, want decompression limit error", err)
	}
}

func TestReadSheets_LimitsRelsTraversalAndEmptyBool(t *testing.T) {
	t.Parallel()

	t.Run("sparse coordinate bomb rejected without OOM", func(t *testing.T) {
		t.Parallel()
		data := buildTestXLSX(t, map[string]string{
			"xl/workbook.xml": xmlDecl + `<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">` +
				`<sheets><sheet name="Bomb" sheetId="1" r:id="rId1"/></sheets></workbook>`,
			"xl/_rels/workbook.xml.rels": xmlDecl + `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
				`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/>` +
				`</Relationships>`,
			"xl/worksheets/sheet1.xml": xmlDecl + `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>` +
				`<row r="1048576"><c r="XFD1048576"><v>1</v></c></row>` +
				`</sheetData></worksheet>`,
		})
		if _, err := ReadSheets(data); err == nil || !strings.Contains(err.Error(), "cell limit") {
			t.Errorf("sparse-coordinate bomb err = %v, want cell limit error", err)
		}
	})

	t.Run("multi-sheet cumulative cell limit rejected", func(t *testing.T) {
		t.Parallel()
		// 3 sheets, each 2000 rows x 1000 cols = 2,000,000 cells -> 6,000,000 > 5,000,000.
		sheetXML := xmlDecl + `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>` +
			`<row r="2000"><c r="ALL2000"><v>1</v></c></row>` +
			`</sheetData></worksheet>`
		data := buildTestXLSX(t, map[string]string{
			"xl/workbook.xml": xmlDecl + `<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">` +
				`<sheets>` +
				`<sheet name="S1" sheetId="1" r:id="rId1"/>` +
				`<sheet name="S2" sheetId="2" r:id="rId2"/>` +
				`<sheet name="S3" sheetId="3" r:id="rId3"/>` +
				`</sheets></workbook>`,
			"xl/_rels/workbook.xml.rels": xmlDecl + `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
				`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/>` +
				`<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet2.xml"/>` +
				`<Relationship Id="rId3" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet3.xml"/>` +
				`</Relationships>`,
			"xl/worksheets/sheet1.xml": sheetXML,
			"xl/worksheets/sheet2.xml": sheetXML,
			"xl/worksheets/sheet3.xml": sheetXML,
		})
		if _, err := ReadSheets(data); err == nil || !strings.Contains(err.Error(), "cell limit") {
			t.Errorf("cumulative multi-sheet cell bomb err = %v, want cell limit error", err)
		}
	})

	t.Run("invalid row r attributes rejected loudly", func(t *testing.T) {
		t.Parallel()
		for _, rAttr := range []string{"abc", "0", "-5"} {
			data := buildTestXLSX(t, map[string]string{
				"xl/workbook.xml": xmlDecl + `<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">` +
					`<sheets><sheet name="Bad" sheetId="1" r:id="rId1"/></sheets></workbook>`,
				"xl/worksheets/sheet1.xml": xmlDecl + `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>` +
					`<row r="` + rAttr + `"><c r="A1"><v>1</v></c></row>` +
					`</sheetData></worksheet>`,
			})
			if _, err := ReadSheets(data); err == nil || !strings.Contains(err.Error(), "invalid row index") {
				t.Errorf("row r=%q err = %v, want invalid row index error", rAttr, err)
			}
		}
		// Implicit row immediately after r="1048576" exceeds maxSheetRows.
		implicitOverflow := buildTestXLSX(t, map[string]string{
			"xl/workbook.xml": xmlDecl + `<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">` +
				`<sheets><sheet name="Overflow" sheetId="1" r:id="rId1"/></sheets></workbook>`,
			"xl/worksheets/sheet1.xml": xmlDecl + `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>` +
				`<row r="1048576"/><row/>` +
				`</sheetData></worksheet>`,
		})
		if _, err := ReadSheets(implicitOverflow); err == nil || !strings.Contains(err.Error(), "exceeds limit") {
			t.Errorf("implicit row overflow err = %v, want exceeds limit error", err)
		}
	})

	t.Run("malformed rels, traversal, external target, backslash, and empty bool", func(t *testing.T) {
		t.Parallel()
		// Malformed rels XML must fail loudly.
		badRels := buildTestXLSX(t, map[string]string{
			"xl/workbook.xml": xmlDecl + `<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">` +
				`<sheets><sheet name="S1" sheetId="1" r:id="rId1"/></sheets></workbook>`,
			"xl/_rels/workbook.xml.rels": `<Relationships><Relationship`,
		})
		if _, err := ReadSheets(badRels); err == nil || !strings.Contains(err.Error(), "rels") {
			t.Errorf("malformed rels err = %v, want rels error", err)
		}

		// Traversal target outside xl/ must fail loudly.
		traversal := buildTestXLSX(t, map[string]string{
			"xl/workbook.xml": xmlDecl + `<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">` +
				`<sheets><sheet name="S1" sheetId="1" r:id="rId1"/></sheets></workbook>`,
			"xl/_rels/workbook.xml.rels": xmlDecl + `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
				`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="../../secret.xml"/>` +
				`</Relationships>`,
			"secret.xml": xmlDecl + `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData/></worksheet>`,
		})
		if _, err := ReadSheets(traversal); err == nil || !strings.Contains(err.Error(), "invalid sheet target") {
			t.Errorf("traversal target err = %v, want invalid sheet target error", err)
		}

		// Backslash target normalized, External TargetMode ignored (falls back to sheet2), empty <c t="b"/> -> "".
		good := buildTestXLSX(t, map[string]string{
			"xl/workbook.xml": xmlDecl + `<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">` +
				`<sheets>` +
				`<sheet name="Win" sheetId="1" r:id="rId1"/>` +
				`<sheet name="Ext" sheetId="2" r:id="rId2"/>` +
				`</sheets></workbook>`,
			"xl/_rels/workbook.xml.rels": xmlDecl + `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
				`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets\sheet1.xml"/>` +
				`<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="https://evil.example/sheet.xml" TargetMode="External"/>` +
				`</Relationships>`,
			"xl/worksheets/sheet1.xml": xmlDecl + `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>` +
				`<row r="1"><c r="A1" t="b"/><c r="B1" t="b"><v>0</v></c><c r="C1" t="b"><v>1</v></c></row>` +
				`</sheetData></worksheet>`,
			"xl/worksheets/sheet2.xml": xmlDecl + `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>` +
				`<row r="1"><c r="A1"><v>ok</v></c></row>` +
				`</sheetData></worksheet>`,
		})
		sheets, err := ReadSheets(good)
		if err != nil {
			t.Fatalf("ReadSheets(good): %v", err)
		}
		if len(sheets) != 2 {
			t.Fatalf("len(sheets) = %d, want 2", len(sheets))
		}
		wantRow := []string{"", "FALSE", "TRUE"}
		if len(sheets[0].Rows) != 1 || len(sheets[0].Rows[0]) != 3 {
			t.Fatalf("Win rows = %#v", sheets[0].Rows)
		}
		for i, want := range wantRow {
			if sheets[0].Rows[0][i] != want {
				t.Errorf("Win[0][%d] = %q, want %q", i, sheets[0].Rows[0][i], want)
			}
		}
		if len(sheets[1].Rows) != 1 || sheets[1].Rows[0][0] != "ok" {
			t.Errorf("Ext fallback rows = %#v, want [[ok]]", sheets[1].Rows)
		}
	})
}
