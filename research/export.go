package research

import (
	"bytes"
	"context"
	"encoding/csv"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/store"
)

// ExportFormats is the closed list of supported report export formats.
var ExportFormats = []string{"md", "csv", "bib", "ris", "docx", "pdf"}

// ValidExportFormat reports whether format is one of ExportFormats.
func ValidExportFormat(format string) bool {
	return slices.Contains(ExportFormats, format)
}

// ExportReport renders a finished research run into format (md, csv, bib, ris,
// docx, or pdf) and returns the encoded bytes and MIME content type.
// md, csv, and bib are byte-identical to the historical desktop exports.
func ExportReport(ctx context.Context, rr store.ResearchRun, facts []Fact, format string) (data []byte, contentType string, err error) {
	if !ValidExportFormat(format) {
		return nil, "", fmt.Errorf("research: export format %q: want one of %s", format, strings.Join(ExportFormats, ", "))
	}
	if rr.Status != "" && rr.Status != "done" {
		return nil, "", fmt.Errorf("research: export: run %s has status %q, want done", rr.RunID, rr.Status)
	}
	switch format {
	case "md":
		return exportMD(rr), "text/markdown; charset=utf-8", nil
	case "csv":
		b, err := exportCSV(citedIDs(rr.Report, facts), facts)
		if err != nil {
			return nil, "", fmt.Errorf("research: export csv: %w", err)
		}
		return b, "text/csv; charset=utf-8", nil
	case "bib":
		return exportBib(rr.RunID, citedIDs(rr.Report, facts), facts), "application/x-bibtex; charset=utf-8", nil
	case "ris":
		return exportRIS(citedIDs(rr.Report, facts), facts), "application/x-research-info-systems; charset=utf-8", nil
	case "docx":
		b, err := exportDOCX(rr)
		if err != nil {
			return nil, "", fmt.Errorf("research: export docx: %w", err)
		}
		return b, "application/vnd.openxmlformats-officedocument.wordprocessingml.document", nil
	case "pdf":
		b, err := fetch.PrintPDF(ctx, renderReportHTML(rr), fetch.PDFOptions{})
		if err != nil {
			return nil, "", fmt.Errorf("research: export pdf: %w", err)
		}
		return b, "application/pdf", nil
	default:
		return nil, "", fmt.Errorf("research: export format %q: want one of %s", format, strings.Join(ExportFormats, ", "))
	}
}

func exportMD(rr store.ResearchRun) []byte {
	return []byte(fmt.Sprintf("# %s\n\n_magpie research · %s · %s_\n\n%s",
		rr.Question, rr.RunID, rr.FinishedAt.Format(time.DateOnly), rr.Report))
}

var footnoteDefRe = regexp.MustCompile(`(?m)^\[\^(\d+)\]: (.*)$`)

// citedIDs maps a resolved report's footnotes to fact IDs in footnote order
// by reproducing each usable fact's footnote line through Resolve.
func citedIDs(md string, facts []Fact) []string {
	byLine := make(map[string][]string, len(facts))
	for _, f := range facts {
		if f.Status != "verified" && f.Status != "softened" && f.Status != "contested" {
			continue
		}
		out, _, _ := Resolve("["+f.FactID+"]", []Fact{f})
		if _, def, ok := strings.Cut(out, "\n[^1]: "); ok {
			k := strings.TrimSpace(def)
			byLine[k] = append(byLine[k], f.FactID)
		}
	}
	cited := []string{}
	for _, m := range footnoteDefRe.FindAllStringSubmatch(md, -1) {
		k, id := strings.TrimSpace(m[2]), ""
		if q := byLine[k]; len(q) > 0 {
			id, byLine[k] = q[0], q[1:]
		}
		cited = append(cited, id)
	}
	return cited
}

func exportCSV(cited []string, facts []Fact) ([]byte, error) {
	byID := make(map[string]Fact, len(facts))
	for _, f := range facts {
		byID[f.FactID] = f
	}
	var b bytes.Buffer
	w := csv.NewWriter(&b)
	_ = w.Write(csvRow([]string{"footnote", "url", "quote", "checked_at", "content_hash"})) //nolint:errcheck // Flush reports it
	for n, id := range cited {
		f, ok := byID[id]
		if !ok {
			continue
		}
		_ = w.Write(csvRow([]string{fmt.Sprint(n + 1), f.URL, f.Quote, f.CheckedAt.UTC().Format(time.RFC3339Nano), f.ContentHash})) //nolint:errcheck // Flush reports it
	}
	w.Flush()
	return b.Bytes(), w.Error()
}

