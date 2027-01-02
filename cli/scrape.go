package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/config"
	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/scrape"

	"github.com/spf13/cobra"
)

func newScrapeCmd() *cobra.Command {
	var schema, render, provider, model, out, format string
	var noCache bool
	var pageFormat, headerProfile, cookies, browser, viewport string
	var include, exclude []string
	var onlyMainContent bool
	var verticalName string
	var actionLines []string
	var actionsFile, lang string
	var captureXHR []string
	var suggestAPI bool
	var cdpURL string
	var headers []string
	var asProfile, sessionDomain string
	var blockAssets, blockTrackers, fullPage bool
	var vision bool
	var visionPages int
	var wasmPaths []string
	var noWASM bool
	cmd := &cobra.Command{
		Use:   "scrape <url>",
		Short: "Fetch → clean → extract a single URL",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			// Action file lines run first, then inline --action lines in
			// flag order (proxy-file precedent for the file format).
			var actions []string
			if actionsFile != "" {
				lines, err := readActionLines(actionsFile)
				if err != nil {
					return err
				}
				actions = append(actions, lines...)
			}
			actions = append(actions, actionLines...)
			cookies, headers, perr := resolveProfile(asProfile, cookies, headers)
			if perr != nil {
				return fail(2, "%v", perr)
			}
			return runScrape(cmd.Context(), args[0], scrapeOptions{
				Schema: schema, Render: render, Provider: provider, Model: model,
				Out: out, Format: format, NoCache: noCache,
				PageFormat: pageFormat, Include: include, Exclude: exclude,
				OnlyMainContent: onlyMainContent, HeaderProfile: headerProfile, Cookies: cookies, Session: sessionDomain,
				Browser: browser, Vertical: verticalName, Viewport: viewport,
				Actions: actions, Lang: lang,
				Headers:    headers,
				CaptureXHR: captureXHR, CDP: cdpURL,
				SuggestAPI:  suggestAPI,
				BlockAssets: blockAssets, BlockTrackers: blockTrackers, FullPage: fullPage,
				Vision: vision, VisionPages: visionPages,
				WASMTransforms: wasmPaths, NoWASM: noWASM,
			})
		},
	}
	cmd.Flags().StringVar(&schema, "schema", "", "JSON Schema: file path (yaml/json) or a schema-library name (see `magpie schema`)")
	cmd.Flags().StringVar(&render, "render", "", "auto|static|browser")
	cmd.Flags().StringVar(&provider, "provider", "", ProviderHelp)
	cmd.Flags().StringVar(&model, "model", "", "model name")
	cmd.Flags().StringVar(&out, "out", "", "output path (default stdout)")
	cmd.Flags().StringVar(&format, "format", "", "json|jsonl (csv|sqlite are crawl and batch formats)")
	cmd.Flags().BoolVar(&noCache, "no-cache", false, "bypass selector cache")
	cmd.Flags().StringVar(&pageFormat, "page-format", "", "page output format: markdown|llm|text|json|html|raw|screenshot|tables|links|highlights")
	cmd.Flags().StringSliceVar(&include, "include", nil, "comma-separated CSS selectors: scrape only matching subtrees")
	cmd.Flags().StringSliceVar(&exclude, "exclude", nil, "comma-separated CSS selectors: drop matching nodes")
	cmd.Flags().BoolVar(&onlyMainContent, "only-main-content", false, "main-content only (trafilatura already does this)")
	cmd.Flags().StringVar(&headerProfile, "header-profile", "", "request header bundle: default|chrome|firefox|safari|edge|ios|chrome_android")
	cmd.Flags().StringVar(&cookies, "cookies", "", "raw Cookie header value, e.g. \"a=b; c=d\"")
	cmd.Flags().StringVar(&browser, "browser", "", "TLS-impersonating browser fingerprint: "+fetch.BrowserHelp)
	cmd.Flags().StringVar(&viewport, "viewport", "", "screenshot viewport WxH, e.g. 1280x800 (page-format screenshot only)")
	cmd.Flags().StringVar(&verticalName, "vertical", "", "zero-LLM typed extractor: auto or a name (default off; `magpie vertical --list` in Phase C)")
	cmd.Flags().StringSliceVar(&actionLines, "action", nil, "browser action line, repeatable: "+fetch.ActionVerbsHelp)
	cmd.Flags().StringVar(&actionsFile, "actions", "", "action file: one action per line, # comments, rest-of-line args need no quoting")
	cmd.Flags().StringVar(&lang, "lang", "", "Accept-Language header value, e.g. fr-CA,fr;q=0.9 (no control characters)")
	cmd.Flags().StringSliceVar(&headers, "header", nil, "raw request header, repeatable: \"Name: value\" (no control characters; wins over profile defaults)")
	cmd.Flags().StringVar(&asProfile, "as", "", "use a saved credential profile (magpie profile save); explicit --cookies/--header win field-by-field")
	cmd.Flags().StringVar(&sessionDomain, "session", "", "use a saved login session domain (see `magpie session ls`); host-scoped, explicit --cookies wins")
	cmd.Flags().StringSliceVar(&captureXHR, "capture-xhr", nil, "Go regexp: capture matching XHR/fetch response bodies (repeatable; browser rendering only)")
	cmd.Flags().BoolVar(&suggestAPI, "suggest-api", false, "rank XHR/fetch responses and suggest the JSON API endpoints behind the page (browser rendering only)")
	cmd.Flags().StringVar(&cdpURL, "cdp-url", "", "remote browser CDP endpoint (ws://, wss://, http(s)://); overrides MAGPIE_CDP_URL — never launches a local browser")
	cmd.Flags().BoolVar(&blockAssets, "block-assets", false, "refuse image/font/media requests on the browser path (faster, lighter renders; browser rendering only)")
	cmd.Flags().BoolVar(&blockTrackers, "block-trackers", false, "refuse known analytics/ad/session-replay tracker requests on the browser path (browser rendering only)")
	cmd.Flags().BoolVar(&fullPage, "full-page", false, "the screenshot action verb captures the whole scrollable page, not the viewport (--page-format screenshot is always full-page)")
	cmd.Flags().BoolVar(&vision, "vision", false, "opt-in multimodal vision extraction (captures screenshot for web pages or rasterizes PDF pages; requires --schema)")
	cmd.Flags().IntVar(&visionPages, "vision-pages", 0, "max PDF pages to rasterize under --vision (default 5, range 1..20)")
	cmd.Flags().StringArrayVar(&wasmPaths, "wasm", nil, "WASM transform plugin .wasm path (repeatable; appends after config.yaml wasm_transforms)")
	cmd.Flags().BoolVar(&noWASM, "no-wasm", false, "disable wasm_transforms configured in config.yaml")
	return cmd
}

