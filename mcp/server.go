// Package mcp exposes the pipeline as an MCP server: scrape_url,
// crawl_site (synchronous, or async through the Job Registry under
// `magpie serve`), extract_structured, get_cached_selectors plus the
// Phase C agent surface (batch, map, summarize, diff, brand,
// list_extractors, vertical_scrape, get_vertical_schema), search, deep
// research, probe_url, and archive_search. Handlers share scrape.Run / scrape.Probe /
// crawl.Run / research.Run with the CLI and the REST API; the transport
// (stdio vs Streamable HTTP) is chosen in cli/serve.go.
package mcp

import (
	"context"

	"github.com/motherlodelab/magpie/embed"
	"github.com/motherlodelab/magpie/jobs"
	"github.com/motherlodelab/magpie/scrape"
	"github.com/motherlodelab/magpie/store"
	"github.com/motherlodelab/magpie/vertical"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Deps wires the server to storage and provider constructors.
// ScrapeDeps carries the DB + ExtractorFor/APIKeyFor func fields so mcp
// never imports the CLI package.
type Deps struct {
	DB              *store.DB
	ScrapeDeps      scrape.Deps
	DefaultProvider string
	DefaultModel    string
	MaxCost         float64
	// Jobs enables crawl_site's async mode (serve opens the registry);
	// nil → async is refused with a clear error, never a panic.
	Jobs *jobs.Registry
	// EmbedProvider optionally supplies the embedding client for
	// archive_search hybrid/semantic modes; when nil, resolved from config.
	EmbedProvider embed.Provider
}

// NewServer registers the sixteen tools on a fresh server. Every tool goes
// through widenedTool (schema inferred from In exactly as before, then
// widened for stringy clients) — never bare sdk.Tool literals, so a new
// tool cannot silently miss coercion.
func NewServer(d Deps) *sdk.Server {
	server := sdk.NewServer(&sdk.Implementation{Name: "magpie", Version: "v1.0.0"}, nil)
	sdk.AddTool(server, widenedTool[ScrapeIn]("scrape_url", "Fetch, clean and extract one URL"), handleScrape(d))
	sdk.AddTool(server, widenedTool[CrawlIn]("crawl_site", "Crawl a site (synchronous by default; async:true starts it in the background and returns at once), or poll a previous run by run_id"), handleCrawl(d))
	sdk.AddTool(server, widenedTool[ExtractIn]("extract_structured", "Extract structured data from HTML or markdown (no fetch)"), handleExtract(d))
	sdk.AddTool(server, widenedTool[SelectorsIn]("get_cached_selectors", "List cached selectors for a domain"), handleSelectors(d))
	sdk.AddTool(server, widenedTool[BatchIn]("batch", "Scrape up to 100 URLs with bounded concurrency (markdown only, zero LLM)"), handleBatch(d))
	sdk.AddTool(server, widenedTool[MapIn]("map", "List sitemap-derived URLs for a site"), handleMap(d))
	sdk.AddTool(server, widenedTool[SummarizeIn]("summarize", "Summarize one URL in at most N sentences"), handleSummarize(d))
	sdk.AddTool(server, widenedTool[DiffIn]("diff", "Word-level diff of a URL against a previous markdown snapshot"), handleDiff(d))
	sdk.AddTool(server, widenedTool[BrandIn]("brand", "Extract brand colors, fonts, logo and favicon (zero LLM)"), handleBrand(d))
	sdk.AddTool(server, widenedTool[ListExtractorsIn]("list_extractors", "List zero-LLM vertical extractors"), handleListExtractors(d))
	sdk.AddTool(server, widenedTool[VerticalScrapeIn]("vertical_scrape", "Extract one URL with a named vertical extractor (zero LLM)"), handleVertical(d))
	sdk.AddTool(server, widenedTool[SearchIn]("search", "Search the web via BYOK/no-key SERP providers, optionally scrape the top hits"), handleSearch(d))
	sdk.AddTool(server, widenedTool[ResearchIn]("research", "Deep research: plan, search, read, verify every quote against a stored snapshot, write a cited report (unmetered; capped by max_cost_usd)"), handleResearch(d))
	sdk.AddTool(server, widenedTool[ProbeIn]("probe_url", "Pre-flight a URL before scrape_url: quality, bot-challenge vendor, JS score, data islands, matching verticals, robots.txt, sitemap, cached selectors + the recommended scrape strategy and command (zero LLM, zero browser)"), handleProbe(d))
	sdk.AddTool(server, widenedTool[VerticalSchemaIn]("get_vertical_schema", "JSON Schema (draft 2020-12) of a vertical's record (zero LLM)"), handleVerticalSchema(d))
	sdk.AddTool(server, widenedTool[ArchiveSearchIn]("archive_search", "Full-text search stored snapshots, crawl records, and research reports in the local SQLite FTS5 archive (offline, zero LLM)"), handleArchiveSearch(d))
	server.AddResource(&sdk.Resource{
		URI:         "magpie://catalog/verticals",
		Name:        "verticals-catalog",
		Title:       "Magpie Vertical Extractors Catalog",
		Description: "Agent-readable Markdown catalog of all built-in zero-LLM vertical extractors, URL patterns, and schema fields.",
		MIMEType:    "text/markdown",
	}, handleVerticalsCatalog)
	return server
}

func handleVerticalsCatalog(_ context.Context, req *sdk.ReadResourceRequest) (*sdk.ReadResourceResult, error) {
	uri := "magpie://catalog/verticals"
	if req != nil && req.Params != nil && req.Params.URI != "" {
		uri = req.Params.URI
	}
	return &sdk.ReadResourceResult{
		Contents: []*sdk.ResourceContents{{
			URI:      uri,
			MIMEType: "text/markdown",
			Text:     vertical.CatalogMarkdown(),
		}},
	}, nil
}
