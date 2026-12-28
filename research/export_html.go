package research

import (
	"fmt"
	"html"
	"regexp"
	"strings"
	"time"

	"github.com/motherlodelab/magpie/store"
)

// Lightweight stdlib GFM-subset block/inline parser shared by HTML (PDF) and
// DOCX report exports.

type gfmBlockKind int

const (
	blockHeading gfmBlockKind = iota
	blockParagraph
	blockUL
	blockOL
	blockTable
	blockFootnotes
)

type gfmBlock struct {
	kind    gfmBlockKind
	level   int // heading 1..6
	text    string
	items   []string    // UL/OL items
	headers []string    // table headers
	rows    [][]string  // table body rows
	notes   [][2]string // footnote [num, text]
}

var (
	tableSepRe = regexp.MustCompile(`^\s*\|?(?:\s*:?-{3,}:?\s*\|)+\s*:?-{3,}:?\s*\|?\s*$`)
	olItemRe   = regexp.MustCompile(`^\s*\d+\.\s+(.*)$`)
	fnLineRe   = regexp.MustCompile(`^\[\^(\d+)\]:\s*(.*)$`)
)

func parseGFMBlocks(md string) []gfmBlock {
	lines := strings.Split(strings.ReplaceAll(md, "\r\n", "\n"), "\n")
	var out []gfmBlock
	for i := 0; i < len(lines); {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			i++
			continue
		}
		if level, text, ok := parseHeading(trimmed); ok {
			out = append(out, gfmBlock{kind: blockHeading, level: level, text: text})
			i++
			continue
		}
		if strings.Contains(line, "|") && i+1 < len(lines) && tableSepRe.MatchString(lines[i+1]) {
			headers := splitTableRow(line)
			i += 2
			var rows [][]string
			for i < len(lines) && strings.Contains(lines[i], "|") && strings.TrimSpace(lines[i]) != "" {
				rows = append(rows, splitTableRow(lines[i]))
				i++
			}
			out = append(out, gfmBlock{kind: blockTable, headers: headers, rows: rows})
			continue
		}
		if m := fnLineRe.FindStringSubmatch(trimmed); m != nil {
			var notes [][2]string
			for i < len(lines) {
				if fm := fnLineRe.FindStringSubmatch(strings.TrimSpace(lines[i])); fm != nil {
					notes = append(notes, [2]string{fm[1], fm[2]})
					i++
				} else {
					break
				}
			}
			out = append(out, gfmBlock{kind: blockFootnotes, notes: notes})
			continue
		}
		if strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ") {
			var items []string
			for i < len(lines) {
				t := strings.TrimSpace(lines[i])
				if strings.HasPrefix(t, "- ") || strings.HasPrefix(t, "* ") {
					items = append(items, strings.TrimSpace(t[2:]))
					i++
				} else {
					break
				}
			}
			out = append(out, gfmBlock{kind: blockUL, items: items})
			continue
		}
		if olItemRe.MatchString(trimmed) {
			var items []string
			for i < len(lines) {
				if om := olItemRe.FindStringSubmatch(strings.TrimSpace(lines[i])); om != nil {
					items = append(items, strings.TrimSpace(om[1]))
					i++
				} else {
					break
				}
			}
			out = append(out, gfmBlock{kind: blockOL, items: items})
			continue
		}
		var para []string
		for i < len(lines) {
			t := strings.TrimSpace(lines[i])
			if t == "" {
				break
			}
			if _, _, ok := parseHeading(t); ok {
				break
			}
			if strings.HasPrefix(t, "- ") || strings.HasPrefix(t, "* ") || olItemRe.MatchString(t) || fnLineRe.MatchString(t) {
				break
			}
			if strings.Contains(lines[i], "|") && i+1 < len(lines) && tableSepRe.MatchString(lines[i+1]) {
				break
			}
			para = append(para, t)
			i++
		}
		out = append(out, gfmBlock{kind: blockParagraph, text: strings.Join(para, " ")})
	}
	return out
}

func parseHeading(line string) (level int, text string, ok bool) {
	for level < len(line) && line[level] == '#' && level < 6 {
		level++
	}
	if level == 0 || level >= len(line) || line[level] != ' ' {
		return 0, "", false
	}
	return level, strings.TrimSpace(strings.TrimRight(line[level+1:], "# ")), true
}

