package crawl

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/config"
	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/plugin/wasm"
	"github.com/motherlodelab/magpie/selector"
	"github.com/motherlodelab/magpie/session"
	"github.com/motherlodelab/magpie/store"
)

func loadCrawlSession(domain, seedURL string) (*session.Session, error) {
	if domain == "" {
		return nil, nil
	}
	st, err := session.Open(config.DefaultConfigDir())
	if err != nil {
		return nil, fmt.Errorf("crawl: open session store: %w", err)
	}
	sess, err := st.Get(domain)
	if err != nil {
		if errors.Is(err, session.ErrNoSession) {
			return nil, fmt.Errorf("crawl: %w for %q (see `magpie session ls`)", err, domain)
		}
		return nil, fmt.Errorf("crawl: load session %q: %w", domain, err)
	}
	if seedURL != "" {
		_, _, _ = st.Attach(domain, seedURL) //nolint:errcheck // LastUsedAt bump is telemetry; sess is already loaded
	}
	return &sess, nil
}

func domainOf(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "invalid"
	}
	if u.Host == "" {
		return "file"
	}
	return strings.ToLower(u.Host)
}

func hostOf(rawURL string) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return "", err
	}
	return strings.ToLower(u.Host), nil
}

func isHTTP(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	return u.Scheme == "http" || u.Scheme == "https"
}

// Run inputs and outputs: the Options/Result types plus the two edge
// validators every entry point (CLI, MCP, Run) shares. Split from
// crawl.go — the Run state machine — at that topic seam.

// ValidateSitemapOnly rejects the contradictory pair (--sitemap-only has
// no seed to fall back to, so --no-sitemap would make it a no-op). Called
// at both edges: CLI (exit 2 via fail) and MCP crawl_site (tool error).
func ValidateSitemapOnly(sitemapOnly, noSitemap bool) error {
	if sitemapOnly && noSitemap {
		return errors.New("crawl: --sitemap-only and --no-sitemap are contradictory (sitemap-only has no seed to fall back to)")
	}
	return nil
}

