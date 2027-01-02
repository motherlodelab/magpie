package mcp

// Agent-surface tools (Phase C): batch, map, summarize, diff, brand,
// list_extractors, vertical_scrape; plus get_vertical_schema (F-06) and
// archive_search (F-42a).
// Handlers are thin shims over scrape/,
// crawl/, clean/, and vertical/ — same as tools.go. Item errors are data,
// never whole-tool aborts.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/config"
	"github.com/motherlodelab/magpie/crawl"
	"github.com/motherlodelab/magpie/embed"
	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/recdiff"
	"github.com/motherlodelab/magpie/scrape"
	"github.com/motherlodelab/magpie/session"
	"github.com/motherlodelab/magpie/store"
	"github.com/motherlodelab/magpie/vertical"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// --- batch ---

// BatchIn is the batch input: up to 100 URLs, markdown-only, zero LLM.
type BatchIn struct {
	URLs            StringList `json:"urls" jsonschema:"up to 100 absolute http(s) or file URLs to scrape"`
	Concurrency     FlexInt    `json:"concurrency,omitempty" jsonschema:"max parallel scrapes (default 8)"`
	Render          string     `json:"render,omitempty" jsonschema:"auto, static, or browser"`
	Profile         string     `json:"profile,omitempty" jsonschema:"header profile: default, chrome, firefox, safari, edge, ios, or chrome_android"`
	Cookies         string     `json:"cookies,omitempty" jsonschema:"raw Cookie header value"`
	Session         string     `json:"session,omitempty" jsonschema:"saved login session domain (refused by default; set MAGPIE_ALLOW_SESSIONS=1 to opt in)"`
	Include         StringList `json:"include,omitempty" jsonschema:"CSS selectors: scrape only matching subtrees"`
	Exclude         StringList `json:"exclude,omitempty" jsonschema:"CSS selectors: drop matching nodes"`
	OnlyMainContent *FlexBool  `json:"only_main_content,omitempty" jsonschema:"main-content only"`
	// F-11 parity with the CLI: extraction and the browser inputs.
	Schema   FlexMap    `json:"schema,omitempty" jsonschema:"JSON Schema object; omit for markdown only"`
	Vertical string     `json:"vertical,omitempty" jsonschema:"zero-LLM typed extractor: auto or a name"`
	Browser  string     `json:"browser,omitempty" jsonschema:"TLS-impersonating browser fingerprint: chrome, firefox, safari, edge, ios, chrome_android, or random"`
	Lang     string     `json:"lang,omitempty" jsonschema:"Accept-Language header value, e.g. fr-CA,fr;q=0.9 (no control characters)"`
	Header   StringList `json:"header,omitempty" jsonschema:"raw request headers, repeatable: Name: value (no control characters)"`
	CDP      string     `json:"cdp_url,omitempty" jsonschema:"remote browser CDP endpoint (ws://, wss://, http(s)://); overrides MAGPIE_CDP_URL"`
}

// BatchItemOut is one per-URL record.
type BatchItemOut struct {
	URL      string `json:"url" jsonschema:"requested URL"`
	OK       bool   `json:"ok" jsonschema:"true when markdown was produced"`
	Title    string `json:"title,omitempty" jsonschema:"page title"`
	Markdown string `json:"markdown,omitempty" jsonschema:"cleaned markdown"`
	Error    string `json:"error,omitempty" jsonschema:"error string when ok is false"`
	// Extracted (schema / vertical) and Records (a list schema's items)
	// ride extraction runs; absent on markdown-only ones.
	Extracted map[string]any   `json:"extracted,omitempty" jsonschema:"extracted record (with schema or vertical)"`
	Records   []map[string]any `json:"records,omitempty" jsonschema:"items of a list schema, one per record"`
}

// BatchOut is the batch output: one record per input URL, input order.
type BatchOut struct {
	Results []BatchItemOut `json:"results" jsonschema:"per-URL records in input order"`
}

