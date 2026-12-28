package clean

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"
)

func cleanDOCX(entries map[string]*zip.File, budget *zipBudget, raw RawPage) (CleanedPage, error) {
	docBytes, _, err := budget.readEntry(entries, "word/document.xml")
	if err != nil {
		return CleanedPage{}, fmt.Errorf("clean: docx: %w", err)
	}
	var rels map[string]string
	relBytes, ok, rerr := budget.readEntry(entries, "word/_rels/document.xml.rels")
	if rerr != nil {
		return CleanedPage{}, fmt.Errorf("clean: docx: %w", rerr)
	}
	if ok {
		rels = parseRels(relBytes)
	}

	md, tables, firstHeading, err := parseDOCXDocument(docBytes, rels)
	if err != nil {
		return CleanedPage{}, fmt.Errorf("clean: docx: %w", err)
	}
	title, err := parseCoreTitle(entries, budget)
	if err != nil {
		return CleanedPage{}, fmt.Errorf("clean: docx: %w", err)
	}
	if title == "" {
		title = firstHeading
	}
	if title == "" {
		title = docTitle(sourceURLOf(raw), ".docx")
	}
	out := CleanedPage{
		Markdown: capTokens(md, MaxTokens),
		Title:    title,
		FinalURL: raw.FinalURL,
		Tables:   tables,
		DocKind:  "docx",
	}
	out.Quality = ClassifyPDF(out, raw.StatusCode)
	return out, nil
}

func parseDOCXDocument(data []byte, rels map[string]string) (string, []Table, string, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	var blocks []string
	var blockIsList []bool
	var tables []Table
	var firstHeading string
	inBody := false

	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", nil, "", err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if !inBody {
				if t.Name.Local == "body" {
					inBody = true
				}
				continue
			}
			switch t.Name.Local {
			case "p":
				text, level, isList, perr := parseDocxParagraph(dec, rels)
				if perr != nil {
					return "", nil, "", perr
				}
				if text == "" {
					continue
				}
				switch {
				case level >= 1 && level <= 6:
					if firstHeading == "" && level == 1 {
						firstHeading = text
					}
					blocks = append(blocks, strings.Repeat("#", level)+" "+text)
					blockIsList = append(blockIsList, false)
				case isList:
					blocks = append(blocks, "- "+text)
					blockIsList = append(blockIsList, true)
				default:
					blocks = append(blocks, text)
					blockIsList = append(blockIsList, false)
				}
			case "tbl":
				tbl, ok, terr := parseDocxTable(dec, rels)
				if terr != nil {
					return "", nil, "", terr
				}
				if ok {
					tables = append(tables, tbl)
					blocks = append(blocks, formatGFMTable(tbl))
					blockIsList = append(blockIsList, false)
				}
			default:
				if serr := dec.Skip(); serr != nil {
					return "", nil, "", serr
				}
			}
		case xml.EndElement:
			if inBody && t.Name.Local == "body" {
				inBody = false
			}
		}
	}

	var b strings.Builder
	for i, blk := range blocks {
		if i > 0 {
			if blockIsList[i] && blockIsList[i-1] {
				b.WriteByte('\n')
			} else {
				b.WriteString("\n\n")
			}
		}
		b.WriteString(blk)
	}
	return strings.TrimSpace(b.String()), tables, firstHeading, nil
}

func parseDocxParagraph(dec *xml.Decoder, rels map[string]string) (text string, heading int, isList bool, err error) {
	var b strings.Builder
	depth := 1
	inPPr := false
	inHyperlink := false
	hyperlinkTarget := ""
	var linkBuf strings.Builder
	inText := false

	for depth > 0 {
		tok, terr := dec.Token()
		if terr != nil {
			return "", 0, false, terr
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			switch t.Name.Local {
			case "pPr":
				inPPr = true
			case "pStyle":
				if inPPr {
					if val := xmlAttr(t.Attr, "val"); val != "" {
						heading = docxHeadingLevel(val)
					}
				}
			case "numPr":
				if inPPr {
					isList = true
				}
			case "hyperlink":
				inHyperlink = true
				hyperlinkTarget = rels[xmlAttr(t.Attr, "id")]
				linkBuf.Reset()
			case "t":
				inText = true
			case "tab":
				if inHyperlink {
					linkBuf.WriteByte(' ')
				} else {
					b.WriteByte(' ')
				}
			case "br":
				if inHyperlink {
					linkBuf.WriteByte(' ')
				} else {
					b.WriteByte('\n')
				}
			}
		case xml.EndElement:
			depth--
			switch t.Name.Local {
			case "pPr":
				inPPr = false
			case "t":
				inText = false
			case "hyperlink":
				inHyperlink = false
				lt := strings.TrimSpace(linkBuf.String())
				if hyperlinkTarget != "" {
					if lt == "" {
						lt = hyperlinkTarget
					}
					fmt.Fprintf(&b, "[%s](%s)", lt, hyperlinkTarget)
				} else {
					b.WriteString(linkBuf.String())
				}
				hyperlinkTarget = ""
				linkBuf.Reset()
			}
		case xml.CharData:
			if inText {
				if inHyperlink {
					linkBuf.Write(t)
				} else {
					b.Write(t)
				}
			}
		}
	}
	return strings.TrimSpace(b.String()), heading, isList, nil
}

