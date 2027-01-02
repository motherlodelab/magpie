// Request and response DTOs — api-owned, plain structs with json tags
// (the jsonschema tags describe them in /openapi.json). omitempty is what
// makes a field optional in the document: a field without it is required,
// and decoding is strict (DisallowUnknownFields) on /api/v1, so the two
// contracts agree. Field names follow the CLI flags in snake_case.
package api

import (
	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/research"
	"github.com/motherlodelab/magpie/scrape"
	"github.com/motherlodelab/magpie/store"
	"github.com/motherlodelab/magpie/vertical"
)

// --- scrape ---

// ScrapeRequest is POST /api/v1/scrape.
type ScrapeRequest struct {
	URL           string   `json:"url" jsonschema:"absolute http(s) URL to scrape (private/loopback hosts are rejected; file:// needs MAGPIE_ALLOW_FILE=1)"`
	Schema        any      `json:"schema,omitempty" jsonschema:"inline JSON Schema (draft 2020-12) to extract against; omit for cleaned markdown only. Mutually exclusive with schema_name"`
	SchemaName    string   `json:"schema_name,omitempty" jsonschema:"a shared schema-library name (magpie schema ls); ignored when schema is set"`
	Render        string   `json:"render,omitempty" jsonschema:"auto|static|browser (default auto)"`
	PageFormat    string   `json:"page_format,omitempty" jsonschema:"markdown|llm|text|json|html|raw|screenshot|tables|links|highlights (default markdown; screenshot returns base64 PNG in content; tables returns JSON array of extracted tables; links returns deduped Markdown anchor list; highlights returns LLM bullet takeaways)"`
	Include       []string `json:"include,omitempty" jsonschema:"CSS selectors: scrape only matching subtrees"`
	Exclude       []string `json:"exclude,omitempty" jsonschema:"CSS selectors: drop matching nodes"`
	Vertical      string   `json:"vertical,omitempty" jsonschema:"zero-LLM typed extractor: auto or a name (magpie vertical --list); replaces the schema path"`
	Actions       []string `json:"actions,omitempty" jsonschema:"browser action lines, one per element: click <sel> | type <sel> <text> | scroll <n|top|bottom> | wait <ms> | wait-for <sel> | select <sel> <value> | press <key> | hover <sel> | wait-idle [ms] | eval-js <expr> | screenshot (forces browser rendering)"`
	Lang          string   `json:"lang,omitempty" jsonschema:"Accept-Language header value, e.g. fr-CA,fr;q=0.9 (no control characters)"`
	Headers       []string `json:"headers,omitempty" jsonschema:"raw request headers \"Name: value\" (no control characters; wins over profile defaults)"`
	Cookies       string   `json:"cookies,omitempty" jsonschema:"raw Cookie header value, e.g. \"a=b; c=d\""`
	Session       string   `json:"session,omitempty" jsonschema:"saved login session domain (refused unless MAGPIE_ALLOW_SESSIONS=1)"`
	Browser       string   `json:"browser,omitempty" jsonschema:"TLS-impersonating browser fingerprint: chrome, firefox, safari, edge, ios, chrome_android, random"`
	Profile       string   `json:"profile,omitempty" jsonschema:"request header bundle: default, chrome, firefox, safari, edge, ios, chrome_android"`
	CaptureXHR    []string `json:"capture_xhr,omitempty" jsonschema:"Go regexps: capture matching XHR/fetch response bodies (browser rendering only)"`
	SuggestAPI    *bool    `json:"suggest_api,omitempty" jsonschema:"rank the page's XHR/fetch JSON responses and suggest the API endpoints behind it (browser rendering only)"`
	BlockAssets   *bool    `json:"block_assets,omitempty" jsonschema:"refuse image/font/media requests on the browser path (browser rendering only)"`
	BlockTrackers *bool    `json:"block_trackers,omitempty" jsonschema:"refuse known analytics/ad/session-replay tracker requests on the browser path (browser rendering only)"`
	CDP           string   `json:"cdp_url,omitempty" jsonschema:"remote browser CDP endpoint (ws://, wss://, http(s)://); never launches a local browser"`
	Proxy         string   `json:"proxy,omitempty" jsonschema:"per-run egress proxy: http|https|socks5://host:port or host:port:user:pass"`
	TimeoutMS     int      `json:"timeout_ms,omitempty" jsonschema:"per-request fetch budget in ms (0 = 20s default; max 120000)"`
	Vision        *bool    `json:"vision,omitempty" jsonschema:"opt-in multimodal vision extraction (captures screenshot for web pages or rasterizes PDF pages; requires schema or schema_name)"`
	VisionPages   int      `json:"vision_pages,omitempty" jsonschema:"max PDF pages to rasterize under vision (default 5, range 1..20)"`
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
	Tables         []clean.Table               `json:"tables,omitempty" jsonschema:"structured tables extracted from the page"`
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
		Tables: res.Cleaned.Tables,
		XHR:    res.XHR, SuggestedAPI: res.SuggestedEndpoints, Records: res.Records, Pages: res.Pages,
	}
	if res.Vertical != "" {
		out.Vertical, out.Record = res.Vertical, res.Record
	} else if sch == nil {
		out.Markdown, out.StructuredData = res.Markdown, structuredData(res.StructuredData)
		if res.Rendered != "" && res.Rendered != res.Markdown {
			out.Content = res.Rendered
		}
		if res.Usage.PromptTokens > 0 || res.Usage.CompletionTokens > 0 {
			out.Usage = &UsageOut{Provider: res.Provider, Model: res.Model,
				PromptTokens: res.Usage.PromptTokens, CompletionTokens: res.Usage.CompletionTokens, USDEstimate: res.Usage.USDEstimate}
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

// --- batch ---

// BatchRequest is POST /api/v1/batch.
type BatchRequest struct {
	URLs            []string `json:"urls" jsonschema:"up to 100 absolute http(s) URLs (the cap is the memory bound); results come back in input order"`
	Concurrency     int      `json:"concurrency,omitempty" jsonschema:"max parallel scrapes (default 8)"`
	Render          string   `json:"render,omitempty" jsonschema:"auto|static|browser (default auto)"`
	Profile         string   `json:"profile,omitempty" jsonschema:"request header bundle: default, chrome, firefox, safari, edge, ios, chrome_android"`
	Browser         string   `json:"browser,omitempty" jsonschema:"TLS-impersonating browser fingerprint: chrome, firefox, safari, edge, ios, chrome_android, random"`
	Cookies         string   `json:"cookies,omitempty" jsonschema:"raw Cookie header value"`
	Session         string   `json:"session,omitempty" jsonschema:"saved login session domain (refused unless MAGPIE_ALLOW_SESSIONS=1)"`
	Lang            string   `json:"lang,omitempty" jsonschema:"Accept-Language header value (no control characters)"`
	Include         []string `json:"include,omitempty" jsonschema:"CSS selectors: scrape only matching subtrees"`
	Exclude         []string `json:"exclude,omitempty" jsonschema:"CSS selectors: drop matching nodes"`
	OnlyMainContent *bool    `json:"only_main_content,omitempty" jsonschema:"main-content only (default true; the cleaner is main-content-only anyway)"`
	Schema          any      `json:"schema,omitempty" jsonschema:"inline JSON Schema; with it (or vertical) every page's extracted records ride extracted/records. Mutually exclusive with schema_name"`
	SchemaName      string   `json:"schema_name,omitempty" jsonschema:"a shared schema-library name; ignored when schema is set"`
	Vertical        string   `json:"vertical,omitempty" jsonschema:"zero-LLM typed extractor: auto or a name (magpie vertical --list)"`
	As              string   `json:"as,omitempty" jsonschema:"a saved credential profile (magpie profile save); explicit cookies/headers win field-by-field"`
	Headers         []string `json:"headers,omitempty" jsonschema:"raw request headers \"Name: value\" (no control characters)"`
	CDP             string   `json:"cdp_url,omitempty" jsonschema:"remote browser CDP endpoint (ws://, wss://, http(s)://)"`
	Provider        string   `json:"provider,omitempty" jsonschema:"LLM provider for extraction runs (default: the server's)"`
	Model           string   `json:"model,omitempty" jsonschema:"model name (default: the server's)"`
}

// BatchResponse is every input URL's record, in input order; a bad URL is
// ok:false + error, never a whole-batch failure.
type BatchResponse struct {
	Results []scrape.BatchItem `json:"results"`
}

// --- map ---

// MapRequest is POST /api/v1/map.
type MapRequest struct {
	Site string `json:"site" jsonschema:"site origin to list sitemap URLs for"`
}

// MapResponse is the sitemap-derived URL list.
type MapResponse struct {
	Site      string   `json:"site"`
	URLs      []string `json:"urls"`
	Truncated bool     `json:"truncated" jsonschema:"true when the sitemap caps cut the listing"`
}

// --- extract ---

// ExtractRequest is POST /api/v1/extract (no fetch).
type ExtractRequest struct {
	Content     string `json:"content" jsonschema:"HTML or markdown to extract from (the whole body is capped at 4 MiB)"`
	ContentType string `json:"content_type,omitempty" jsonschema:"html or markdown (default html)"`
	Schema      any    `json:"schema,omitempty" jsonschema:"inline JSON Schema; required unless prompt is set. Mutually exclusive with prompt and schema_name"`
	SchemaName  string `json:"schema_name,omitempty" jsonschema:"a shared schema-library name; ignored when schema is set"`
	Prompt      string `json:"prompt,omitempty" jsonschema:"free-text instruction; returns plain text with no validator. Mutually exclusive with schema"`
	Provider    string `json:"provider,omitempty" jsonschema:"LLM provider (default: the server's)"`
	Model       string `json:"model,omitempty" jsonschema:"model name (default: the server's)"`
}

// ExtractResponse carries the record (schema) or the answer (prompt).
type ExtractResponse struct {
	Extracted map[string]any `json:"extracted,omitempty"`
	Answer    string         `json:"answer,omitempty"`
	Usage     *UsageOut      `json:"usage,omitempty"`
	Provider  string         `json:"provider"`
	Model     string         `json:"model"`
}

// --- diff ---

// DiffRequest is POST /api/v1/diff: the live page vs an inline snapshot.
type DiffRequest struct {
	URL              string `json:"url" jsonschema:"absolute http(s) URL to diff"`
	PreviousSnapshot string `json:"previous_snapshot" jsonschema:"previous markdown snapshot to diff against (empty = everything is new)"`
}

// DiffResponse is the word-level diff; an empty diff means identical.
type DiffResponse struct {
	URL     string `json:"url"`
	Diff    string `json:"diff" jsonschema:"word-level -old +new stream (empty when identical)"`
	Changed bool   `json:"changed"`
}

// --- search ---

// SearchRequest is POST /api/v1/search.
type SearchRequest struct {
	Query     string   `json:"query,omitempty" jsonschema:"single search query (mutually exclusive with queries)"`
	Queries   []string `json:"queries,omitempty" jsonschema:"multiple search queries to fan out and merge (mutually exclusive with query)"`
	Provider  string   `json:"provider,omitempty" jsonschema:"brave, serper, serpapi, searxng, exa or duckduckgo (default duckduckgo; keyed backends need their key, searxng needs MAGPIE_SEARXNG_URL; mutually exclusive with engines)"`
	Engines   []string `json:"engines,omitempty" jsonschema:"multiple search providers to fan out across: brave, serper, serpapi, searxng, exa, duckduckgo (mutually exclusive with provider)"`
	Profile   string   `json:"profile,omitempty" jsonschema:"search profile: general (default), developer, or academic"`
	Limit     int      `json:"limit,omitempty" jsonschema:"max hits per query and provider (default 10, 1..100)"`
	Merge     string   `json:"merge,omitempty" jsonschema:"merge strategy for multi-query/multi-engine search: rrf (default) or interleave"`
	ScrapeTop int      `json:"scrape_top,omitempty" jsonschema:"scrape the first N hits through the pipeline; each hit then carries page"`
}

// SearchResponse is the hits in position order.
type SearchResponse struct {
	Query   string                `json:"query,omitempty"`
	Queries []string              `json:"queries,omitempty"`
	Hits    []scrape.SearchRecord `json:"hits" jsonschema:"hits in position order; page carries the scraped record when scrape_top reached it"`
	Capped  []scrape.SearchCap    `json:"capped,omitempty" jsonschema:"cells capped by a provider without pagination"`
}

// --- probe ---

// ProbeRequest is POST /api/v1/probe.
type ProbeRequest struct {
	URL string `json:"url" jsonschema:"absolute http(s) URL to pre-flight (zero LLM, zero browser)"`
}

// ProbeResponse is the report itself — the CLI's --json and the MCP
// tool's shape, one definition.
type ProbeResponse = scrape.ProbeReport

// --- crawl (async) + runs ---

// CrawlRequest is POST /api/v1/crawl. Without a schema (and without a
// vertical) the crawl is a corpus crawl: one {url,title,depth,markdown}
// record per page, zero LLM calls.
type CrawlRequest struct {
	URL             string   `json:"url,omitempty" jsonschema:"seed URL (exactly one of url or seeds)"`
	Seeds           []string `json:"seeds,omitempty" jsonschema:"seed URLs for one multi-seed crawl (exactly one of url or seeds)"`
	MaxPages        int      `json:"max_pages,omitempty" jsonschema:"max pages to fetch (default 50)"`
	MaxDepth        int      `json:"max_depth,omitempty" jsonschema:"max link depth from the seed (default 3)"`
	SameHost        *bool    `json:"same_host,omitempty" jsonschema:"follow only same-host links (default true)"`
	PathPrefix      string   `json:"path_prefix,omitempty" jsonschema:"only follow links under this path prefix"`
	Include         []string `json:"include,omitempty" jsonschema:"URL globs to include (** crosses /, * stays in one segment)"`
	Exclude         []string `json:"exclude,omitempty" jsonschema:"URL globs to exclude (wins over include)"`
	AllowSubdomains *bool    `json:"allow_subdomains,omitempty" jsonschema:"follow links into subdomains of the seed host"`
	NoSitemap       *bool    `json:"no_sitemap,omitempty" jsonschema:"skip sitemap seed expansion"`
	SitemapOnly     *bool    `json:"sitemap_only,omitempty" jsonschema:"frontier = sitemap URLs only; contradicts no_sitemap"`
	AutoThrottle    *bool    `json:"auto_throttle,omitempty" jsonschema:"adaptive per-host pacing: back off on 429/5xx"`
	Browser         string   `json:"browser,omitempty" jsonschema:"TLS-impersonating browser fingerprint: chrome, firefox, safari, edge, ios, chrome_android, random"`
	Schema          any      `json:"schema,omitempty" jsonschema:"inline JSON Schema to extract against; omit for a corpus crawl. Mutually exclusive with schema_name"`
	SchemaName      string   `json:"schema_name,omitempty" jsonschema:"a shared schema-library name; ignored when schema is set"`
	Actions         []string `json:"actions,omitempty" jsonschema:"browser action lines (forces the browser path for every page)"`
	Wait            *bool    `json:"wait,omitempty" jsonschema:"run inline: respond 200 with the finished Job instead of 202"`
	// D-B parity with the CLI crawl flags.
	Vertical      string   `json:"vertical,omitempty" jsonschema:"zero-LLM typed extractor for every page: auto or a name"`
	Render        string   `json:"render,omitempty" jsonschema:"auto|static|browser page fetches"`
	Cookies       string   `json:"cookies,omitempty" jsonschema:"raw Cookie header value riding every page fetch"`
	Session       string   `json:"session,omitempty" jsonschema:"saved login session domain (refused unless MAGPIE_ALLOW_SESSIONS=1)"`
	Headers       []string `json:"headers,omitempty" jsonschema:"raw request headers \"Name: value\""`
	CDP           string   `json:"cdp_url,omitempty" jsonschema:"remote browser CDP endpoint (ws://, wss://, http(s)://)"`
	Lang          string   `json:"lang,omitempty" jsonschema:"Accept-Language header value (no control characters)"`
	Rate          float64  `json:"rate,omitempty" jsonschema:"per-host requests/sec (default 1)"`
	Concurrency   int      `json:"concurrency,omitempty" jsonschema:"fetch workers (default 8)"`
	IgnoreRobots  *bool    `json:"ignore_robots,omitempty" jsonschema:"fetch despite robots.txt"`
	BlockAssets   *bool    `json:"block_assets,omitempty" jsonschema:"refuse image/font/media requests on the browser path (browser rendering only)"`
	BlockTrackers *bool    `json:"block_trackers,omitempty" jsonschema:"refuse known analytics/ad/session-replay tracker requests on the browser path (browser rendering only)"`
}

// JobAccepted is the 202 body of an async route.
type JobAccepted struct {
	ID         string `json:"id"`
	RunID      string `json:"run_id" jsonschema:"the run_history row the job drives (minted at submit, so it can be polled at once)"`
	Status     string `json:"status"`
	StatusURL  string `json:"status_url"`
	EventsURL  string `json:"events_url" jsonschema:"SSE progress stream"`
	RecordsURL string `json:"records_url" jsonschema:"the extracted records, paged (crawl jobs)"`
}

// RunStats is a crawl job's live run_history/frontier picture.
type RunStats struct {
	PagesOK  int       `json:"pages_ok"`
	PagesErr int       `json:"pages_err"`
	Pending  int       `json:"pending"`
	Inflight int       `json:"inflight"`
	Records  int       `json:"records" jsonschema:"items extracted so far (records, not pages)"`
	Status   string    `json:"status" jsonschema:"run_history status"`
	Usage    *RunUsage `json:"usage,omitempty"`
}

// RunUsage mirrors the run_history cost columns.
type RunUsage struct {
	PromptTokens     int     `json:"prompt_tokens"`
	CompletionTokens int     `json:"completion_tokens"`
	USDEstimate      float64 `json:"usd_estimate"`
	FetchPages       int64   `json:"fetch_pages"`
	FetchBytes       int64   `json:"fetch_bytes"`
	FetchMs          int64   `json:"fetch_ms"`
}

// Job is one registry row as the API shows it: never the stored request.
type Job struct {
	ID              string    `json:"id"`
	Kind            string    `json:"kind"`
	Status          string    `json:"status"`
	CancelRequested bool      `json:"cancel_requested"`
	CreatedAt       string    `json:"created_at"`
	StartedAt       string    `json:"started_at,omitempty"`
	FinishedAt      string    `json:"finished_at,omitempty"`
	RunID           string    `json:"run_id"`
	Run             *RunStats `json:"run,omitempty" jsonschema:"live stats once the job has a run_id"`
	Result          any       `json:"result,omitempty"`
	Error           string    `json:"error,omitempty" jsonschema:"the pipeline error verbatim (failed jobs)"`
	ExitCode        int       `json:"exit_code,omitempty" jsonschema:"the CLI exit code a failed job would have (0 otherwise)"`
}

// RecordOut is one extracted record of a crawl job (a records-page row
// and the SSE `record` frame; Dropped rides the frame only).
type RecordOut struct {
	URL     string         `json:"url"`
	Record  map[string]any `json:"record"`
	TS      string         `json:"ts,omitempty"`
	Dropped int            `json:"dropped,omitempty"`
}

// RecordsPage is GET /runs/{id}/records: a stable offset/limit page.
type RecordsPage struct {
	RunID   string      `json:"run_id"`
	Offset  int         `json:"offset"`
	Limit   int         `json:"limit" jsonschema:"the effective page size (≤ 1000)"`
	Total   int         `json:"total"`
	Records []RecordOut `json:"records"`
}

// --- research (async) ---

// ResearchRequest is POST /api/v1/research. Options.provider, model and
// max_cost_usd default to the server's when empty; a negative cap is a
// validation error. The plan always runs (nothing prompts).
type ResearchRequest struct {
	Question string           `json:"question" jsonschema:"the research question (≤ 2000 characters)"`
	Options  research.Options `json:"options" jsonschema:"provider, model, judge_provider, judge_model, max_cost_usd, max_tool_calls, effort (quick|standard|deep), sources{allow[],deny[],prefer[]}, search[]"`
}

// researchSummary is what an oversized report leaves on the job: the
// report stays reachable through its run_id.
type researchSummary struct {
	RunID    string  `json:"run_id"`
	Status   string  `json:"status"`
	SpentUSD float64 `json:"spent_usd"`
}

// --- parity routes (F-76) ---

// ArchiveSearchRequest is POST /api/v1/archive/search.
type ArchiveSearchRequest struct {
	Q     string `json:"q,omitempty" jsonschema:"full-text or semantic search query"`
	Kind  string `json:"kind,omitempty" jsonschema:"optional kind filter: snapshot|record|fact"`
	RunID string `json:"run_id,omitempty" jsonschema:"optional run_id filter"`
	Limit int    `json:"limit,omitempty" jsonschema:"max hits to return (default 20)"`
	Mode  string `json:"mode,omitempty" jsonschema:"search mode: fts (default), hybrid, or semantic"`
}

// ArchiveSearchResponse is the POST /api/v1/archive/search response.
type ArchiveSearchResponse struct {
	Hits []store.ArchiveHit `json:"hits"`
	Mode string             `json:"mode"`
	Note string             `json:"note,omitempty"`
}

// VerticalsResponse is GET /api/v1/verticals.
type VerticalsResponse struct {
	Verticals []vertical.Info `json:"verticals"`
}

// VerticalSchemaResponse is GET /api/v1/verticals/{name}/schema.
type VerticalSchemaResponse struct {
	Name   string         `json:"name"`
	Schema map[string]any `json:"schema"`
}

// BrandRequest is POST /api/v1/brand.
type BrandRequest struct {
	URL string `json:"url" jsonschema:"absolute http(s) URL to extract brand palette, fonts, logo, and favicon from (zero LLM)"`
}

// BrandResponse is the POST /api/v1/brand response.
type BrandResponse struct {
	URL     string   `json:"url"`
	Title   string   `json:"title"`
	Colors  []string `json:"colors"`
	Fonts   []string `json:"fonts"`
	Logo    string   `json:"logo,omitempty"`
	Favicon string   `json:"favicon,omitempty"`
}

// SummarizeRequest is POST /api/v1/summarize.
type SummarizeRequest struct {
	URL          string `json:"url" jsonschema:"absolute http(s) URL to summarize"`
	MaxSentences int    `json:"max_sentences,omitempty" jsonschema:"target sentence count (default 3)"`
	Provider     string `json:"provider,omitempty" jsonschema:"LLM provider override (default: server default)"`
	Model        string `json:"model,omitempty" jsonschema:"model name override (default: server default)"`
}

// SummarizeResponse is the POST /api/v1/summarize response.
type SummarizeResponse struct {
	URL     string    `json:"url"`
	Title   string    `json:"title"`
	Summary string    `json:"summary"`
	Usage   *UsageOut `json:"usage,omitempty"`
}

// StatsResponse is GET /api/v1/stats.
type StatsResponse = store.StatsSummary

// RecipeRunRequest is POST /api/v1/recipes/run.
type RecipeRunRequest struct {
	Recipe string            `json:"recipe" jsonschema:"YAML recipe document (kind: scrape|batch|crawl|research)"`
	Vars   map[string]string `json:"vars,omitempty" jsonschema:"variable overrides for ${NAME} interpolation"`
	DryRun bool              `json:"dry_run,omitempty" jsonschema:"validate and return {kind, vars, options} without fetching"`
}

// RecipeRunResponse is the 200 response of POST /api/v1/recipes/run (sync
// scrape/batch or dry_run:true). Async crawl/research recipes return 202
// JobAccepted.
type RecipeRunResponse struct {
	Kind    string            `json:"kind"`
	Vars    map[string]string `json:"vars,omitempty"`
	DryRun  bool              `json:"dry_run,omitempty"`
	Options any               `json:"options,omitempty"`
	Result  any               `json:"result,omitempty"`
}
