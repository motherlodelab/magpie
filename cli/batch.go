package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/config"
	"github.com/motherlodelab/magpie/crawl"
	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/scrape"
	"github.com/motherlodelab/magpie/store"

	"github.com/spf13/cobra"
)

func newBatchCmd() *cobra.Command {
	var file, format, render, profile, cookies, browser, lang, schema, verticalName, asProfile, sessionDomain, cdpURL, out, provider, model string
	var concurrency int
	var include, exclude, headers []string
	var onlyMainContent bool
	var wasmPaths []string
	var noWASM bool
	cmd := &cobra.Command{
		Use:   "batch [urls...]",
		Short: "Scrape many URLs with bounded concurrency (markdown or records)",
		Long: `Scrape many URLs in one call, streaming one record per URL as it
finishes (no URL cap; --format json buffers). Without --schema/--vertical
each record is {url,ok,title,markdown} and a bad URL is {ok:false,error} —
never a whole-batch failure. With --schema (or --vertical) every page's
extracted records stream in crawl's formats (jsonl|json|csv|sqlite) and
per-URL errors go to stderr. Zero LLM unless a schema needs it.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runBatch(cmd.Context(), args, batchOptions{
				File: file, Format: format, Concurrency: concurrency, Out: out,
				Render: render, Profile: profile, Cookies: cookies, Browser: browser, Lang: lang,
				Include: include, Exclude: exclude, OnlyMainContent: onlyMainContent,
				Schema: schema, Vertical: verticalName, Headers: headers, AsProfile: asProfile, Session: sessionDomain, CDP: cdpURL,
				Provider: provider, Model: model,
				WASMTransforms: wasmPaths, NoWASM: noWASM,
			})
		},
	}
	cmd.Flags().StringVar(&file, "file", "", "URL list file, one per line (- = stdin); no line-count cap")
	cmd.Flags().StringVar(&format, "format", "jsonl", "jsonl|json (markdown mode) or jsonl|json|csv|sqlite (with --schema/--vertical)")
	cmd.Flags().IntVar(&concurrency, "concurrency", scrape.DefaultBatchConcurrency, "max parallel scrapes")
	cmd.Flags().StringVar(&render, "render", "", "auto|static|browser")
	cmd.Flags().StringVar(&profile, "profile", "", "request header bundle: default|chrome|firefox|safari|edge|ios|chrome_android")
	cmd.Flags().StringVar(&cookies, "cookies", "", "raw Cookie header value")
	cmd.Flags().StringVar(&browser, "browser", "", "TLS-impersonating browser fingerprint: "+fetch.BrowserHelp)
	cmd.Flags().StringVar(&lang, "lang", "", "Accept-Language header value, e.g. fr-CA,fr;q=0.9")
	cmd.Flags().StringSliceVar(&include, "include", nil, "comma-separated CSS selectors: scrape only matching subtrees")
	cmd.Flags().StringSliceVar(&exclude, "exclude", nil, "comma-separated CSS selectors: drop matching nodes")
	cmd.Flags().BoolVar(&onlyMainContent, "only-main-content", false, "main-content only")
	cmd.Flags().StringVar(&schema, "schema", "", "JSON Schema: file path (yaml/json) or a schema-library name (see `magpie schema`) — records mode")
	cmd.Flags().StringVar(&provider, "provider", "", ProviderHelp)
	cmd.Flags().StringVar(&model, "model", "", "model name")
	cmd.Flags().StringVar(&verticalName, "vertical", "", "zero-LLM typed extractor: auto or a name (`magpie vertical --list`) — records mode")
	cmd.Flags().StringVar(&asProfile, "as", "", "use a saved credential profile (magpie profile save); explicit --cookies/--header win field-by-field")
	cmd.Flags().StringVar(&sessionDomain, "session", "", "use a saved login session domain (see `magpie session ls`); host-scoped, explicit --cookies wins")
	cmd.Flags().StringSliceVar(&headers, "header", nil, "raw request header, repeatable: \"Name: value\" (no control characters; wins over profile defaults)")
	cmd.Flags().StringVar(&cdpURL, "cdp-url", "", "remote browser CDP endpoint (ws://, wss://, http(s)://); overrides MAGPIE_CDP_URL — never launches a local browser")
	cmd.Flags().StringVar(&out, "out", "", "output path (default stdout)")
	cmd.Flags().StringArrayVar(&wasmPaths, "wasm", nil, "WASM transform plugin .wasm path (repeatable; appends after config.yaml wasm_transforms)")
	cmd.Flags().BoolVar(&noWASM, "no-wasm", false, "disable wasm_transforms configured in config.yaml")
	return cmd
}

type batchOptions struct {
	File            string
	Format          string
	Concurrency     int
	Out             string
	Render          string
	Profile         string
	Browser         string
	Cookies         string
	Lang            string
	Include         []string
	Exclude         []string
	OnlyMainContent bool
	Schema          string
	Vertical        string
	Headers         []string
	AsProfile       string
	Session         string
	CDP             string
	Provider        string
	Model           string
	WASMTransforms  []string
	NoWASM          bool
}

// batchInputs are what runBatch's pre-I/O gate produced — the resolved
// config, the full URL list (args plus --file), the profile-resolved
// cookies/headers and the mode — so nothing is read or resolved twice.
type batchInputs struct {
	cfg        config.Config
	urls       []string
	format     string // o.Format, or jsonl
	cookies    string
	headers    []string
	extraction bool // --schema or --vertical: records mode
}

// validateBatch is batch's pre-I/O gate: the --file read, the URL list,
// --concurrency, the format (and its schema/vertical requirement), the
// saved profile, then scrape.ValidateOptions. Shared by runBatch and
// `magpie run` (whose --dry-run stops here).
func validateBatch(urls []string, o batchOptions) (batchInputs, error) {
	var in batchInputs
	cfg, err := resolveConfig()
	if err != nil {
		return in, err
	}
	if o.File != "" {
		more, err := readURLFile(o.File)
		if err != nil {
			return in, err
		}
		urls = append(urls, more...)
	}
	// Input validation fails pre-I/O, before any fetch or DB row.
	if len(urls) == 0 {
		return in, fail(2, "batch: at least one URL is required (args or --file)")
	}
	if o.Concurrency <= 0 {
		return in, fail(2, "batch: --concurrency %d must be positive", o.Concurrency)
	}
	format := o.Format
	if format == "" {
		format = "jsonl"
	}
	extraction := o.Schema != "" || o.Vertical != ""
	switch format {
	case "jsonl", "json":
	case "csv", "sqlite":
		if !extraction {
			return in, fail(2, "batch: --format %s needs --schema or --vertical (records to write)", format)
		}
	default:
		return in, fail(2, "batch: --format %q must be jsonl|json|csv|sqlite", o.Format)
	}
	cookies, headers, perr := resolveProfile(o.AsProfile, o.Cookies, o.Headers)
	if perr != nil {
		return in, fail(2, "%v", perr)
	}
	if err := scrape.ValidateOptions(scrape.Options{Browser: o.Browser, Lang: o.Lang, Vertical: o.Vertical, Render: o.Render, Headers: headers, CDP: o.CDP}); err != nil {
		return in, err
	}
	if o.Schema != "" && strings.EqualFold(cfg.ExtractProvider, "ollama") {
		if _, err := scrape.ResolveOllamaHost(cfg.OllamaHost); err != nil {
			return in, err
		}
	}
	return batchInputs{cfg: cfg, urls: urls, format: format, cookies: cookies, headers: headers, extraction: extraction}, nil
}

// runBatch streams one record per URL as it finishes. Two modes: markdown
// (no --schema/--vertical: today's {url,ok,title,markdown} items, jsonl|json)
// and records (--schema or --vertical: {url,extracted} per record in
// crawl's formats through the crawl record writer — csv/sqlite need it).
// The 100-URL cap stays on the MCP path (scrape.Batch); the CLI has none.
func runBatch(ctx context.Context, urls []string, o batchOptions) error {
	in, err := validateBatch(urls, o)
	if err != nil {
		return err
	}
	cfg, urls, cookies, headers, format, extraction := in.cfg, in.urls, in.cookies, in.headers, in.format, in.extraction

	db, err := openCmdDB(cfg)
	if err != nil {
		return err
	}
	defer closeDB(db)

	// Markdown mode: today's item shape, one line per finished URL.
	if !extraction {
		out := io.Writer(os.Stdout)
		if o.Out != "" {
			f, err := os.Create(o.Out)
			if err != nil {
				return fmt.Errorf("batch: create out: %w", err)
			}
			defer func() { _ = f.Close() }() //nolint:errcheck // output file; close failure unactionable
			out = f
		}
		return runBatchMarkdown(ctx, db, cfg, urls, o, out, format)
	}

	// Records mode: {url, extracted} per record through the crawl writer
	// (its lazy --out contract: created on the first record).
	var sch *extract.Schema
	if o.Schema != "" {
		var lerr error
		sch, lerr = loadSchemaRef(o.Schema)
		if lerr != nil {
			return lerr
		}
		provider := cfg.ExtractProvider
		if o.Provider != "" {
			provider = o.Provider
		}
		if err := preflightProviderAuth(provider, cfg.APIKey(provider)); err != nil {
			return err
		}
	}
	// The provider/model flags override the config for the extractor wiring.
	if o.Provider != "" {
		cfg.ExtractProvider = o.Provider
	}
	if o.Model != "" {
		cfg.Model = o.Model
	}
	rw, err := crawl.NewRecordWriter(o.Out, format, sch, db, store.NewRunID())
	if err != nil {
		return err
	}
	defer func() {
		if cerr := rw.Close(); cerr != nil {
			fmt.Fprintf(os.Stderr, "warning: batch: close output: %v\n", cerr)
		}
	}()
	opts := scrape.BatchOptions{
		Concurrency: o.Concurrency, Render: o.Render, Profile: o.Profile,
		Browser: o.Browser, Cookies: cookies, Session: o.Session, Lang: o.Lang, Headers: headers, CDP: o.CDP,
		Scope:  clean.Scope{Include: o.Include, Exclude: o.Exclude, OnlyMainContent: o.OnlyMainContent},
		Schema: sch, Vertical: o.Vertical,
		Provider: cfg.ExtractProvider, Model: cfg.Model, MaxCost: cfg.MaxCost,
		WASMTransforms: resolveWASMTransforms(cfg.WASMTransforms, o.WASMTransforms, o.NoWASM),
	}
	// Counters the concurrent sink bumps (BatchStream calls it from the
	// worker goroutines).
	var okURLs, errs atomic.Int64
	deps := scrapeDeps(db, cfg)
	sink := func(it scrape.BatchItem) {
		tagRunProject(db, it.RunID)
		if !it.OK {
			errs.Add(1)
			fmt.Fprintf(os.Stderr, "batch: %s: %s\n", it.URL, it.Error)
			return
		}
		okURLs.Add(1)
		recs := it.Records
		if len(recs) == 0 && it.Extracted != nil {
			recs = []map[string]any{it.Extracted}
		}
		for _, rec := range recs {
			if _, werr := rw.Write(it.URL, rec); werr != nil {
				fmt.Fprintf(os.Stderr, "batch: write %s: %v\n", it.URL, werr)
			}
		}
	}
	if err := scrape.BatchStream(ctx, deps, urls, opts, sink); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "batch: urls=%d ok=%d errors=%d records=%d\n", len(urls), okURLs.Load(), errs.Load(), rw.Count())
	return nil
}

// runBatchMarkdown is the markdown-only mode: one item per finished URL
// (jsonl), or the buffered {"results":[…]} array (json).
func runBatchMarkdown(ctx context.Context, db *store.DB, cfg config.Config, urls []string, o batchOptions, out io.Writer, format string) error {
	var mu sync.Mutex
	var results []scrape.BatchItem
	enc := json.NewEncoder(out)
	sink := func(it scrape.BatchItem) {
		tagRunProject(db, it.RunID)
		mu.Lock()
		defer mu.Unlock()
		if format == "json" {
			results = append(results, it)
			return
		}
		_ = enc.Encode(it) //nolint:errcheck // a batch item always marshals; write errors surface at close
	}
	opts := scrape.BatchOptions{
		Concurrency: o.Concurrency, Render: o.Render, Profile: o.Profile,
		Browser: o.Browser, Cookies: o.Cookies, Session: o.Session, Lang: o.Lang,
		Scope:          clean.Scope{Include: o.Include, Exclude: o.Exclude, OnlyMainContent: o.OnlyMainContent},
		WASMTransforms: resolveWASMTransforms(cfg.WASMTransforms, o.WASMTransforms, o.NoWASM),
	}
	if err := scrape.BatchStream(ctx, scrapeDeps(db, cfg), urls, opts, sink); err != nil {
		return err
	}
	if format == "json" {
		doc, merr := marshalOut(map[string]any{"results": results}, "batch")
		if merr != nil {
			return merr
		}
		_, _ = fmt.Fprintln(out, doc) //nolint:errcheck // output write; a batch run reports errors per URL
	}
	return nil
}

// readURLFile reads one URL per line ("-" = stdin); blanks skipped.
func readURLFile(path string) ([]string, error) {
	var r io.Reader
	if path == "-" {
		r = io.LimitReader(os.Stdin, 1<<20)
	} else {
		f, err := os.Open(path)
		if err != nil {
			return nil, fmt.Errorf("batch: read %s: %w", path, err)
		}
		defer func() { _ = f.Close() }() //nolint:errcheck // read-only; close unactionable
		r = f
	}
	var urls []string
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		if line := strings.TrimSpace(sc.Text()); line != "" {
			urls = append(urls, line)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("batch: read %s: %w", path, err)
	}
	return urls, nil
}
