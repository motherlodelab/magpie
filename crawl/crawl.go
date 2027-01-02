package crawl

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/core"
	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/plugin/wasm"
	"github.com/motherlodelab/magpie/selector"
	"github.com/motherlodelab/magpie/session"
	"github.com/motherlodelab/magpie/store"
)

// ErrRobotsBlocked marks a crawl refused by robots.txt (deny or unreachable).
var ErrRobotsBlocked = errors.New("robots.txt disallows crawl")

// ErrCostCeiling marks a crawl aborted before exceeding --max-cost.
var ErrCostCeiling = errors.New("cost ceiling exceeded")

// ErrSitemapOnlyEmpty marks a --sitemap-only run whose sitemap expansion
// produced zero in-scope URLs. Mapped to exit 3 (all pages failed) —
// never a silent 0-page success.
var ErrSitemapOnlyEmpty = errors.New("sitemap-only: no URLs found")

// crawlContext carries the run-wide collaborators shared by Run's phases
// (setup, seeding, pipeline stages, heal, finish) so helpers take one
// receiver instead of a parameter list. Pure refactor of the former
// ~500-line Run — no behavior change.
type crawlContext struct {
	db         *store.DB
	opts       Options
	runID      string
	maxPages   int
	maxDepth   int
	format     string
	scope      Scope
	schemaHash string
	required   []string
	filter     *Filter
	checker    *Checker
	limiters   *HostLimiters
	gate       *core.BrowserGate
	frontier   *Frontier
	static     *fetch.StaticFetcher
	// proxy is the validated per-run egress (opts.Proxy), wired into
	// the checker at begin(); nil when unset.
	proxy *url.URL
	// opened: begin() created or resumed the run row, so Run owns its
	// terminal status from here on.
	opened bool

	outstanding atomic.Int64
	// budgetHit: the pump stopped on --max-pages (not on an empty frontier
	// or a cancel), so finish can say so when rows were left behind.
	budgetHit atomic.Bool

	// Per-domain cache/heal state, shared by the extract workers and the
	// final null-rate flush.
	domains   map[string]*domainState
	domainsMu sync.Mutex
	// dedup is the sink's item set (list schemas); duplicates counts what
	// it dropped. Sink-owned: one goroutine, no lock by design.
	dedup      *dedup
	duplicates int
	// actions is opts.Actions parsed once (nil = none).
	actions   []fetch.Action
	session   *session.Session
	startedAt time.Time
	wasmChain *wasm.Chain
}

// seedList is the run's seed set — the one home for "which seeds":
// Options.Seeds when set (multi-seed mode), else the single SeedURL.
func (c *crawlContext) seedList() []string {
	if len(c.opts.Seeds) > 0 {
		return c.opts.Seeds
	}
	return []string{c.opts.SeedURL}
}

// Run executes a crawl: seed/resume → pump + pipeline → writer → FinishRun.
func Run(ctx context.Context, opts Options) (_ Result, err error) {
	cc, err := newCrawlContext(opts)
	if err != nil {
		return Result{}, err
	}
	extra, err := loadCrawlWASM(ctx, opts.WASMTransforms)
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = extra.Close(context.WithoutCancel(ctx)) }() //nolint:errcheck // teardown unactionable
	cc.wasmChain = wasm.JoinChains(opts.WASMChain, extra)
	// QA B3: once the row is open, no error return may leave it `running`
	// (begin's resume tail, seed's sitemap/frontier errors, newWriter).
	// Paths that already finished it (robots_blocked, finish) are kept.
	defer func() {
		if err == nil || !cc.opened {
			return
		}
		r, gerr := cc.db.GetRun(cc.runID)
		if gerr != nil {
			fmt.Fprintf(os.Stderr, "warning: finish guard: read run: %v\n", gerr)
			return
		}
		if r.Status != "running" {
			return
		}
		status := "error"
		if ctx.Err() != nil {
			status = "interrupted"
		}
		_, _, done, errs, serr := cc.db.CrawlStats(cc.runID)
		if serr != nil { // zero counts then: the status is what matters
			fmt.Fprintf(os.Stderr, "warning: crawl stats: %v\n", serr)
		}
		if ferr := cc.db.FinishRun(cc.runID, done, errs, status); ferr != nil {
			fmt.Fprintf(os.Stderr, "warning: finish run: %v\n", ferr)
		}
	}()
	if err := cc.begin(); err != nil {
		return Result{}, err
	}
	if err := cc.seed(ctx); err != nil {
		return Result{}, err
	}
	return cc.runPipeline(ctx)
}

