package clean_test

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/clean"
)

func buildTestZip(t *testing.T, entries map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	return buf.Bytes()
}

func TestClean_DOCX(t *testing.T) {
	t.Parallel()
	const docXML = `<?xml version="1.0" encoding="UTF-8"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"
            xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
  <w:body>
    <w:p>
      <w:pPr><w:pStyle w:val="Heading1"/></w:pPr>
      <w:r><w:t>Annual Report</w:t></w:r>
    </w:p>
    <w:p>
      <w:pPr><w:pStyle w:val="Heading2"/></w:pPr>
      <w:r><w:t>Highlights</w:t></w:r>
    </w:p>
    <w:p>
      <w:r><w:t>See the </w:t></w:r>
      <w:hyperlink r:id="rId1"><w:r><w:t>documentation</w:t></w:r></w:hyperlink>
      <w:r><w:t> for details.</w:t></w:r>
    </w:p>
    <w:p>
      <w:pPr><w:numPr><w:ilvl w:val="0"/><w:numId w:val="1"/></w:numPr></w:pPr>
      <w:r><w:t>First bullet</w:t></w:r>
    </w:p>
    <w:p>
      <w:pPr><w:numPr><w:ilvl w:val="0"/><w:numId w:val="1"/></w:numPr></w:pPr>
      <w:r><w:t>Second bullet</w:t></w:r>
    </w:p>
    <w:tbl>
      <w:tr>
        <w:tc><w:p><w:r><w:t>Metric</w:t></w:r></w:p></w:tc>
        <w:tc><w:p><w:r><w:t>Value</w:t></w:r></w:p></w:tc>
      </w:tr>
      <w:tr>
        <w:tc><w:p><w:r><w:t>Revenue</w:t></w:r></w:p></w:tc>
        <w:tc><w:p><w:r><w:t>42M</w:t></w:r></w:p></w:tc>
      </w:tr>
    </w:tbl>
  </w:body>
</w:document>`

	const relsXML = `<?xml version="1.0" encoding="UTF-8"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/hyperlink" Target="https://example.com/docs" TargetMode="External"/>
</Relationships>`

	body := buildTestZip(t, map[string]string{
		"word/document.xml":            docXML,
		"word/_rels/document.xml.rels": relsXML,
	})

	got, err := clean.Clean(t.Context(), clean.RawPage{
		HTML:     body,
		URL:      "https://example.com/files/report.docx",
		FinalURL: "https://example.com/files/report.docx",
	})
	if err != nil {
		t.Fatalf("Clean(docx): %v", err)
	}
	if got.DocKind != "docx" {
		t.Errorf("DocKind = %q, want docx", got.DocKind)
	}
	if got.Quality != clean.IssueNone {
		t.Errorf("Quality = %q, want none", got.Quality)
	}
	for _, want := range []string{
		"# Annual Report",
		"## Highlights",
		"[documentation](https://example.com/docs)",
		"- First bullet",
		"- Second bullet",
		"| Metric | Value |",
		"| Revenue | 42M |",
	} {
		if !strings.Contains(got.Markdown, want) {
			t.Errorf("markdown missing %q:\n%s", want, got.Markdown)
		}
	}
	if len(got.Tables) != 1 {
		t.Fatalf("Tables len = %d, want 1", len(got.Tables))
	}
	if !reflect.DeepEqual(got.Tables[0].Headers, []string{"Metric", "Value"}) ||
		!reflect.DeepEqual(got.Tables[0].Rows, [][]string{{"Revenue", "42M"}}) {
		t.Errorf("Tables[0] = %#v", got.Tables[0])
	}
}