// readActionLines reads a proxy-file-style action file: one action per
// line; blanks and # comments are skipped by the parser but kept here so
// inline line numbers stay aligned with the file.
func readActionLines(path string) ([]string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fail(2, "read actions file: %v", err)
	}
	return strings.Split(string(raw), "\n"), nil
}

type scrapeOptions struct {
	Schema   string
	Render   string
	Provider string
	Model    string
	Out      string
	Format   string
	NoCache  bool
	// PageFormat is flag-only: it must never enter config.Config.Format,
	// which crawl validates as jsonl|json|csv|sqlite.
	PageFormat      string
	Include         []string
	Exclude         []string
	OnlyMainContent bool
	HeaderProfile   string
	Cookies         string
	Session         string
	Browser         string
	Viewport        string
	// Vertical is flag-only (auto|name, default off): validated pre-I/O.
	Vertical string
	// Actions are browser action lines (file first, then inline) and Lang
	// the Accept-Language override; both validated pre-I/O by scrape.
	Actions []string
	Lang    string
	// CaptureXHR patterns and CDP endpoint; both validated pre-I/O by
	// scrape.ValidateOptions (render=static + capture-xhr rejected).
	CaptureXHR []string
	CDP        string
	// SuggestAPI ranks the page's XHR/fetch JSON responses as endpoint
	// suggestions; validated pre-I/O by scrape.ValidateOptions too
	// (render=static rejected).
	SuggestAPI bool
	// Headers are raw "Name: value" request headers (--header,
	// repeatable); validated pre-I/O by scrape.ValidateOptions.
	Headers []string
	// BlockAssets and FullPage ride the browser path (scrape.ValidateOptions
	// rejects block-assets under render=static).
	BlockAssets    bool
	BlockTrackers  bool
	FullPage       bool
	Vision         bool
	VisionPages    int
	WASMTransforms []string
	NoWASM         bool
}

