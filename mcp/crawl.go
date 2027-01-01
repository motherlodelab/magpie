package mcp

// crawl_site: synchronous by default, or async through the Job Registry
// (Deps.Jobs, opened by `magpie serve`). Shares crawl.Run with the CLI
// and the REST API; the two modes differ only in persistence.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/motherlodelab/magpie/crawl"
	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/scrape"
	"github.com/motherlodelab/magpie/session"
	"github.com/motherlodelab/magpie/store"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// defaultCrawlSchema is used when crawl_site gets no schema: crawl.Run
// needs a non-nil *extract.Schema, and records flow to the writer
// unvalidated, so a permissive object schema is the honest default.
var defaultCrawlSchema = []byte(`{"type":"object","properties":{"title":{"type":"string"}}}`)

// --- crawl_site ---

// CrawlIn is the crawl_site input. Set only RunID to poll a previous run
// (status path: zero extractor calls).
type CrawlIn struct {
	URL             string     `json:"url,omitempty" jsonschema:"seed URL for a fresh crawl"`
	MaxPages        FlexInt    `json:"max_pages,omitempty" jsonschema:"max pages to claim and fetch"`
	MaxDepth        FlexInt    `json:"max_depth,omitempty" jsonschema:"max link depth from seed"`
	SameHost        *FlexBool  `json:"same_host,omitempty" jsonschema:"follow only same-host links (default true)"`
	PathPrefix      string     `json:"path_prefix,omitempty" jsonschema:"only follow links under this path prefix"`
	Include         StringList `json:"include,omitempty" jsonschema:"URL globs to include, e.g. **/docs/** (** crosses /, * stays in one segment)"`
	Exclude         StringList `json:"exclude,omitempty" jsonschema:"URL globs to exclude (wins over include)"`
	AllowSubdomains *FlexBool  `json:"allow_subdomains,omitempty" jsonschema:"follow links into subdomains of the seed host"`
	NoSitemap       *FlexBool  `json:"no_sitemap,omitempty" jsonschema:"skip sitemap seed expansion"`
	SitemapOnly     *FlexBool  `json:"sitemap_only,omitempty" jsonschema:"frontier = sitemap URLs only (no seed enqueue, no link-following); contradicts no_sitemap"`
	AutoThrottle    *FlexBool  `json:"auto_throttle,omitempty" jsonschema:"adaptive per-host pacing: back off on 429/5xx, decay on success"`
	Browser         string     `json:"browser,omitempty" jsonschema:"TLS-impersonating browser fingerprint: chrome, firefox, safari, edge, ios, chrome_android, or random"`
	Schema          FlexMap    `json:"schema,omitempty" jsonschema:"JSON Schema object for extraction"`
	// F-11 parity with the CLI: vertical dispatch and the browser inputs.
	Vertical string     `json:"vertical,omitempty" jsonschema:"zero-LLM typed extractor for every page: auto or a name; replaces the selector path"`
	Actions  StringList `json:"actions,omitempty" jsonschema:"browser action lines (rod), one per element: click <sel> | type <sel> <text> | scroll <n|top|bottom> | wait <ms> | wait-for <sel> | select <sel> <value> | press <key> | hover <sel> | wait-idle [ms] | paginate <next-sel> [max] | scroll-until-stable [max] | eval-js <expr>; every page through the browser; screenshot is CLI-only"`
	Cookies  string     `json:"cookies,omitempty" jsonschema:"raw Cookie header value riding every page fetch"`
	Session  string     `json:"session,omitempty" jsonschema:"saved login session domain (refused by default; set MAGPIE_ALLOW_SESSIONS=1 to opt in)"`
	Header   StringList `json:"header,omitempty" jsonschema:"raw request headers, repeatable: Name: value (no control characters)"`
	Render   string     `json:"render,omitempty" jsonschema:"auto, static, or browser page fetches"`
	CDP      string     `json:"cdp_url,omitempty" jsonschema:"remote browser CDP endpoint (ws://, wss://, http(s)://); overrides MAGPIE_CDP_URL"`
	RunID    string     `json:"run_id,omitempty" jsonschema:"poll a previous run instead of crawling"`
	// Async starts the crawl in the Job Registry and returns at once with
	// {run_id, status:"queued"} — poll that run_id for the result; its
	// records are kept (GET /api/v1/runs/<job>/records under serve --api).
	Async *FlexBool `json:"async,omitempty" jsonschema:"start the crawl in the background and return at once (requires magpie serve); poll the returned run_id"`
}

