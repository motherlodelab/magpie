package magpie

import (
	"slices"
	"time"

	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/config"
	"github.com/motherlodelab/magpie/crawl"
	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/scrape"
	"github.com/motherlodelab/magpie/vertical"
)

// ClientOption configures a [Client] created by [New].
type ClientOption func(*clientOptions)

type clientOptions struct {
	configPath string
	hasConfig  bool
	cfg        config.Config
	dbPath     string
	tempDB     bool

	hasProvider bool
	provider    string
	model       string
	apiKey      string

	hasMaxCost bool
	maxCost    float64

	proxyFile string
	wasmPaths []string
	extractor extract.Extractor
}

// WithConfigPath loads configuration from path instead of the default
// ~/.config/magpie/config.yaml.
func WithConfigPath(path string) ClientOption {
	return func(o *clientOptions) {
		o.configPath = path
	}
}

// WithConfig uses cfg directly without reading a config file from disk.
func WithConfig(cfg config.Config) ClientOption {
	return func(o *clientOptions) {
		o.hasConfig = true
		o.cfg = cfg
	}
}

// WithDBPath opens the SQLite cache and history store at path.
func WithDBPath(path string) ClientOption {
	return func(o *clientOptions) {
		o.dbPath = path
	}
}

// WithTempDB creates an isolated SQLite store in a temporary directory that is
// removed when [Client.Close] is called. When neither [WithConfig] nor
// [WithConfigPath] is set, WithTempDB avoids reading ~/.config/magpie or the
// OS keyring.
func WithTempDB() ClientOption {
	return func(o *clientOptions) {
		o.tempDB = true
	}
}

// WithProvider overrides the LLM extraction provider, model, and API key.
// An empty model selects [config.DefaultModel] for provider; an empty apiKey
// falls back to environment variables (and the OS keyring unless [WithTempDB]
// is active).
func WithProvider(provider, model, apiKey string) ClientOption {
	return func(o *clientOptions) {
		o.hasProvider = true
		o.provider = provider
		o.model = model
		o.apiKey = apiKey
	}
}

// WithMaxCost sets the per-run USD spend ceiling for LLM extraction calls.
func WithMaxCost(usd float64) ClientOption {
	return func(o *clientOptions) {
		o.hasMaxCost = true
		o.maxCost = usd
	}
}

// WithProxyFile loads and activates a proxy pool file via the process-global
// fetch proxy pool ([fetch.ConfigureProxyPool]). Because the pool is shared
// process-wide, concurrent Clients with different proxy files are not isolated
// from one another. Closing a Client only clears the pool if that Client
// configured it and no newer Client has replaced it.
func WithProxyFile(path string) ClientOption {
	return func(o *clientOptions) {
		o.proxyFile = path
	}
}

// WithWASM configures default .wasm transform plugins applied to extracted
// records across Scrape, Crawl, Batch, and Extract calls. Plugins are compiled
// eagerly in [New] and released on [Client.Close].
func WithWASM(paths ...string) ClientOption {
	return func(o *clientOptions) {
		o.wasmPaths = append(o.wasmPaths, slices.Clone(paths)...)
	}
}

// WithExtractor injects a custom [extract.Extractor] for schema extraction
// across Scrape, Crawl, Batch, and Extract calls without requiring live LLM
// API keys or OS keyring access.
func WithExtractor(ex extract.Extractor) ClientOption {
	return func(o *clientOptions) {
		o.extractor = ex
	}
}

// ScrapeOption configures a single [Client.Scrape] call.
type ScrapeOption func(*scrape.Options)

// WithSchema enables structured extraction against sch.
func WithSchema(sch *extract.Schema) ScrapeOption {
	return func(o *scrape.Options) {
		o.Schema = sch
	}
}

// WithPageFormat selects the rendered output format (markdown|llm|text|json|html|raw|screenshot|tables).
func WithPageFormat(format string) ScrapeOption {
	return func(o *scrape.Options) {
		o.PageFormat = format
	}
}

// WithRender selects the fetch rendering mode (auto|static|browser).
func WithRender(mode string) ScrapeOption {
	return func(o *scrape.Options) {
		o.Render = mode
	}
}

// WithVertical selects a zero-LLM typed vertical extractor ("auto" or a vertical name).
func WithVertical(name string) ScrapeOption {
	return func(o *scrape.Options) {
		o.Vertical = name
	}
}