func TestClean_XLSX(t *testing.T) {
	t.Parallel()
	const workbookXML = `<?xml version="1.0" encoding="UTF-8"?>
<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"
          xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
  <sheets>
    <sheet name="Pricing" sheetId="1" r:id="rId1"/>
    <sheet name="Notes" sheetId="2" r:id="rId2"/>
  </sheets>
</workbook>`

	const relsXML = `<?xml version="1.0" encoding="UTF-8"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Target="worksheets/sheet1.xml"/>
  <Relationship Id="rId2" Target="worksheets/sheet2.xml"/>
</Relationships>`

	const sharedStringsXML = `<?xml version="1.0" encoding="UTF-8"?>
<sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">
  <si><t>SKU</t></si>
  <si><t>Price</t></si>
  <si><t>Widget</t></si>
  <si><t>Topic</t></si>
  <si><t>Detail</t></si>
</sst>`

	const sheet1XML = `<?xml version="1.0" encoding="UTF-8"?>
<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">
  <sheetData>
    <row r="1">
      <c r="A1" t="s"><v>0</v></c>
      <c r="B1" t="s"><v>1</v></c>
    </row>
    <row r="2">
      <c r="A2" t="s"><v>2</v></c>
      <c r="B2"><v>19.99</v></c>
    </row>
  </sheetData>
</worksheet>`

	const sheet2XML = `<?xml version="1.0" encoding="UTF-8"?>
<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">
  <sheetData>
    <row r="1">
      <c r="A1" t="s"><v>3</v></c>
      <c r="B1" t="s"><v>4</v></c>
    </row>
    <row r="2">
      <c r="A2" t="inlineStr"><is><t>Inline</t></is></c>
      <c r="B2" t="str"><v>Computed</v></c>
    </row>
  </sheetData>
</worksheet>`

	body := buildTestZip(t, map[string]string{
		"xl/workbook.xml":            workbookXML,
		"xl/_rels/workbook.xml.rels": relsXML,
		"xl/sharedStrings.xml":       sharedStringsXML,
		"xl/worksheets/sheet1.xml":   sheet1XML,
		"xl/worksheets/sheet2.xml":   sheet2XML,
	})

	got, err := clean.Clean(t.Context(), clean.RawPage{
		HTML:     body,
		URL:      "https://example.com/files/catalog.xlsx",
		FinalURL: "https://example.com/files/catalog.xlsx",
	})
	if err != nil {
		t.Fatalf("Clean(xlsx): %v", err)
	}
	if got.DocKind != "xlsx" {
		t.Errorf("DocKind = %q, want xlsx", got.DocKind)
	}
	if got.Quality != clean.IssueNone {
		t.Errorf("Quality = %q, want none", got.Quality)
	}
	if len(got.Tables) != 2 {
		t.Fatalf("Tables len = %d, want 2", len(got.Tables))
	}
	if got.Tables[0].Caption != "Pricing" ||
		!reflect.DeepEqual(got.Tables[0].Headers, []string{"SKU", "Price"}) ||
		!reflect.DeepEqual(got.Tables[0].Rows, [][]string{{"Widget", "19.99"}}) {
		t.Errorf("Tables[0] = %#v", got.Tables[0])
	}
	if got.Tables[1].Caption != "Notes" ||
		!reflect.DeepEqual(got.Tables[1].Headers, []string{"Topic", "Detail"}) ||
		!reflect.DeepEqual(got.Tables[1].Rows, [][]string{{"Inline", "Computed"}}) {
		t.Errorf("Tables[1] = %#v", got.Tables[1])
	}
	idxPricing := strings.Index(got.Markdown, "## Pricing")
	idxNotes := strings.Index(got.Markdown, "## Notes")
	if idxPricing < 0 || idxNotes < 0 || idxPricing >= idxNotes {
		t.Errorf("sheets not in order in markdown:\n%s", got.Markdown)
	}
	for _, want := range []string{"| SKU | Price |", "| Widget | 19.99 |", "| Inline | Computed |"} {
		if !strings.Contains(got.Markdown, want) {
			t.Errorf("markdown missing %q:\n%s", want, got.Markdown)
		}
	}
}

func TestClean_ZIPNonDocument(t *testing.T) {
	t.Parallel()
	body := buildTestZip(t, map[string]string{
		"readme.txt": "just a plain archive",
	})
	_, err := clean.Clean(t.Context(), clean.RawPage{
		HTML: body,
		URL:  "https://example.com/archive.zip",
	})
	if err == nil {
		t.Fatal("Clean(non-doc zip) succeeded, want error")
	}
	if !strings.Contains(err.Error(), "zip archives are not documents") {
		t.Errorf("err = %q, want substring \"zip archives are not documents\"", err.Error())
	}
}