// validateScrape is scrape's pre-I/O gate: the resolved config (format
// included), then scrape.ValidateOptions. Shared by runScrape and `magpie
// run` (whose --dry-run stops here); it returns the config the run
// proceeds with, so nothing is resolved twice.
func validateScrape(o scrapeOptions) (config.Config, error) {
	cfg, err := resolveConfig()
	if err != nil {
		return config.Config{}, err
	}
	applyScrapeFlags(&cfg, o)

	if cfg.Format == "" {
		cfg.Format = "json"
	}
	if cfg.Format != "json" && cfg.Format != "jsonl" {
		return config.Config{}, fail(2, "format %q must be json|jsonl", cfg.Format)
	}
	// One validation site (scrape owns the switches): render, page format,
	// browser fingerprint, vertical name, actions, lang — all pre-I/O,
	// exit 2 via exitFor.
	if err := scrape.ValidateOptions(scrape.Options{
		Render: cfg.Render, PageFormat: o.PageFormat,
		Provider: cfg.ExtractProvider, OllamaHost: cfg.OllamaHost,
		Browser: o.Browser, Vertical: o.Vertical,
		Actions: o.Actions, Lang: o.Lang,
		Headers:    o.Headers,
		CaptureXHR: o.CaptureXHR, CDP: o.CDP,
		SuggestAPI: o.SuggestAPI, BlockAssets: o.BlockAssets, BlockTrackers: o.BlockTrackers,
		Vision: o.Vision && cfg.Schema == "", MaxVisionPages: o.VisionPages,
	}); err != nil {
		return config.Config{}, err
	}
	if o.Vision && o.PageFormat == "screenshot" {
		return config.Config{}, scrape.ValidateOptions(scrape.Options{Vision: true, PageFormat: o.PageFormat})
	}
	return cfg, nil
}

