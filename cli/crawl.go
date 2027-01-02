package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/signal"
	"strings"

	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/config"
	"github.com/motherlodelab/magpie/core"
	"github.com/motherlodelab/magpie/crawl"
	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/fetch"
	pluginExec "github.com/motherlodelab/magpie/plugin/exec"
	"github.com/motherlodelab/magpie/scrape"
	"github.com/motherlodelab/magpie/selector"
	"github.com/motherlodelab/magpie/store"

	"github.com/spf13/cobra"
)

func newCrawlCmd() *cobra.Command {
	var schema, format, out, resume, status, seedsFile string
	var maxPages, maxDepth, concurrency int
	var sameHost bool
	var rate float64
	var ignoreRobots bool
	var provider, model, exporterCmd string
	var pathPrefix string
	var include, exclude []string
	var allowSubdomains, noSitemap, sitemapOnly, autoThrottle bool
	var browser, lang string
	var verticalName, cookies, asProfile, sessionDomain, cdpURL, render string
	var headers []string
	var actionLines []string
	var actionsFile string
	var corpus bool
	var chunk bool
	var chunkTokens, chunkOverlap int
	var blockAssets, blockTrackers bool
	var wasmPaths []string
	var noWASM bool
	cmd := &cobra.Command{
		Use:   "crawl <url>",
		Short: "BFS crawl + extract a site",
		Args: func(cmd *cobra.Command, args []string) error {
			if seedsFile != "" {
				// A file and a positional seed are two sources for one run —
				// contradictory, and settled here so no file is ever opened.
				if status != "" {
					return fail(2, "crawl: --seeds-file and --status are mutually exclusive (--status polls a run and takes no source)")
				}
				if len(args) != 0 {
					return fail(2, "crawl: --seeds-file takes no URL argument (the seeds come from the file)")
				}
				return nil
			}
			if status != "" {
				if len(args) != 0 {
					return fmt.Errorf("crawl: --status takes no URL argument")
				}
				return nil
			}
			if len(args) != 1 {
				return fmt.Errorf("accepts 1 arg(s), received %d", len(args))
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if status != "" {
				return runCrawlStatus(status)
			}
			// Args guarantees exactly one arg unless --seeds-file supplied the
			// seeds instead.
			seedURL := ""
			if len(args) == 1 {
				seedURL = args[0]
			}
			return runCrawl(cmd.Context(), seedURL, crawlCLIOptions{
				Schema: schema, Format: format, Out: out, Resume: resume, SeedsFile: seedsFile,
				MaxPages: maxPages, MaxDepth: maxDepth, Concurrency: concurrency,
				SameHost: sameHost, Rate: rate, IgnoreRobots: ignoreRobots,
				Provider: provider, Model: model, ExporterCmd: exporterCmd,
				PathPrefix: pathPrefix, Include: include, Exclude: exclude,
				AllowSubdomains: allowSubdomains, NoSitemap: noSitemap, Browser: browser,
				Lang: lang, Corpus: corpus, SitemapOnly: sitemapOnly, AutoThrottle: autoThrottle,
				Chunk: chunk, ChunkTokens: chunkTokens, ChunkOverlap: chunkOverlap,
				Vertical: verticalName, Cookies: cookies, Headers: headers, AsProfile: asProfile, Session: sessionDomain, CDP: cdpURL, Render: render,
				BlockAssets: blockAssets, BlockTrackers: blockTrackers,
				Actions: actionLines, ActionsFile: actionsFile,
				WASMTransforms: wasmPaths, NoWASM: noWASM,
			})
		},
	}
	cmd.Flags().StringVar(&schema, "schema", "", "JSON Schema: file path (yaml/json) or a schema-library name (see `magpie schema`; required unless --corpus)")
	cmd.Flags().BoolVar(&corpus, "corpus", false, "schema-less corpus mode: one {url,title,depth,markdown} JSONL record per page with cleaned main-content text; zero LLM calls, no API key (jsonl only; mutually exclusive with --schema)")
	cmd.Flags().StringVar(&format, "format", "jsonl", "jsonl|json|csv|sqlite|xlsx|parquet")
	cmd.Flags().StringVar(&out, "out", "", "output path (default stdout; jsonl/csv/xlsx/parquet are created on the first record, so a run that writes no record leaves an existing file untouched; --format json still writes [] at the end)")
	cmd.Flags().BoolVar(&chunk, "chunk", false, "corpus only: split each page's cleaned markdown into RAG chunks — one {url,title,heading_path,chunk_index,content,tokens,hash} JSONL record per chunk (sections split at ATX headings; a section over the budget becomes several chunks)")
	cmd.Flags().IntVar(&chunkTokens, "chunk-tokens", clean.DefaultChunkTokens, "--chunk: per-chunk budget in tokens (chars/4), > 0")
	cmd.Flags().IntVar(&chunkOverlap, "chunk-overlap", 0, "--chunk: tokens the next chunk re-includes from this one's tail, ≥ 0 (0 = none)")
	cmd.Flags().StringVar(&resume, "resume", "", "resume a checkpointed run_id")
	cmd.Flags().IntVar(&maxPages, "max-pages", 100, "max pages to claim/fetch (counts pages that fed synthesis too); the global budget across all --seeds-file seeds")
	cmd.Flags().IntVar(&maxDepth, "max-depth", 3, "max link depth from seed")
	cmd.Flags().IntVar(&concurrency, "concurrency", 8, "fetch workers")
	cmd.Flags().BoolVar(&sameHost, "same-host", true, "follow only same-host links")
	cmd.Flags().StringVar(&pathPrefix, "path-prefix", "", "only follow links under this path prefix")
	cmd.Flags().StringSliceVar(&include, "include", nil, "comma-separated URL globs to include, e.g. '**/docs/**' (** crosses /, * stays in one segment)")
	cmd.Flags().StringSliceVar(&exclude, "exclude", nil, "comma-separated URL globs to exclude (wins over --include)")
	cmd.Flags().BoolVar(&allowSubdomains, "allow-subdomains", false, "follow links into subdomains of the seed host")
	cmd.Flags().BoolVar(&noSitemap, "no-sitemap", false, "skip sitemap seed expansion")
	cmd.Flags().BoolVar(&sitemapOnly, "sitemap-only", false, "frontier = sitemap URLs only (no seed enqueue, no link-following); contradicts --no-sitemap")
	cmd.Flags().BoolVar(&autoThrottle, "auto-throttle", false, "adaptive per-host pacing: back off ×2 on 429/5xx, decay on success (static path only)")
	cmd.Flags().StringVar(&browser, "browser", "", "TLS-impersonating browser fingerprint: "+fetch.BrowserHelp)
	cmd.Flags().StringVar(&lang, "lang", "", "Accept-Language header value, e.g. fr-CA,fr;q=0.9 (no control characters)")
	cmd.Flags().StringVar(&verticalName, "vertical", "", "zero-LLM typed extractor for every page: auto or a name (`magpie vertical --list`); replaces the selector path")
	cmd.Flags().StringVar(&render, "render", "", "auto|static|browser page fetches: browser forces the browser path for every page; static forbids escalation; any --action implies browser")
	cmd.Flags().StringVar(&cookies, "cookies", "", "raw Cookie header value, e.g. \"a=b; c=d\"")
	cmd.Flags().StringSliceVar(&headers, "header", nil, "raw request header, repeatable: \"Name: value\" (no control characters; wins over profile defaults)")
	cmd.Flags().StringVar(&asProfile, "as", "", "use a saved credential profile (magpie profile save); explicit --cookies/--header win field-by-field")
	cmd.Flags().StringVar(&sessionDomain, "session", "", "use a saved login session domain (see `magpie session ls`); host-scoped, explicit --cookies wins")
	cmd.Flags().StringVar(&cdpURL, "cdp-url", "", "remote browser CDP endpoint (ws://, wss://, http(s)://); overrides MAGPIE_CDP_URL — never launches a local browser")
	cmd.Flags().BoolVar(&blockAssets, "block-assets", false, "refuse image/font/media requests on the browser path (faster renders; browser rendering only)")
	cmd.Flags().BoolVar(&blockTrackers, "block-trackers", false, "refuse known analytics/ad/session-replay tracker requests on the browser path (browser rendering only)")
	cmd.Flags().StringSliceVar(&actionLines, "action", nil, "browser action line, repeatable: "+fetch.ActionVerbsHelp)
	cmd.Flags().StringVar(&actionsFile, "actions", "", "action file: one action per line, # comments, rest-of-line args need no quoting")
	cmd.Flags().StringVar(&status, "status", "", "print a run's status row + pending/inflight/done/errors counts instead of crawling")
	cmd.Flags().StringVar(&seedsFile, "seeds-file", "", "store URL list file: one absolute http(s) URL per line, '-' = stdin; replaces the <url> argument (mutually exclusive); no line-count cap (--max-pages is the global budget across seeds); on --resume, read only so the multi-seed budget warning stays active (seeds are never re-fetched)")
	cmd.Flags().Float64Var(&rate, "rate", 1, "per-host requests/sec")
	cmd.Flags().BoolVar(&ignoreRobots, "ignore-robots", false, "fetch despite robots.txt (prints a warning)")
	cmd.Flags().StringVar(&provider, "provider", "", ProviderHelp)
	cmd.Flags().StringVar(&model, "model", "", "model name")
	// ponytail: argv = strings.Fields (no quoting) — paths with spaces need a wrapper script.
	cmd.Flags().StringVar(&exporterCmd, "exporter-cmd", "", "pipe each record as JSONL to this program's stdin (in addition to --out)")
	cmd.Flags().StringArrayVar(&wasmPaths, "wasm", nil, "WASM transform plugin .wasm path (repeatable; appends after config.yaml wasm_transforms)")
	cmd.Flags().BoolVar(&noWASM, "no-wasm", false, "disable wasm_transforms configured in config.yaml")
	return cmd
}

type crawlCLIOptions struct {
	Schema       string
	Format       string
	Out          string
	Resume       string
	SeedsFile    string
	MaxPages     int
	MaxDepth     int
	Concurrency  int
	SameHost     bool
	Rate         float64
	IgnoreRobots bool
	Provider     string
	Model        string
	ExporterCmd  string
	Corpus       bool
	// Scope bounds; validated inside crawl.Run pre-I/O (ErrBadScope → exit 2).
	PathPrefix      string
	Include         []string
	Exclude         []string
	AllowSubdomains bool
	NoSitemap       bool
	SitemapOnly     bool
	AutoThrottle    bool
	Browser         string
	Lang            string
	// Chunk (corpus only) splits pages into RAG chunks; validated by
	// crawl.ValidateChunk pre-I/O (exit 2).
	Chunk        bool
	ChunkTokens  int
	ChunkOverlap int
	// F-11 parity: vertical dispatch, credential profile, browser inputs.
	Vertical       string
	Cookies        string
	Headers        []string
	AsProfile      string
	Session        string
	CDP            string
	Render         string
	BlockAssets    bool
	BlockTrackers  bool
	Actions        []string
	ActionsFile    string
	WASMTransforms []string
	NoWASM         bool
}

// runCrawlStatus is the CLI twin of the MCP crawl_site run_id poll: the
// run row plus frontier counts. Unknown ids fail handler-locally with
// exit 4 (no exitFor arm — status misses are command-specific usage).
func runCrawlStatus(runID string) error {
	_, db, err := openConfigDB()
	if err != nil {
		return err
	}
	defer closeDB(db)
	info, err := db.GetRun(runID)
	if err != nil {
		return fail(4, "crawl: %v", err)
	}
	pending, inflight, done, errs, serr := db.CrawlStats(runID)
	if serr != nil {
		return serr
	}
	doc, merr := marshalOut(crawlStatusOut{
		RunID: info.RunID, Command: info.Command,
		StartedAt: info.StartedAt, FinishedAt: info.FinishedAt,
		Status: info.Status, PagesOK: info.PagesOK, PagesErr: info.PagesErr,
		Pending: pending, Inflight: inflight, Done: done, Errors: errs,
	}, "crawl")
	if merr != nil {
		return merr
	}
	fmt.Println(doc)
	return nil
}

type crawlStatusOut struct {
	RunID      string `json:"run_id"`
	Command    string `json:"command"`
	StartedAt  string `json:"started_at"`
	FinishedAt string `json:"finished_at,omitempty"`
	Status     string `json:"status"`
	PagesOK    int    `json:"pages_ok"`
	PagesErr   int    `json:"pages_err"`
	Pending    int    `json:"pending"`
	Inflight   int    `json:"inflight"`
	Done       int    `json:"done"`
	Errors     int    `json:"errors"`
}

// readSeedsFile reads one absolute http(s) URL per line ("-" = stdin);
// blanks skipped, every other line validated by its physical line number
// (a bad line is a usage error, exit 2, raised before any fetch).
//
// No total-size or line-count cap, on stdin or files: a seeds file is
// operator input, not an untrusted stream, and thousands of stores is
// the point — batch's --file reader caps stdin at 1 MiB, which silently
// dropped the tail of a long list here. --max-pages is the global budget.
// The per-LINE cap (1 MiB) stays: one over-long line is a loud read error.
func readSeedsFile(path string) ([]string, error) {
	var r io.Reader
	if path == "-" {
		r = os.Stdin
	} else {
		f, err := os.Open(path)
		if err != nil {
			return nil, fmt.Errorf("crawl: read %s: %w", path, err)
		}
		defer func() { _ = f.Close() }() //nolint:errcheck // read-only; close unactionable
		r = f
	}
	var urls []string
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	line := 0
	for sc.Scan() {
		line++
		raw := strings.TrimSpace(sc.Text())
		if raw == "" {
			continue
		}
		if _, ok := parseHTTPURL(raw); !ok {
			return nil, fail(2, "crawl: seeds file line %d: not an absolute http(s) URL", line)
		}
		urls = append(urls, raw)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("crawl: read %s: %w", path, err)
	}
	if len(urls) == 0 {
		return nil, fail(2, "crawl: seeds file %s: no URLs", path)
	}
	return urls, nil
}

// parseHTTPURL accepts an absolute http(s) URL with a host — the CLI's
// one rule for "a web origin" (seed lines, the shopify store argument).
func parseHTTPURL(raw string) (*url.URL, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, false
	}
	return u, true
}

