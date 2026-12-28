package clean

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/PuerkitoBio/goquery"
)

// RawPage is the fetch output handed to Clean.
type RawPage struct {
	HTML          []byte
	URL           string
	FinalURL      string
	StructuredRaw json.RawMessage // pre-harvested sidecar (optional)
	Scope         Scope           // A2 scoping pre-pass; empty = identity
	StatusCode    int             // fetch status; 0/200 = same; non-2xx feeds Classify
	ContentType   string          // fetch Content-Type header; PDFs branch on it too
}

// CleanedPage is the cleaning output.
type CleanedPage struct {
	Markdown       string          `json:"markdown"`
	StructuredData json.RawMessage `json:"structured_data,omitempty"`
	Title          string          `json:"title"`
	FinalURL       string          `json:"final_url"`
	Metadata       Metadata        `json:"metadata,omitempty"`
	Quality        Issue           `json:"quality,omitempty"`
	// HTML is the cleaned (scope-applied) document for page-format html;
	// empty for PDFs (there is no HTML). Additive + omitempty so markdown
	// goldens and JSON envelopes never drift.
	HTML string `json:"html,omitempty"`
	// HiddenStripped is the count of hidden prompt-injection carriers
	// (styled-hidden elements, [hidden] elements, HTML comments) stripped
	// from the HTML; 0 for clean pages and PDFs.
	HiddenStripped int `json:"hidden_stripped,omitempty"`
	// Tables holds structured tables extracted from HTML/DOCX/XLSX/CSV.
	// Additive + omitempty so table-free JSON goldens stay byte-identical.
	Tables []Table `json:"tables,omitempty"`
	// DocKind records the detected document kind (html|pdf|docx|xlsx|csv|xml|feed).
	DocKind string `json:"doc_kind,omitempty"`
}

// Cleaner cleans one page.
type Cleaner interface {
	Clean(ctx context.Context, raw RawPage) (CleanedPage, error)
}

// MaxTokens caps markdown fed to the LLM (sidecar always sent in full).
const MaxTokens = 8000

// Clean harvests the sidecar first, then trafilatura, then markdown.
// Quality never fails here: Classify attaches Quality and enforcement
// happens in scrape.Run / crawl.
func Clean(ctx context.Context, raw RawPage) (CleanedPage, error) {
	// Non-HTML documents never reach trafilatura/goquery: binary/XML/CSV
	// bodies would score as empty shells. Magic prefix OR Content-Type
	// (plus local extension for CSV/XML), decided BEFORE scoping.
	if isPDF := isPDFBody(raw.HTML) || IsPDFContentType(raw.ContentType); isPDF {
		return cleanPDF(raw)
	}
	if isZIPBody(raw.HTML) || isOOXMLContentType(raw.ContentType) {
		return cleanZIP(raw)
	}
	if isFeedDoc(raw.HTML, raw.ContentType) {
		return cleanFeed(raw)
	}
	if isXMLDoc(raw.HTML, raw.ContentType, sourceURLOf(raw)) {
		return cleanXML(raw)
	}
	if isCSVDoc(raw.ContentType, sourceURLOf(raw)) {
		return cleanCSV(raw)
	}
	htmlStr := string(raw.HTML)
	if len(raw.Scope.Include)+len(raw.Scope.Exclude) > 0 {
		htmlStr = ApplyScope(htmlStr, raw.Scope, func(string) {})
	}
	// Prompt-injection strip at the choke point: hidden text must not
	// reach any consumer (markdown, CleanedPage.HTML, Classify). Runs
	// after scoping (a scope-included subtree can still carry hidden
	// vectors), before conversion. Untouched when nothing is hidden —
	// clean pages stay byte-identical. Escape hatch: --page-format raw
	// bypasses Clean entirely. Never fails the page.
	htmlStr, hiddenStripped := StripHiddenHTMLCount(htmlStr)
	sidecar := HarvestSidecar(raw.HTML)
	title := extractTitle(raw.HTML)
	md, fellBack, err := trafilaturaToMarkdown(ctx, htmlStr, raw.FinalURL)
	if err != nil {
		return CleanedPage{}, fmt.Errorf("clean: %w", err)
	}
	md = capTokens(md, MaxTokens)
	// Phase B rescue: thin unscoped pages gain island/player text. Scoped
	// and rich pages are provably untouched (guard mirrors Classify's
	// thin-page philosophy).
	if len(raw.Scope.Include)+len(raw.Scope.Exclude) == 0 && WordCount(md) < 200 {
		if extra := IslandText(sidecar, 4000); WordCount(md+"\n"+extra) > WordCount(md) {
			md += "\n\n" + extra
		}
		if pd := PlayerDetails(raw.HTML); pd != nil && isYouTubeHost(raw.FinalURL) {
			md = "# " + pd["title"] + "\n" + pd["author"] + "\n\n" + pd["description"] + "\n\n" + md
		}
	}
	meta := HarvestMetadata(raw.HTML, raw.FinalURL, md)
	var tables []Table
	if doc, derr := goquery.NewDocumentFromReader(strings.NewReader(htmlStr)); derr == nil {
		tables = ExtractTables(doc)
	}
	out := CleanedPage{
		Markdown:       md,
		StructuredData: sidecar,
		Title:          title,
		FinalURL:       raw.FinalURL,
		Metadata:       meta,
		HTML:           htmlStr,
		HiddenStripped: hiddenStripped,
		Tables:         tables,
		DocKind:        "html",
	}
	// Classify against the scoped document: scoping legitimately narrows
	// content, so the pre-scope body must not count as "richer".
	out.Quality = Classify(out, raw.StatusCode, []byte(htmlStr), false)
	if out.Quality == IssueNone && fellBack && WordCount(md) < 50 {
		out.Quality = IssueEmpty // trafilatura found no main content
	}
	return out, nil
}