func handleBatch(d Deps) func(context.Context, *sdk.CallToolRequest, BatchIn) (*sdk.CallToolResult, BatchOut, error) {
	return func(ctx context.Context, _ *sdk.CallToolRequest, in BatchIn) (*sdk.CallToolResult, BatchOut, error) {
		if err := session.CheckHeadless(in.Session); err != nil {
			return nil, BatchOut{}, fmt.Errorf("mcp: batch: %w", err)
		}
		conc := int(in.Concurrency)
		if conc == 0 {
			conc = scrape.DefaultBatchConcurrency
		}
		var onlyMain bool
		if in.OnlyMainContent != nil {
			onlyMain = bool(*in.OnlyMainContent)
		}
		var sch *extract.Schema
		if len(in.Schema) > 0 {
			raw, merr := json.Marshal(in.Schema)
			if merr != nil {
				return nil, BatchOut{}, fmt.Errorf("mcp: batch schema: %w", merr)
			}
			var perr error
			if sch, perr = extract.ParseSchema(raw); perr != nil {
				return nil, BatchOut{}, fmt.Errorf("mcp: batch schema: %w", perr)
			}
		}
		if verr := scrape.ValidateOptions(scrape.Options{Browser: in.Browser, Lang: in.Lang, Vertical: in.Vertical, Render: in.Render, Headers: []string(in.Header), CDP: in.CDP}); verr != nil {
			return nil, BatchOut{}, fmt.Errorf("mcp: batch: %w", verr)
		}
		items, err := scrape.Batch(ctx, d.ScrapeDeps, []string(in.URLs), scrape.BatchOptions{
			Concurrency: conc, Render: in.Render, Profile: in.Profile, Cookies: in.Cookies, Session: in.Session,
			Scope:  clean.Scope{Include: []string(in.Include), Exclude: []string(in.Exclude), OnlyMainContent: onlyMain},
			Schema: sch, Vertical: in.Vertical, Browser: in.Browser, Lang: in.Lang, Headers: []string(in.Header), CDP: in.CDP,
			Provider: d.DefaultProvider, Model: d.DefaultModel, MaxCost: d.MaxCost,
		})
		if err != nil {
			return nil, BatchOut{}, fmt.Errorf("mcp: batch: %w", err)
		}
		out := BatchOut{Results: make([]BatchItemOut, 0, len(items))}
		for _, it := range items {
			tagMCPRun(d.DB, it.RunID)
			out.Results = append(out.Results, BatchItemOut{
				URL: it.URL, OK: it.OK, Title: it.Title, Markdown: it.Markdown, Error: it.Error,
				Extracted: it.Extracted, Records: it.Records,
			})
		}
		return nil, out, nil
	}
}

// --- map ---

// MapIn is the map input.
type MapIn struct {
	Site string `json:"site" jsonschema:"site origin to list sitemap URLs for"`
}

// MapOut is the map output.
type MapOut struct {
	Site      string   `json:"site" jsonschema:"mapped site"`
	URLs      []string `json:"urls" jsonschema:"sitemap-derived URLs"`
	Truncated bool     `json:"truncated" jsonschema:"true when sitemap caps cut the listing"`
}

func handleMap(d Deps) func(context.Context, *sdk.CallToolRequest, MapIn) (*sdk.CallToolResult, MapOut, error) {
	return func(ctx context.Context, _ *sdk.CallToolRequest, in MapIn) (*sdk.CallToolResult, MapOut, error) {
		urls, truncated, err := crawl.ListSitemapURLs(ctx, d.ScrapeDeps.Fetcher, in.Site)
		if err != nil {
			return nil, MapOut{}, fmt.Errorf("mcp: map: %w", err)
		}
		if urls == nil {
			urls = []string{}
		}
		return nil, MapOut{Site: in.Site, URLs: urls, Truncated: truncated}, nil
	}
}

// --- summarize ---

// SummarizeIn is the summarize input.
type SummarizeIn struct {
	URL          string  `json:"url" jsonschema:"absolute http(s) or file URL to summarize"`
	MaxSentences FlexInt `json:"max_sentences,omitempty" jsonschema:"max sentences in the summary (default 3, clamp 1-20)"`
	Provider     string  `json:"provider,omitempty" jsonschema:"LLM provider (default server provider; auto tries keyed providers in order)"`
	Model        string  `json:"model,omitempty" jsonschema:"model name (default server model)"`
}

// SummarizeOut is the summarize output.
type SummarizeOut struct {
	URL     string         `json:"url" jsonschema:"requested URL"`
	Title   string         `json:"title" jsonschema:"page title"`
	Summary string         `json:"summary" jsonschema:"summary text, at most max_sentences sentences"`
	Usage   map[string]any `json:"usage,omitempty" jsonschema:"LLM usage"`
}

