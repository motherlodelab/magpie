package clean

import (
	"archive/zip"
	"bytes"
	"encoding/csv"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path"
	"strings"
)

const (
	maxZipArchiveBytes = 50 << 20
	maxXLSXSheets      = 100
)

// zipBudget enforces a cumulative decompression cap across every entry read
// from a single OOXML archive so multi-sheet / aliased-entry zip bombs fail
// loudly instead of expanding unboundedly in memory.
type zipBudget struct {
	remaining int64
}

func newZipBudget() *zipBudget { return &zipBudget{remaining: maxZipArchiveBytes} }

var (
	zipMagic = []byte{'P', 'K', 0x03, 0x04}
	utf8BOM  = []byte{0xEF, 0xBB, 0xBF}
)

func isZIPBody(b []byte) bool { return bytes.HasPrefix(b, zipMagic) }

func isOOXMLContentType(ct string) bool {
	ct = mediaType(ct)
	return ct == "application/vnd.openxmlformats-officedocument.wordprocessingml.document" ||
		ct == "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
}

func isFeedDoc(body []byte, ct string) bool {
	mt := mediaType(ct)
	if mt == "application/rss+xml" || mt == "application/atom+xml" {
		return true
	}
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(body, utf8BOM))
	if bytes.HasPrefix(trimmed, []byte("<?xml")) ||
		bytes.HasPrefix(trimmed, []byte("<rss")) ||
		bytes.HasPrefix(trimmed, []byte("<feed")) {
		root := xmlRootElement(trimmed)
		return root == "rss" || root == "feed"
	}
	return false
}

func isXMLDoc(body []byte, ct, source string) bool {
	mt := mediaType(ct)
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(body, utf8BOM))
	if mt == "application/xml" || mt == "text/xml" {
		return !strings.EqualFold(xmlRootElement(trimmed), "html")
	}
	if bytes.HasPrefix(trimmed, []byte("<?xml")) {
		root := xmlRootElement(trimmed)
		return root != "" && !strings.EqualFold(root, "html")
	}
	if strings.EqualFold(urlExt(source), ".xml") {
		root := xmlRootElement(trimmed)
		return root != "" && !strings.EqualFold(root, "html")
	}
	return false
}

func isCSVDoc(ct, source string) bool {
	if mediaType(ct) == "text/csv" {
		return true
	}
	return strings.EqualFold(urlExt(source), ".csv")
}

func mediaType(ct string) string {
	ct, _, _ = strings.Cut(ct, ";")
	return strings.ToLower(strings.TrimSpace(ct))
}

func sourceURLOf(raw RawPage) string {
	if raw.FinalURL != "" {
		return raw.FinalURL
	}
	return raw.URL
}

func urlExt(rawURL string) string {
	if rawURL == "" {
		return ""
	}
	if u, err := url.Parse(rawURL); err == nil && u.Path != "" {
		return path.Ext(u.Path)
	}
	return path.Ext(rawURL)
}

func docTitle(rawURL, ext string) string {
	name := "document"
	if u, err := url.Parse(rawURL); err == nil && u.Path != "" && u.Path != "/" {
		if base := path.Base(u.Path); base != "" && base != "." && base != "/" {
			name = base
		}
	}
	if ext != "" && len(name) > len(ext) && strings.EqualFold(name[len(name)-len(ext):], ext) {
		return name[:len(name)-len(ext)]
	}
	return name
}