func splitTableRow(line string) []string {
	s := strings.TrimSpace(line)
	s = strings.TrimPrefix(s, "|")
	s = strings.TrimSuffix(s, "|")
	var cells []string
	var cur strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) && s[i+1] == '|' {
			cur.WriteByte('|')
			i++
			continue
		}
		if s[i] == '|' {
			cells = append(cells, strings.TrimSpace(cur.String()))
			cur.Reset()
			continue
		}
		cur.WriteByte(s[i])
	}
	cells = append(cells, strings.TrimSpace(cur.String()))
	return cells
}

type spanKind int

const (
	spanText spanKind = iota
	spanBold
	spanItalic
	spanCode
	spanFootRef
	spanLink
)

type inlineSpan struct {
	kind spanKind
	text string
	href string
}

// parseInline splits inline markdown (bold, italic, code, footnote ref [^n],
// and [label](url) links) into flat spans for HTML and DOCX rendering.
func parseInline(s string) []inlineSpan {
	var out []inlineSpan
	var buf strings.Builder
	flush := func() {
		if buf.Len() > 0 {
			out = append(out, inlineSpan{kind: spanText, text: buf.String()})
			buf.Reset()
		}
	}
	for i := 0; i < len(s); {
		switch {
		case strings.HasPrefix(s[i:], "[^"):
			if end := strings.IndexByte(s[i+2:], ']'); end > 0 {
				num := s[i+2 : i+2+end]
				if isDigits(num) {
					flush()
					out = append(out, inlineSpan{kind: spanFootRef, text: num})
					i += 2 + end + 1
					continue
				}
			}
		case strings.HasPrefix(s[i:], "**"):
			if end := strings.Index(s[i+2:], "**"); end > 0 {
				flush()
				out = append(out, inlineSpan{kind: spanBold, text: s[i+2 : i+2+end]})
				i += 2 + end + 2
				continue
			}
		case s[i] == '`':
			if end := strings.IndexByte(s[i+1:], '`'); end > 0 {
				flush()
				out = append(out, inlineSpan{kind: spanCode, text: s[i+1 : i+1+end]})
				i += 1 + end + 1
				continue
			}
		case s[i] == '[':
			if mid := strings.Index(s[i+1:], "]("); mid > 0 {
				rest := s[i+1+mid+2:]
				if end := strings.IndexByte(rest, ')'); end > 0 {
					label := s[i+1 : i+1+mid]
					href := rest[:end]
					flush()
					out = append(out, inlineSpan{kind: spanLink, text: label, href: href})
					i += 1 + mid + 2 + end + 1
					continue
				}
			}
		case s[i] == '*' && !strings.HasPrefix(s[i:], "**"):
			if end := strings.IndexByte(s[i+1:], '*'); end > 0 {
				flush()
				out = append(out, inlineSpan{kind: spanItalic, text: s[i+1 : i+1+end]})
				i += 1 + end + 1
				continue
			}
		}
		buf.WriteByte(s[i])
		i++
	}
	flush()
	return out
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

const reportPrintCSS = `
@page { margin: 0.6in; }
body { font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif; color: #1a1a1a; line-height: 1.55; font-size: 11pt; max-width: 720px; margin: 0 auto; }
h1 { font-size: 20pt; margin: 0 0 6pt; line-height: 1.25; }
h2 { font-size: 14pt; margin: 18pt 0 6pt; border-bottom: 1px solid #ddd; padding-bottom: 3pt; page-break-after: avoid; }
h3 { font-size: 12pt; margin: 14pt 0 4pt; page-break-after: avoid; }
p { margin: 0 0 9pt; }
.meta { color: #555; font-style: italic; font-size: 9.5pt; margin-bottom: 16pt; }
ul, ol { margin: 0 0 10pt; padding-left: 20pt; }
li { margin: 3pt 0; }
table { width: 100%; border-collapse: collapse; margin: 12pt 0; font-size: 9.5pt; page-break-inside: avoid; }
th, td { border: 1px solid #ccc; padding: 5pt 7pt; text-align: left; vertical-align: top; }
th { background: #f4f4f6; font-weight: 600; }
code { font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: 9.5pt; background: #f4f4f6; padding: 1pt 3pt; border-radius: 2pt; }
sup { font-size: 7.5pt; color: #333; }
ol.footnotes { font-size: 9pt; color: #444; padding-left: 18pt; }
ol.footnotes li { margin: 4pt 0; word-break: break-word; }
`

// renderReportHTML produces a self-contained HTML document suitable for
// fetch.PrintPDF from a stored research run.
func renderReportHTML(rr store.ResearchRun) string {
	var b strings.Builder
	b.WriteString("<!doctype html><html><head><meta charset=\"utf-8\"><title>")
	b.WriteString(html.EscapeString(rr.Question))
	b.WriteString("</title><style>")
	b.WriteString(reportPrintCSS)
	b.WriteString("</style></head><body>\n")
	fmt.Fprintf(&b, "<h1>%s</h1>\n", html.EscapeString(rr.Question))
	fmt.Fprintf(&b, "<p class=\"meta\">magpie research · %s · %s</p>\n",
		html.EscapeString(rr.RunID), html.EscapeString(rr.FinishedAt.Format(time.DateOnly)))

	for _, blk := range parseGFMBlocks(rr.Report) {
		switch blk.kind {
		case blockHeading:
			fmt.Fprintf(&b, "<h%d>%s</h%d>\n", blk.level, renderInlineHTML(blk.text), blk.level)
		case blockParagraph:
			fmt.Fprintf(&b, "<p>%s</p>\n", renderInlineHTML(blk.text))
		case blockUL:
			b.WriteString("<ul>\n")
			for _, it := range blk.items {
				fmt.Fprintf(&b, "<li>%s</li>\n", renderInlineHTML(it))
			}
			b.WriteString("</ul>\n")
		case blockOL:
			b.WriteString("<ol>\n")
			for _, it := range blk.items {
				fmt.Fprintf(&b, "<li>%s</li>\n", renderInlineHTML(it))
			}
			b.WriteString("</ol>\n")
		case blockTable:
			b.WriteString("<table><thead><tr>")
			for _, h := range blk.headers {
				fmt.Fprintf(&b, "<th>%s</th>", renderInlineHTML(h))
			}
			b.WriteString("</tr></thead><tbody>\n")
			for _, row := range blk.rows {
				b.WriteString("<tr>")
				for c := range blk.headers {
					cell := ""
					if c < len(row) {
						cell = row[c]
					}
					fmt.Fprintf(&b, "<td>%s</td>", renderInlineHTML(cell))
				}
				b.WriteString("</tr>\n")
			}
			b.WriteString("</tbody></table>\n")
		case blockFootnotes:
			b.WriteString("<ol class=\"footnotes\">\n")
			for _, fn := range blk.notes {
				fmt.Fprintf(&b, "<li value=\"%s\">%s</li>\n", html.EscapeString(fn[0]), renderInlineHTML(fn[1]))
			}
			b.WriteString("</ol>\n")
		}
	}
	b.WriteString("</body></html>\n")
	return b.String()
}

func renderInlineHTML(s string) string {
	var b strings.Builder
	for _, sp := range parseInline(s) {
		switch sp.kind {
		case spanText:
			b.WriteString(html.EscapeString(sp.text))
		case spanBold:
			b.WriteString("<strong>")
			b.WriteString(html.EscapeString(sp.text))
			b.WriteString("</strong>")
		case spanItalic:
			b.WriteString("<em>")
			b.WriteString(html.EscapeString(sp.text))
			b.WriteString("</em>")
		case spanCode:
			b.WriteString("<code>")
			b.WriteString(html.EscapeString(sp.text))
			b.WriteString("</code>")
		case spanFootRef:
			fmt.Fprintf(&b, "<sup>[%s]</sup>", html.EscapeString(sp.text))
		case spanLink:
			if strings.HasPrefix(sp.href, "http://") || strings.HasPrefix(sp.href, "https://") {
				fmt.Fprintf(&b, "<a href=\"%s\">%s</a>", html.EscapeString(sp.href), html.EscapeString(sp.text))
			} else {
				b.WriteString(html.EscapeString(sp.text))
			}
		}
	}
	return b.String()
}