// CrawlOut is the crawl_site output (fresh run and status poll share it).
type CrawlOut struct {
	RunID        string `json:"run_id" jsonschema:"run id (pass back as run_id to poll)"`
	PagesCrawled int    `json:"pages_crawled" jsonschema:"pages done plus errored"`
	// Records is the ITEM count on a fresh run (pages for a scalar
	// schema) and the page count on the run_id poll path — the run row
	// stores no item count. The jsonschema text is the contract. An async
	// start returns 0 (nothing has run yet).
	Records    int            `json:"records" jsonschema:"fresh run: records extracted (items for a list schema); run_id poll: pages_ok (the run row stores no item count); async start: 0"`
	Duplicates int            `json:"duplicates,omitempty" jsonschema:"list items dropped as repeats at the sink (fresh run; absent when 0)"`
	Errors     int            `json:"errors,omitempty" jsonschema:"pages errored"`
	Status     string         `json:"status" jsonschema:"run status (an async start answers queued)"`
	Usage      map[string]any `json:"usage,omitempty" jsonschema:"accumulated LLM usage"`
	// Note rides an async start: where the records live.
	Note string `json:"note,omitempty" jsonschema:"async start: how to follow the job"`
}

// flexBool dereferences an optional bool input with a default
// (same_host nil→true; the scope bools nil→false).

func handleCrawl(d Deps) func(context.Context, *sdk.CallToolRequest, CrawlIn) (*sdk.CallToolResult, CrawlOut, error) {
	return func(ctx context.Context, req *sdk.CallToolRequest, in CrawlIn) (*sdk.CallToolResult, CrawlOut, error) {
		// Status-only path: stored status, zero extractor involvement. An
		// async-started crawl that has not reached its slot yet has no
		// run_history row (nor does one cancelled while queued): the job
		// row answers with its registry status.
		if in.RunID != "" {
			info, err := d.DB.GetRun(in.RunID)
			if err != nil && d.Jobs != nil {
				if j, jerr := d.Jobs.ByRunID(in.RunID); jerr == nil {
					return nil, CrawlOut{RunID: in.RunID, Status: j.Status}, nil
				}
			}
			if err != nil {
				return nil, CrawlOut{}, fmt.Errorf("mcp: crawl_site: %w", err)
			}
			_, _, done, errs, serr := d.DB.CrawlStats(in.RunID)
			if serr != nil {
				return nil, CrawlOut{}, fmt.Errorf("mcp: crawl_site: %w", serr)
			}
			return nil, CrawlOut{
				RunID: in.RunID, PagesCrawled: done + errs, Records: done,
				Errors: errs, Status: info.Status, Usage: runUsage(info),
			}, nil
		}

		return runCrawlSite(ctx, d, in, req, progressOf(req))
	}
}

// progressOf adapts the client's progress token to crawl's Progress
// callback (nil when the client sent none).
func progressOf(req *sdk.CallToolRequest) func(done int) {
	token := req.Params.GetProgressToken()
	if token == nil {
		return nil
	}
	return func(done int) {
		_ = req.Session.NotifyProgress(context.Background(), &sdk.ProgressNotificationParams{ //nolint:errcheck // progress is best-effort; a failed notify must not fail the crawl
			ProgressToken: token, Progress: float64(done),
			Message: fmt.Sprintf("%d pages", done),
		})
	}
}

