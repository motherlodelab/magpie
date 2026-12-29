package magpie

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/config"
	"github.com/motherlodelab/magpie/crawl"
	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/plugin/wasm"
	"github.com/motherlodelab/magpie/scrape"
	"github.com/motherlodelab/magpie/store"
)

var (
	proxyPoolMu    sync.Mutex
	proxyPoolOwner atomic.Uint64
)

// Client owns a magpie SQLite store, resolved configuration, and any compiled
// WASM transform plugins. A Client is safe for concurrent use by multiple
// goroutines; call [Client.Close] when done.
type Client struct {
	cfg          config.Config
	db           *store.DB
	wasmChain    *wasm.Chain
	extractor    extract.Extractor
	tempDB       bool
	tempDir      string
	setProxyPool bool
	proxyPoolGen uint64

	opMu      sync.RWMutex
	closed    bool
	closeOnce sync.Once
	closeErr  error
}

// New constructs a [Client] from opts.
func New(opts ...ClientOption) (*Client, error) {
	var o clientOptions
	for _, fn := range opts {
		if fn != nil {
			fn(&o)
		}
	}

	cfg, err := resolveConfig(o)
	if err != nil {
		return nil, err
	}

	if o.hasProvider {
		if o.provider != "" {
			cfg.ExtractProvider = o.provider
		}
		if o.model != "" {
			cfg.Model = o.model
		} else if o.provider != "" {
			cfg.Model = config.DefaultModel(o.provider)
		}
		if o.apiKey != "" {
			cfg.APIKeyFlag = o.apiKey
		}
	}
	if cfg.ExtractProvider != "" && cfg.Model == "" {
		cfg.Model = config.DefaultModel(cfg.ExtractProvider)
	}
	if o.hasMaxCost {
		if o.maxCost < 0 {
			return nil, fmt.Errorf("magpie: max cost must be >= 0, got %v", o.maxCost)
		}
		cfg.MaxCost = o.maxCost
	}
	if len(o.wasmPaths) > 0 {
		cfg.WASMTransforms = append(slices.Clone(cfg.WASMTransforms), o.wasmPaths...)
	}

	var setProxyPool bool
	var proxyPoolGen uint64
	if o.proxyFile != "" {
		if _, err := fetch.ValidateProxyEnv(o.proxyFile, "", ""); err != nil {
			return nil, fmt.Errorf("magpie: proxy file %s: %w", o.proxyFile, err)
		}
		raw, err := os.ReadFile(o.proxyFile)
		if err != nil {
			return nil, fmt.Errorf("magpie: read proxy file %s: %w", o.proxyFile, err)
		}
		proxyPoolMu.Lock()
		err = fetch.ConfigureProxyPool(strings.Split(string(raw), "\n"), "")
		if err == nil {
			setProxyPool = true
			proxyPoolGen = proxyPoolOwner.Add(1)
		}
		proxyPoolMu.Unlock()
		if err != nil {
			return nil, fmt.Errorf("magpie: proxy file %s: %w", o.proxyFile, err)
		}
	}

	cleanupProxy := func() {
		if setProxyPool {
			proxyPoolMu.Lock()
			if proxyPoolOwner.Load() == proxyPoolGen {
				_ = fetch.ConfigureProxyPool(nil, "") //nolint:errcheck // startup rollback
			}
			proxyPoolMu.Unlock()
		}
	}

	var tempDir string
	dbPath := o.dbPath
	if o.tempDB {
		dir, err := os.MkdirTemp("", "magpie-*")
		if err != nil {
			cleanupProxy()
			return nil, fmt.Errorf("magpie: create temp db dir: %w", err)
		}
		tempDir = dir
		dbPath = filepath.Join(dir, "cache.db")
	} else if dbPath == "" {
		dbPath = cfg.CacheDB
		if dbPath == "" {
			dbPath = config.DefaultDBPath()
		}
	}

	db, err := store.Open(dbPath)
	if err != nil {
		if tempDir != "" {
			_ = os.RemoveAll(tempDir) //nolint:errcheck // startup rollback
		}
		cleanupProxy()
		return nil, fmt.Errorf("magpie: open db: %w", err)
	}

	var wasmChain *wasm.Chain
	if len(cfg.WASMTransforms) > 0 {
		chain, err := wasm.LoadChain(context.Background(), cfg.WASMTransforms, wasm.Options{})
		if err != nil {
			_ = db.Close() //nolint:errcheck // startup rollback
			if tempDir != "" {
				_ = os.RemoveAll(tempDir) //nolint:errcheck // startup rollback
			}
			cleanupProxy()
			return nil, fmt.Errorf("magpie: load wasm transforms: %w", err)
		}
		wasmChain = chain
	}

	return &Client{
		cfg:          cfg,
		db:           db,
		wasmChain:    wasmChain,
		extractor:    o.extractor,
		tempDB:       o.tempDB,
		tempDir:      tempDir,
		setProxyPool: setProxyPool,
		proxyPoolGen: proxyPoolGen,
	}, nil
}