func handleSummarize(d Deps) func(context.Context, *sdk.CallToolRequest, SummarizeIn) (*sdk.CallToolResult, SummarizeOut, error) {
	return func(ctx context.Context, _ *sdk.CallToolRequest, in SummarizeIn) (*sdk.CallToolResult, SummarizeOut, error) {
		provider := in.Provider
		if provider == "" {
			provider = d.DefaultProvider
		}
		model := in.Model
		if model == "" {
			model = d.DefaultModel
		}
		res, err := scrape.Summarize(ctx, d.ScrapeDeps, in.URL, scrape.SummarizeOptions{
			MaxSentences: int(in.MaxSentences), Provider: provider, Model: model, MaxCost: d.MaxCost,
		})
		if err != nil {
			return nil, SummarizeOut{}, fmt.Errorf("mcp: summarize: %w", err)
		}
		tagMCPRun(d.DB, res.RunID)
		return nil, SummarizeOut{URL: res.URL, Title: res.Title, Summary: res.Summary, Usage: extract.UsageMap(res.Provider, res.Model, res.Usage)}, nil
	}
}

// --- diff ---

// DiffIn is the diff input: either a live URL vs an inline previous snapshot,
// or two stored crawl run IDs (run_a, run_b) for structured record diffing.
type DiffIn struct {
	URL              string `json:"url,omitempty" jsonschema:"absolute http(s) or file URL to diff (omit when using run_a/run_b)"`
	PreviousSnapshot string `json:"previous_snapshot,omitempty" jsonschema:"previous markdown snapshot to diff against"`
	RunA             string `json:"run_a,omitempty" jsonschema:"baseline stored run_id for structured record diffing"`
	RunB             string `json:"run_b,omitempty" jsonschema:"current stored run_id for structured record diffing"`
	Key              string `json:"key,omitempty" jsonschema:"record key path for run_a/run_b diff (default: url)"`
}

// DiffOut is the diff output: empty diff means identical.
type DiffOut struct {
	URL     string          `json:"url,omitempty" jsonschema:"requested URL"`
	Diff    string          `json:"diff" jsonschema:"word-level -old +new stream (empty when identical)"`
	Changed bool            `json:"changed" jsonschema:"false when identical"`
	RecDiff *recdiff.Result `json:"recdiff,omitempty" jsonschema:"structured record diff when run_a/run_b are supplied"`
}

func handleDiff(d Deps) func(context.Context, *sdk.CallToolRequest, DiffIn) (*sdk.CallToolResult, DiffOut, error) {
	return func(ctx context.Context, _ *sdk.CallToolRequest, in DiffIn) (*sdk.CallToolResult, DiffOut, error) {
		if in.RunA != "" || in.RunB != "" {
			if in.RunA == "" || in.RunB == "" {
				return nil, DiffOut{}, fmt.Errorf("mcp: diff: both run_a and run_b are required for record diffing")
			}
			if d.DB == nil {
				return nil, DiffOut{}, fmt.Errorf("mcp: diff: store not configured")
			}
			opts := recdiff.Options{Key: in.Key}
			setA, err := loadRunRecordSet(d.DB, in.RunA, opts)
			if err != nil {
				return nil, DiffOut{}, fmt.Errorf("mcp: diff run_a %q: %w", in.RunA, err)
			}
			setB, err := loadRunRecordSet(d.DB, in.RunB, opts)
			if err != nil {
				return nil, DiffOut{}, fmt.Errorf("mcp: diff run_b %q: %w", in.RunB, err)
			}
			res := recdiff.Diff(setA, setB, opts)
			return nil, DiffOut{
				Changed: res.Added > 0 || res.Changed > 0 || res.Gone > 0,
				RecDiff: &res,
			}, nil
		}
		res, err := scrape.Run(ctx, d.ScrapeDeps, in.URL, scrape.Options{})
		if err != nil {
			tagMCPRun(d.DB, res.RunID)
			return nil, DiffOut{}, fmt.Errorf("mcp: diff: %w", err)
		}
		tagMCPRun(d.DB, res.RunID)
		diff, err := scrape.DiffWords(in.PreviousSnapshot, res.Markdown)
		if err != nil {
			return nil, DiffOut{}, fmt.Errorf("mcp: diff: %w", err)
		}
		return nil, DiffOut{URL: res.URL, Diff: diff, Changed: diff != ""}, nil
	}
}