func runScrape(ctx context.Context, rawURL string, o scrapeOptions) error {
	cfg, err := validateScrape(o)
	if err != nil {
		return err
	}

	db, err := openCmdDB(cfg)
	if err != nil {
		return err
	}
	defer closeDB(db)

	provider := cfg.ExtractProvider
	if o.Provider != "" {
		provider = o.Provider
	}
	model := cfg.Model
	if o.Model != "" {
		model = o.Model
	}

	var sch *extract.Schema
	if cfg.Schema != "" {
		sch, err = loadSchemaRef(cfg.Schema)
		if err != nil {
			return err
		}
	}

	res, err := scrape.Run(ctx, scrapeDeps(db, cfg), rawURL, scrape.Options{
		Schema: sch, Render: cfg.Render, Provider: provider, Model: model,
		OllamaHost: cfg.OllamaHost,
		MaxCost:    cfg.MaxCost, UseCache: !cfg.NoCache,
		PageFormat: o.PageFormat,
		Scope:      clean.Scope{Include: o.Include, Exclude: o.Exclude, OnlyMainContent: o.OnlyMainContent},
		Profile:    o.HeaderProfile, Cookies: o.Cookies, Session: o.Session, Browser: o.Browser,
		Vertical: o.Vertical, Viewport: o.Viewport,
		Actions: o.Actions, Lang: o.Lang,
		Headers:    o.Headers,
		CaptureXHR: o.CaptureXHR, CDP: o.CDP,
		SuggestAPI:  o.SuggestAPI,
		BlockAssets: o.BlockAssets, BlockTrackers: o.BlockTrackers, FullPage: o.FullPage,
		Vision: o.Vision, MaxVisionPages: o.VisionPages,
		OCRCmd: cfg.OCRCmd, PDFRasterCmd: cfg.PDFRasterCmd,
		WASMTransforms: resolveWASMTransforms(cfg.WASMTransforms, o.WASMTransforms, o.NoWASM),
	})
	tagRunProject(db, res.RunID)
	if err != nil {
		printSuggestHints(res, err)
		return keyHint(err, provider) // exitFor owns the code mapping
	}
	// Screenshot owns its whole output contract in one place: --out
	// writes the raw PNG; without it the base64 rides in a JSON envelope
	// (same shape the MCP tool returns) — never silently dropped.
	if o.PageFormat == "screenshot" {
		if cfg.Out != "" {
			if err := os.WriteFile(cfg.Out, res.ScreenshotPNG, 0o644); err != nil {
				return fmt.Errorf("write out: %w", err)
			}
			return nil
		}
		sdoc, merr := screenshotDoc(res)
		if merr != nil {
			return merr
		}
		return writeOut(cfg.Out, sdoc)
	}
	if res.Vertical != "" {
		vdoc, merr := verticalDoc(res)
		if merr != nil {
			return merr
		}
		return writeOut(cfg.Out, vdoc)
	}
	if sch == nil {
		// Content formats print the rendered page directly. html/raw must
		// stay in this branch: markdownDoc's envelope has no field for
		// them, so falling through would silently drop the requested
		// content (the screenshot-drop bug, again).
		switch o.PageFormat {
		case "json":
			// XHR captures and API suggestions ride the json envelope when
			// either exists; output stays byte-identical when neither flag
			// is set (Phase-G lesson: one cohesive block per output contract).
			doc, merr := pageJSONDoc(res)
			if merr != nil {
				return merr
			}
			return writeOut(cfg.Out, doc)
		case "llm", "text", "html", "raw", "tables", "links", "highlights":
			return writeOut(cfg.Out, res.Rendered)
		}
		mdoc, merr := markdownDoc(res)
		if merr != nil {
			return merr
		}
		return writeOut(cfg.Out, mdoc)
	}
	// A list run under --format jsonl is one {url, extracted} line per
	// item; a scalar schema keeps today's indented envelope under jsonl
	// too (the flag is accepted-but-ignored for it — D10, pinned).
	if cfg.Format == "jsonl" && len(res.Records) > 0 {
		var b strings.Builder
		for _, item := range res.Records {
			line, merr := json.Marshal(map[string]any{"url": res.FinalURL, "extracted": item})
			if merr != nil {
				return merr
			}
			b.Write(line)
			b.WriteByte('\n')
		}
		return writeOut(cfg.Out, b.String())
	}
	edoc, merr := extractedDoc(res)
	if merr != nil {
		return merr
	}
	return writeOut(cfg.Out, edoc)
}

func applyScrapeFlags(cfg *config.Config, o scrapeOptions) {
	f := config.Flags{}
	if o.Provider != "" {
		f.Provider, f.ProviderChanged = o.Provider, true
	}
	if o.Model != "" {
		f.Model, f.ModelChanged = o.Model, true
	}
	if o.Render != "" {
		f.Render, f.RenderChanged = o.Render, true
	}
	if o.Format != "" {
		f.Format, f.FormatChanged = o.Format, true
	}
	if o.Out != "" {
		f.Out, f.OutChanged = o.Out, true
	}
	if o.Schema != "" {
		f.Schema, f.SchemaChanged = o.Schema, true
	}
	if o.NoCache {
		f.NoCache, f.NoCacheChanged = true, true
	}
	cfg.ApplyFlags(f)
}

func markdownDoc(r scrape.Result) (string, error) {
	return marshalOut(markdownOut{
		URL: r.URL, FinalURL: r.FinalURL, Title: r.Title,
		Markdown: r.Markdown, StructuredData: orEmpty(r.StructuredData),
		Tables: r.Cleaned.Tables,
		XHR:    r.XHR, SuggestedAPI: r.SuggestedEndpoints,
		Records: r.Records, RecordCount: len(r.Records),
	}, "scrape")
}

