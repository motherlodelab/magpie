package clean

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path"
	"strconv"
	"strings"
)

func cleanXLSX(entries map[string]*zip.File, budget *zipBudget, raw RawPage) (CleanedPage, error) {
	wbBytes, _, err := budget.readEntry(entries, "xl/workbook.xml")
	if err != nil {
		return CleanedPage{}, fmt.Errorf("clean: xlsx: %w", err)
	}
	var shared []string
	ssBytes, ok, serr := budget.readEntry(entries, "xl/sharedStrings.xml")
	if serr != nil {
		return CleanedPage{}, fmt.Errorf("clean: xlsx: sharedStrings: %w", serr)
	}
	if ok {
		shared, err = parseXLSXSharedStrings(ssBytes)
		if err != nil {
			return CleanedPage{}, fmt.Errorf("clean: xlsx: sharedStrings: %w", err)
		}
	}
	var rels map[string]string
	relBytes, ok, rerr := budget.readEntry(entries, "xl/_rels/workbook.xml.rels")
	if rerr != nil {
		return CleanedPage{}, fmt.Errorf("clean: xlsx: rels: %w", rerr)
	}
	if ok {
		rels = parseRels(relBytes)
	}
	sheets, err := parseXLSXWorkbook(wbBytes)
	if err != nil {
		return CleanedPage{}, fmt.Errorf("clean: xlsx: workbook: %w", err)
	}
	if len(sheets) > maxXLSXSheets {
		return CleanedPage{}, fmt.Errorf("clean: xlsx: too many sheets (%d > %d)", len(sheets), maxXLSXSheets)
	}

	var tables []Table
	var sections []string
	seenTargets := make(map[string]bool, len(sheets))
	for i, sh := range sheets {
		target := resolveXLSXSheetPath(rels, sh.relID, i+1)
		if seenTargets[target] {
			return CleanedPage{}, fmt.Errorf("clean: xlsx: duplicate sheet target %q", target)
		}
		seenTargets[target] = true
		sheetBytes, ok, serr := budget.readEntry(entries, target)
		if serr != nil {
			return CleanedPage{}, fmt.Errorf("clean: xlsx: sheet %q: %w", sh.name, serr)
		}
		if !ok {
			continue
		}
		tbl, hasRows, perr := parseXLSXSheet(sheetBytes, sh.name, shared)
		if perr != nil {
			return CleanedPage{}, fmt.Errorf("clean: xlsx: sheet %q: %w", sh.name, perr)
		}
		if !hasRows {
			continue
		}
		tables = append(tables, tbl)
		header := ""
		if sh.name != "" {
			header = "## " + sh.name + "\n\n"
		}
		sections = append(sections, header+formatGFMTable(tbl))
	}

	title, err := parseCoreTitle(entries, budget)
	if err != nil {
		return CleanedPage{}, fmt.Errorf("clean: xlsx: %w", err)
	}
	if title == "" {
		title = docTitle(sourceURLOf(raw), ".xlsx")
	}
	out := CleanedPage{
		Markdown: capTokens(strings.Join(sections, "\n\n"), MaxTokens),
		Title:    title,
		FinalURL: raw.FinalURL,
		Tables:   tables,
		DocKind:  "xlsx",
	}
	out.Quality = ClassifyPDF(out, raw.StatusCode)
	return out, nil
}

type xlsxSheetRef struct {
	name  string
	relID string
}

func parseXLSXWorkbook(data []byte) ([]xlsxSheetRef, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	var sheets []xlsxSheetRef
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if se, ok := tok.(xml.StartElement); ok && se.Name.Local == "sheet" {
			sheets = append(sheets, xlsxSheetRef{
				name:  xmlAttr(se.Attr, "name"),
				relID: xmlAttr(se.Attr, "id"),
			})
		}
	}
	return sheets, nil
}