// Close releases the underlying SQLite store, any compiled WASM transform
// runners, any proxy pool installed via [WithProxyFile] (if still owned by
// this Client), and any temporary directory created by [WithTempDB]. Close
// waits for in-flight operations to finish and is safe to call more than once.
func (c *Client) Close() error {
	if c == nil {
		return nil
	}
	c.closeOnce.Do(func() {
		c.opMu.Lock()
		defer c.opMu.Unlock()
		c.closed = true
		var errs []error
		if c.wasmChain != nil {
			if err := c.wasmChain.Close(context.Background()); err != nil {
				errs = append(errs, err)
			}
		}
		if c.db != nil {
			if err := c.db.Close(); err != nil {
				errs = append(errs, err)
			}
		}
		if c.setProxyPool {
			proxyPoolMu.Lock()
			if proxyPoolOwner.Load() == c.proxyPoolGen {
				if err := fetch.ConfigureProxyPool(nil, ""); err != nil {
					errs = append(errs, err)
				}
			}
			proxyPoolMu.Unlock()
		}
		if c.tempDir != "" {
			if err := os.RemoveAll(c.tempDir); err != nil {
				errs = append(errs, err)
			}
		}
		c.closeErr = errors.Join(errs...)
	})
	return c.closeErr
}

// Scrape fetches, cleans, and optionally extracts structured data from rawURL.
func (c *Client) Scrape(ctx context.Context, rawURL string, opts ...ScrapeOption) (scrape.Result, error) {
	c.opMu.RLock()
	if c.closed {
		c.opMu.RUnlock()
		return scrape.Result{}, ErrClosed
	}
	defer c.opMu.RUnlock()

	o := scrape.Options{
		Render:     c.cfg.Render,
		Provider:   c.cfg.ExtractProvider,
		Model:      c.cfg.Model,
		MaxCost:    c.cfg.MaxCost,
		UseCache:   !c.cfg.NoCache,
		OllamaHost: c.cfg.OllamaHost,
		WASMChain:  c.wasmChain,
	}
	for _, fn := range opts {
		if fn != nil {
			fn(&o)
		}
	}
	return scrape.Run(ctx, c.scrapeDeps(), rawURL, o)
}

