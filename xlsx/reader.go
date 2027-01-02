package xlsx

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

const (
	maxZipArchiveBytes = 50 << 20
	maxReadSheets      = 100
	maxSheetCols       = 16384
	maxSheetRows       = 1048576
	maxWorkbookCells   = 5_000_000
)

// Sheet is one worksheet read losslessly from an OOXML (.xlsx) workbook.
// Rows are 0-based from row 1 of the sheet, preserving completely blank rows
// at their exact index, sparse column gaps as "", and raw cell text without
// whitespace normalization.
type Sheet struct {
	Name string
	Rows [][]string
}

type zipBudget struct {
	remaining int64
}

func (b *zipBudget) readEntry(entries map[string]*zip.File, name string) ([]byte, bool, error) {
	f, ok := entries[name]
	if !ok {
		return nil, false, nil
	}
	if b.remaining <= 0 {
		return nil, true, fmt.Errorf("read %s: archive exceeds %d byte decompression limit", name, maxZipArchiveBytes)
	}
	rc, err := f.Open()
	if err != nil {
		return nil, true, fmt.Errorf("open %s: %w", name, err)
	}
	defer func() { _ = rc.Close() }() //nolint:errcheck // read complete
	data, err := io.ReadAll(io.LimitReader(rc, b.remaining+1))
	if err != nil {
		return nil, true, fmt.Errorf("read %s: %w", name, err)
	}
	if int64(len(data)) > b.remaining {
		b.remaining = 0
		return nil, true, fmt.Errorf("read %s: archive exceeds %d byte decompression limit", name, maxZipArchiveBytes)
	}
	b.remaining -= int64(len(data))
	return data, true, nil
}

// ReadSheets parses every worksheet in an OOXML (.xlsx) archive using only the
// stdlib, preserving exact sheet names, raw cell strings (no whitespace
// normalization), completely blank rows at their exact 0-based index, and
// sparse column gaps as "". Total decompressed bytes across the archive are
// capped at 50 MiB.
func ReadSheets(data []byte) ([]Sheet, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("xlsx: malformed zip: %w", err)
	}
	entries := make(map[string]*zip.File, len(zr.File))
	for _, f := range zr.File {
		entries[f.Name] = f
	}

	budget := &zipBudget{remaining: maxZipArchiveBytes}
	wbBytes, ok, err := budget.readEntry(entries, "xl/workbook.xml")
	if err != nil {
		return nil, fmt.Errorf("xlsx: workbook: %w", err)
	}
	if !ok {
		return nil, errors.New("xlsx: missing xl/workbook.xml")
	}

	var shared []string
	ssBytes, ok, err := budget.readEntry(entries, "xl/sharedStrings.xml")
	if err != nil {
		return nil, fmt.Errorf("xlsx: sharedStrings: %w", err)
	}
	if ok {
		shared, err = parseSharedStrings(ssBytes)
		if err != nil {
			return nil, fmt.Errorf("xlsx: sharedStrings: %w", err)
		}
	}

	var rels map[string]string
	relBytes, ok, err := budget.readEntry(entries, "xl/_rels/workbook.xml.rels")
	if err != nil {
		return nil, fmt.Errorf("xlsx: rels: %w", err)
	}
	if ok {
		rels, err = parseWorkbookRels(relBytes)
		if err != nil {
			return nil, fmt.Errorf("xlsx: rels: %w", err)
		}
	}

	refs, err := parseWorkbookSheets(wbBytes)
	if err != nil {
		return nil, fmt.Errorf("xlsx: workbook: %w", err)
	}
	if len(refs) > maxReadSheets {
		return nil, fmt.Errorf("xlsx: too many sheets (%d > %d)", len(refs), maxReadSheets)
	}

	out := make([]Sheet, 0, len(refs))
	seenTargets := make(map[string]bool, len(refs))
	var totalCells int64
	for i, ref := range refs {
		target, err := resolveSheetPath(rels, ref.relID, i+1)
		if err != nil {
			return nil, fmt.Errorf("xlsx: sheet %q: %w", ref.name, err)
		}
		if seenTargets[target] {
			return nil, fmt.Errorf("xlsx: duplicate sheet target %q", target)
		}
		seenTargets[target] = true

		sheetBytes, ok, err := budget.readEntry(entries, target)
		if err != nil {
			return nil, fmt.Errorf("xlsx: sheet %q: %w", ref.name, err)
		}
		if !ok {
			out = append(out, Sheet{Name: ref.name})
			continue
		}
		rows, sheetCells, err := parseSheetRows(sheetBytes, shared, maxWorkbookCells-totalCells)
		if err != nil {
			return nil, fmt.Errorf("xlsx: sheet %q: %w", ref.name, err)
		}
		totalCells += sheetCells
		out = append(out, Sheet{Name: ref.name, Rows: rows})
	}
	return out, nil
}

type sheetRef struct {
	name  string
	relID string
}

func parseWorkbookSheets(data []byte) ([]sheetRef, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	var sheets []sheetRef
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if se, ok := tok.(xml.StartElement); ok && se.Name.Local == "sheet" {
			sheets = append(sheets, sheetRef{
				name:  xmlAttr(se.Attr, "name"),
				relID: xmlAttr(se.Attr, "id"),
			})
		}
	}
	return sheets, nil
}