// newCrawlContext validates options and derives the run-wide defaults:
// maxPages/maxDepth/format, compiled scope, schema hash, and run ID.
func newCrawlContext(opts Options) (*crawlContext, error) {
	if opts.DB == nil {
		return nil, fmt.Errorf("crawl: nil DB")
	}
	if opts.Schema == nil && !opts.Corpus {
		return nil, fmt.Errorf("crawl: nil schema")
	}
	// An explicit vertical never calls the LLM (every page is the typed
	// extractor's), so — like corpus mode — it needs no extractor.
	explicitVertical := opts.Vertical != "" && opts.Vertical != "auto"
	if opts.Extractor == nil && !opts.Corpus && !explicitVertical {
		return nil, fmt.Errorf("crawl: nil extractor")
	}
	// The list-shape rejection BEFORE begin(): no run row, 0 fetches, 0
	// LLM — the same predicate scrape.ValidateOptions applies, because
	// crawl cannot import scrape (a corpus crawl's nil schema passes).
	if err := extract.ValidateListShape(opts.Schema); err != nil {
		return nil, err
	}
	if err := ValidateCorpus(opts.Corpus, opts.Format); err != nil {
		return nil, err
	}
	if err := ValidateChunk(opts.Corpus, opts.Chunk, opts.ChunkTokens, opts.ChunkOverlap); err != nil {
		return nil, err
	}
	// Per-run egress validated once, pre-I/O (typed ErrProxyConfig) —
	// page fetches read opts.Proxy on their FetchRequests, the robots
	// checker gets the parsed URL at begin().
	var proxy *url.URL
	if opts.Proxy != "" {
		u, err := fetch.ValidateRequestProxy(opts.Proxy)
		if err != nil {
			return nil, err
		}
		proxy = u
	}
	// The browser path's inputs, validated pre-I/O for library callers too
	// (the CLI/MCP edges already ran scrape.ValidateOptions, which crawl
	// cannot import): the action lines must parse, render must be a mode.
	acts, err := fetch.ParseActions(opts.Actions)
	if err != nil {
		return nil, err
	}
	switch opts.Render {
	case "", "auto", "static", "browser":
	default:
		return nil, fmt.Errorf("crawl: render %q must be auto|static|browser", opts.Render)
	}
	if verr := validateVerticalSeed(opts); verr != nil {
		return nil, verr
	}
	if opts.Render == "static" && len(acts) > 0 {
		return nil, fmt.Errorf("crawl: actions require browser rendering (render auto|browser, not static)")
	}
	seedForSession := opts.SeedURL
	if seedForSession == "" && len(opts.Seeds) > 0 {
		seedForSession = opts.Seeds[0]
	}
	loadedSess, err := loadCrawlSession(opts.Session, seedForSession)
	if err != nil {
		return nil, err
	}
	cc := &crawlContext{db: opts.DB, opts: opts, proxy: proxy, actions: acts, session: loadedSess}
	cc.dedup = newDedup(dedupKeyFor(opts.DedupKey, opts.Schema))
	cc.maxPages = opts.MaxPages
	if cc.maxPages <= 0 {
		cc.maxPages = 100
	}
	// maxDepth <= 0 = unset → default 3; explicit seed-only passes -1.
	cc.maxDepth = opts.MaxDepth
	if cc.maxDepth <= 0 {
		cc.maxDepth = 3
	}
	if opts.MaxDepth < 0 {
		cc.maxDepth = 0
	}
	cc.format = opts.Format
	if cc.format == "" {
		cc.format = "jsonl"
	}
	// Corpus mode has no schema: the selector-cache reads that would consult
	// the hash are skipped, so the hash is never used. SchemaHash would panic
	// on nil (sch.Raw), so both derivations stay schema-guarded.
	if opts.Schema != nil {
		cc.schemaHash = selector.SchemaHash(opts.Schema)
		cc.required = requiredFields(opts.Schema)
	}
	// Compile the frontier scope once; a bad glob fails before any I/O.
	scope, err := CompileScope(opts.SameHost, opts.AllowSubdomains, opts.PathPrefix, opts.Include, opts.Exclude)
	if err != nil {
		return nil, err
	}
	cc.scope = scope
	cc.runID = opts.RunID
	if cc.runID == "" {
		cc.runID = newRunID()
	}
	if opts.Resume && opts.ResumeID != "" {
		cc.runID = opts.ResumeID
	}
	// Static fetcher for the pipeline (and sitemap expansion in seed);
	// created in setup so Run reads as pure phase calls.
	if cc.static, err = fetch.NewStaticFetcher(); err != nil {
		return nil, err
	}
	return cc, nil
}