func loadRunRecordSet(db *store.DB, runID string, opts recdiff.Options) (recdiff.Set, error) {
	var buf bytes.Buffer
	const pageSize = 1000
	for offset := 0; ; offset += pageSize {
		recs, err := db.ListRecords(runID, offset, pageSize)
		if err != nil {
			return recdiff.Set{}, err
		}
		for _, r := range recs {
			buf.WriteString(r.RecordJSON)
			buf.WriteByte('\n')
		}
		if len(recs) < pageSize {
			break
		}
	}
	return recdiff.Load(&buf, opts)
}

// --- brand ---

// BrandIn is the brand input.
type BrandIn struct {
	URL string `json:"url" jsonschema:"absolute http(s) or file URL to extract brand from"`
}

// BrandOut is the brand output: zero LLM.
type BrandOut struct {
	URL     string   `json:"url" jsonschema:"requested URL"`
	Title   string   `json:"title" jsonschema:"page title"`
	Colors  []string `json:"colors" jsonschema:"hex colors in first-seen order"`
	Fonts   []string `json:"fonts" jsonschema:"font families in first-seen order"`
	Logo    string   `json:"logo,omitempty" jsonschema:"logo image src, inline-SVG hook, or og:image fallback"`
	Favicon string   `json:"favicon,omitempty" jsonschema:"absolute favicon URL"`
}

func handleBrand(d Deps) func(context.Context, *sdk.CallToolRequest, BrandIn) (*sdk.CallToolResult, BrandOut, error) {
	return func(ctx context.Context, _ *sdk.CallToolRequest, in BrandIn) (*sdk.CallToolResult, BrandOut, error) {
		res, err := scrape.BrandPage(ctx, d.ScrapeDeps, in.URL)
		if err != nil {
			return nil, BrandOut{}, fmt.Errorf("mcp: brand: %w", err)
		}
		return nil, BrandOut{
			URL: res.URL, Title: res.Title,
			Colors: res.Colors, Fonts: res.Fonts, Logo: res.Logo, Favicon: res.Favicon,
		}, nil
	}
}

// --- list_extractors ---

// ListExtractorsIn is the list_extractors input (no fields).
type ListExtractorsIn struct{}

// ExtractorInfoOut describes one zero-LLM extractor.
type ExtractorInfoOut struct {
	Name     string   `json:"name" jsonschema:"extractor name (for vertical_scrape)"`
	Label    string   `json:"label" jsonschema:"human label"`
	Desc     string   `json:"desc" jsonschema:"what it extracts"`
	Patterns []string `json:"patterns" jsonschema:"example URL shapes"`
}

// ListExtractorsOut is the list_extractors output.
type ListExtractorsOut struct {
	Extractors []ExtractorInfoOut `json:"extractors" jsonschema:"all registered extractors"`
}

func handleListExtractors(_ Deps) func(context.Context, *sdk.CallToolRequest, ListExtractorsIn) (*sdk.CallToolResult, ListExtractorsOut, error) {
	return func(_ context.Context, _ *sdk.CallToolRequest, _ ListExtractorsIn) (*sdk.CallToolResult, ListExtractorsOut, error) {
		infos := vertical.List()
		out := ListExtractorsOut{Extractors: make([]ExtractorInfoOut, 0, len(infos))}
		for _, info := range infos {
			out.Extractors = append(out.Extractors, ExtractorInfoOut{
				Name: info.Name, Label: info.Label, Desc: info.Desc, Patterns: info.Patterns,
			})
		}
		return nil, out, nil
	}
}

// --- vertical_scrape ---

// VerticalScrapeIn is the vertical_scrape input.
type VerticalScrapeIn struct {
	URL      string `json:"url" jsonschema:"absolute http(s) or file URL to extract"`
	Vertical string `json:"vertical" jsonschema:"extractor name (see list_extractors)"`
}

// VerticalScrapeOut is the vertical_scrape output: zero LLM.
type VerticalScrapeOut struct {
	URL      string         `json:"url" jsonschema:"requested URL"`
	Vertical string         `json:"vertical" jsonschema:"extractor that handled the URL"`
	Record   map[string]any `json:"record" jsonschema:"typed extraction record"`
}