// crawlInputs are what runCrawl's pre-I/O gate produced — the resolved
// config, the seeds, the merged action lines, the profile-resolved
// cookies/headers, the provider/model/key, the loaded schema and whether
// the run is keyless — so nothing is read or resolved twice.
type crawlInputs struct {
	cfg                  config.Config
	seeds                []string
	actions              []string
	cookies              string
	headers              []string
	provider, model, key string
	sch                  *extract.Schema
	keyless              bool
}

// validateCrawl is crawl's pre-I/O gate, everything before the cache DB
// opens: the corpus/schema/chunk/format/sitemap rules, the seeds file, the
// action lines, the saved profile, scrape.ValidateOptions, the schema and
// the provider credentials. Shared by runCrawl and `magpie run` (whose
// --dry-run stops here — every step is local: files, env, the keyring).
func validateCrawl(o crawlCLIOptions) (crawlInputs, error) {
	var in crawlInputs
	cfg, err := resolveConfig()
	if err != nil {
		return in, err
	}
	if o.Schema != "" {
		cfg.Schema = o.Schema
	}
	if o.Format != "" {
		cfg.Format = o.Format
	}
	if o.Out != "" {
		cfg.Out = o.Out
	}
	if o.Corpus {
		if cfg.Schema != "" {
			return in, fail(2, "crawl: --corpus and --schema are mutually exclusive")
		}
		if err := crawl.ValidateCorpus(true, cfg.Format); err != nil {
			return in, fail(2, "%v", err)
		}
		cfg.Format = "jsonl"
	} else if cfg.Schema == "" {
		return in, fail(2, "crawl: --schema is required")
	}
	if err := crawl.ValidateChunk(o.Corpus, o.Chunk, o.ChunkTokens, o.ChunkOverlap); err != nil {
		return in, fail(2, "%v", err)
	}
	switch cfg.Format {
	case "jsonl", "json", "csv", "sqlite", "xlsx", "parquet":
	default:
		return in, fail(2, "crawl: --format must be jsonl|json|csv|sqlite|xlsx|parquet")
	}
	// Pure option contradiction: fails before credential resolution.
	if err := crawl.ValidateSitemapOnly(o.SitemapOnly, o.NoSitemap); err != nil {
		return in, fail(2, "%v", err)
	}
	// Multi-seed mode: the file replaces the <url> argument (Args enforces
	// the either/or). Read and validated here, pre-I/O, like every other
	// input; on --resume it is still read, and crawl.Run consults it only for
	// the multi-seed budget-warning gate (seeds are never re-fetched).
	var seeds []string
	if o.SeedsFile != "" {
		var serr error
		if seeds, serr = readSeedsFile(o.SeedsFile); serr != nil {
			return in, serr
		}
	}
	provider := cfg.ExtractProvider
	if o.Provider != "" {
		provider = o.Provider
	}
	model := cfg.Model
	if o.Model != "" {
		model = o.Model
	}
	// Action file lines run first, then inline --action lines in flag
	// order (scrape's proxy-file precedent for the file format).
	var actions []string
	if o.ActionsFile != "" {
		lines, err := readActionLines(o.ActionsFile)
		if err != nil {
			return in, err
		}
		actions = append(actions, lines...)
	}
	actions = append(actions, o.Actions...)
	// The saved-profile override: explicit --cookies/--header win field-by-field.
	cookies, headers, perr := resolveProfile(o.AsProfile, o.Cookies, o.Headers)
	if perr != nil {
		return in, fail(2, "%v", perr)
	}
	// Pre-I/O, ONE validation site (scrape owns the switches): fingerprint,
	// lang, vertical, actions, headers, CDP, render — exit 2, never a fetch.
	if err := scrape.ValidateOptions(scrape.Options{Browser: o.Browser, Lang: o.Lang, Vertical: o.Vertical, Render: o.Render,
		BlockAssets: o.BlockAssets, BlockTrackers: o.BlockTrackers,
		Actions: actions, Headers: headers, CDP: o.CDP}); err != nil {
		return in, err
	}
	// Corpus mode and an explicit --vertical are keyless: no provider/API-key
	// resolution, no extractor wiring — Run never calls the extractor (a
	// typed extractor replaces the LLM for every page). "auto" still needs
	// the key: a page no vertical claims falls back to the LLM.
	keyless := o.Corpus || (o.Vertical != "" && o.Vertical != "auto")
	var key string
	var sch *extract.Schema
	if !o.Corpus {
		var lerr error
		sch, lerr = loadSchemaRef(cfg.Schema)
		if lerr != nil {
			return in, lerr
		}
	}
	if !keyless {
		key = cfg.APIKey(provider)
		if err := preflightProviderAuth(provider, key); err != nil {
			return in, err
		}
		if strings.EqualFold(provider, "ollama") {
			if _, err := scrape.ResolveOllamaHost(cfg.OllamaHost); err != nil {
				return in, err
			}
		}
	}
	if o.ExporterCmd != "" {
		cfg.ExporterCmd = o.ExporterCmd
	}
	return crawlInputs{cfg: cfg, seeds: seeds, actions: actions, cookies: cookies, headers: headers,
		provider: provider, model: model, key: key, sch: sch, keyless: keyless}, nil
}