func parseWorkbookRels(data []byte) (map[string]string, error) {
	type rel struct {
		ID         string `xml:"Id,attr"`
		Target     string `xml:"Target,attr"`
		TargetMode string `xml:"TargetMode,attr"`
	}
	var doc struct {
		Rels []rel `xml:"Relationship"`
	}
	if err := xml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	out := make(map[string]string, len(doc.Rels))
	for _, r := range doc.Rels {
		if strings.EqualFold(r.TargetMode, "External") {
			continue
		}
		if r.ID != "" && r.Target != "" {
			out[r.ID] = r.Target
		}
	}
	return out, nil
}

func resolveSheetPath(rels map[string]string, relID string, fallbackIdx int) (string, error) {
	if rawTarget := rels[relID]; rawTarget != "" {
		target := strings.ReplaceAll(rawTarget, "\\", "/")
		target = strings.TrimPrefix(target, "/")
		if !strings.HasPrefix(target, "xl/") {
			target = "xl/" + target
		}
		cleaned := path.Clean(target)
		if !strings.HasPrefix(cleaned, "xl/") {
			return "", fmt.Errorf("invalid sheet target %q", rawTarget)
		}
		return cleaned, nil
	}
	return fmt.Sprintf("xl/worksheets/sheet%d.xml", fallbackIdx), nil
}

func parseSharedStrings(data []byte) ([]string, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	var out []string
	inSI := false
	inT := false
	inRPh := false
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
			case "rPh":
				if inSI {
					inRPh = true
				}
			case "t":
				if inSI && !inRPh {
					inT = true
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inT = false
			case "rPh":
				inRPh = false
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

func parseSheetRows(data []byte, shared []string, cellsRemaining int64) ([][]string, int64, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	rowMaps := map[int]map[int]string{}
	numRows := 0
	maxCols := 0
	nextRow := 0

	var curRow map[int]string
	curRowIdx := 0
	inRow := false
	nextCol := 0

	inCell := false
	cellCol := 0
	cellType := ""
	inV := false
	inIS := false
	inRPh := false
	inIST := false
	var valBuf strings.Builder

	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, 0, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "row":
				inRow = true
				curRow = map[int]string{}
				nextCol = 0
				curRowIdx = nextRow
				if rStr := xmlAttr(t.Attr, "r"); rStr != "" {
					rNum, err := strconv.Atoi(rStr)
					if err != nil || rNum < 1 {
						return nil, 0, fmt.Errorf("invalid row index %q", rStr)
					}
					curRowIdx = rNum - 1
				}
				if curRowIdx >= maxSheetRows {
					return nil, 0, fmt.Errorf("row index %d exceeds limit %d", curRowIdx+1, maxSheetRows)
				}
				if curRowIdx+1 > nextRow {
					nextRow = curRowIdx + 1
				}
			case "c":
				if inRow {
					inCell = true
					cellType = xmlAttr(t.Attr, "t")
					if idx, ok := parseColIndex(xmlAttr(t.Attr, "r")); ok {
						cellCol = idx
					} else {
						cellCol = nextCol
					}
					if cellCol >= maxSheetCols {
						return nil, 0, fmt.Errorf("column index %d exceeds limit %d", cellCol, maxSheetCols)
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
			case "rPh":
				if inIS {
					inRPh = true
				}
			case "t":
				if inIS && !inRPh {
					inIST = true
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inIST = false
			case "rPh":
				inRPh = false
			case "is":
				inIS = false
			case "v":
				inV = false
			case "c":
				if inCell {
					val := resolveRawCell(cellType, valBuf.String(), shared)
					curRow[cellCol] = val
					if cellCol+1 > maxCols {
						maxCols = cellCol + 1
					}
					inCell = false
				}
			case "row":
				if inRow {
					rowMaps[curRowIdx] = curRow
					if curRowIdx+1 > numRows {
						numRows = curRowIdx + 1
					}
				}
				inRow = false
			}
		case xml.CharData:
			if inV || inIST {
				valBuf.Write(t)
			}
		}
	}

	if numRows == 0 {
		return nil, 0, nil
	}
	cells := int64(numRows) * int64(maxCols)
	if cells > cellsRemaining {
		return nil, 0, fmt.Errorf("workbook exceeds %d materialized cell limit (%d rows x %d cols)", maxWorkbookCells, numRows, maxCols)
	}
	rows := make([][]string, numRows)
	for i := range numRows {
		row := make([]string, maxCols)
		for col, v := range rowMaps[i] {
			row[col] = v
		}
		rows[i] = row
	}
	return rows, cells, nil
}

func resolveRawCell(cellType, raw string, shared []string) string {
	switch cellType {
	case "s":
		idx, err := strconv.Atoi(strings.TrimSpace(raw))
		if err != nil || idx < 0 || idx >= len(shared) {
			return ""
		}
		return shared[idx]
	case "b":
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return ""
		}
		if trimmed == "1" {
			return "TRUE"
		}
		return "FALSE"
	default:
		return raw
	}
}

func parseColIndex(ref string) (int, bool) {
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
		if col > maxSheetCols {
			return maxSheetCols, true
		}
	}
	if !found {
		return 0, false
	}
	return col - 1, true
}

func xmlAttr(attrs []xml.Attr, local string) string {
	for _, a := range attrs {
		if a.Name.Local == local {
			return a.Value
		}
	}
	return ""
}