func handleVertical(d Deps) func(context.Context, *sdk.CallToolRequest, VerticalScrapeIn) (*sdk.CallToolResult, VerticalScrapeOut, error) {
	return func(ctx context.Context, _ *sdk.CallToolRequest, in VerticalScrapeIn) (*sdk.CallToolResult, VerticalScrapeOut, error) {
		if in.Vertical == "" {
			// Required, not auto: an empty name is a caller bug, and failing
			// here names the fix (list_extractors). Run would reject "" as
			// an unknown name anyway — this message is the actionable one.
			return nil, VerticalScrapeOut{}, fmt.Errorf("mcp: vertical_scrape: vertical is required (see list_extractors)")
		}
		// Explicit vertical rides the shared Run dispatch: unknown names
		// fail pre-I/O, mismatches return ErrURLMismatch wording.
		res, err := scrape.Run(ctx, d.ScrapeDeps, in.URL, scrape.Options{Vertical: in.Vertical})
		if err != nil {
			tagMCPRun(d.DB, res.RunID)
			return nil, VerticalScrapeOut{}, fmt.Errorf("mcp: vertical_scrape: %w", err)
		}
		tagMCPRun(d.DB, res.RunID)
		return nil, VerticalScrapeOut{URL: res.URL, Vertical: res.Vertical, Record: res.Record}, nil
	}
}

// --- probe_url ---

// ProbeIn is the probe_url input: one URL, zero options (three requests
// is the contract — page, robots.txt, one sitemap document).
type ProbeIn struct {
	URL string `json:"url" jsonschema:"absolute http(s) or file URL to pre-flight before scraping"`
}

// ProbeOut is the probe_url output: the report itself. An alias, so the
// CLI and the MCP tool print one definition.
type ProbeOut = scrape.ProbeReport

// handleProbe returns the report for any fetch outcome — a transport
// failure is a finding (strategy "unreachable"), never a tool error. The
// one error is a bad URL (a caller bug the message names the fix for).
func handleProbe(d Deps) func(context.Context, *sdk.CallToolRequest, ProbeIn) (*sdk.CallToolResult, ProbeOut, error) {
	return func(ctx context.Context, _ *sdk.CallToolRequest, in ProbeIn) (*sdk.CallToolResult, ProbeOut, error) {
		report, err := scrape.Probe(ctx, d.ScrapeDeps, in.URL)
		if err != nil {
			return nil, ProbeOut{}, fmt.Errorf("mcp: probe_url: %w", err)
		}
		return nil, report, nil
	}
}

// --- get_vertical_schema ---

// VerticalSchemaIn is the get_vertical_schema input.
type VerticalSchemaIn struct {
	Name string `json:"name" jsonschema:"extractor name (see list_extractors)"`
}

// VerticalSchemaOut is the get_vertical_schema output: the JSON Schema
// (draft 2020-12) of the record vertical_scrape returns for this vertical —
// zero LLM, zero I/O.
type VerticalSchemaOut struct {
	Name   string         `json:"name" jsonschema:"the extractor name"`
	Schema map[string]any `json:"schema" jsonschema:"JSON Schema (draft 2020-12) of the record vertical_scrape returns; additionalProperties is false"`
}

func handleVerticalSchema(_ Deps) func(context.Context, *sdk.CallToolRequest, VerticalSchemaIn) (*sdk.CallToolResult, VerticalSchemaOut, error) {
	return func(_ context.Context, _ *sdk.CallToolRequest, in VerticalSchemaIn) (*sdk.CallToolResult, VerticalSchemaOut, error) {
		sch, ok := vertical.Schema(in.Name)
		if !ok {
			names := make([]string, 0, len(vertical.List()))
			for _, info := range vertical.List() {
				names = append(names, info.Name)
			}
			return nil, VerticalSchemaOut{}, fmt.Errorf("mcp: get_vertical_schema: unknown vertical %q (valid: %s)", in.Name, strings.Join(names, ", "))
		}
		return nil, VerticalSchemaOut{Name: in.Name, Schema: sch}, nil
	}
}

