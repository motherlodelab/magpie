// Package scrape is the shared single-URL flow: fetch → clean →
// extract + selector-cache apply. Both the CLI `scrape` command and the
// MCP `scrape_url` tool call Run; output formatting stays in the CLI, except
// FormatSuggestHints — one spelling of the suggested_api hint lines that
// both surfaces print.
package scrape

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/crawl"
	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/plugin/wasm"
	"github.com/motherlodelab/magpie/selector"
	"github.com/motherlodelab/magpie/store"
	"github.com/motherlodelab/magpie/vertical"
)

// ErrMissingKey marks a schema extraction without credentials (CLI maps to exit 7).
var ErrMissingKey = errors.New("missing API key")

// Deps injects CLI-owned constructors so scrape never imports the CLI
// package (which would cycle once serve lives there).
// Deps must be safe for concurrent use: Batch fans one Deps out over N
// goroutines sharing DB and the constructors. Nil-schema (markdown-only)
// runs never call ExtractorFor; *store.DB handles concurrent readers.
type Deps struct {
	DB           *store.DB
	ExtractorFor func(provider, key, model string, sch *extract.Schema, runID string) (extract.Extractor, error)
	APIKeyFor    func(provider string) string
	// OAuthPreflight validates OAuth provider readiness (client configured
	// + stored credential readable) with zero network I/O. Nil = skip.
	OAuthPreflight func(provider string) error
	// Fetcher serves raw-URL fetches and vertical sub-fetches; nil =
	// NewStaticFetcher() (production default; tests inject a fake).
	Fetcher vertical.Fetcher
}

// Run fetches, cleans, and optionally extracts one URL. An extraction
// failure after a clean fetch returns the page (no Record) with the error
// (QA S9); a fetch or clean failure returns an empty Result (its RunID set).
// A page that cleans but fails the quality gate returns a bare Result —
// URL and FinalURL, plus the ranked endpoints when SuggestAPI is set —
// beside a *clean.QualityError, so a caller that checks err first can still
// name the API behind a thin or blocked page.
func Run(ctx context.Context, d Deps, rawURL string, o Options) (Result, error) {
	return runAs(ctx, d, rawURL, o, "scrape")
}

// runAs is Run under a run_history command: "scrape", or "watch" for
// CheckForChange — a check is not a run (QA ST8).
func runAs(ctx context.Context, d Deps, rawURL string, o Options, command string) (Result, error) {
	if d.DB == nil {
		return Result{}, fmt.Errorf("scrape: nil DB")
	}
	o.CDP = resolveCDP(o) // resolve before validation so the scheme check sees the env fallback
	if err := ValidateOptions(o); err != nil {
		return Result{}, err
	}
	if o.Session != "" && o.loadedSession == nil {
		touchTarget := ""
		if o.Cookies == "" {
			touchTarget = rawURL
		}
		sess, serr := resolveSession(o.Session, touchTarget)
		if serr != nil {
			return Result{}, serr
		}
		o.loadedSession = sess
	}
	// ValidateOptions guaranteed the name; resolve the extractor for dispatch.
	var explicit *vertical.Extractor
	if o.Vertical != "" && o.Vertical != "auto" {
		ex, _ := vertical.Lookup(o.Vertical)
		explicit = &ex
		if explicit.NormalizeInput != nil {
			if norm, ok := explicit.NormalizeInput(rawURL); ok {
				rawURL = norm
			}
		}
	}
	if len(o.WASMTransforms) > 0 {
		extra, werr := loadWASMChain(ctx, o.WASMTransforms)
		if werr != nil {
			return Result{}, werr
		}
		defer func() { _ = extra.Close(context.WithoutCancel(ctx)) }() //nolint:errcheck // teardown unactionable
		o.WASMChain = wasm.JoinChains(o.WASMChain, extra)
	}

	runID, joined := o.RunID, o.RunID != ""
	if !joined {
		runID = store.NewRunID()
		if err := d.DB.BeginRun(runID, command); err != nil {
			return Result{}, err
		}
	}
	// The row exists from here on: every failure carries its id, so the
	// caller can annotate the "error" row (desktop D8 records why it
	// failed). Stamped once here, so a new error return in run can't
	// forget it.
	res, err := run(ctx, d, rawURL, o, explicit, runID, joined)
	if err != nil {
		res.RunID = runID
	}
	return res, err
}