// cleanZIP dispatches OOXML archives (DOCX/XLSX) and rejects arbitrary zips.
func cleanZIP(raw RawPage) (CleanedPage, error) {
	zr, err := zip.NewReader(bytes.NewReader(raw.HTML), int64(len(raw.HTML)))
	if err != nil {
		return CleanedPage{}, fmt.Errorf("clean: malformed zip: %w", err)
	}
	entries := make(map[string]*zip.File, len(zr.File))
	for _, f := range zr.File {
		entries[f.Name] = f
	}
	budget := newZipBudget()
	if _, ok := entries["word/document.xml"]; ok {
		return cleanDOCX(entries, budget, raw)
	}
	if _, ok := entries["xl/workbook.xml"]; ok {
		return cleanXLSX(entries, budget, raw)
	}
	return CleanedPage{}, errors.New("clean: zip archives are not documents")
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

func parseRels(data []byte) map[string]string {
	type rel struct {
		ID     string `xml:"Id,attr"`
		Target string `xml:"Target,attr"`
	}
	var doc struct {
		Rels []rel `xml:"Relationship"`
	}
	if err := xml.Unmarshal(data, &doc); err != nil {
		return nil
	}
	out := make(map[string]string, len(doc.Rels))
	for _, r := range doc.Rels {
		if r.ID != "" && r.Target != "" {
			out[r.ID] = r.Target
		}
	}
	return out
}

func parseCoreTitle(entries map[string]*zip.File, budget *zipBudget) (string, error) {
	data, ok, err := budget.readEntry(entries, "docProps/core.xml")
	if err != nil {
		return "", err
	}
	if !ok {
		return "", nil
	}
	var doc struct {
		Title string `xml:"title"`
	}
	if err := xml.Unmarshal(data, &doc); err != nil {
		return "", nil
	}
	return strings.TrimSpace(doc.Title), nil
}

// --- CSV ---

func cleanCSV(raw RawPage) (CleanedPage, error) {
	r := csv.NewReader(bytes.NewReader(bytes.TrimPrefix(raw.HTML, utf8BOM)))
	r.FieldsPerRecord = -1
	records, err := r.ReadAll()
	if err != nil {
		return CleanedPage{}, fmt.Errorf("clean: csv: %w", err)
	}
	maxCols := 0
	for _, rec := range records {
		if len(rec) > maxCols {
			maxCols = len(rec)
		}
	}
	title := docTitle(sourceURLOf(raw), ".csv")
	if len(records) == 0 || maxCols == 0 {
		out := CleanedPage{Title: title, FinalURL: raw.FinalURL, DocKind: "csv"}
		out.Quality = ClassifyPDF(out, raw.StatusCode)
		return out, nil
	}
	norm := make([][]string, len(records))
	for i, rec := range records {
		row := make([]string, maxCols)
		for j, cell := range rec {
			row[j] = normalizeSpace(cell)
		}
		norm[i] = row
	}
	dataRows := make([][]string, 0, max(0, len(norm)-1))
	dataRows = append(dataRows, norm[1:]...)
	tbl := Table{Headers: norm[0], Rows: dataRows}
	out := CleanedPage{
		Markdown: capTokens(formatGFMTable(tbl), MaxTokens),
		Title:    title,
		FinalURL: raw.FinalURL,
		Tables:   []Table{tbl},
		DocKind:  "csv",
	}
	out.Quality = ClassifyPDF(out, raw.StatusCode)
	return out, nil
}

// --- Feed ---

func cleanFeed(raw RawPage) (CleanedPage, error) {
	feed, err := ParseFeed(raw.HTML)
	if err != nil {
		return CleanedPage{}, err
	}
	var b strings.Builder
	title := feed.Title
	if title != "" {
		b.WriteString("# " + title + "\n")
	} else {
		title = docTitle(sourceURLOf(raw), ".xml")
	}
	if feed.Description != "" {
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(feed.Description + "\n")
	}
	if len(feed.Items) > 0 {
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		for _, it := range feed.Items {
			b.WriteString("- ")
			switch {
			case it.Title != "" && it.Link != "":
				fmt.Fprintf(&b, "[%s](%s)", it.Title, it.Link)
			case it.Title != "":
				b.WriteString(it.Title)
			case it.Link != "":
				b.WriteString(it.Link)
			}
			if it.Published != "" {
				fmt.Fprintf(&b, " (%s)", it.Published)
			}
			if it.Author != "" {
				fmt.Fprintf(&b, " — %s", it.Author)
			}
			if it.Summary != "" {
				fmt.Fprintf(&b, ": %s", normalizeSpace(it.Summary))
			}
			b.WriteByte('\n')
		}
	}
	out := CleanedPage{
		Markdown: capTokens(strings.TrimSpace(b.String()), MaxTokens),
		Title:    title,
		FinalURL: raw.FinalURL,
		DocKind:  "feed",
	}
	out.Quality = ClassifyPDF(out, raw.StatusCode)
	return out, nil
}

// --- XML ---

func cleanXML(raw RawPage) (CleanedPage, error) {
	dec := xml.NewDecoder(bytes.NewReader(bytes.TrimPrefix(raw.HTML, utf8BOM)))
	var lines []string
	var title string
	inTitle := false
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return CleanedPage{}, fmt.Errorf("clean: xml: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if strings.EqualFold(t.Name.Local, "title") && title == "" {
				inTitle = true
			}
		case xml.EndElement:
			if strings.EqualFold(t.Name.Local, "title") {
				inTitle = false
			}
		case xml.CharData:
			if s := normalizeSpace(string(t)); s != "" {
				if inTitle && title == "" {
					title = s
				}
				lines = append(lines, s)
			}
		}
	}
	if title == "" {
		title = docTitle(sourceURLOf(raw), ".xml")
	}
	out := CleanedPage{
		Markdown: capTokens(strings.Join(lines, "\n"), MaxTokens),
		Title:    title,
		FinalURL: raw.FinalURL,
		DocKind:  "xml",
	}
	out.Quality = ClassifyPDF(out, raw.StatusCode)
	return out, nil
}

// --- helpers ---

func xmlAttr(attrs []xml.Attr, local string) string {
	for _, a := range attrs {
		if a.Name.Local == local {
			return a.Value
		}
	}
	return ""
}

func formatGFMTable(t Table) string {
	if len(t.Headers) == 0 {
		return ""
	}
	var b strings.Builder
	writeRow := func(cells []string) {
		b.WriteByte('|')
		for _, c := range cells {
			b.WriteByte(' ')
			b.WriteString(escapeGFMCell(c))
			b.WriteString(" |")
		}
		b.WriteByte('\n')
	}
	writeRow(t.Headers)
	b.WriteByte('|')
	for range t.Headers {
		b.WriteString(" --- |")
	}
	b.WriteByte('\n')
	for _, row := range t.Rows {
		writeRow(row)
	}
	return strings.TrimRight(b.String(), "\n")
}

func escapeGFMCell(s string) string {
	return strings.ReplaceAll(normalizeSpace(s), "|", `\|`)
}