func TestClean_CSV(t *testing.T) {
	t.Parallel()
	const rawCSV = "Name,Price,Stock\nWidget,12.99,40\nGadget,29.50,12\n"

	for _, tc := range []struct {
		name string
		raw  clean.RawPage
	}{
		{
			name: "content-type",
			raw: clean.RawPage{
				HTML:        []byte(rawCSV),
				URL:         "https://example.com/export",
				FinalURL:    "https://example.com/export",
				ContentType: "text/csv; charset=utf-8",
			},
		},
		{
			name: "local-ext",
			raw: clean.RawPage{
				HTML:     []byte(rawCSV),
				URL:      "file:///tmp/prices.csv",
				FinalURL: "file:///tmp/prices.csv",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := clean.Clean(t.Context(), tc.raw)
			if err != nil {
				t.Fatalf("Clean(csv): %v", err)
			}
			if got.DocKind != "csv" {
				t.Errorf("DocKind = %q, want csv", got.DocKind)
			}
			if got.Quality != clean.IssueNone {
				t.Errorf("Quality = %q, want none", got.Quality)
			}
			if len(got.Tables) != 1 {
				t.Fatalf("Tables len = %d, want 1", len(got.Tables))
			}
			if !reflect.DeepEqual(got.Tables[0].Headers, []string{"Name", "Price", "Stock"}) ||
				!reflect.DeepEqual(got.Tables[0].Rows, [][]string{{"Widget", "12.99", "40"}, {"Gadget", "29.50", "12"}}) {
				t.Errorf("Tables[0] = %#v", got.Tables[0])
			}
			if !strings.Contains(got.Markdown, "| Name | Price | Stock |") ||
				!strings.Contains(got.Markdown, "| Widget | 12.99 | 40 |") {
				t.Errorf("markdown missing GFM table:\n%s", got.Markdown)
			}
		})
	}
}

func TestClean_XML(t *testing.T) {
	t.Parallel()
	const rawXML = `<?xml version="1.0" encoding="UTF-8"?>
<catalog>
  <title>Widget Catalog</title>
  <product>
    <name>Widget One</name>
    <price>14.95</price>
  </product>
</catalog>`

	got, err := clean.Clean(t.Context(), clean.RawPage{
		HTML:     []byte(rawXML),
		URL:      "https://example.com/catalog.xml",
		FinalURL: "https://example.com/catalog.xml",
	})
	if err != nil {
		t.Fatalf("Clean(xml): %v", err)
	}
	if got.DocKind != "xml" {
		t.Errorf("DocKind = %q, want xml", got.DocKind)
	}
	if got.Quality != clean.IssueNone {
		t.Errorf("Quality = %q, want none", got.Quality)
	}
	for _, want := range []string{"Widget Catalog", "Widget One", "14.95"} {
		if !strings.Contains(got.Markdown, want) {
			t.Errorf("markdown missing %q:\n%s", want, got.Markdown)
		}
	}
}

func TestClean_Feed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		file string
		ct   string
		want []string
	}{
		{
			name: "rss2-magic",
			file: "feed-rss.xml",
			want: []string{"# Example Blog", "- [RSS item one](https://blog.example/one)", "First RSS entry"},
		},
		{
			name: "atom-ct",
			file: "feed-atom.xml",
			ct:   "application/atom+xml; charset=utf-8",
			want: []string{"# Example Blog", "- [First post](https://blog.example/first)", "About first things"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			body, err := os.ReadFile(filepath.Join("..", "testdata", "vertical", tc.file))
			if err != nil {
				t.Fatal(err)
			}
			got, err := clean.Clean(t.Context(), clean.RawPage{
				HTML:        body,
				URL:         "https://blog.example/feed.xml",
				FinalURL:    "https://blog.example/feed.xml",
				ContentType: tc.ct,
			})
			if err != nil {
				t.Fatalf("Clean(feed): %v", err)
			}
			if got.DocKind != "feed" {
				t.Errorf("DocKind = %q, want feed", got.DocKind)
			}
			if got.Quality != clean.IssueNone {
				t.Errorf("Quality = %q, want none", got.Quality)
			}
			if got.Title != "Example Blog" {
				t.Errorf("Title = %q, want Example Blog", got.Title)
			}
			for _, w := range tc.want {
				if !strings.Contains(got.Markdown, w) {
					t.Errorf("markdown missing %q:\n%s", w, got.Markdown)
				}
			}
		})
	}
}