// printSuggestHints writes the endpoint suggestions a --suggest-api run
// collected before its page failed the quality gate: discovery is for
// exactly those pages, and the error path owns no stdout. stderr only —
// stdout on exit 8 stays empty (the page-json envelope is success-only).
// Run already capped the list at the top 5.
func printSuggestHints(res scrape.Result, err error) {
	var qe *clean.QualityError
	if !errors.As(err, &qe) {
		return
	}
	if hints := scrape.FormatSuggestHints(res.SuggestedEndpoints); hints != "" {
		fmt.Fprintln(os.Stderr, hints)
	}
}

// pageJSONDoc renders the page-format json output: the rendered page
// verbatim, unless the run produced captures or API suggestions — then
// the envelope carries them. Suggestions count on their own: a
// suggest-only run has no captures (scrape keeps XHR to pattern matches),
// and a guard on captures alone would drop every suggestion.
func pageJSONDoc(r scrape.Result) (string, error) {
	if len(r.XHR) > 0 || len(r.SuggestedEndpoints) > 0 {
		return xhrJSONEnvelope(r.Rendered, r.XHR, r.SuggestedEndpoints)
	}
	return r.Rendered, nil
}

// xhrJSONEnvelope injects captured XHR bodies and API suggestions into
// the page-format json envelope. Each key is set only when it has
// entries: an empty one must stay absent, never null (the no-flag output
// is byte-identical to the rendered page).
func xhrJSONEnvelope(rendered string, xhr []fetch.XHRCapture, suggested []scrape.EndpointSuggestion) (string, error) {
	// UseNumber keeps the page JSON's number literals verbatim on the
	// re-marshal — plain Unmarshal makes every number a float64 and
	// silently rounds IDs above 2^53 (the data this flag exists to fetch).
	dec := json.NewDecoder(strings.NewReader(rendered))
	dec.UseNumber()
	var env map[string]any
	if err := dec.Decode(&env); err != nil {
		return "", fmt.Errorf("xhr envelope: %w", err)
	}
	if len(xhr) > 0 {
		env["xhr"] = xhr
	}
	if len(suggested) > 0 {
		env["suggested_api"] = suggested
	}
	b, err := json.MarshalIndent(env, "", "  ")
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func extractedDoc(r scrape.Result) (string, error) {
	out := extractedOut{
		URL: r.URL, FinalURL: r.FinalURL, Title: r.Title,
		Extracted: r.Record, FromCache: r.FromCache,
		Records: r.Records, RecordCount: len(r.Records),
	}
	if !r.FromCache {
		out.Usage = usageOut{
			Provider: r.Provider, Model: r.Model,
			PromptTokens: r.Usage.PromptTokens, CompletionTokens: r.Usage.CompletionTokens,
			USDEstimate: r.Usage.USDEstimate,
		}
	}
	return marshalOut(out, "scrape")
}

// verticalDoc renders a zero-LLM vertical hit: the typed record plus the
// extractor name, no LLM usage block (nothing was billed).
func verticalDoc(r scrape.Result) (string, error) {
	return marshalOut(struct {
		URL      string         `json:"url"`
		FinalURL string         `json:"final_url"`
		Title    string         `json:"title"`
		Vertical string         `json:"vertical"`
		Record   map[string]any `json:"record"`
	}{r.URL, r.FinalURL, r.Title, r.Vertical, r.Record}, "scrape")
}

// screenshotDoc renders the screenshot output when --out is absent: the
// base64 PNG in content, mirroring the MCP envelope (raw bytes only
// ever travel via --out).
func screenshotDoc(r scrape.Result) (string, error) {
	return marshalOut(struct {
		URL      string `json:"url"`
		FinalURL string `json:"final_url"`
		Format   string `json:"page_format"`
		Content  string `json:"content"`
	}{r.URL, r.FinalURL, "screenshot", r.Rendered}, "scrape")
}

func orEmpty(r json.RawMessage) json.RawMessage {
	if len(r) == 0 {
		return json.RawMessage("null")
	}
	return r
}