// WithUseCache toggles selector-cache reuse for schema scrapes.
func WithUseCache(use bool) ScrapeOption {
	return func(o *scrape.Options) {
		o.UseCache = use
	}
}

// WithScrapeWASM appends .wasm transform plugin paths to the client's defaults
// for a single scrape call.
func WithScrapeWASM(paths ...string) ScrapeOption {
	return func(o *scrape.Options) {
		o.WASMTransforms = append(o.WASMTransforms, slices.Clone(paths)...)
	}
}

// WithScope sets CSS include/exclude/main-content cleaning scope for a scrape.
func WithScope(scope clean.Scope) ScrapeOption {
	return func(o *scrape.Options) {
		o.Scope = scope
	}
}

// WithHeaders adds "Name: value" request headers to a scrape.
func WithHeaders(headers ...string) ScrapeOption {
	return func(o *scrape.Options) {
		o.Headers = append(o.Headers, slices.Clone(headers)...)
	}
}

// WithCookies attaches a raw Cookie header value to a scrape.
func WithCookies(cookies string) ScrapeOption {
	return func(o *scrape.Options) {
		o.Cookies = cookies
	}
}

// WithTimeout sets the per-request fetch budget for a scrape.
func WithTimeout(d time.Duration) ScrapeOption {
	return func(o *scrape.Options) {
		o.Timeout = d
	}
}

// WithProxy sets a per-call proxy override for a scrape.
func WithProxy(proxy string) ScrapeOption {
	return func(o *scrape.Options) {
		o.Proxy = proxy
	}
}

// ExtractOption configures a single [Client.Extract] call.
type ExtractOption func(*extractOptions)

type extractOptions struct {
	contentType string
	provider    string
	model       string
	wasmPaths   []string
}

// WithContentType selects how inline content is prepared before extraction:
// "html" (default, cleaned to markdown + JSON-LD) or "markdown" (passed through).
func WithContentType(contentType string) ExtractOption {
	return func(o *extractOptions) {
		o.contentType = contentType
	}
}

// WithExtractProvider overrides the provider and model for a single [Client.Extract] call.
func WithExtractProvider(provider, model string) ExtractOption {
	return func(o *extractOptions) {
		o.provider = provider
		o.model = model
	}
}

// WithExtractWASM appends .wasm transform plugin paths for a single [Client.Extract] call.
func WithExtractWASM(paths ...string) ExtractOption {
	return func(o *extractOptions) {
		o.wasmPaths = append(o.wasmPaths, slices.Clone(paths)...)
	}
}

// CrawlOption configures a single [Client.Crawl] call.
type CrawlOption func(*crawlOptions)

type crawlOptions struct {
	opts        crawl.Options
	corpusSet   bool
	formatSet   bool
	outSet      bool
	sameHostSet bool
}

// WithCrawlSchema enables structured extraction for a crawl against sch.
func WithCrawlSchema(sch *extract.Schema) CrawlOption {
	return func(o *crawlOptions) {
		o.opts.Schema = sch
	}
}

// WithCorpus explicitly enables or disables schema-less corpus mode.
func WithCorpus(corpus bool) CrawlOption {
	return func(o *crawlOptions) {
		o.opts.Corpus = corpus
		o.corpusSet = true
	}
}

// WithMaxPages caps the number of pages fetched in a crawl.
func WithMaxPages(n int) CrawlOption {
	return func(o *crawlOptions) {
		o.opts.MaxPages = n
	}
}

// WithMaxDepth sets the maximum link depth from the seed URL.
func WithMaxDepth(n int) CrawlOption {
	return func(o *crawlOptions) {
		o.opts.MaxDepth = n
	}
}

// WithSameHost restricts link following to the seed URL's host (default true).
func WithSameHost(sameHost bool) CrawlOption {
	return func(o *crawlOptions) {
		o.opts.SameHost = sameHost
		o.sameHostSet = true
	}
}

// WithCrawlWorkers sets the number of concurrent fetch workers for a crawl.
func WithCrawlWorkers(n int) CrawlOption {
	return func(o *crawlOptions) {
		o.opts.FetchWorkers = n
	}
}