// Crawl runs a breadth-first crawl starting at seedURL. When neither
// [WithCrawlSchema] nor [WithCrawlVertical] is set, Crawl defaults to
// zero-LLM corpus mode; pass [WithOnRecord] or [WithCrawlOut] to consume
// emitted records.
func (c *Client) Crawl(ctx context.Context, seedURL string, opts ...CrawlOption) (crawl.Result, error) {
	c.opMu.RLock()
	if c.closed {
		c.opMu.RUnlock()
		return crawl.Result{}, ErrClosed
	}
	defer c.opMu.RUnlock()

	co := crawlOptions{
		opts: crawl.Options{
			SeedURL:   seedURL,
			SameHost:  true,
			Render:    c.cfg.Render,
			Provider:  c.cfg.ExtractProvider,
			Model:     c.cfg.Model,
			MaxCost:   c.cfg.MaxCost,
			DB:        c.db,
			WASMChain: c.wasmChain,
		},
	}
	for _, fn := range opts {
		if fn != nil {
			fn(&co)
		}
	}
	o := co.opts
	if !co.corpusSet && o.Schema == nil && o.Vertical == "" {
		o.Corpus = true
	}
	if !co.formatSet && !co.outSet {
		if o.Corpus {
			o.Format = "jsonl"
			o.Out = os.DevNull
		} else {
			o.Format = "sqlite"
			o.Out = ""
		}
	}
	if o.RunID == "" && !o.Resume {
		o.RunID = store.NewRunID()
	}

	explicitVertical := o.Vertical != "" && o.Vertical != "auto"
	keyless := o.Corpus || explicitVertical
	if !keyless {
		key := c.apiKeyFor(o.Provider)
		if key == "" && extract.NeedsAPIKey(o.Provider) {
			return crawl.Result{}, fmt.Errorf("magpie: crawl: provider %s: %w", o.Provider, scrape.ErrMissingKey)
		}
		if extract.NeedsOAuth(o.Provider) {
			if err := c.oauthPreflight(o.Provider); err != nil {
				return crawl.Result{}, fmt.Errorf("magpie: crawl: provider %s: %w", o.Provider, err)
			}
		}
		ex, err := c.extractorFor(o.Provider, key, o.Model, o.Schema, o.RunID)
		if err != nil {
			return crawl.Result{}, err
		}
		o.Extractor = ex
		if c.extractor == nil {
			o.Propose = c.proposeFor(o.Provider, key, o.Model, o.RunID, o.MaxCost)
		}
	}

	return crawl.Run(ctx, o)
}

// Extract runs structured schema extraction over inline HTML or markdown
// content without making any network fetch, mirroring POST /api/v1/extract.
func (c *Client) Extract(ctx context.Context, content string, schema *extract.Schema, opts ...ExtractOption) (extract.ExtractResult, error) {
	c.opMu.RLock()
	if c.closed {
		c.opMu.RUnlock()
		return extract.ExtractResult{}, ErrClosed
	}
	defer c.opMu.RUnlock()
	if schema == nil {
		return extract.ExtractResult{}, fmt.Errorf("magpie: extract: nil schema")
	}
	if err := extract.ValidateListShape(schema); err != nil {
		return extract.ExtractResult{}, fmt.Errorf("magpie: extract: %w", err)
	}
	var eo extractOptions
	for _, fn := range opts {
		if fn != nil {
			fn(&eo)
		}
	}
	switch eo.contentType {
	case "", "html", "markdown":
	default:
		return extract.ExtractResult{}, fmt.Errorf("magpie: extract: content_type %q must be html|markdown", eo.contentType)
	}

	var extraChain *wasm.Chain
	if len(eo.wasmPaths) > 0 {
		ch, err := wasm.LoadChain(ctx, eo.wasmPaths, wasm.Options{})
		if err != nil {
			return extract.ExtractResult{}, fmt.Errorf("magpie: extract: %w", err)
		}
		defer func() { _ = ch.Close(context.WithoutCancel(ctx)) }() //nolint:errcheck // teardown unactionable
		extraChain = ch
	}

	var cleaned clean.CleanedPage
	if eo.contentType == "markdown" {
		cleaned = clean.CleanedPage{Markdown: content}
	} else {
		var err error
		cleaned, err = clean.Clean(ctx, clean.RawPage{HTML: []byte(content)})
		if err != nil {
			return extract.ExtractResult{}, fmt.Errorf("magpie: extract: clean: %w", err)
		}
	}

	provider := cmp.Or(eo.provider, c.cfg.ExtractProvider)
	model := eo.model
	if model == "" {
		if eo.provider != "" {
			model = config.DefaultModel(eo.provider)
		} else {
			model = c.cfg.Model
		}
	}
	key := c.apiKeyFor(provider)
	if key == "" && extract.NeedsAPIKey(provider) {
		return extract.ExtractResult{}, fmt.Errorf("magpie: extract: provider %s: %w", provider, scrape.ErrMissingKey)
	}
	if extract.NeedsOAuth(provider) {
		if err := c.oauthPreflight(provider); err != nil {
			return extract.ExtractResult{}, fmt.Errorf("magpie: extract: provider %s: %w", provider, err)
		}
	}

	runID := store.NewRunID()
	if err := c.db.BeginRun(runID, "extract"); err != nil {
		return extract.ExtractResult{}, fmt.Errorf("magpie: extract: begin run: %w", err)
	}
	okCount, errCount, status := 0, 1, "error"
	defer func() {
		if status == "error" && ctx.Err() != nil {
			errCount, status = 0, "interrupted"
		}
		if err := c.db.FinishRun(runID, okCount, errCount, status); err != nil {
			fmt.Fprintf(os.Stderr, "warning: finish run: %v\n", err)
		}
	}()

	promptText := "Extract structured data.\n" + string(cleaned.StructuredData) + "\n" + cleaned.Markdown
	if err := scrape.CheckCostCeiling(c.db, runID, provider, model, promptText, c.cfg.MaxCost); err != nil {
		errCount = 0
		return extract.ExtractResult{}, fmt.Errorf("magpie: extract: %w", err)
	}

	ex, err := c.extractorFor(provider, key, model, schema, runID)
	if err != nil {
		return extract.ExtractResult{}, err
	}
	res, err := ex.Extract(ctx, extract.ExtractInput{
		Markdown:       cleaned.Markdown,
		StructuredData: cleaned.StructuredData,
		Schema:         schema,
	})
	if err != nil {
		return extract.ExtractResult{}, err
	}

	if res.Record != nil {
		rec := res.Record
		kept := true
		for _, ch := range []*wasm.Chain{c.wasmChain, extraChain} {
			if ch == nil || !kept {
				continue
			}
			var werr error
			rec, kept, werr = ch.TransformRecord(ctx, rec)
			if werr != nil {
				return extract.ExtractResult{}, fmt.Errorf("magpie: extract: %w", werr)
			}
		}
		if !kept {
			res.Record = nil
			res.Raw = nil
		} else if c.wasmChain != nil || extraChain != nil {
			raw, merr := json.Marshal(rec)
			if merr != nil {
				return extract.ExtractResult{}, fmt.Errorf("magpie: extract: marshal transformed record: %w", merr)
			}
			res.Record = rec
			res.Raw = raw
		}
	}

	okCount, errCount, status = 1, 0, "finished"
	return res, nil
}