// run is Run after BeginRun: it owns the run row's finish, unless the run
// was joined (its owner finishes it).
func run(ctx context.Context, d Deps, rawURL string, o Options, explicit *vertical.Extractor, runID string, joined bool) (Result, error) {
	runStart := time.Now()
	domain := domainOfURL(rawURL)
	if !joined {
		logScrapeStart(runID, rawURL, domain)
	}
	finish := func(ok, er int, status string) {
		if joined {
			return
		}
		if err := d.DB.FinishRun(runID, ok, er, status); err != nil {
			fmt.Fprintf(os.Stderr, "warning: finish run: %v\n", err)
		}
		logScrapeFinish(d.DB, runID, rawURL, domain, status, ok, er, runStart)
	}
	// One deferred finish owns the run row: return paths below only flip
	// the counters. (0,1,"error") is the default; success paths set
	// (1,0,"finished"); missing-key and cost-ceiling aborts zero the error
	// count (er=0) — config errors, not page errors.
	ok, er, status := 0, 1, "error"
	defer func() {
		if status == "error" && ctx.Err() != nil { // QA S6: a cancel is not a failure (crawl's rule)
			er, status = 0, "interrupted"
		}
		finish(ok, er, status)
	}()
	finishResult := func(res Result, rerr error) (Result, error) {
		if rerr != nil {
			return res, rerr
		}
		if werr := applyWASMTransforms(ctx, o.WASMChain, &res); werr != nil {
			return res, werr
		}
		ok, er, status = 1, 0, "finished"
		return res, nil
	}

	// Screenshot is a browser-only capability: no static fetch, no clean,
	// no LLM. Fresh browser per capture — same pattern as fetchBrowser.
	// With actions, the capture joins that browser session (click-then-
	// capture: the screenshot becomes the final action step).
	if o.PageFormat == "screenshot" {
		png, serr := screenshotPage(ctx, rawURL, o)
		if serr != nil {
			return Result{}, serr
		}
		ok, er, status = 1, 0, "finished"
		return Result{RunID: runID, URL: rawURL, FinalURL: rawURL,
			Rendered: base64.StdEncoding.EncodeToString(png), ScreenshotPNG: png}, nil
	}

	var vf = d.Fetcher
	if vf == nil {
		static, serr := fetch.NewStaticFetcher()
		if serr != nil {
			return Result{}, serr
		}
		vf = static
	}
	fetchStart := time.Now()
	render := defaultRender(o.Render) // same default ValidateOptions validated

	// Vertical dispatch is decided from the URL alone, BEFORE any fetch:
	// extractors fetch their own targets (watch pages, JSON APIs), so the
	// main page fetch is result context for them, never a gate. A blocked
	// or JS-shell main page must not kill a vertical run (youtube's
	// consent shell used to die in Clean before dispatch ever ran).
	var dispatch *vertical.Extractor
	if explicit != nil {
		// ^ --list ships in Phase C; the message names it anyway so the string never changes.
		if u, err := url.Parse(rawURL); err != nil || !explicit.Match(u) {
			return Result{}, fmt.Errorf("scrape: vertical %q: %w for %s", o.Vertical, vertical.ErrURLMismatch, rawURL)
		}
		dispatch = explicit
	} else if o.Vertical == "auto" {
		if ex, ok := vertical.MatchURL(rawURL); ok {
			dispatch = &ex
		}
	}

	// The wrapper rides every vertical fetch; the browser func only fires
	// on a typed challenge from an extractor's sub-fetch.
	vfetch := verticalFetcher{static: vf, o: o}
	vbase := Result{RunID: runID, URL: rawURL}

	page, err := fetchURL(ctx, vf, rawURL, render, o)
	fetchMS := time.Since(fetchStart).Milliseconds()
	if err != nil {
		var ce *fetch.ChallengeError
		if errors.As(err, &ce) {
			recordScrapeChallenge(d.DB, runID, rawURL, domain, strconv.Itoa(ce.StatusCode), ce.Vendor, fetchMS, true)
		} else {
			logScrapeFetchErr(runID, rawURL, domain, fetchMS, err)
		}
		if dispatch == nil {
			return Result{}, err
		}
		return finishResult(runVertical(ctx, vfetch, rawURL, *dispatch, vbase))
	}
	logScrapeFetch(runID, page.FinalURL, page.StatusCode, int64(len(page.HTML)), fetchMS)
	// Fetch telemetry rides the run row next to LLM usage; warn-only,
	// never fails the page. The proxy entry that served (redacted
	// host:port) lands in run_history.proxy.
	if lerr := d.DB.LogFetch(runID, int64(len(page.HTML)), fetchMS); lerr != nil {
		fmt.Fprintf(os.Stderr, "warning: log fetch: %v\n", lerr)
	}
	if page.Proxy != "" {
		if perr := d.DB.SetRunProxy(runID, page.Proxy); perr != nil {
			fmt.Fprintf(os.Stderr, "warning: record proxy: %v\n", perr)
		}
	}

	cleaned, err := clean.Clean(ctx, clean.RawPage{
		HTML: page.HTML, URL: page.URL, FinalURL: page.FinalURL,
		Scope: o.Scope, StatusCode: page.StatusCode,
		ContentType: page.Headers.Get("Content-Type"),
	})
	if err != nil || cleaned.Quality != clean.IssueNone {
		if dispatch != nil {
			return finishResult(runVertical(ctx, vfetch, rawURL, *dispatch, vbase))
		}
		if err != nil {
			return Result{}, err
		}
		// Discovery is for exactly the pages the gate stops (thin/blocked
		// SPAs): rank the full drain before leaving so the CLI can still name
		// the API behind the page. Bodies stay off the error path (XHR nil).
		// A Result beside an error is never a success — every caller checks
		// err first (the CLI prints these to stderr only; stdout on exit 8
		// stays empty).
		res := Result{RunID: runID, URL: page.URL, FinalURL: cleaned.FinalURL}
		if o.SuggestAPI {
			res.SuggestedEndpoints = SuggestEndpoints(page.URL, page.XHR, suggestTopN)
		}
		if cleaned.Quality == clean.IssueAccessDenied {
			recordScrapeChallenge(d.DB, runID, rawURL, domainOfURL(cleaned.FinalURL), string(cleaned.Quality), "", 0, false)
		}
		return res, &clean.QualityError{Issue: cleaned.Quality, URL: rawURL}
	}
	// The browser collector drained EVERYTHING under SuggestAPI: rank the
	// full drain first, then put the pattern filter back on XHR so it keeps
	// meaning "pattern matches" (nil without patterns — raw bodies are
	// never dumped).
	xhr := page.XHR
	var suggested []EndpointSuggestion
	if o.SuggestAPI {
		suggested = SuggestEndpoints(page.URL, page.XHR, suggestTopN)
		xhr, err = filterXHR(page.XHR, o.CaptureXHR)
		if err != nil {
			return Result{}, err
		}
	}
	base := Result{RunID: runID, URL: page.URL, FinalURL: cleaned.FinalURL, StatusCode: page.StatusCode, ContentType: page.Headers.Get("Content-Type"), Title: cleaned.Title,
		Markdown: cleaned.Markdown, StructuredData: cleaned.StructuredData, XHR: xhr,
		SuggestedEndpoints: suggested, Cleaned: cleaned}
	if herr := renderPageFormat(ctx, d, runID, page.HTML, cleaned, o, &base); herr != nil {
		if o.PageFormat == "highlights" {
			er = 0 // config/LLM failure; keep cleaned page in base (QA S9)
			return base, herr
		}
		return Result{}, herr
	}

	if dispatch != nil {
		return finishResult(runVertical(ctx, vfetch, rawURL, *dispatch, base))
	}

	// No schema → markdown only, no LLM.
	if o.Schema == nil {
		ok, er, status = 1, 0, "finished"
		return base, nil
	}

	provider := o.Provider
	model := o.Model
	key := ""
	if d.APIKeyFor != nil {
		key = d.APIKeyFor(provider)
	}
	if key == "" && extract.NeedsAPIKey(provider) {
		er = 0 // nothing was attempted — config error, not a page error
		return base, fmt.Errorf("scrape: provider %s: %w", provider, ErrMissingKey)
	}
	if extract.NeedsOAuth(provider) && d.OAuthPreflight != nil {
		if err := d.OAuthPreflight(provider); err != nil {
			er = 0 // nothing was attempted — config/auth error, not a page error
			return base, fmt.Errorf("scrape: provider %s: %w", provider, err)
		}
	}
	if d.ExtractorFor == nil { // a schema run needs a constructor; fail loudly, never nil-panic
		er = 0 // config error, not a page error
		return base, fmt.Errorf("scrape: nil ExtractorFor (a schema run needs an extractor constructor)")
	}
	ex, err := d.ExtractorFor(provider, key, model, o.Schema, runID)
	if err != nil {
		return base, err
	}

	// List schema (D10): extract EVERY snapshot and concatenate; a scalar
	// schema extracts only the final page. Snapshots are the pagination
	// verbs' (cumulative for scroll-until-stable — dedup is mandatory).
	listProp, isList := selector.ListProperty(o.Schema)
	var snapshots []fetch.PageSnapshot
	if isList {
		snapshots = page.Pages
		if len(snapshots) == 0 {
			snapshots = []fetch.PageSnapshot{{URL: page.FinalURL, HTML: page.HTML}}
		}
	}

	// Selector cache: hit + all required fields non-null → 0 LLM calls.
	if o.UseCache {
		finalDomain := domainOfURL(cleaned.FinalURL)
		if doc, found, gerr := d.DB.GetSelectors(finalDomain, selector.SchemaHash(o.Schema)); gerr == nil && found {
			if isMultiOrNestedList(o.Schema) {
				if r, handled, err := applyCachedWithFallback(ctx, d, runID, ex, o, page.HTML, cleaned, finalDomain, doc, base); handled {
					return finishResult(r, err)
				}
			} else if isList {
				records, nulls := selectorApplyList(doc, o.Schema, snapshots, cleaned.StructuredData)
				if len(nulls) == 0 {
					recordScrapeCacheHit(d.DB, runID, cleaned.FinalURL, finalDomain)
					base.Records, base.Pages, base.FromCache = dedupeItems(records, o.Schema), len(snapshots), true
					return finishResult(base, nil)
				}
			} else if rec, nulls := selectorApply(doc, o.Schema, page.HTML, cleaned.StructuredData); len(nulls) == 0 {
				recordScrapeCacheHit(d.DB, runID, cleaned.FinalURL, finalDomain)
				base.Record = rec
				base.FromCache = true
				return finishResult(base, nil)
			}
		}
		recordScrapeCacheMiss(d.DB, runID)
	}

	promptText := "Extract structured data.\n" + string(cleaned.StructuredData) + "\n" + cleaned.Markdown
	if err := CheckCostCeiling(d.DB, runID, provider, model, promptText, o.MaxCost); err != nil {
		er = 0 // abort before any spend — not a page error
		return base, fmt.Errorf("scrape: %w", err)
	}

	extractStart := time.Now()
	if isList {
		// One LLM extraction per snapshot; each record's list property is
		// projected to items and the concatenation deduplicated.
		var records []map[string]any
		var totalUSD float64
		for i, snap := range snapshots {
			md, sidecar := cleaned.Markdown, cleaned.StructuredData
			if i < len(snapshots)-1 || len(snapshots) > 1 {
				if c, cerr := clean.Clean(ctx, clean.RawPage{HTML: snap.HTML, URL: snap.URL, StatusCode: page.StatusCode, ContentType: page.Headers.Get("Content-Type")}); cerr == nil {
					md, sidecar = c.Markdown, c.StructuredData
				}
			}
			res, err := ex.Extract(ctx, extract.ExtractInput{Markdown: md, StructuredData: sidecar, Schema: o.Schema})
			if err != nil {
				return base, err
			}
			totalUSD += res.Usage.USDEstimate
			records = append(records, projectItems(res.Record, listProp)...)
			if i == len(snapshots)-1 {
				base.Usage, base.Provider, base.Model = res.Usage, res.Provider, res.Model
				base.Record = res.Record
			}
		}
		logScrapeExtract(runID, cleaned.FinalURL, base.Provider, base.Model, time.Since(extractStart).Milliseconds(), totalUSD)
		base.Records, base.Pages = dedupeItems(records, o.Schema), len(snapshots)
		return finishResult(base, nil)
	}
	res, err := ex.Extract(ctx, extract.ExtractInput{
		Markdown: cleaned.Markdown, StructuredData: cleaned.StructuredData, Schema: o.Schema,
	})
	if err != nil {
		return base, err
	}
	logScrapeExtract(runID, cleaned.FinalURL, res.Provider, res.Model, time.Since(extractStart).Milliseconds(), res.Usage.USDEstimate)
	base.Record = res.Record
	base.Usage = res.Usage
	base.Provider = res.Provider
	base.Model = res.Model
	return finishResult(base, nil)
}