func runCrawl(ctx context.Context, seedURL string, o crawlCLIOptions) error {
	in, err := validateCrawl(o)
	if err != nil {
		return err
	}
	cfg, seeds, actions, cookies, headers, provider, model, key, sch, keyless :=
		in.cfg, in.seeds, in.actions, in.cookies, in.headers, in.provider, in.model, in.key, in.sch, in.keyless

	if o.IgnoreRobots {
		fmt.Fprintln(os.Stderr, "WARNING: --ignore-robots set; fetching despite robots.txt")
	}

	db, err := openCmdDB(cfg)
	if err != nil {
		return err
	}
	defer closeDB(db)

	runID := o.Resume
	resuming := runID != ""
	if !resuming {
		runID = store.NewRunID()
	}
	var ex extract.Extractor
	var propose selector.ProposeFunc
	if !keyless {
		ex, propose, err = wireExtractor(provider, key, model, sch, db, runID, cfg)
		if err != nil {
			return err
		}
	}

	ctx, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()

	// Subprocess exporter tee: records flow to --out AND the child stdin.
	// The exporter is a copy — its failure warns (exit 4) but never blocks
	// the primary sink. Spawned after the NotifyContext swap: the closure
	// captures the ctx VARIABLE, so spawning must follow the last write
	// (go-statement ordering is the happens-before edge).
	var exportCh chan map[string]any
	var exportDone chan error
	var onRecord func(map[string]any)
	if cfg.ExporterCmd != "" {
		argv := strings.Fields(cfg.ExporterCmd)
		exp := &pluginExec.Exporter{Cmd: argv}
		exportCh = make(chan map[string]any, 1000)
		exportDone = make(chan error, 1)
		go func() { exportDone <- exp.Export(ctx, exportCh) }()
		onRecord = func(r map[string]any) { exportCh <- r }
	}

	res, err := crawl.Run(ctx, crawl.Options{
		SeedURL: seedURL, Seeds: seeds, Schema: sch, MaxPages: o.MaxPages, MaxDepth: o.MaxDepth,
		SameHost: o.SameHost, FetchWorkers: o.Concurrency, Rate: o.Rate,
		PathPrefix: o.PathPrefix, Include: o.Include, Exclude: o.Exclude,
		AllowSubdomains: o.AllowSubdomains, NoSitemap: o.NoSitemap,
		SitemapOnly: o.SitemapOnly, AutoThrottle: o.AutoThrottle,
		Format: cfg.Format, Out: cfg.Out, RunID: runID,
		Resume: resuming, ResumeID: o.Resume, IgnoreRobots: o.IgnoreRobots,
		Browser: o.Browser, Lang: o.Lang, Corpus: o.Corpus,
		Chunk: o.Chunk, ChunkTokens: o.ChunkTokens, ChunkOverlap: o.ChunkOverlap,
		Vertical: o.Vertical, Cookies: cookies, Session: o.Session, Headers: headers, CDP: o.CDP, Render: o.Render,
		BlockAssets: o.BlockAssets, BlockTrackers: o.BlockTrackers, Actions: actions,
		Provider: provider, Model: model, MaxCost: cfg.MaxCost,
		DB: db, Extractor: ex, Propose: propose, OnRecord: onRecord,
		WASMTransforms: resolveWASMTransforms(cfg.WASMTransforms, o.WASMTransforms, o.NoWASM),
	})
	if !resuming && projectID != "" {
		if res.RunID != "" {
			tagRunProject(db, res.RunID)
		} else if _, gerr := db.GetRun(runID); gerr == nil {
			tagRunProject(db, runID)
		}
	}
	if exportCh != nil {
		close(exportCh)
		if exportErr := <-exportDone; exportErr != nil {
			fmt.Fprintf(os.Stderr, "WARNING: exporter: %v\n", exportErr)
			if err == nil && res.Records > 0 && res.PagesErr == 0 {
				return fail(4, "crawl: exporter failed: %v", exportErr)
			}
		}
	}
	if err != nil {
		// Typed crawl errors map in exitFor: robots → 5, ceiling → 6,
		// scope/SSRF → 2.
		return err
	}
	if !core.JSONLogging() {
		fmt.Fprintf(os.Stderr, "crawl: run_id=%s pages_ok=%d pages_err=%d records=%d duplicates=%d\n", res.RunID, res.PagesOK, res.PagesErr, res.Records, res.Duplicates)
	}
	if res.Records == 0 {
		return fail(3, "crawl: no records extracted")
	}
	if res.PagesErr > 0 {
		return fail(4, "crawl: partial success (%d pages errored)", res.PagesErr)
	}
	return nil
}

