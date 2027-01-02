// Firecrawl v2 compatibility: POST /v2/scrape, /v2/map, /v2/search — the
// shapes the Firecrawl SDKs read, served by magpie's pipeline (crawl is
// compat_crawl.go). Decoding is lenient (Postel: SDKs we do not control);
// every option magpie cannot honour is named in `warning`, never silent.
// The response shapes are pinned by api/testdata/firecrawl-v2-shapes.json
// (see its README: no licence upstream; structure transcribed, not copied).
package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/crawl"
	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/scrape"
)

// fireWarningHeader carries the ignored-option report on responses whose
// Firecrawl shape has no warning field (crawl start). 299 = "miscellaneous
// persistent warning" (RFC 9110 §5.5).
const fireWarningHeader = `299 magpie "unsupported options ignored: `

// --- request mapping ---

func decodeFormats(raw []any) []string {
	out := make([]string, 0, len(raw))
	for _, f := range raw {
		switch v := f.(type) {
		case string:
			out = append(out, v)
		case map[string]any:
			if t, ok := v["type"].(string); ok {
				out = append(out, t)
			}
		}
	}
	return out
}

// fireAction is one actions[] item (unknown types become warnings).
type fireAction struct {
	Type         string `json:"type"`
	Selector     string `json:"selector"`
	Milliseconds int    `json:"milliseconds"`
	Text         string `json:"text"`
	Key          string `json:"key"`
	Script       string `json:"script"`
	Direction    string `json:"direction"`
	Amount       int    `json:"amount"`
	FullPage     bool   `json:"fullPage"`
}

// mapFireActions is the action-mapping table (D8, amended A2): every
// produced line is one fetch.ParseActions accepts. screenshot sets the
// flag (the capture is a format for us, not an action line).
func mapFireActions(actions []fireAction) (lines []string, warnings []string, screenshot bool) {
	for _, a := range actions {
		switch a.Type {
		case "click":
			if a.Selector == "" {
				warnings = append(warnings, "click without selector")
				continue
			}
			lines = append(lines, "click "+a.Selector)
		case "wait":
			if a.Milliseconds > 0 {
				lines = append(lines, fmt.Sprintf("wait %d", a.Milliseconds))
			} else if a.Selector != "" {
				lines = append(lines, "wait-for "+a.Selector)
			} else {
				warnings = append(warnings, "wait without milliseconds or selector")
			}
		case "scroll":
			switch {
			case a.Amount > 0:
				lines = append(lines, fmt.Sprintf("scroll %d", a.Amount))
			case a.Direction == "down":
				lines = append(lines, "scroll bottom")
			case a.Direction == "up":
				lines = append(lines, "scroll top")
			default:
				warnings = append(warnings, "scroll direction "+a.Direction)
			}
		case "write":
			if a.Selector == "" {
				warnings = append(warnings, "write without selector (magpie types into a selector)")
				continue
			}
			lines = append(lines, "type "+a.Selector+" "+a.Text)
		case "press":
			if a.Key == "" {
				warnings = append(warnings, "press without key")
				continue
			}
			lines = append(lines, "press "+a.Key)
		case "executeJavascript":
			if a.Script == "" || strings.ContainsAny(a.Script, "\r\n") {
				warnings = append(warnings, "executeJavascript (multi-line or empty scripts are not supported)")
				continue
			}
			lines = append(lines, "eval-js "+a.Script)
		case "screenshot":
			screenshot = true
		default:
			warnings = append(warnings, a.Type)
		}
	}
	return lines, warnings, screenshot
}

// mapFireWait maps waitFor: an integer is a pause, a string a selector.
func mapFireWait(v any) (lines []string, warnings []string, screenshot bool) {
	switch w := v.(type) {
	case float64:
		if w > 0 {
			lines = append(lines, fmt.Sprintf("wait %d", int(w)))
		}
	case string:
		if w != "" {
			lines = append(lines, "wait-for "+w)
		}
	case nil:
	default:
		warnings = append(warnings, "waitFor")
	}
	return lines, warnings, false
}