// Options configures one crawl run.
type Options struct {
	SeedURL string
	// Seeds switches to multi-seed mode: every URL is enqueued at depth 0
	// in one run (one frontier, one resume id). SeedURL is ignored when
	// set; empty = the legacy single-seed semantics above.
	Seeds  []string
	Schema *extract.Schema
	Corpus bool // schema-less corpus mode: emit {url,title,depth,markdown} per page; jsonl only; zero LLM calls
	// Chunk splits each corpus page's markdown into RAG records
	// ({url,title,heading_path,chunk_index,content,tokens,hash}) instead of
	// one page record. Corpus only. ChunkTokens is the per-chunk budget
	// (chars/4; must be > 0 — ValidateChunk); ChunkOverlap the tokens the
	// next chunk re-includes (0 = none).
	Chunk        bool
	ChunkTokens  int
	ChunkOverlap int
	// DedupKey drops repeated list items at the sink: a field name for
	// key-field dedup, "" = the schema's x-magpie.dedup_key hint, else an
	// exact-value match. Per run, in memory; counted in Result.Duplicates.
	DedupKey string
	// Vertical selects a zero-LLM typed extractor per page: "" = off,
	// "auto" = strict auto-dispatch, a name = explicit (a mismatching URL
	// fails the page with vertical.ErrURLMismatch).
	Vertical string
	// Actions are browser action lines (fetch.ParseActions grammar); any
	// action fetches every page through the browser (render=static
	// contradicts them — rejected at the edges by scrape.ValidateOptions).
	Actions []string
	// Cookies, Headers, Lang ride every page fetch (static and browser).
	Cookies string
	// Session is a saved login session domain (`magpie session ls`); when
	// set and Cookies is empty, host-scoped cookies attach per page fetch.
	Session string
	Headers []string
	// CDP is a remote browser endpoint for the browser path ("" = the
	// local warm pool).
	CDP string
	// Render is auto|static|browser for page fetches: browser forces the
	// browser path for every page, static forbids escalation, auto (the
	// default) escalates on the JS-required score.
	Render string
	// BlockAssets refuses image/font/media requests on the browser path.
	BlockAssets bool
	// BlockTrackers refuses known analytics/ad/session-replay tracker
	// requests on the browser path.
	BlockTrackers bool
	MaxPages      int
	MaxDepth      int
	SameHost      bool
	FetchWorkers  int
	Rate          float64 // per-host rps; <=0 = 1
	Format        string  // jsonl|json|csv|sqlite
	Out           string
	RunID         string // fresh id (cmd-generated); ignored when Resume is set
	Resume        bool
	ResumeID      string // id to resume (set iff Resume)
	IgnoreRobots  bool
	Provider      string
	Model         string
	MaxCost       float64
	Browser       string // TLS fingerprint: chrome|firefox|random ("" = stock)
	Lang          string // verbatim Accept-Language override (control chars rejected by scrape.ValidateOptions)
	// Proxy is a per-run egress override (pool-line grammar) for every
	// page fetch (static + rod escalation); beats the env pool. Validated
	// pre-I/O by the caller via fetch.ValidateRequestProxy.
	Proxy string
	DB    *store.DB
	// Scope bounds (compiled once in Run; bad globs fail pre-I/O).
	PathPrefix      string
	Include         []string
	Exclude         []string
	AllowSubdomains bool
	NoSitemap       bool // skip sitemap seed expansion
	// SitemapOnly makes the frontier exactly the (scope-filtered) sitemap
	// URLs: no seed enqueue, no link-following. Contradicts NoSitemap.
	SitemapOnly bool
	// AutoThrottle enables adaptive per-host pacing: Report backs off ×2
	// on 429/5xx, decays on success (opt-in — Scrapy ships it off too).
	AutoThrottle bool
	// Progress is called once per done/errored page from the sink goroutine
	// (nil = off). Total is intentionally omitted: the frontier total is
	// unknowable upfront.
	Progress func(done int)
	// PageDone is called once per done/errored page from the sink goroutine
	// — serially, never concurrently — after that page's OnRecord and before
	// Progress. url is the frontier URL (pre-redirect); depth its link depth;
	// err the page's failure (fetch/clean/extract, or the record write), nil
	// on success. nil = off.
	PageDone func(url string, depth int, err error)
	// OnRecord receives each extracted record at the sink (nil = off).
	// The MCP crawl_site handler captures records through it.
	OnRecord func(map[string]any)
	// Extractor serves per-page LLM (cold start + non-cacheable + heal).
	Extractor extract.Extractor
	// Propose is the LLM-proposal step inside synthesis (nil = free paths only).
	Propose selector.ProposeFunc
	// WASMTransforms lists ordered .wasm transform plugin paths applied to
	// extracted records (JSON null drops the record).
	WASMTransforms []string
	// WASMChain is an optional caller-owned precompiled WASM chain applied
	// before any per-call WASMTransforms paths. Run does not close WASMChain.
	WASMChain *wasm.Chain
}

// Result summarizes a finished crawl.
// On error, the counts reached before the run stopped (QA C6).
type Result struct {
	RunID    string
	PagesOK  int
	PagesErr int
	// Records is the ITEM count for a list schema (pages otherwise).
	Records int
	// Duplicates counts items the sink dropped as repeats (visible, never
	// silent: `duplicates=%d` on the CLI summary, CrawlOut.Duplicates).
	Duplicates int
}

// ValidateCorpus rejects an impossible corpus/format pair. Shared by the
// CLI edge (exit 2) and newCrawlContext (Options error) so the rule can't
// drift between them.
func ValidateCorpus(corpus bool, format string) error {
	if corpus && format != "" && format != "jsonl" {
		return fmt.Errorf("crawl: corpus mode requires --format jsonl")
	}
	return nil
}

// ValidateChunk rejects an impossible --chunk configuration: chunking
// needs the corpus markdown (a schema crawl emits extracted records, not
// markdown); the budget must be positive, the overlap non-negative. Shared
// by the CLI edge (exit 2) and newCrawlContext, like ValidateCorpus.
func ValidateChunk(corpus, chunk bool, tokens, overlap int) error {
	if !chunk {
		return nil
	}
	if !corpus {
		return fmt.Errorf("crawl: --chunk needs --corpus (it chunks the corpus markdown)")
	}
	if tokens <= 0 {
		return fmt.Errorf("crawl: --chunk-tokens must be > 0 (the CLI default is %d)", clean.DefaultChunkTokens)
	}
	if overlap < 0 {
		return fmt.Errorf("crawl: --chunk-overlap must be ≥ 0")
	}
	return nil
}
