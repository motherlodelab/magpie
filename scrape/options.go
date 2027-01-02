package scrape

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode"

	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/crawl"
	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/plugin/wasm"
	"github.com/motherlodelab/magpie/session"
	"github.com/motherlodelab/magpie/store"
	"github.com/motherlodelab/magpie/vertical"
)

// Run inputs and outputs: the Options/Result types, the pre-I/O validator
// and its typed error, plus the two option-shaped helpers the validator and
// Run share (the Render default, the CDP endpoint resolution). A pure move
// out of scrape.go, which TestScrapeSource_UnderHygieneBar keeps under the
// 500-line hygiene bar; nothing here changes behaviour.

// Options configures one scrape. A nil Schema means markdown-only (no LLM).
type Options struct {
	Schema     *extract.Schema
	Render     string // auto|static|browser ("" = auto)
	Provider   string
	Model      string
	MaxCost    float64
	UseCache   bool
	PageFormat string // markdown|llm|text|json|html|raw|screenshot|tables ("" = markdown)
	Scope      clean.Scope
	Profile    string
	Browser    string // TLS fingerprint: chrome|firefox|safari|edge|ios|chrome_android|random ("" = stock)
	Cookies    string
	// Session is a saved login domain from `magpie session ls`. When set and
	// Cookies is empty, host-scoped cookies and capture-time UA attach per
	// request (and re-scope on redirects). Missing sessions return an error
	// wrapping session.ErrNoSession (exit 7).
	Session       string
	loadedSession *session.Session
	// Viewport is "WxH" (e.g. 1280x800) for page-format screenshot.
	Viewport string
	// Actions are browser action lines (fetch.ParseActions grammar); they
	// force the browser path and reject render=static. Validated here
	// pre-I/O (parse errors surface as OptionsError with verb + line).
	Actions []string
	// Lang is the verbatim Accept-Language header value (control chars
	// rejected — header-injection boundary).
	Lang string
	// Headers are raw "Name: value" request headers for the static
	// path, merged after the profile bundle (user wins). Shape and
	// control characters are validated here pre-I/O (OptionsError).
	Headers []string
	// Webhook URL for watch change notifications (operator-chosen
	// endpoint; the POST client is scoped AllowPrivate).
	Webhook string
	// JQ is an optional jq-subset filter expression for JSON-aware watch
	// (e.g. `.filings.recent | rows | select(.form == "10-K")`).
	JQ string
	// JSONDiff enables semantic JSON diffing in watch mode without requiring
	// a JQ filter expression.
	JSONDiff bool
	// Vertical selects a zero-LLM typed extractor: "" (default) = off,
	// "auto" = strict auto-dispatch, or an extractor name for explicit
	// selection. Explicit selection with a schema ignores the schema.
	Vertical string
	// CaptureXHR lists Go regexps for XHR/fetch response capture (rod
	// only; render=static rejected at this boundary). Validated here.
	CaptureXHR []string
	// SuggestAPI ranks every captured XHR/fetch JSON response and fills
	// Result.SuggestedEndpoints (browser rendering only — render=static
	// rejected here like CaptureXHR). Observation only: a suggestion is
	// never fetched. With CaptureXHR, XHR still holds pattern matches only.
	SuggestAPI bool
	// CDP is a remote browser endpoint (ws://, wss://, http(s)://);
	// MAGPIE_CDP_URL is the env fallback (flag wins). Scheme validated
	// here pre-I/O; empty = launch locally as always.
	CDP string
	// RunID joins an existing run instead of minting one: no BeginRun, no
	// FinishRun (the owner finishes it); fetch telemetry and LLM spend
	// accrue to that row. Library-only (surfaces never set it); it must name
	// a BeginRun row. Research reads pass it, so a run's ~20 reads are one
	// History row, not twenty.
	RunID string
	// Proxy is a per-run egress override (pool-line grammar) that beats
	// the env pool for this run's fetches: main page (static + browser),
	// screenshot captures, and extractor sub-fetches (verticalFetcher
	// injects it — extractors build their own FetchRequest and can't see
	// run options). Validated here pre-I/O (OptionsError, ErrProxyConfig
	// family).
	Proxy string
	// BlockAssets refuses image/font/media requests on the browser path
	// (rod-only; render=static rejected here like CaptureXHR).
	BlockAssets bool
	// BlockTrackers refuses known analytics/ad/session-replay tracker
	// requests on the browser path (rod-only; render=static rejected).
	BlockTrackers bool
	// FullPage makes the `screenshot <path>` action verb capture the whole
	// page instead of the viewport. --page-format screenshot is always
	// full-page regardless.
	FullPage bool
	// Timeout is the per-request fetch budget for both the static and the
	// browser path (the REST API's timeout_ms). 0 = fetch's 20 s default;
	// ValidateOptions bounds it to 120 s pre-I/O.
	Timeout time.Duration
	// OllamaHost is the configured per-provider Ollama host override
	// (config.Config.OllamaHost); resolved via ResolveOllamaHost with
	// MAGPIE_OLLAMA_HOST and OLLAMA_HOST env fallbacks.
	OllamaHost string
	// WASMTransforms lists ordered .wasm transform plugin paths applied to
	// extracted records (JSON null drops the record).
	WASMTransforms []string
	// WASMChain is an optional caller-owned precompiled WASM chain applied
	// before any per-call WASMTransforms paths. Run does not close WASMChain.
	WASMChain *wasm.Chain
	// Vision opts into multimodal image-based LLM extraction (screenshots
	// for web pages, rasterized page PNGs for PDFs). Requires Schema;
	// refuses PageFormat == "screenshot"; bypasses selector cache.
	Vision bool
	// MaxVisionPages caps rasterized PDF pages sent to vision extraction
	// (0 defaults to 5; valid range 1..20).
	MaxVisionPages int
	// OCRCmd is an optional external zero-LLM OCR command (tokenized via
	// strings.Fields, no sh -c) invoked when a PDF yields IssueEmpty.
	// Falls back to MAGPIE_OCR_CMD when empty.
	OCRCmd string
	// PDFRasterCmd overrides the default `pdftoppm -png -r 150 -f 1 -l <N>`
	// rasterizer for --vision on PDFs (tokenized via strings.Fields).
	// Falls back to MAGPIE_PDF_RASTER_CMD when empty.
	PDFRasterCmd string
}

