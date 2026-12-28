package research

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/motherlodelab/magpie/store"
)

// Minimal OOXML Word document (.docx) writer using pure stdlib archive/zip +
// encoding/xml, mirroring xlsx/writer.go's minimal package shape.
// ponytail: no styles/theme part — Word and LibreOffice resolve built-in
// Heading1..Heading6 style IDs by name; add word/styles.xml if custom themes
// are ever requested.

const docxXMLDecl = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n"

var docxFixedParts = []struct{ name, body string }{
	{"[Content_Types].xml", docxXMLDecl +
		`<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">` +
		`<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>` +
		`<Default Extension="xml" ContentType="application/xml"/>` +
		`<Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/>` +
		`</Types>`},
	{"_rels/.rels", docxXMLDecl +
		`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
		`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/>` +
		`</Relationships>`},
}

func exportDOCX(rr store.ResearchRun) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, part := range docxFixedParts {
		f, err := zw.Create(part.name)
		if err != nil {
			return nil, err
		}
		if _, err := io.WriteString(f, part.body); err != nil {
			return nil, err
		}
	}
	doc, err := zw.Create("word/document.xml")
	if err != nil {
		return nil, err
	}
	if _, err := io.WriteString(doc, buildDocxDocumentXML(rr)); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func buildDocxDocumentXML(rr store.ResearchRun) string {
	var b strings.Builder
	b.WriteString(docxXMLDecl)
	b.WriteString(`<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body>`)

	// Document title as Heading1 + metadata subtitle.
	writeDocxHeading(&b, 1, rr.Question)
	meta := fmt.Sprintf("magpie research · %s · %s", rr.RunID, rr.FinishedAt.Format(time.DateOnly))
	b.WriteString(`<w:p><w:r><w:rPr><w:i/></w:rPr><w:t xml:space="preserve">`)
	writeDocxText(&b, meta)
	b.WriteString(`</w:t></w:r></w:p>`)

	for _, blk := range parseGFMBlocks(rr.Report) {
		switch blk.kind {
		case blockHeading:
			writeDocxHeading(&b, blk.level, blk.text)
		case blockParagraph:
			writeDocxParagraph(&b, blk.text, "")
		case blockUL:
			for _, it := range blk.items {
				writeDocxParagraph(&b, "• "+it, "")
			}
		case blockOL:
			for i, it := range blk.items {
				writeDocxParagraph(&b, fmt.Sprintf("%d. %s", i+1, it), "")
			}
		case blockTable:
			writeDocxTable(&b, blk.headers, blk.rows)
		case blockFootnotes:
			for _, fn := range blk.notes {
				writeDocxParagraph(&b, fmt.Sprintf("[%s] %s", fn[0], fn[1]), "")
			}
		}
	}
	b.WriteString(`</w:body></w:document>`)
	return b.String()
}

func writeDocxHeading(b *strings.Builder, level int, text string) {
	if level < 1 {
		level = 1
	}
	if level > 6 {
		level = 6
	}
	writeDocxParagraph(b, text, fmt.Sprintf("Heading%d", level))
}

func writeDocxParagraph(b *strings.Builder, text, style string) {
	b.WriteString(`<w:p>`)
	if style != "" {
		fmt.Fprintf(b, `<w:pPr><w:pStyle w:val="%s"/></w:pPr>`, style)
	}
	writeDocxRuns(b, text, false)
	b.WriteString(`</w:p>`)
}

func writeDocxTable(b *strings.Builder, headers []string, rows [][]string) {
	b.WriteString(`<w:tbl>`)
	b.WriteString(`<w:tr>`)
	for _, h := range headers {
		b.WriteString(`<w:tc><w:p>`)
		writeDocxRuns(b, h, true)
		b.WriteString(`</w:p></w:tc>`)
	}
	b.WriteString(`</w:tr>`)
	for _, row := range rows {
		b.WriteString(`<w:tr>`)
		for c := range headers {
			cell := ""
			if c < len(row) {
				cell = row[c]
			}
			b.WriteString(`<w:tc><w:p>`)
			writeDocxRuns(b, cell, false)
			b.WriteString(`</w:p></w:tc>`)
		}
		b.WriteString(`</w:tr>`)
	}
	b.WriteString(`</w:tbl>`)
}

func writeDocxRuns(b *strings.Builder, s string, forceBold bool) {
	for _, sp := range parseInline(s) {
		b.WriteString(`<w:r>`)
		switch sp.kind {
		case spanBold:
			b.WriteString(`<w:rPr><w:b/></w:rPr>`)
		case spanItalic:
			if forceBold {
				b.WriteString(`<w:rPr><w:b/><w:i/></w:rPr>`)
			} else {
				b.WriteString(`<w:rPr><w:i/></w:rPr>`)
			}
		case spanFootRef:
			b.WriteString(`<w:rPr><w:vertAlign w:val="superscript"/></w:rPr>`)
		default:
			if forceBold {
				b.WriteString(`<w:rPr><w:b/></w:rPr>`)
			}
		}
		b.WriteString(`<w:t xml:space="preserve">`)
		if sp.kind == spanFootRef {
			writeDocxText(b, "["+sp.text+"]")
		} else {
			writeDocxText(b, sp.text)
		}
		b.WriteString(`</w:t></w:r>`)
	}
}

func writeDocxText(b *strings.Builder, s string) {
	_ = xml.EscapeText(b, []byte(stripXMLControl(s))) //nolint:errcheck // strings.Builder Write never errors
}

// stripXMLControl removes characters forbidden in XML 1.0 (leaving TAB, LF, CR).
func stripXMLControl(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 && r != '\t' && r != '\n' && r != '\r' {
			return -1
		}
		return r
	}, s)
}