// extractPrompt serves the extract_structured prompt path: schema-less
// text with no validator. The prompt fan-out lives in scrape.Prompt;
// this handler owns the content prep and the run.
func extractPrompt(ctx context.Context, d Deps, in ExtractIn) (*sdk.CallToolResult, ExtractOut, error) {
	markdown, _, err := prepContent(ctx, in)
	if err != nil {
		return nil, ExtractOut{}, err
	}

	runID := store.NewRunID()
	if err := d.DB.BeginRun(runID, "mcp-extract"); err != nil {
		return nil, ExtractOut{}, fmt.Errorf("mcp: extract_structured: %w", err)
	}
	tagMCPRun(d.DB, runID)
	finish := func(ok int, status string) {
		if err := d.DB.FinishRun(runID, ok, 0, status); err != nil {
			fmt.Fprintf(os.Stderr, "warning: finish run: %v\n", err)
		}
	}
	pr, err := scrape.Prompt(ctx, d.ScrapeDeps, runID, scrape.PromptOptions{
		Provider: d.DefaultProvider, Model: d.DefaultModel, MaxCost: d.MaxCost,
		System: "Reply with plain text only, no JSON.",
		User:   in.Prompt + "\n\nContent:\n" + markdown, Purpose: "extract",
	})
	if err != nil {
		finish(0, "error")
		return nil, ExtractOut{}, fmt.Errorf("mcp: extract_structured: %w", err)
	}
	finish(1, "finished")
	return nil, ExtractOut{Content: pr.Text, Usage: extract.UsageMap(pr.Provider, d.DefaultModel, pr.Usage)}, nil
}

// --- search ---

// SearchIn is the search input: one or more SERP queries via one or more
// BYOK/no-key backends, optionally scraping the top hits through the normal
// pipeline. Provide either query or queries (mutually exclusive).
type SearchIn struct {
	Query     string     `json:"query,omitempty" jsonschema:"single search query (mutually exclusive with queries)"`
	Queries   StringList `json:"queries,omitempty" jsonschema:"multiple search queries to fan out and merge (mutually exclusive with query)"`
	Provider  string     `json:"provider,omitempty" jsonschema:"brave, serper, serpapi, searxng, exa, or duckduckgo (default duckduckgo — zero-key; mutually exclusive with engines)"`
	Engines   StringList `json:"engines,omitempty" jsonschema:"multiple search providers to fan out across: brave, serper, serpapi, searxng, exa, duckduckgo (mutually exclusive with provider)"`
	Profile   string     `json:"profile,omitempty" jsonschema:"search profile: general (default), developer, or academic"`
	Limit     FlexInt    `json:"limit,omitempty" jsonschema:"max hits per query and provider (default 10, 1..100)"`
	Merge     string     `json:"merge,omitempty" jsonschema:"merge strategy for multi-query/multi-engine search: rrf (default) or interleave"`
	ScrapeTop FlexInt    `json:"scrape_top,omitempty" jsonschema:"scrape the first N hits through the normal pipeline"`
}

// SearchOut is the search output: hits in position order, each with an
// optional page record when scrape_top reached it.
type SearchOut struct {
	Query   string                `json:"query,omitempty" jsonschema:"the query (single-query mode)"`
	Queries []string              `json:"queries,omitempty" jsonschema:"the queries (multi-query/multi-engine mode)"`
	Hits    []scrape.SearchRecord `json:"hits" jsonschema:"hits in position order; page carries the scraped record when scrape_top ran"`
	Capped  []scrape.SearchCap    `json:"capped,omitempty" jsonschema:"cells capped by a provider without pagination"`
}