func fetchURL(ctx context.Context, vf vertical.Fetcher, rawURL, render string, o Options) (*fetch.FetchResponse, error) {
	// Actions force the browser path: their whole point is DOM interaction
	// a static fetch cannot honor (ValidateOptions rejected static). XHR
	// capture and endpoint suggestion need the browser's network events.
	if render == "browser" || len(o.Actions) > 0 || len(o.CaptureXHR) > 0 || o.SuggestAPI {
		return fetchBrowserChecked(ctx, rawURL, o)
	}
	// file:// never auto-escalates to the browser: a local file that failed
	// or parsed tiny stays that way — Chrome cannot make it appear, and the
	// attempt costs a launch (plus a 150MB chromium download on a cold box).
	isFile := false
	if u, perr := url.Parse(rawURL); perr == nil {
		isFile = u.Scheme == "file"
	}
	// A4 pass-through: every status reaches Clean+Classify so blocked pages
	// get typed quality errors instead of "fetch: HTTP %d".
	resp, err := vf.Fetch(ctx, fetch.FetchRequest{URL: rawURL, Profile: o.Profile, Cookies: o.Cookies, Session: o.loadedSession, Browser: o.Browser, Lang: o.Lang, Headers: o.Headers, Proxy: o.Proxy, Timeout: o.Timeout})
	if err != nil {
		if isFile {
			return nil, err
		}
		// G.2: a typed challenge gets exactly one rod escalation attempt
		// under render=auto (a real browser often clears it); static
		// callers asked for no browser and get the typed error directly.
		var ce *fetch.ChallengeError
		if render != "static" && errors.As(err, &ce) {
			bresp, berr := fetchBrowserChecked(ctx, rawURL, o)
			if berr == nil {
				return bresp, nil
			}
			// Header-authoritative static detection wins over the
			// browser-side vendor, and launch noise never masks it.
			return nil, ce
		}
		return nil, err
	}
	if render == "static" {
		return resp, nil
	}
	score, embedded := fetch.ScoreJSRequired(resp.HTML, resp.Headers)
	if isFile || embedded || !fetch.NeedsBrowser(score) {
		return resp, nil
	}
	bresp, berr := autoBrowser(ctx, rawURL, o)
	if errors.Is(berr, fetch.ErrNoBrowser) {
		// K8: the embedder asked before the download (AskBeforeDownload
		// already fired); auto keeps the static page rather than failing.
		return resp, nil
	}
	return bresp, berr
}