func docxHeadingLevel(style string) int {
	s := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(style), " ", ""))
	if s == "title" {
		return 1
	}
	if strings.HasPrefix(s, "heading") && len(s) == len("heading")+1 {
		d := int(s[len(s)-1] - '0')
		if d >= 1 && d <= 6 {
			return d
		}
	}
	return 0
}

type docxCell struct {
	text       string
	colspan    int
	vMergeCont bool
}

func parseDocxTable(dec *xml.Decoder, rels map[string]string) (Table, bool, error) {
	var rawRows [][]docxCell
	depth := 1
	for depth > 0 {
		tok, err := dec.Token()
		if err != nil {
			return Table{}, false, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if depth == 1 && t.Name.Local == "tr" {
				row, rerr := parseDocxRow(dec, rels)
				if rerr != nil {
					return Table{}, false, rerr
				}
				if len(row) > 0 {
					rawRows = append(rawRows, row)
				}
			} else {
				depth++
			}
		case xml.EndElement:
			depth--
		}
	}
	if len(rawRows) == 0 {
		return Table{}, false, nil
	}

	grid := make([][]string, len(rawRows))
	maxCols := 0
	for r, row := range rawRows {
		var expanded []string
		for _, cell := range row {
			text := cell.text
			if cell.vMergeCont && r > 0 {
				col := len(expanded)
				if col < len(grid[r-1]) {
					text = grid[r-1][col]
				}
			}
			for range cell.colspan {
				expanded = append(expanded, text)
			}
		}
		grid[r] = expanded
		if len(expanded) > maxCols {
			maxCols = len(expanded)
		}
	}
	if maxCols == 0 {
		return Table{}, false, nil
	}
	for r := range grid {
		for len(grid[r]) < maxCols {
			grid[r] = append(grid[r], "")
		}
	}
	rows := make([][]string, 0, max(0, len(grid)-1))
	rows = append(rows, grid[1:]...)
	return Table{Headers: grid[0], Rows: rows}, true, nil
}

func parseDocxRow(dec *xml.Decoder, rels map[string]string) ([]docxCell, error) {
	var cells []docxCell
	depth := 1
	for depth > 0 {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if depth == 1 && t.Name.Local == "tc" {
				c, cerr := parseDocxCell(dec, rels)
				if cerr != nil {
					return nil, cerr
				}
				cells = append(cells, c)
			} else {
				depth++
			}
		case xml.EndElement:
			depth--
		}
	}
	return cells, nil
}

func parseDocxCell(dec *xml.Decoder, rels map[string]string) (docxCell, error) {
	cell := docxCell{colspan: 1}
	var parts []string
	depth := 1
	inTcPr := false
	for depth > 0 {
		tok, err := dec.Token()
		if err != nil {
			return docxCell{}, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch {
			case depth == 1 && t.Name.Local == "p":
				p, _, _, perr := parseDocxParagraph(dec, rels)
				if perr != nil {
					return docxCell{}, perr
				}
				if p != "" {
					parts = append(parts, p)
				}
			case t.Name.Local == "tcPr":
				inTcPr = true
				depth++
			case inTcPr && t.Name.Local == "gridSpan":
				cell.colspan = parseSpan(xmlAttr(t.Attr, "val"), maxTableSpan)
				depth++
			case inTcPr && t.Name.Local == "vMerge":
				val := strings.ToLower(strings.TrimSpace(xmlAttr(t.Attr, "val")))
				if val != "restart" {
					cell.vMergeCont = true
				}
				depth++
			default:
				depth++
			}
		case xml.EndElement:
			if t.Name.Local == "tcPr" {
				inTcPr = false
			}
			depth--
		}
	}
	cell.text = normalizeSpace(strings.Join(parts, " "))
	return cell, nil
}