// unknownKeys lists the top-level keys of raw that the struct behind
// known does not declare (known = its json tag names).
func unknownKeys(raw map[string]json.RawMessage, known map[string]bool) []string {
	var out []string
	for k := range raw {
		if !known[k] {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func joinWarnings(parts []string) string { return strings.Join(parts, "; ") }

// --- scrape ---

type fireScrapeRequest struct {
	URL              string            `json:"url"`
	Formats          []any             `json:"formats"`
	OnlyMainContent  *bool             `json:"onlyMainContent"`
	OnlyCleanContent *bool             `json:"onlyCleanContent"`
	IncludeTags      []string          `json:"includeTags"`
	ExcludeTags      []string          `json:"excludeTags"`
	WaitFor          any               `json:"waitFor"`
	Timeout          int               `json:"timeout"`
	Actions          []fireAction      `json:"actions"`
	JSONOptions      json.RawMessage   `json:"jsonOptions"`
	Headers          map[string]string `json:"headers"`
}

var fireScrapeKeys = jsonKeySet[fireScrapeRequest]()

// fireScrapeData is the `data` object of a successful scrape.
type fireScrapeData struct {
	Markdown   string         `json:"markdown,omitempty"`
	HTML       string         `json:"html,omitempty"`
	RawHTML    string         `json:"rawHtml,omitempty"`
	Links      []string       `json:"links,omitempty"`
	Screenshot string         `json:"screenshot,omitempty"`
	JSON       map[string]any `json:"json,omitempty"`
	Metadata   map[string]any `json:"metadata"`
	Warning    string         `json:"warning,omitempty"`
}

type fireScrapeResponse struct {
	Success bool           `json:"success"`
	Data    fireScrapeData `json:"data"`
}

func (s *Server) handleCompatScrape(w http.ResponseWriter, r *http.Request) {
	var raw map[string]json.RawMessage
	if err := readJSON(w, r, false, &raw); err != nil {
		writeCompatError(w, r, err, http.StatusBadRequest)
		return
	}
	var req fireScrapeRequest
	if err := json.Unmarshal(mustJSON(raw), &req); err != nil {
		writeCompatError(w, r, fmt.Errorf("request: %v", err), http.StatusBadRequest)
		return
	}
	if req.URL == "" {
		writeCompatError(w, r, fmt.Errorf("url is required"), http.StatusBadRequest)
		return
	}
	warnings := unknownKeys(raw, fireScrapeKeys)
	if req.OnlyMainContent != nil && !*req.OnlyMainContent {
		warnings = append(warnings, "onlyMainContent=false (the cleaner is main-content-only)")
	}
	if req.OnlyCleanContent != nil {
		warnings = append(warnings, "onlyCleanContent")
	}
	want := map[string]bool{}
	for _, f := range decodeFormats(req.Formats) {
		switch f {
		case "markdown", "html", "rawHtml", "screenshot", "json", "links":
			want[f] = true
		default:
			warnings = append(warnings, "formats:"+f)
		}
	}
	var sch *extract.Schema
	if want["json"] {
		if len(req.JSONOptions) > 0 {
			var opts struct {
				Schema json.RawMessage `json:"schema"`
				Prompt string          `json:"prompt"`
			}
			if err := json.Unmarshal(req.JSONOptions, &opts); err == nil && len(opts.Schema) > 0 && len(opts.Schema) < 64<<10 && string(opts.Schema) != "null" {
				var perr error
				if sch, perr = extract.ParseSchema(opts.Schema); perr != nil {
					writeCompatError(w, r, fmt.Errorf("jsonOptions.schema: %v", perr), http.StatusBadRequest)
					return
				}
			} else if opts.Prompt != "" {
				warnings = append(warnings, "jsonOptions.prompt (schema extraction only)")
			} else {
				warnings = append(warnings, "formats:json without jsonOptions.schema")
			}
		} else {
			warnings = append(warnings, "formats:json without jsonOptions.schema")
		}
	}
	lines, wActs, shot := mapFireActions(req.Actions)
	warnings = append(warnings, wActs...)
	screenshot := shot || want["screenshot"]
	if lines2, w2, _ := mapFireWait(req.WaitFor); len(lines2) > 0 {
		lines = append(lines2, lines...)
		warnings = append(warnings, w2...)
	}
	pageFormat := ""
	switch {
	case screenshot:
		pageFormat = "screenshot"
		if want["rawHtml"] {
			warnings = append(warnings, "formats:rawHtml (one page format per request; screenshot won)")
		}
	case want["rawHtml"]:
		pageFormat = "raw"
	}
	var headers []string
	for k, v := range req.Headers {
		headers = append(headers, k+": "+v)
	}
	timeout := time.Duration(req.Timeout) * time.Millisecond
	if timeout > scrape.MaxTimeout {
		timeout = scrape.MaxTimeout
		warnings = append(warnings, fmt.Sprintf("timeout (capped at %s)", scrape.MaxTimeout))
	}
	defs := s.runtimeDefaults()
	res, err := scrape.Run(r.Context(), s.deps.ScrapeDeps, req.URL, scrape.Options{
		Schema: sch, PageFormat: pageFormat,
		Scope:   clean.Scope{Include: req.IncludeTags, Exclude: req.ExcludeTags},
		Actions: lines, Headers: headers, Timeout: timeout,
		Provider: defs.DefaultProvider, Model: defs.DefaultModel, MaxCost: defs.MaxCost,
		OCRCmd: defs.OCRCmd, PDFRasterCmd: defs.PDFRasterCmd, UseCache: true,
	})
	s.tagRunSource(res.RunID)
	if err != nil {
		writeCompatError(w, r, err, 0)
		return
	}
	data := fireScrapeData{Metadata: fireMetadata(res)}
	if res.Markdown != "" {
		data.Markdown = res.Markdown
		if want["links"] {
			if links := clean.MarkdownLinks(res.Markdown); len(links) > 0 {
				data.Links = links
			}
		}
	}
	if want["html"] {
		if html, herr := clean.Render(res.Cleaned, "html"); herr == nil {
			data.HTML = html
		} else {
			warnings = append(warnings, "formats:html: "+herr.Error())
		}
	}
	switch pageFormat {
	case "raw":
		data.RawHTML = res.Rendered
	case "screenshot":
		data.Screenshot = res.Rendered
	}
	if sch != nil {
		data.JSON = res.Record
	}
	data.Warning = joinWarnings(warnings)
	writeJSON(w, r, http.StatusOK, fireScrapeResponse{Success: true, Data: data})
}

// fireMetadata is Firecrawl's metadata: the cleaner's and fetch's fields
// under Firecrawl's names.
func fireMetadata(res scrape.Result) map[string]any {
	md := map[string]any{"title": res.Title, "sourceURL": res.FinalURL}
	if res.StatusCode > 0 {
		md["statusCode"] = res.StatusCode
	}
	if res.ContentType != "" {
		md["contentType"] = res.ContentType
	}
	if d := res.Cleaned.Metadata.Description; d != "" {
		md["description"] = d
	}
	if l := res.Cleaned.Metadata.Lang; l != "" {
		md["language"] = l
	}
	if a := res.Cleaned.Metadata.Author; a != "" {
		md["author"] = a
	}
	return md
}

// --- map ---

type fireMapRequest struct {
	URL               string `json:"url"`
	Search            string `json:"search"`
	Sitemap           string `json:"sitemap"`
	IncludeSubdomains *bool  `json:"includeSubdomains"`
	Limit             int    `json:"limit"`
}

type fireLink struct {
	URL string `json:"url"`
}

type fireMapResponse struct {
	Success bool       `json:"success"`
	Links   []fireLink `json:"links"`
	Warning string     `json:"warning,omitempty"`
}

func (s *Server) handleCompatMap(w http.ResponseWriter, r *http.Request) {
	var req fireMapRequest
	if err := readJSON(w, r, false, &req); err != nil {
		writeCompatError(w, r, err, http.StatusBadRequest)
		return
	}
	if req.URL == "" {
		writeCompatError(w, r, fmt.Errorf("url is required"), http.StatusBadRequest)
		return
	}
	var warnings []string
	if req.IncludeSubdomains != nil && !*req.IncludeSubdomains {
		warnings = append(warnings, "includeSubdomains=false (links are the sitemap's)")
	}
	urls, _, err := crawl.ListSitemapURLs(r.Context(), s.deps.ScrapeDeps.Fetcher, req.URL)
	if err != nil {
		writeCompatError(w, r, err, 0)
		return
	}
	if req.Sitemap == "skip" {
		urls, warnings = nil, append(warnings, "sitemap=skip (map is sitemap-based; nothing to list)")
	}
	if req.Search != "" {
		var kept []string
		for _, u := range urls {
			if strings.Contains(u, req.Search) {
				kept = append(kept, u)
			}
		}
		urls = kept
	}
	if req.Limit > 0 && len(urls) > req.Limit {
		urls = urls[:req.Limit]
	}
	out := fireMapResponse{Success: true, Links: make([]fireLink, 0, len(urls)), Warning: joinWarnings(warnings)}
	for _, u := range urls {
		out.Links = append(out.Links, fireLink{URL: u})
	}
	writeJSON(w, r, http.StatusOK, out)
}

// --- search ---

type fireSearchRequest struct {
	Query         string `json:"query"`
	Limit         int    `json:"limit"`
	ScrapeOptions struct {
		Formats []any `json:"formats"`
	} `json:"scrapeOptions"`
	// Provider is a magpie extension (Firecrawl's shape has none): the
	// SERP backend — brave, serper, serpapi, searxng, exa or duckduckgo
	// (the default, zero-key).
	Provider string `json:"provider"`
}

type fireWebHit struct {
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	URL         string `json:"url"`
	Markdown    string `json:"markdown,omitempty"`
}

type fireSearchResponse struct {
	Success bool `json:"success"`
	Data    struct {
		Web []fireWebHit `json:"web"`
	} `json:"data"`
}

func (s *Server) handleCompatSearch(w http.ResponseWriter, r *http.Request) {
	var req fireSearchRequest
	if err := readJSON(w, r, false, &req); err != nil {
		writeCompatError(w, r, err, http.StatusBadRequest)
		return
	}
	if req.Query == "" {
		writeCompatError(w, r, fmt.Errorf("query is required"), http.StatusBadRequest)
		return
	}
	scrapeTop := 0
	for _, f := range decodeFormats(req.ScrapeOptions.Formats) {
		if f == "markdown" {
			scrapeTop = req.Limit
			if scrapeTop <= 0 {
				scrapeTop = 10
			}
		}
	}
	hits, err := scrape.Search(r.Context(), s.deps.ScrapeDeps, req.Query, scrape.SearchOptions{Provider: req.Provider, Limit: req.Limit, ScrapeTop: scrapeTop})
	if err != nil {
		writeCompatError(w, r, err, 0)
		return
	}
	out := fireSearchResponse{Success: true}
	out.Data.Web = make([]fireWebHit, 0, len(hits))
	for _, h := range hits {
		hit := fireWebHit{Title: h.Title, Description: h.Snippet, URL: h.URL}
		if h.Page != nil {
			s.tagRunSource(h.Page.RunID)
			if h.Page.OK {
				hit.Markdown = h.Page.Markdown
			}
		}
		out.Data.Web = append(out.Data.Web, hit)
	}
	writeJSON(w, r, http.StatusOK, out)
}

func mustJSON(raw map[string]json.RawMessage) []byte {
	b, _ := json.Marshal(raw) //nolint:errcheck // a map of RawMessage always marshals
	return b
}