// WithRate sets the per-host requests-per-second limit for a crawl.
func WithRate(rps float64) CrawlOption {
	return func(o *crawlOptions) {
		o.opts.Rate = rps
	}
}

// WithIgnoreRobots controls whether robots.txt rules are ignored during a crawl.
func WithIgnoreRobots(ignore bool) CrawlOption {
	return func(o *crawlOptions) {
		o.opts.IgnoreRobots = ignore
	}
}

// WithPathPrefix restricts crawled URLs to paths starting with prefix.
func WithPathPrefix(prefix string) CrawlOption {
	return func(o *crawlOptions) {
		o.opts.PathPrefix = prefix
	}
}

// WithInclude restricts crawled URLs to those matching any of globs.
func WithInclude(globs ...string) CrawlOption {
	return func(o *crawlOptions) {
		o.opts.Include = append(o.opts.Include, slices.Clone(globs)...)
	}
}

// WithExclude skips crawled URLs matching any of globs.
func WithExclude(globs ...string) CrawlOption {
	return func(o *crawlOptions) {
		o.opts.Exclude = append(o.opts.Exclude, slices.Clone(globs)...)
	}
}

// WithNoSitemap disables automatic sitemap expansion during crawl seeding.
func WithNoSitemap(noSitemap bool) CrawlOption {
	return func(o *crawlOptions) {
		o.opts.NoSitemap = noSitemap
	}
}

// WithOnRecord registers a callback invoked serially for each extracted or
// corpus record emitted by the crawl.
func WithOnRecord(fn func(map[string]any)) CrawlOption {
	return func(o *crawlOptions) {
		o.opts.OnRecord = fn
	}
}

// WithCrawlOut writes crawl records to path using format (jsonl|json|csv|sqlite|xlsx|parquet).
func WithCrawlOut(format, path string) CrawlOption {
	return func(o *crawlOptions) {
		o.opts.Format = format
		o.opts.Out = path
		o.formatSet = format != ""
		o.outSet = path != ""
	}
}

// WithCrawlVertical selects a zero-LLM vertical extractor for a crawl.
func WithCrawlVertical(name string) CrawlOption {
	return func(o *crawlOptions) {
		o.opts.Vertical = name
	}
}

// WithCrawlWASM appends .wasm transform plugin paths for a single crawl call.
func WithCrawlWASM(paths ...string) CrawlOption {
	return func(o *crawlOptions) {
		o.opts.WASMTransforms = append(o.opts.WASMTransforms, slices.Clone(paths)...)
	}
}

// BatchOption configures a single [Client.Batch] call.
type BatchOption func(*scrape.BatchOptions)

// WithBatchConcurrency sets the worker pool size for a batch scrape.
func WithBatchConcurrency(n int) BatchOption {
	return func(o *scrape.BatchOptions) {
		o.Concurrency = n
	}
}

// WithBatchSchema enables structured extraction for every URL in a batch.
func WithBatchSchema(sch *extract.Schema) BatchOption {
	return func(o *scrape.BatchOptions) {
		o.Schema = sch
	}
}

// WithBatchRender selects the fetch rendering mode (auto|static|browser) for a batch.
func WithBatchRender(mode string) BatchOption {
	return func(o *scrape.BatchOptions) {
		o.Render = mode
	}
}

// WithBatchVertical selects a zero-LLM typed vertical extractor for a batch.
func WithBatchVertical(name string) BatchOption {
	return func(o *scrape.BatchOptions) {
		o.Vertical = name
	}
}

// WithBatchWASM appends .wasm transform plugin paths for a single batch call.
func WithBatchWASM(paths ...string) BatchOption {
	return func(o *scrape.BatchOptions) {
		o.WASMTransforms = append(o.WASMTransforms, slices.Clone(paths)...)
	}
}

// MapOption configures a single [Client.Map] call.
type MapOption func(*mapOptions)

type mapOptions struct {
	fetcher vertical.Fetcher
	limit   int
}

// WithMapLimit caps the number of sitemap URLs returned by [Client.Map].
func WithMapLimit(n int) MapOption {
	return func(o *mapOptions) {
		o.limit = n
	}
}

// WithMapFetcher injects a custom [vertical.Fetcher] for [Client.Map].
func WithMapFetcher(f vertical.Fetcher) MapOption {
	return func(o *mapOptions) {
		o.fetcher = f
	}
}