// runCrawlSite is crawl_site's fresh-run body for both modes. The two
// branches differ only in persistence (D5/D9): the async branch runs under
// the Job Registry with Format "sqlite", so its records are readable
// through the API; the sync branch keeps today's jsonl → os.DevNull
// (records are the tool's reply, nothing is kept). Everything before —
// schema, screenshot refusal, validation — is shared.
func runCrawlSite(ctx context.Context, d Deps, in CrawlIn, req *sdk.CallToolRequest, progress func(done int)) (*sdk.CallToolResult, CrawlOut, error) {
	if err := session.CheckHeadless(in.Session); err != nil {
		return nil, CrawlOut{}, fmt.Errorf("mcp: crawl_site: %w", err)
	}
	sch, err := crawlSchema(map[string]any(in.Schema))
	if err != nil {
		return nil, CrawlOut{}, err
	}
	// The screenshot action verb never crosses the MCP boundary (an
	// action line would hand an agent a server-side file-write).
	for i, line := range in.Actions {
		if verb, _, _ := strings.Cut(strings.TrimSpace(string(line)), " "); verb == "screenshot" {
			return nil, CrawlOut{}, fmt.Errorf("mcp: crawl_site: screenshot action is CLI-only (line %d)", i+1)
		}
	}
	// One pre-I/O validation site (scrape owns the switches), as the CLI.
	if verr := scrape.ValidateOptions(scrape.Options{Browser: in.Browser, Vertical: in.Vertical, Render: in.Render,
		Actions: []string(in.Actions), Headers: []string(in.Header), CDP: in.CDP}); verr != nil {
		return nil, CrawlOut{}, fmt.Errorf("mcp: crawl_site: %w", verr)
	}
	sameHost := flexBool(in.SameHost, true)
	allowSubdomains, noSitemap := flexBool(in.AllowSubdomains, false), flexBool(in.NoSitemap, false)
	sitemapOnly, autoThrottle := flexBool(in.SitemapOnly, false), flexBool(in.AutoThrottle, false)
	// Contradiction check rides the crawl-side predicate so CLI and MCP
	// can never drift (the crawl package owns its option semantics).
	if err := crawl.ValidateSitemapOnly(sitemapOnly, noSitemap); err != nil {
		return nil, CrawlOut{}, fmt.Errorf("mcp: crawl_site: %w", err)
	}
	key := ""
	if d.ScrapeDeps.APIKeyFor != nil {
		key = d.ScrapeDeps.APIKeyFor(d.DefaultProvider)
	}
	build := func(runID string) (extract.Extractor, error) {
		return d.ScrapeDeps.ExtractorFor(d.DefaultProvider, key, d.DefaultModel, sch, runID)
	}
	opts := func(runID, format, out string) crawl.Options {
		return crawl.Options{
			SeedURL: in.URL, Schema: sch, MaxPages: int(in.MaxPages), MaxDepth: int(in.MaxDepth),
			SameHost: sameHost, PathPrefix: in.PathPrefix,
			Include: []string(in.Include), Exclude: []string(in.Exclude),
			AllowSubdomains: allowSubdomains, NoSitemap: noSitemap,
			SitemapOnly: sitemapOnly, AutoThrottle: autoThrottle,
			Format: format, Out: out, RunID: runID,
			Browser:  in.Browser,
			Vertical: in.Vertical, Actions: []string(in.Actions), Cookies: in.Cookies, Session: in.Session, Headers: []string(in.Header), CDP: in.CDP, Render: in.Render,
			Provider: d.DefaultProvider, Model: d.DefaultModel, MaxCost: d.MaxCost,
			DB: d.DB, Progress: progress,
		}
	}

	if in.Async != nil && bool(*in.Async) {
		if d.Jobs == nil {
			return nil, CrawlOut{}, errors.New("mcp: crawl_site: async requires a job registry (start via magpie serve)")
		}
		job, err := d.Jobs.Submit(ctx, "mcp_crawl", map[string]any{"url": in.URL}, func(jctx context.Context, j store.Job) (any, error) {
			ex, err := build(j.RunID)
			if err != nil {
				return nil, err
			}
			o := opts(j.RunID, "sqlite", "")
			o.Extractor = ex
			res, err := crawl.Run(jctx, o)
			tagMCPRun(d.DB, j.RunID)
			if err != nil {
				if jctx.Err() != nil {
					return nil, jctx.Err()
				}
				return nil, err
			}
			return map[string]any{"pages_ok": res.PagesOK, "pages_err": res.PagesErr, "records": res.Records}, nil
		})
		if err != nil {
			return nil, CrawlOut{}, fmt.Errorf("mcp: crawl_site: %w", err)
		}
		return nil, CrawlOut{RunID: job.RunID, Status: job.Status,
			Note: "started in the background; poll with run_id (records: GET /api/v1/runs/" + job.ID + "/records under serve --api)"}, nil
	}

	runID := store.NewRunID()
	ex, err := build(runID)
	if err != nil {
		return nil, CrawlOut{}, fmt.Errorf("mcp: crawl_site: %w", err)
	}
	o := opts(runID, "jsonl", os.DevNull)
	o.Extractor = ex
	res, err := crawl.Run(ctx, o)
	tagMCPRun(d.DB, runID)
	if err != nil {
		return nil, CrawlOut{}, fmt.Errorf("mcp: crawl_site: %w", err)
	}
	info, err := d.DB.GetRun(res.RunID)
	if err != nil {
		return nil, CrawlOut{}, fmt.Errorf("mcp: crawl_site: %w", err)
	}
	return nil, CrawlOut{
		RunID: res.RunID, PagesCrawled: res.PagesOK + res.PagesErr,
		Records: res.Records, Duplicates: res.Duplicates, Errors: res.PagesErr,
		Status: info.Status, Usage: runUsage(info),
	}, nil
}

func crawlSchema(m map[string]any) (*extract.Schema, error) {
	raw := defaultCrawlSchema
	if len(m) > 0 {
		var err error
		raw, err = json.Marshal(m)
		if err != nil {
			return nil, fmt.Errorf("mcp: crawl_site schema: %w", err)
		}
	}
	sch, err := extract.ParseSchema(raw)
	if err != nil {
		return nil, fmt.Errorf("mcp: crawl_site schema: %w", err)
	}
	return sch, nil
}

func runUsage(info store.RunInfo) map[string]any {
	return map[string]any{
		"prompt_tokens":     info.PromptTokens,
		"completion_tokens": info.CompletionTokens,
		"usd_estimate":      info.USDEstimate,
		"fetch_pages":       info.FetchPages,
		"fetch_bytes":       info.FetchBytes,
		"fetch_ms":          info.FetchMs,
	}
}