// wireExtractor builds the per-run LLM extractor and the selector-proposal
// step (synthesis) — one cohesive unit: both exist only in extracted mode,
// and corpus mode passes nil/nil all the way to crawl.Run.
func wireExtractor(provider, key, model string, sch *extract.Schema, db *store.DB, runID string, cfg config.Config) (extract.Extractor, selector.ProposeFunc, error) {
	ex, err := newExtractor(provider, key, model, sch, db, runID, cfg)
	if err != nil {
		return nil, nil, err
	}
	propose := func(pctx context.Context, fields []string, trimmed string) (map[string]string, error) {
		props := map[string]any{}
		for _, f := range fields {
			props[f] = map[string]any{"type": "string"}
		}
		raw, merr := json.Marshal(map[string]any{
			"type": "object", "properties": props,
			"required": fields, "additionalProperties": false,
		})
		if merr != nil {
			return nil, merr
		}
		asch, merr := extract.ParseSchema(raw)
		if merr != nil {
			return nil, merr
		}
		pex, err := newExtractor(provider, key, model, asch, db, runID, cfg)
		if err != nil {
			return nil, err
		}
		if cerr := scrape.CheckCostCeiling(db, runID, provider, model, trimmed, cfg.MaxCost); cerr != nil {
			return nil, cerr
		}
		res, xerr := pex.Extract(pctx, extract.ExtractInput{
			Markdown: "Propose one CSS selector per required field that extracts its value from the page below.\n\n" + trimmed,
			Schema:   asch, Purpose: "synth",
		})
		if xerr != nil {
			return nil, xerr
		}
		out := map[string]string{}
		for _, f := range fields {
			if v, ok := res.Record[f].(string); ok && v != "" {
				out[f] = v
			}
		}
		return out, nil
	}
	return ex, propose, nil
}