func resolveXLSXSheetPath(rels map[string]string, relID string, fallbackIdx int) string {
	if target := rels[relID]; target != "" {
		target = strings.TrimPrefix(target, "/")
		if !strings.HasPrefix(target, "xl/") {
			target = "xl/" + target
		}
		return path.Clean(target)
	}
	return fmt.Sprintf("xl/worksheets/sheet%d.xml", fallbackIdx)
}

func parseXLSXSharedStrings(data []byte) ([]string, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	var out []string
	inSI := false
	inT := false
	var buf strings.Builder
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "si":
				inSI = true
				buf.Reset()
			case "t":
				if inSI {
					inT = true
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inT = false
			case "si":
				out = append(out, buf.String())
				inSI = false
			}
		case xml.CharData:
			if inT {
				buf.Write(t)
			}
		}
	}
	return out, nil
}

func parseXLSXSheet(data []byte, name string, shared []string) (Table, bool, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	var rows [][]string
	maxCols := 0

	var curRow map[int]string
	inRow := false
	nextCol := 0

	inCell := false
	cellCol := 0
	cellType := ""
	inV := false
	inIS := false
	inIST := false
	var valBuf strings.Builder

	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return Table{}, false, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "row":
				inRow = true
				curRow = map[int]string{}
				nextCol = 0
			case "c":
				if inRow {
					inCell = true
					cellType = xmlAttr(t.Attr, "t")
					if idx, ok := xlsxColIndex(xmlAttr(t.Attr, "r")); ok {
						cellCol = idx
					} else {
						cellCol = nextCol
					}
					nextCol = cellCol + 1
					valBuf.Reset()
				}
			case "v":
				if inCell {
					inV = true
				}
			case "is":
				if inCell {
					inIS = true
				}
			case "t":
				if inIS {
					inIST = true
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inIST = false
			case "is":
				inIS = false
			case "v":
				inV = false
			case "c":
				if inCell {
					val := resolveXLSXCell(cellType, valBuf.String(), shared)
					curRow[cellCol] = val
					if cellCol+1 > maxCols {
						maxCols = cellCol + 1
					}
					inCell = false
				}
			case "row":
				if inRow && len(curRow) > 0 {
					rowMax := 0
					for col := range curRow {
						if col+1 > rowMax {
							rowMax = col + 1
						}
					}
					row := make([]string, rowMax)
					for col, v := range curRow {
						row[col] = v
					}
					rows = append(rows, row)
				}
				inRow = false
			}
		case xml.CharData:
			if inV || inIST {
				valBuf.Write(t)
			}
		}
	}

	if len(rows) == 0 || maxCols == 0 {
		return Table{}, false, nil
	}
	for i := range rows {
		for len(rows[i]) < maxCols {
			rows[i] = append(rows[i], "")
		}
	}
	dataRows := make([][]string, 0, max(0, len(rows)-1))
	dataRows = append(dataRows, rows[1:]...)
	return Table{
		Caption: name,
		Headers: rows[0],
		Rows:    dataRows,
	}, true, nil
}

func resolveXLSXCell(cellType, raw string, shared []string) string {
	switch cellType {
	case "s":
		idx, err := strconv.Atoi(strings.TrimSpace(raw))
		if err != nil || idx < 0 || idx >= len(shared) {
			return ""
		}
		return normalizeSpace(shared[idx])
	case "b":
		if strings.TrimSpace(raw) == "1" {
			return "TRUE"
		}
		return "FALSE"
	default:
		return normalizeSpace(raw)
	}
}

func xlsxColIndex(ref string) (int, bool) {
	col := 0
	found := false
	for i := range len(ref) {
		ch := ref[i]
		if ch >= 'a' && ch <= 'z' {
			ch -= 'a' - 'A'
		}
		if ch < 'A' || ch > 'Z' {
			break
		}
		found = true
		col = col*26 + int(ch-'A'+1)
		if col > maxTableSpan {
			return maxTableSpan - 1, true
		}
	}
	if !found {
		return 0, false
	}
	return col - 1, true
}