// csvCell defuses spreadsheet formulas (leading = + - @ TAB CR) unless the
// value parses as a plain number, matching desktop export parity (R8).
func csvCell(s string) string {
	if s == "" || !strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return s
	}
	if _, err := strconv.ParseFloat(s, 64); err == nil {
		return s
	}
	return "'" + s
}

func csvRow(cells []string) []string {
	out := make([]string, len(cells))
	for i, c := range cells {
		out[i] = csvCell(c)
	}
	return out
}

func exportBib(runID string, cited []string, facts []Fact) []byte {
	byID := make(map[string]Fact, len(facts))
	for _, f := range facts {
		byID[f.FactID] = f
	}
	key := runID[:min(len(runID), 8)]
	seen := map[string]bool{}
	var entries []string
	for _, id := range cited {
		f, ok := byID[id]
		pin := f.URL + "\x00" + f.CheckedAt.UTC().Format(time.RFC3339Nano)
		if !ok || seen[pin] {
			continue
		}
		seen[pin] = true
		host := f.URL
		if u, err := url.Parse(f.URL); err == nil && u.Hostname() != "" {
			host = u.Hostname()
		}
		day := f.CheckedAt.UTC().Format(time.DateOnly)
		entries = append(entries, fmt.Sprintf("@misc{magpie-%s-%d,\n  title = {%s},\n  url = {%s},\n  howpublished = {\\url{%s}},\n  urldate = {%s},\n  note = {Accessed %s; magpie snapshot %s}\n}\n",
			key, len(entries)+1, bibEscape(host), bibURL(f.URL), bibURL(f.URL), day, day, bibEscape(f.ContentHash)))
	}
	return []byte(strings.Join(entries, "\n"))
}

// bibEscape makes text safe in a BibTeX field: the ten LaTeX specials.
var bibEscape = strings.NewReplacer(
	`\`, `\textbackslash{}`, `{`, `\{`, `}`, `\}`, `%`, `\%`, `&`, `\&`, `$`, `\$`,
	`#`, `\#`, `_`, `\_`, `~`, `\textasciitilde{}`, `^`, `\textasciicircum{}`,
).Replace

// bibURL escapes what breaks a URL inside \url{} and a BibTeX field.
var bibURL = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `#`, `\#`, `{`, `\{`, `}`, `\}`).Replace

// exportRIS emits one TY - ELEC ... ER -  block per distinct cited URL in
// first-citation order, with non-empty TI, UR, PY, and DA tags.
func exportRIS(cited []string, facts []Fact) []byte {
	byID := make(map[string]Fact, len(facts))
	for _, f := range facts {
		byID[f.FactID] = f
	}
	seen := map[string]bool{}
	var blocks []string
	for _, id := range cited {
		f, ok := byID[id]
		if !ok || f.URL == "" || seen[f.URL] {
			continue
		}
		seen[f.URL] = true
		title := oneLine(f.URL)
		if u, err := url.Parse(f.URL); err == nil && u.Hostname() != "" {
			title = u.Hostname()
		}
		at := f.CheckedAt.UTC()
		py := at.Format("2006")
		da := at.Format("2006/01/02/")
		if pub, err := time.Parse(time.DateOnly, strings.TrimSpace(f.Published)); err == nil {
			py = pub.Format("2006")
			da = pub.Format("2006/01/02/")
		}
		var b strings.Builder
		b.WriteString("TY  - ELEC\n")
		fmt.Fprintf(&b, "TI  - %s\n", title)
		fmt.Fprintf(&b, "UR  - %s\n", oneLine(f.URL))
		fmt.Fprintf(&b, "PY  - %s\n", py)
		fmt.Fprintf(&b, "DA  - %s\n", da)
		note := "Accessed " + at.Format(time.DateOnly)
		if f.ContentHash != "" {
			note += "; magpie snapshot " + oneLine(f.ContentHash)
		}
		fmt.Fprintf(&b, "N1  - %s\n", note)
		b.WriteString("ER  - \n")
		blocks = append(blocks, b.String())
	}
	return []byte(strings.Join(blocks, "\n"))
}