// autoBrowser is render=auto's escalation (a var: tests have no browser).
var autoBrowser = fetchBrowser

func domainOfURL(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return "file"
	}
	return strings.ToLower(u.Host)
}

func selectorApply(docJSON string, sch *extract.Schema, html []byte, sidecar json.RawMessage) (map[string]any, []string) {
	var doc selector.SelectorDoc
	if err := json.Unmarshal([]byte(docJSON), &doc); err != nil {
		return nil, []string{"*"}
	}
	return selector.NewApplier(doc, sch).Apply(string(html), sidecar)
}

// CheckCostCeiling reuses crawl.ErrCostCeiling — no second sentinel.
// Exported so the CLI (crawl/extract/heal) and the desktop app share this
// one guard and the fail-closed semantics can't drift between surfaces.
// The message carries no package prefix — callers add context when wrapping.
func CheckCostCeiling(db *store.DB, runID, provider, model, promptText string, maxCost float64) error {
	if maxCost <= 0 {
		return nil
	}
	if extract.IsFlatRateProvider(provider) {
		return nil
	}
	running, err := db.RunCost(runID)
	if err != nil {
		return err
	}
	proj := extract.ProjectedCostWithFallback(model, promptText)
	if running+proj > maxCost {
		return fmt.Errorf("running %.6f + projected %.6f > max %.6f: %w", running, proj, maxCost, crawl.ErrCostCeiling)
	}
	return nil
}