func handleSearch(d Deps) func(context.Context, *sdk.CallToolRequest, SearchIn) (*sdk.CallToolResult, SearchOut, error) {
	return func(ctx context.Context, _ *sdk.CallToolRequest, in SearchIn) (*sdk.CallToolResult, SearchOut, error) {
		if in.Query != "" && len(in.Queries) > 0 {
			return nil, SearchOut{}, fmt.Errorf("mcp: search: query and queries are mutually exclusive")
		}
		if in.Provider != "" && len(in.Engines) > 0 {
			return nil, SearchOut{}, fmt.Errorf("mcp: search: provider and engines are mutually exclusive")
		}
		if in.Query == "" && len(in.Queries) == 0 {
			return nil, SearchOut{}, fmt.Errorf("mcp: search: query or queries is required")
		}
		if int(in.Limit) < 0 || int(in.Limit) > scrape.MaxSearchLimit {
			return nil, SearchOut{}, fmt.Errorf("mcp: search: limit %d must be between 1 and %d", int(in.Limit), scrape.MaxSearchLimit)
		}
		if len(in.Queries) == 0 && len(in.Engines) == 0 && in.Merge == "" {
			records, err := scrape.Search(ctx, d.ScrapeDeps, in.Query, scrape.SearchOptions{
				Provider: in.Provider, Profile: in.Profile, Limit: int(in.Limit), ScrapeTop: int(in.ScrapeTop),
			})
			if err != nil {
				return nil, SearchOut{}, fmt.Errorf("mcp: search: %w", err)
			}
			if records == nil {
				records = []scrape.SearchRecord{}
			}
			return nil, SearchOut{Query: in.Query, Hits: records}, nil
		}
		queries := []string(in.Queries)
		if len(queries) == 0 {
			queries = []string{in.Query}
		}
		providers := []string(in.Engines)
		if len(providers) == 0 && in.Provider != "" {
			providers = []string{in.Provider}
		}
		res, err := scrape.SearchMulti(ctx, d.ScrapeDeps, queries, providers, scrape.SearchMultiOptions{
			Profile: in.Profile, Limit: int(in.Limit), Merge: in.Merge, ScrapeTop: int(in.ScrapeTop),
		})
		if err != nil {
			return nil, SearchOut{}, fmt.Errorf("mcp: search: %w", err)
		}
		records := res.Records
		if records == nil {
			records = []scrape.SearchRecord{}
		}
		return nil, SearchOut{Queries: queries, Hits: records, Capped: res.Capped}, nil
	}
}

// --- archive_search ---

// ArchiveSearchIn is the archive_search input: full-text or hybrid semantic
// query over the local SQLite archive index (snapshots, crawl records, research reports).
type ArchiveSearchIn struct {
	Q     string  `json:"q" jsonschema:"search query words (matched against stored snapshots, records, and research reports)"`
	Kind  string  `json:"kind,omitempty" jsonschema:"optional kind filter: snapshot, record, or report"`
	RunID string  `json:"run_id,omitempty" jsonschema:"optional run_id filter"`
	Limit FlexInt `json:"limit,omitempty" jsonschema:"max hits to return (default 25, max 100)"`
	Mode  string  `json:"mode,omitempty" jsonschema:"optional search mode: fts (default), hybrid, or semantic"`
}

// ArchiveHitOut is one ranked match returned by archive_search.
type ArchiveHitOut struct {
	Kind       string  `json:"kind" jsonschema:"document kind: snapshot, record, or report"`
	URL        string  `json:"url" jsonschema:"source URL (empty for research reports)"`
	RunID      string  `json:"run_id" jsonschema:"run_id (when scoped to a run)"`
	CheckedAt  string  `json:"checked_at" jsonschema:"timestamp of the indexed document"`
	Title      string  `json:"title" jsonschema:"document title or host"`
	Snippet    string  `json:"snippet" jsonschema:"matching excerpt from the document body"`
	Rank       float64 `json:"rank" jsonschema:"BM25 relevance score (lower is better)"`
	Score      float64 `json:"score,omitempty" jsonschema:"hybrid RRF or semantic similarity score"`
	Similarity float64 `json:"similarity,omitempty" jsonschema:"cosine similarity (0..1) for semantic/hybrid hits"`
}

// ArchiveSearchOut is the archive_search output.
type ArchiveSearchOut struct {
	Hits []ArchiveHitOut `json:"hits" jsonschema:"matching archive hits ordered by relevance"`
	Mode string          `json:"mode,omitempty" jsonschema:"effective search mode used: fts, hybrid, or semantic"`
	Note string          `json:"note,omitempty" jsonschema:"optional fallback notice when embeddings are unavailable"`
}

func resolveMCPEmbedProvider(d Deps) (embed.Provider, error) {
	if d.EmbedProvider != nil {
		return d.EmbedProvider, nil
	}
	cfg, err := config.Load(config.DefaultConfigPath())
	if err != nil {
		return nil, err
	}
	if cfg.EmbedProvider == "" && cfg.EmbedBaseURL == "" {
		return nil, nil
	}
	baseURL := cfg.EmbedBaseURL
	if baseURL == "" && strings.EqualFold(cfg.EmbedProvider, "ollama") {
		u, uerr := scrape.EffectiveOllamaURL(cfg.OllamaHost)
		if uerr != nil {
			return nil, uerr
		}
		baseURL = u
	}
	apiKey := ""
	if cfg.EmbedProvider != "" {
		if d.ScrapeDeps.APIKeyFor != nil {
			apiKey = d.ScrapeDeps.APIKeyFor(cfg.EmbedProvider)
		}
		if apiKey == "" {
			apiKey = cfg.APIKey(cfg.EmbedProvider)
		}
	}
	return embed.NewProvider(cfg.EmbedProvider, cfg.EmbedModel, baseURL, apiKey)
}

