// Request and response DTOs — api-owned, plain structs with json tags
// (the jsonschema tags describe them in /openapi.json). omitempty is what
// makes a field optional in the document: a field without it is required,
// and decoding is strict (DisallowUnknownFields) on /api/v1, so the two
// contracts agree. Field names follow the CLI flags in snake_case.
package api

import (
	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/scrape"
)

// --- scrape ---

// ScrapeRequest is POST /api/v1/scrape.
type ScrapeRequest struct {
	URL        string   `json:"url" jsonschema:"absolute http(s) URL to scrape (private/loopback hosts are rejected unless MAGPIE_ALLOW_PRIVATE=1; file:// needs MAGPIE_ALLOW_FILE=1)"`
	Schema     any      `json:"schema,omitempty" jsonschema:"inline JSON Schema (draft 2020-12) to extract against; omit for cleaned markdown only. Mutually exclusive with schema_name"`
	SchemaName string   `json:"schema_name,omitempty" jsonschema:"a shared schema-library name (magpie schema ls); ignored when schema is set"`
	Render     string   `json:"render,omitempty" jsonschema:"auto|static|browser (default auto)"`
	PageFormat string   `json:"page_format,omitempty" jsonschema:"markdown|llm|text|json|html|raw|screenshot (default markdown; screenshot returns base64 PNG in content)"`
	Vertical   string   `json:"vertical,omitempty" jsonschema:"zero-LLM typed extractor: auto or a name (magpie vertical --list); replaces the schema path"`
	Actions    []string `json:"actions,omitempty" jsonschema:"browser action lines, one per element: click <sel> | type <sel> <text> | scroll <n|top|bottom> | wait <ms> | wait-for <sel> | select <sel> <value> | press <key> | hover <sel> | wait-idle [ms] | eval-js <expr> | screenshot (forces browser rendering)"`
	Lang       string   `json:"lang,omitempty" jsonschema:"Accept-Language header value, e.g. fr-CA,fr;q=0.9 (no control characters)"`
	Headers    []string `json:"headers,omitempty" jsonschema:"raw request headers \"Name: value\" (no control characters; wins over profile defaults)"`
	Cookies    string   `json:"cookies,omitempty" jsonschema:"raw Cookie header value, e.g. \"a=b; c=d\""`
	Browser    string   `json:"browser,omitempty" jsonschema:"TLS-impersonating browser fingerprint: chrome, firefox, safari, edge, ios, chrome_android, random"`
	Profile    string   `json:"profile,omitempty" jsonschema:"request header bundle: default, chrome, firefox, safari, edge, ios, chrome_android"`
	CaptureXHR []string `json:"capture_xhr,omitempty" jsonschema:"Go regexps: capture matching XHR/fetch response bodies (browser rendering only)"`
	SuggestAPI *bool    `json:"suggest_api,omitempty" jsonschema:"rank the page's XHR/fetch JSON responses and suggest the API endpoints behind it (browser rendering only)"`
	CDP        string   `json:"cdp_url,omitempty" jsonschema:"remote browser CDP endpoint (ws://, wss://, http(s)://); never launches a local browser"`
	Proxy      string   `json:"proxy,omitempty" jsonschema:"per-run egress proxy: http|https|socks5://host:port or host:port:user:pass"`
}

// UsageOut is the LLM spend of an extraction (present exactly when the
// extractor ran — a cached result carries none).
type UsageOut struct {
	Provider         string  `json:"provider"`
	Model            string  `json:"model"`
	PromptTokens     int     `json:"prompt_tokens"`
	CompletionTokens int     `json:"completion_tokens"`
	USDEstimate      float64 `json:"usd_estimate"`
}

// ScrapeResponse mirrors what the CLI prints for one page (and the MCP
// scrape_url output): markdown-only runs carry markdown (content for a
// page_format), extraction runs extracted (+usage unless cached), list
// runs records, vertical runs record + vertical.
type ScrapeResponse struct {
	URL            string                      `json:"url"`
	FinalURL       string                      `json:"final_url"`
	Title          string                      `json:"title"`
	Markdown       string                      `json:"markdown,omitempty"`
	Content        string                      `json:"content,omitempty" jsonschema:"the page in page_format (base64 PNG for screenshot); markdown-only runs"`
	StructuredData any                         `json:"structured_data,omitempty" jsonschema:"JSON-LD / OpenGraph / microdata the cleaner found (markdown-only runs)"`
	Extracted      map[string]any              `json:"extracted,omitempty" jsonschema:"the record (with a schema)"`
	Vertical       string                      `json:"vertical,omitempty" jsonschema:"the typed extractor that produced record"`
	Record         map[string]any              `json:"record,omitempty" jsonschema:"the typed record (vertical runs)"`
	FromCache      bool                        `json:"from_cache" jsonschema:"served from the selector cache with zero LLM calls"`
	Usage          *UsageOut                   `json:"usage,omitempty"`
	Records        []map[string]any            `json:"records,omitempty" jsonschema:"items of a list schema, one per record, deduplicated"`
	Pages          int                         `json:"pages,omitempty" jsonschema:"snapshots a pagination action took"`
	XHR            []fetch.XHRCapture          `json:"xhr,omitempty" jsonschema:"captured XHR/fetch response bodies (with capture_xhr)"`
	SuggestedAPI   []scrape.EndpointSuggestion `json:"suggested_api,omitempty" jsonschema:"ranked API endpoint candidates behind the page (with suggest_api)"`
}

func newScrapeResponse(res scrape.Result, sch *extract.Schema) ScrapeResponse {
	out := ScrapeResponse{
		URL: res.URL, FinalURL: res.FinalURL, Title: res.Title, FromCache: res.FromCache,
		XHR: res.XHR, SuggestedAPI: res.SuggestedEndpoints, Records: res.Records, Pages: res.Pages,
	}
	if res.Vertical != "" {
		out.Vertical, out.Record = res.Vertical, res.Record
	} else if sch == nil {
		out.Markdown, out.StructuredData = res.Markdown, structuredData(res.StructuredData)
		if res.Rendered != "" && res.Rendered != res.Markdown {
			out.Content = res.Rendered
		}
	} else {
		out.Extracted = res.Record
		if !res.FromCache {
			out.Usage = &UsageOut{Provider: res.Provider, Model: res.Model,
				PromptTokens: res.Usage.PromptTokens, CompletionTokens: res.Usage.CompletionTokens, USDEstimate: res.Usage.USDEstimate}
		}
	}
	return out
}