// Batch scrapes urls concurrently and returns one [scrape.BatchItem] per URL
// in input order. Per-URL failures are captured on the corresponding item's
// Error field rather than aborting the entire batch.
func (c *Client) Batch(ctx context.Context, urls []string, opts ...BatchOption) ([]scrape.BatchItem, error) {
	c.opMu.RLock()
	if c.closed {
		c.opMu.RUnlock()
		return nil, ErrClosed
	}
	defer c.opMu.RUnlock()

	bo := scrape.BatchOptions{
		Concurrency: scrape.DefaultBatchConcurrency,
		Render:      c.cfg.Render,
		Provider:    c.cfg.ExtractProvider,
		Model:       c.cfg.Model,
		MaxCost:     c.cfg.MaxCost,
		WASMChain:   c.wasmChain,
	}
	for _, fn := range opts {
		if fn != nil {
			fn(&bo)
		}
	}
	return scrape.Batch(ctx, c.scrapeDeps(), urls, bo)
}

// Map discovers sitemap-listed URLs for seedURL's origin (via robots.txt
// Sitemap directives or /sitemap.xml) with zero LLM calls.
func (c *Client) Map(ctx context.Context, seedURL string, opts ...MapOption) ([]string, error) {
	c.opMu.RLock()
	if c.closed {
		c.opMu.RUnlock()
		return nil, ErrClosed
	}
	defer c.opMu.RUnlock()
	u, err := url.Parse(seedURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, fmt.Errorf("magpie: map: seed URL must be an http(s) URL, got %q", seedURL)
	}
	var mo mapOptions
	for _, fn := range opts {
		if fn != nil {
			fn(&mo)
		}
	}
	urls, _, err := crawl.ListSitemapURLs(ctx, mo.fetcher, seedURL)
	if err != nil {
		return nil, err
	}
	if mo.limit > 0 && len(urls) > mo.limit {
		urls = urls[:mo.limit]
	}
	if urls == nil {
		urls = []string{}
	}
	return urls, nil
}