// Result is one scraped page.
type Result struct {
	RunID          string
	URL            string
	FinalURL       string
	StatusCode     int    `json:",omitempty"`
	ContentType    string `json:",omitempty"`
	Title          string
	Markdown       string          `json:",omitempty"`
	StructuredData json.RawMessage `json:",omitempty"`
	Record         map[string]any  `json:",omitempty"`
	FromCache      bool
	Usage          extract.TokenUsage
	Provider       string
	Model          string
	Rendered       string
	// Vertical names the extractor that produced Record ("" when unused).
	Vertical string `json:",omitempty"`
	// Records is the list-schema projection — one map per item across every
	// snapshot (deduplicated); Pages the snapshot count a pagination verb
	// took. Nil/0 for every non-list run (pinned).
	Records []map[string]any `json:"records,omitempty"`
	Pages   int              `json:"pages,omitempty"`
	// ScreenshotPNG carries raw PNG bytes for page-format screenshot;
	// never JSON-serialized (Rendered carries the base64 form).
	ScreenshotPNG []byte `json:"-"`
	// XHR carries captured XHR/fetch bodies (additive-omitempty; nil
	// unless --capture-xhr matched something).
	XHR []fetch.XHRCapture `json:",omitempty"`
	// SuggestedEndpoints are the ranked JSON API candidates behind the
	// page (additive-omitempty; nil unless --suggest-api ranked something).
	SuggestedEndpoints []EndpointSuggestion `json:",omitempty"`
	// Cleaned is the page every non-raw format renders from:
	// clean.Render(res.Cleaned, f) is what Rendered would hold had the run
	// used PageFormat f, so a caller can show several formats from one
	// fetch. Zero on screenshot runs and on vertical runs whose main page
	// didn't clean. Never serialized: Markdown, Title, FinalURL and
	// StructuredData already carry its public half.
	Cleaned clean.CleanedPage `json:"-"`
}

// OptionsError marks a pre-I/O options validation failure (CLI exit 2).
// Callers match it with errors.As; the message text is API surface
// (crosses the MCP boundary to agents) — change only with a declared
// message change.
type OptionsError struct{ msg string }

func (e *OptionsError) Error() string { return e.msg }