func archiveHitsToOut(hits []store.ArchiveHit) []ArchiveHitOut {
	out := make([]ArchiveHitOut, 0, len(hits))
	for _, h := range hits {
		out = append(out, ArchiveHitOut{
			Kind:       h.Kind,
			URL:        h.URL,
			RunID:      h.RunID,
			CheckedAt:  h.CheckedAt,
			Title:      h.Title,
			Snippet:    h.Snippet,
			Rank:       h.Rank,
			Score:      h.Score,
			Similarity: h.Similarity,
		})
	}
	return out
}

func handleArchiveSearch(d Deps) func(context.Context, *sdk.CallToolRequest, ArchiveSearchIn) (*sdk.CallToolResult, ArchiveSearchOut, error) {
	return func(ctx context.Context, _ *sdk.CallToolRequest, in ArchiveSearchIn) (*sdk.CallToolResult, ArchiveSearchOut, error) {
		if d.DB == nil {
			return nil, ArchiveSearchOut{}, fmt.Errorf("mcp: archive_search: store not configured")
		}
		mode := strings.ToLower(strings.TrimSpace(in.Mode))
		switch mode {
		case "", "fts", "hybrid", "semantic":
		default:
			return nil, ArchiveSearchOut{}, fmt.Errorf("mcp: archive_search: invalid mode %q (want fts|hybrid|semantic)", in.Mode)
		}

		q := store.ArchiveQuery{
			Kind:  in.Kind,
			RunID: in.RunID,
			Limit: int(in.Limit),
		}

		if mode == "" || mode == "fts" {
			hits, err := d.DB.SearchArchive(in.Q, q)
			if err != nil {
				return nil, ArchiveSearchOut{}, fmt.Errorf("mcp: archive_search: %w", err)
			}
			return nil, ArchiveSearchOut{Hits: archiveHitsToOut(hits), Mode: "fts"}, nil
		}

		if strings.TrimSpace(in.Q) == "" {
			return nil, ArchiveSearchOut{}, fmt.Errorf("mcp: archive_search: %w", store.ErrEmptyArchiveQuery)
		}

		fallbackFTS := func(note string) (*sdk.CallToolResult, ArchiveSearchOut, error) {
			hits, err := d.DB.SearchArchive(in.Q, q)
			if err != nil {
				return nil, ArchiveSearchOut{}, fmt.Errorf("mcp: archive_search: %w", err)
			}
			return nil, ArchiveSearchOut{Hits: archiveHitsToOut(hits), Mode: "fts", Note: note}, nil
		}

		p, err := resolveMCPEmbedProvider(d)
		if err != nil {
			return fallbackFTS(fmt.Sprintf("embedding provider unavailable (%v); fell back to FTS5", err))
		}
		if p == nil {
			return fallbackFTS("no embedding provider configured; fell back to FTS5")
		}
		indexed, _, err := d.DB.ArchiveEmbedStatus(p.Model())
		if err != nil {
			return nil, ArchiveSearchOut{}, fmt.Errorf("mcp: archive_search: %w", err)
		}
		if indexed == 0 {
			return fallbackFTS(fmt.Sprintf("no archive embeddings indexed for model %q; run 'magpie archive index' first; fell back to FTS5", p.Model()))
		}
		vecs, err := p.Embed(ctx, []string{in.Q})
		if err != nil || len(vecs) == 0 {
			return fallbackFTS(fmt.Sprintf("embedding query failed (%v); fell back to FTS5", err))
		}

		var hits []store.ArchiveHit
		if mode == "semantic" {
			hits, err = d.DB.SearchArchiveSemantic(ctx, vecs[0], p.Model(), q)
		} else {
			hits, err = d.DB.SearchArchiveHybrid(ctx, in.Q, vecs[0], p.Model(), q)
		}
		if err != nil {
			return nil, ArchiveSearchOut{}, fmt.Errorf("mcp: archive_search: %w", err)
		}
		return nil, ArchiveSearchOut{Hits: archiveHitsToOut(hits), Mode: mode}, nil
	}
}