// begin opens the run row (or resumes it) and rebuilds resume state:
// inflight reset, visited-hash reload, outstanding count. Former Run
// middle section, verbatim.
func (c *crawlContext) begin() error {
	c.filter = NewFilter()
	if !c.opts.Resume {
		if err := c.db.BeginRun(c.runID, "crawl"); err != nil {
			return err
		}
		if seeds := c.seedList(); len(seeds) > 0 {
			if u, perr := url.Parse(seeds[0]); perr == nil && u.Host != "" {
				if derr := c.db.SetRunDomain(c.runID, strings.ToLower(u.Host)); derr != nil {
					fmt.Fprintf(os.Stderr, "warning: record domain: %v\n", derr)
				}
			}
		}
	} else {
		if err := c.db.ResumeRun(c.runID); err != nil {
			return err
		}
	}
	c.opened = true
	c.logStart()

	c.checker = NewChecker()
	// Validated in newCrawlContext (pre-I/O); robots fetches ride the
	// per-run egress so a proxy-only site's politeness check uses the
	// same route as its page fetches. One crawl, one egress story.
	c.checker.UseProxy(c.proxy)
	c.limiters = NewHostLimiters(c.opts.Rate, 3)
	if c.opts.AutoThrottle {
		c.limiters.SetAuto()
	}

	if c.opts.Resume {
		if _, err := c.db.ResetInflight(c.runID); err != nil {
			return err
		}
		hashes, err := c.db.LoadHashes(c.runID)
		if err != nil {
			return err
		}
		for _, h := range hashes {
			c.filter.Add(h)
		}
		if p, _, _, _, err := c.db.CrawlStats(c.runID); err == nil {
			c.outstanding.Add(int64(p))
		}
	}
	c.frontier = NewFrontier(c.db, c.filter, c.runID)
	return nil
}

// runPipeline wires the fetch/clean/extract stages, pumps the frontier
// into core.Run, and delegates result handling to finish. Former Run
// stage wiring, verbatim.
func (c *crawlContext) runPipeline(ctx context.Context) (Result, error) {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	source := make(chan core.FetchTask, 1000)
	var pumpErr atomic.Value
	go func() {
		defer close(source)
		claimed := 0
		for {
			if runCtx.Err() != nil {
				return
			}
			if claimed >= c.maxPages {
				c.budgetHit.Store(true)
				return
			}
			batch := c.maxPages - claimed
			if batch > 32 {
				batch = 32
			}
			rows, err := c.db.Claim(c.runID, batch)
			if err != nil {
				pumpErr.Store(err)
				return
			}
			if len(rows) == 0 {
				if c.outstanding.Load() == 0 {
					return
				}
				time.Sleep(50 * time.Millisecond)
				continue
			}
			for _, r := range rows {
				select {
				case source <- core.FetchTask{URL: r.URL, URLHash: r.URLHash, Depth: r.Depth}:
					claimed++
				case <-runCtx.Done():
					return
				}
			}
		}
	}()

	c.gate = core.NewBrowserGate(2)
	c.domains = map[string]*domainState{}

	w, err := newWriter(c.opts.Out, c.format, c.opts.Schema, c.db, c.runID, c.opts.Corpus)
	if err != nil {
		return Result{}, err
	}
	if c.opts.Chunk {
		w.chunk = &clean.ChunkOptions{MaxTokens: c.opts.ChunkTokens, Overlap: c.opts.ChunkOverlap}
	}
	var sinkErr error
	doneCount := 0
	sink := func(r core.PageResult) {
		if sinkErr != nil {
			return
		}
		pageErr := r.Err
		if r.Err != nil {
			if merr := c.db.MarkError(c.runID, hashTask(r.Task), r.Err.Error()); merr != nil {
				fmt.Fprintf(os.Stderr, "warning: mark error: %v\n", merr)
			}
		} else {
			// List schemas: one write per ITEM (deduped at the sink), the
			// page-level invariants untouched — outstanding, doneCount and
			// MarkDone stay ONCE PER PAGE below, or the pump would hang.
			var recs []map[string]any
			var werr error
			if len(r.Records) > 0 {
				for _, item := range r.Records {
					if c.dedup.drop(item) {
						c.duplicates++
						continue
					}
					var rs []map[string]any
					rs, werr = w.write(core.PageResult{Task: r.Task, Record: item})
					if werr != nil {
						break
					}
					recs = append(recs, rs...)
				}
			} else if !r.Dropped {
				recs, werr = w.write(r)
			}
			if werr != nil {
				sinkErr = werr
				pageErr = werr
				cancel()
				if merr := c.db.MarkError(c.runID, hashTask(r.Task), werr.Error()); merr != nil {
					fmt.Fprintf(os.Stderr, "warning: mark error: %v\n", merr)
				}
			} else if merr := c.db.MarkDone(c.runID, hashTask(r.Task)); merr != nil {
				fmt.Fprintf(os.Stderr, "warning: mark done: %v\n", merr)
			} else if c.opts.OnRecord != nil {
				// The envelopes --out received (one record, each item, or each
				// chunk of a --chunk corpus page) — never a re-derived shape.
				for _, rec := range recs {
					c.opts.OnRecord(rec)
				}
			}
		}
		c.outstanding.Add(-1)
		doneCount++
		if c.opts.PageDone != nil {
			c.opts.PageDone(r.Task.URL, r.Task.Depth, pageErr)
		}
		if c.opts.Progress != nil {
			c.opts.Progress(doneCount)
		}
	}

	cfg := core.DefaultPipelineConfig()
	if c.opts.FetchWorkers > 0 {
		cfg.FetchWorkers = c.opts.FetchWorkers
	}
	runErr := core.Run(runCtx, cfg, source, c.fetchPage, c.cleanPage, c.extractAndTransform, sink)
	perr, _ := pumpErr.Load().(error) // nil when the pump never failed
	return c.finish(ctx, w, sinkErr, perr, runErr)
}