// cleanPDF routes a PDF body through page extraction into a normal
// CleanedPage (no sidecar, no metadata harvest — there is no HTML). A
// read failure is a hard error; zero words becomes IssueEmpty via the
// pdf-empty quality rule.
func cleanPDF(raw RawPage) (CleanedPage, error) {
	source := raw.FinalURL
	if source == "" {
		source = raw.URL
	}
	md, title, err := pdfToMarkdown(raw.HTML, source)
	if err != nil {
		return CleanedPage{}, err
	}
	out := CleanedPage{
		Markdown: capTokens(md, MaxTokens),
		Title:    title,
		FinalURL: raw.FinalURL,
		DocKind:  "pdf",
	}
	out.Quality = ClassifyPDF(out, raw.StatusCode)
	return out, nil
}

func extractTitle(page []byte) string {
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(page))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(doc.Find("title").First().Text())
}

var nuxtRe = regexp.MustCompile(`window\.__NUXT__\s*=\s*(\{.*?\});?\s*</script>`)

// HarvestSidecar pulls JSON-LD + __NEXT_DATA__ + __NUXT__ verbatim,
// before trafilatura strips scripts.
func HarvestSidecar(page []byte) json.RawMessage {
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(page))
	if err != nil {
		return nil
	}
	var blocks []json.RawMessage
	doc.Find(`script[type="application/ld+json"]`).Each(func(_ int, s *goquery.Selection) {
		t := strings.TrimSpace(s.Text())
		if t != "" && json.Valid([]byte(t)) {
			blocks = append(blocks, json.RawMessage(t))
		}
	})
	if next := strings.TrimSpace(doc.Find("#__NEXT_DATA__").First().Text()); next != "" {
		if json.Valid([]byte(next)) {
			blocks = append(blocks, json.RawMessage(next))
		}
	}
	if m := nuxtRe.FindSubmatch(page); m != nil {
		if json.Valid(m[1]) {
			c := append([]byte(nil), m[1]...)
			blocks = append(blocks, c)
		}
	}
	if len(blocks) == 0 {
		return nil
	}
	if len(blocks) == 1 {
		return blocks[0]
	}
	joined, err := json.Marshal(blocks)
	if err != nil {
		return blocks[0] // elements are pre-validated JSON; unreachable
	}
	return joined
}

// capTokens is a naive top-down fill: ponytail: count ≈ len/4 chars
// (no tokenizer dep; ceiling = ±20% budget error — irrelevant at 8k scale).
func capTokens(md string, maxTokens int) string {
	if len(md)/4 <= maxTokens {
		return md
	}
	cut := maxTokens * 4
	// Avoid splitting mid-line.
	if idx := strings.LastIndex(md[:cut], "\n"); idx > cut/2 {
		cut = idx
	}
	return md[:cut]
}