// ValidateOptions checks Render, PageFormat, Browser, and Vertical before
// any I/O. One switch site, shared by Run (which calls it first), the CLI
// commands, and batch — adding an option edits this function, not four
// validators. The trust boundary stays in this package: callers map the
// typed error (exit 2) but never re-implement the checks. CLI commands
// may call it with a partial Options (browser-only pre-flight in
// crawl/batch) — every check must stay optional-field-only, or those
// subset calls break.
func ValidateOptions(o Options) error {
	render := defaultRender(o.Render)
	switch render {
	case "auto", "static", "browser":
	default:
		return &OptionsError{fmt.Sprintf("scrape: render %q must be auto|static|browser", render)}
	}
	switch o.PageFormat {
	case "", "markdown", "llm", "text", "json", "html", "raw", "screenshot", "tables", "links", "highlights":
	default:
		return &OptionsError{fmt.Sprintf("scrape: page format %q must be markdown|llm|text|json|html|raw|screenshot|tables|links|highlights", o.PageFormat)}
	}
	if o.PageFormat == "screenshot" && render == "static" {
		return &OptionsError{"scrape: page format \"screenshot\" requires browser rendering (render auto|browser, not static)"}
	}
	if o.MaxVisionPages < 0 || o.MaxVisionPages > MaxAllowedVisionPages {
		return &OptionsError{fmt.Sprintf("scrape: vision-pages %d must be between 1 and %d", o.MaxVisionPages, MaxAllowedVisionPages)}
	}
	if o.Vision {
		if o.PageFormat == "screenshot" {
			return &OptionsError{"scrape: vision cannot be combined with page format \"screenshot\""}
		}
		if o.Schema == nil {
			return &OptionsError{"scrape: vision requires a schema"}
		}
	}
	if len(o.CaptureXHR) > 0 {
		if render == "static" {
			return &OptionsError{"scrape: capture-xhr requires browser rendering (render auto|browser, not static)"}
		}
		if _, err := fetch.ValidateXHRPatterns(o.CaptureXHR); err != nil {
			return &OptionsError{fmt.Sprintf("scrape: %v", err)}
		}
	}
	if o.SuggestAPI && render == "static" {
		return &OptionsError{"scrape: suggest-api requires browser rendering (render auto|browser, not static)"}
	}
	if o.BlockAssets && render == "static" {
		return &OptionsError{"scrape: block-assets requires browser rendering (render auto|browser, not static)"}
	}
	if o.BlockTrackers && render == "static" {
		return &OptionsError{"scrape: block-trackers requires browser rendering (render auto|browser, not static)"}
	}
	if cdp := resolveCDP(o); cdp != "" {
		u, err := url.Parse(cdp)
		switch {
		case err != nil || u.Host == "":
			return &OptionsError{fmt.Sprintf("scrape: cdp-url must be an absolute ws://, wss://, or http(s):// endpoint (got %s)", fetch.RedactCDP(cdp))}
		case u.Scheme != "ws" && u.Scheme != "wss" && u.Scheme != "http" && u.Scheme != "https":
			return &OptionsError{fmt.Sprintf("scrape: cdp-url scheme %q must be ws, wss, http, or https (%s)", u.Scheme, fetch.RedactCDP(cdp))}
		}
	}
	if o.Viewport != "" {
		if w, h, err := parseViewport(o.Viewport); err != nil || w <= 0 || h <= 0 {
			return &OptionsError{fmt.Sprintf("scrape: viewport %q must be WxH (e.g. 1280x800)", o.Viewport)}
		}
	}
	if !fetch.ValidBrowser(o.Browser) {
		return &OptionsError{fmt.Sprintf("scrape: browser %q must be %s", o.Browser, fetch.BrowserHelp)}
	}
	if o.Vertical != "" && o.Vertical != "auto" {
		if _, ok := vertical.Lookup(o.Vertical); !ok {
			return &OptionsError{fmt.Sprintf("scrape: vertical %q unknown (see `magpie vertical --list`)", o.Vertical)}
		}
	}
	// The one list-shape rejection (extract.ValidateListShape) at this
	// edge: a bare top-level array or two array properties exits 2 before
	// any fetch, with the D1 message under scrape's usual prefix.
	if err := extract.ValidateListShape(o.Schema); err != nil {
		return &OptionsError{fmt.Sprintf("scrape: %v", err)}
	}
	if len(o.Actions) > 0 {
		if render == "static" {
			return &OptionsError{"scrape: actions require browser rendering (render auto|browser, not static)"}
		}
		if _, err := fetch.ParseActions(o.Actions); err != nil {
			return &OptionsError{fmt.Sprintf("scrape: %v", err)}
		}
	}
	if strings.ContainsFunc(o.Lang, unicode.IsControl) {
		return &OptionsError{"scrape: lang must not contain control characters (it becomes a raw Accept-Language header value)"}
	}
	for i, h := range o.Headers {
		if strings.ContainsFunc(h, unicode.IsControl) {
			return &OptionsError{fmt.Sprintf("scrape: header %d must not contain control characters (it becomes a raw request header line)", i+1)}
		}
		name, _, ok := strings.Cut(h, ":")
		if !ok || strings.TrimSpace(name) == "" {
			return &OptionsError{fmt.Sprintf("scrape: header %d must be \"Name: value\"", i+1)}
		}
	}
	if o.Proxy != "" {
		if _, err := fetch.ValidateRequestProxy(o.Proxy); err != nil {
			return &OptionsError{fmt.Sprintf("scrape: %v", err)}
		}
	}
	if o.Timeout < 0 || o.Timeout > MaxTimeout {
		return &OptionsError{fmt.Sprintf("scrape: timeout must be between 0 and %s", MaxTimeout)}
	}
	if err := clean.ValidateScope(o.Scope); err != nil {
		return &OptionsError{fmt.Sprintf("scrape: %v", err)}
	}
	if o.JQ != "" {
		if _, err := ParseJSONFilter(o.JQ); err != nil {
			return &OptionsError{fmt.Sprintf("scrape: watch: %v", err)}
		}
	}
	if strings.EqualFold(o.Provider, "ollama") || (o.Provider == "" && o.OllamaHost != "") {
		if _, err := ResolveOllamaHost(o.OllamaHost); err != nil {
			return err
		}
	}
	return nil
}

