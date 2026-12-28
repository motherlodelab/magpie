package clean

import (
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"golang.org/x/net/html"
)

// Table is a structured table extracted from HTML or rich documents with
// resolved grid positions (colspan/rowspan mirrored, uniform row width).
type Table struct {
	Caption string     `json:"caption"`
	Headers []string   `json:"headers"`
	Rows    [][]string `json:"rows"`
}

const maxTableSpan = 1000

// ExtractTables extracts all non-empty tables from doc in document order.
// Spanned cells are mirrored into covered grid positions and all rows are
// padded to uniform width. Nested tables are emitted after their parent and
// do not contribute rows to the parent.
func ExtractTables(doc *goquery.Document) []Table {
	if doc == nil {
		return nil
	}
	var out []Table
	doc.Find("table").Each(func(_ int, tbl *goquery.Selection) {
		if t, ok := extractTable(tbl); ok {
			out = append(out, t)
		}
	})
	return out
}

type rawTableRow struct {
	tr      *goquery.Selection
	inThead bool
}

func extractTable(tbl *goquery.Selection) (Table, bool) {
	rows := ownTableRows(tbl)
	if len(rows) == 0 {
		return Table{}, false
	}

	type gridCell struct {
		text     string
		occupied bool
	}

	numRows := len(rows)
	grid := make([][]gridCell, numRows)
	rowAllTH := make([]bool, numRows)
	rowHasCells := make([]bool, numRows)

	for r, rr := range rows {
		cells := rr.tr.ChildrenFiltered("th, td")
		if cells.Length() == 0 {
			continue
		}
		rowHasCells[r] = true
		allTH := true
		col := 0
		cells.Each(func(_ int, cell *goquery.Selection) {
			if !cell.Is("th") {
				allTH = false
			}
			for col < len(grid[r]) && grid[r][col].occupied {
				col++
			}
			colspan := parseSpan(cell.AttrOr("colspan", ""), maxTableSpan)
			rowspan := parseSpan(cell.AttrOr("rowspan", ""), numRows-r)
			text := cellTextNoNestedTables(cell)
			for dr := 0; dr < rowspan && r+dr < numRows; dr++ {
				need := col + colspan
				if len(grid[r+dr]) < need {
					grown := make([]gridCell, need)
					copy(grown, grid[r+dr])
					grid[r+dr] = grown
				}
				for dc := 0; dc < colspan; dc++ {
					if !grid[r+dr][col+dc].occupied {
						grid[r+dr][col+dc] = gridCell{text: text, occupied: true}
					}
				}
			}
			col += colspan
		})
		rowAllTH[r] = allTH
	}

	maxCols := 0
	for _, row := range grid {
		if len(row) > maxCols {
			maxCols = len(row)
		}
	}
	if maxCols == 0 {
		return Table{}, false
	}

	// Build uniform-width string rows and pick the header row: first row
	// inside <thead> or all <th>, else the first row.
	headerIdx := -1
	for i, rr := range rows {
		if !rowHasCells[i] {
			continue
		}
		if rr.inThead || rowAllTH[i] {
			headerIdx = i
			break
		}
	}
	if headerIdx < 0 {
		headerIdx = 0
	}

	strRow := func(r int) []string {
		out := make([]string, maxCols)
		for c := 0; c < len(grid[r]); c++ {
			out[c] = grid[r][c].text
		}
		return out
	}

	headers := strRow(headerIdx)
	dataRows := make([][]string, 0, max(0, numRows-1))
	for i := range numRows {
		if i == headerIdx {
			continue
		}
		if !rowHasCells[i] && len(grid[i]) == 0 {
			continue
		}
		dataRows = append(dataRows, strRow(i))
	}

	return Table{
		Caption: tableCaption(tbl),
		Headers: headers,
		Rows:    dataRows,
	}, true
}

// ownTableRows collects direct table rows (<thead>, <tbody>/direct <tr>,
// <tfoot>) without descending into nested <table> elements.
func ownTableRows(tbl *goquery.Selection) []rawTableRow {
	var head, body, foot []rawTableRow
	tbl.Children().Each(func(_ int, child *goquery.Selection) {
		switch {
		case child.Is("thead"):
			child.ChildrenFiltered("tr").Each(func(_ int, tr *goquery.Selection) {
				head = append(head, rawTableRow{tr: tr, inThead: true})
			})
		case child.Is("tbody"):
			child.ChildrenFiltered("tr").Each(func(_ int, tr *goquery.Selection) {
				body = append(body, rawTableRow{tr: tr})
			})
		case child.Is("tfoot"):
			child.ChildrenFiltered("tr").Each(func(_ int, tr *goquery.Selection) {
				foot = append(foot, rawTableRow{tr: tr})
			})
		case child.Is("tr"):
			body = append(body, rawTableRow{tr: child})
		}
	})
	out := make([]rawTableRow, 0, len(head)+len(body)+len(foot))
	out = append(out, head...)
	out = append(out, body...)
	out = append(out, foot...)
	return out
}

// tableCaption extracts caption priority: <caption> → aria-label → preceding
// <figcaption> → "".
func tableCaption(tbl *goquery.Selection) string {
	if cap := tbl.ChildrenFiltered("caption").First(); cap.Length() > 0 {
		if t := normalizeSpace(cap.Text()); t != "" {
			return t
		}
	}
	if al := normalizeSpace(tbl.AttrOr("aria-label", "")); al != "" {
		return al
	}
	if prev := tbl.Prev(); prev.Is("figcaption") {
		if t := normalizeSpace(prev.Text()); t != "" {
			return t
		}
	}
	if tbl.Parent().Is("figure") {
		if fc := tbl.PrevAllFiltered("figcaption").First(); fc.Length() > 0 {
			if t := normalizeSpace(fc.Text()); t != "" {
				return t
			}
		}
	}
	return ""
}

// cellTextNoNestedTables extracts normalized text from a cell while skipping
// any descendant <table> subtrees so nested tables are not duplicated.
func cellTextNoNestedTables(cell *goquery.Selection) string {
	if cell.Length() == 0 {
		return ""
	}
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && strings.EqualFold(n.Data, "table") {
			return
		}
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	for c := cell.Get(0).FirstChild; c != nil; c = c.NextSibling {
		walk(c)
	}
	return normalizeSpace(b.String())
}

func parseSpan(raw string, capVal int) int {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n < 1 {
		return 1
	}
	if capVal > 0 && n > capVal {
		return capVal
	}
	return n
}

func normalizeSpace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