// finish flushes per-domain null rates, closes the writer, and records
// the terminal run status (error / interrupted / finished). Former Run
// result-handling tail, verbatim.
func (c *crawlContext) finish(ctx context.Context, w *writer, sinkErr error, pumpErr error, runErr error) (Result, error) {
	// Final null-rate flush per domain.
	c.domainsMu.Lock()
	for domain, st := range c.domains {
		st.mu.Lock()
		if st.loaded && len(st.doc.Fields) > 0 {
			c.flushNullRates(st, domain)
		}
		st.mu.Unlock()
	}
	c.domainsMu.Unlock()

	if werr := w.close(); werr != nil && sinkErr == nil {
		sinkErr = werr
	}
	// QA C6: an aborted run (cost ceiling, budget, sink) still reports the
	// pages it finished — the stats are read before the error branches.
	pending, _, done, errs, serr := c.db.CrawlStats(c.runID)
	if serr != nil {
		if ferr := c.db.FinishRun(c.runID, 0, 0, "error"); ferr != nil {
			fmt.Fprintf(os.Stderr, "warning: finish run: %v\n", ferr)
		}
		return Result{RunID: c.runID}, serr
	}
	res := Result{RunID: c.runID, PagesOK: done, PagesErr: errs, Records: w.count(), Duplicates: c.duplicates}
	finishWarn := func(status string) {
		if ferr := c.db.FinishRun(c.runID, done, errs, status); ferr != nil {
			fmt.Fprintf(os.Stderr, "warning: finish run: %v\n", ferr)
		}
		c.logFinish(status, done, errs)
	}
	if sinkErr != nil {
		finishWarn("error")
		return res, sinkErr
	}
	if pumpErr != nil {
		finishWarn("error")
		return res, pumpErr
	}
	if runErr != nil && !errors.Is(runErr, context.Canceled) {
		finishWarn("error")
		return res, runErr
	}

	status := "finished"
	if ctx.Err() != nil || (runErr != nil && errors.Is(runErr, context.Canceled)) {
		status = "interrupted"
	}
	if status == "finished" {
		c.warnBudgetLeftPending(pending)
	}
	if ferr := c.db.FinishRun(c.runID, done, errs, status); ferr != nil {
		return Result{RunID: c.runID}, ferr
	}
	c.logFinish(status, done, errs)
	return res, nil
}

func hashTask(t core.FetchTask) string {
	if t.URLHash != "" {
		return t.URLHash
	}
	return t.URL
}

func newRunID() string {
	return fmt.Sprintf("%d-crawl", time.Now().UnixNano())
}