// MaxTimeout bounds Options.Timeout: a per-request budget above two
// minutes is a usage error, not a request worth waiting on. Exported for
// surfaces that clamp before validating (the Firecrawl compat layer).
const MaxTimeout = 120 * time.Second

// defaultRender is the single home for the Render empty→"auto" default,
// shared by ValidateOptions and Run's dispatch.
func defaultRender(r string) string {
	if r == "" {
		return "auto"
	}
	return r
}

// resolveCDP returns the CDP endpoint: the explicit option, else the
// MAGPIE_CDP_URL env fallback (flag > env, the MAGPIE_PROXY pattern).
func resolveCDP(o Options) string {
	if o.CDP != "" {
		return o.CDP
	}
	return os.Getenv("MAGPIE_CDP_URL")
}

// ResolveOllamaHost resolves an explicit Ollama host override from config and
// environment (configured > MAGPIE_OLLAMA_HOST > OLLAMA_HOST) and normalises
// it to end in /v1. Empty returns "", nil so callers fall through to
// MAGPIE_BASE_URL and extract.DefaultOllamaBaseURL. Invalid URLs or non-/v1
// paths fail pre-I/O with *OptionsError (exit 2).
func ResolveOllamaHost(configured string) (string, error) {
	raw := cmp.Or(
		strings.TrimSpace(configured),
		strings.TrimSpace(os.Getenv("MAGPIE_OLLAMA_HOST")),
	)
	if raw == "" {
		raw = strings.TrimSpace(os.Getenv("OLLAMA_HOST"))
		// Upstream Ollama CLI accepts schemeless host:port (e.g. 127.0.0.1:11434).
		if raw != "" && !strings.Contains(raw, "://") {
			if host, port, err := net.SplitHostPort(raw); err == nil && host != "" && port != "" {
				raw = "http://" + raw
			}
		}
	}
	if raw == "" {
		return "", nil
	}
	host, err := extract.NormalizeOllamaHost(raw)
	if err != nil {
		return "", &OptionsError{fmt.Sprintf("scrape: %v", err)}
	}
	return host, nil
}

// EffectiveOllamaURL returns the full effective Ollama base URL across the
// five-step precedence: configured > MAGPIE_OLLAMA_HOST > OLLAMA_HOST >
// MAGPIE_BASE_URL > extract.DefaultOllamaBaseURL.
func EffectiveOllamaURL(configured string) (string, error) {
	host, err := ResolveOllamaHost(configured)
	if err != nil {
		return "", err
	}
	if host != "" {
		return host, nil
	}
	if v := os.Getenv("MAGPIE_BASE_URL"); v != "" {
		return v, nil
	}
	return extract.DefaultOllamaBaseURL, nil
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
