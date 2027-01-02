package recipe

// Specs are the typed, per-kind halves of a recipe: one struct per kind,
// one field per recipe key, every yaml tag the CLI flag's name in
// snake_case (`max_pages` = `--max-pages`). The cli maps these onto its own
// options structs (cli/run.go toXxxOptions); nothing downstream is re-mapped.
// A field absent from the file keeps its zero value — except a key whose CLI
// default is not its zero value, which is a pointer (CrawlSpec.SameHost).

// ScrapeSpec is `magpie scrape`. Excluded on purpose: the --actions FILE
// flag (recipes inline `actions`) and the root globals (--config, --cache-db,
// --max-cost, --api-key, --proxy-file), which stay global like every command.
type ScrapeSpec struct {
	URL             string   `yaml:"url"`
	Schema          string   `yaml:"schema"`      // file path or library name; a path resolves against the recipe's directory
	Vertical        string   `yaml:"vertical"`    // auto or a name
	Render          string   `yaml:"render"`      // auto|static|browser
	PageFormat      string   `yaml:"page_format"` // markdown|llm|text|json|html|raw|screenshot|tables
	Format          string   `yaml:"format"`      // json|jsonl
	Out             string   `yaml:"out"`         // against the cwd
	NoCache         bool     `yaml:"no_cache"`
	Include         []string `yaml:"include"`
	Exclude         []string `yaml:"exclude"`
	OnlyMainContent bool     `yaml:"only_main_content"`
	HeaderProfile   string   `yaml:"header_profile"` // request header bundle
	As              string   `yaml:"as"`             // saved credential profile (a different flag from header_profile)
	Cookies         string   `yaml:"cookies"`
	Browser         string   `yaml:"browser"`
	Viewport        string   `yaml:"viewport"`
	Lang            string   `yaml:"lang"`
	Actions         []string `yaml:"actions"`
	CaptureXHR      []string `yaml:"capture_xhr"`
	SuggestAPI      bool     `yaml:"suggest_api"`
	CDP             string   `yaml:"cdp_url"`
	Headers         []string `yaml:"headers"`
	BlockAssets     bool     `yaml:"block_assets"`
	BlockTrackers   bool     `yaml:"block_trackers"`
	FullPage        bool     `yaml:"full_page"`
	Provider        string   `yaml:"provider"`
	Model           string   `yaml:"model"`
}

// CrawlSpec is `magpie crawl`. `url` xor `seeds_file`; `schema` or
// `corpus`. Excluded on purpose: --resume and --status (operational), the
// --actions FILE flag.
type CrawlSpec struct {
	URL          string `yaml:"url"`
	SeedsFile    string `yaml:"seeds_file"` // resolves against the recipe's directory
	Schema       string `yaml:"schema"`
	Corpus       bool   `yaml:"corpus"`
	Chunk        bool   `yaml:"chunk"`
	ChunkTokens  int    `yaml:"chunk_tokens"`
	ChunkOverlap int    `yaml:"chunk_overlap"`
	Format       string `yaml:"format"` // jsonl|json|csv|sqlite|xlsx|parquet
	Out          string `yaml:"out"`    // against the cwd
	MaxPages     int    `yaml:"max_pages"`
	MaxDepth     int    `yaml:"max_depth"`
	Concurrency  int    `yaml:"concurrency"`
	// SameHost is a pointer because the CLI default is true: nil = unset
	// (the default applies), false = the recipe turned it off.
	SameHost        *bool    `yaml:"same_host"`
	Rate            float64  `yaml:"rate"`
	IgnoreRobots    bool     `yaml:"ignore_robots"`
	ExporterCmd     string   `yaml:"exporter_cmd"`
	PathPrefix      string   `yaml:"path_prefix"`
	Include         []string `yaml:"include"`
	Exclude         []string `yaml:"exclude"`
	AllowSubdomains bool     `yaml:"allow_subdomains"`
	NoSitemap       bool     `yaml:"no_sitemap"`
	SitemapOnly     bool     `yaml:"sitemap_only"`
	AutoThrottle    bool     `yaml:"auto_throttle"`
	Browser         string   `yaml:"browser"`
	Lang            string   `yaml:"lang"`
	Vertical        string   `yaml:"vertical"`
	Cookies         string   `yaml:"cookies"`
	Headers         []string `yaml:"headers"`
	As              string   `yaml:"as"`
	CDP             string   `yaml:"cdp_url"`
	Render          string   `yaml:"render"`
	BlockAssets     bool     `yaml:"block_assets"`
	BlockTrackers   bool     `yaml:"block_trackers"`
	Actions         []string `yaml:"actions"`
	Provider        string   `yaml:"provider"`
	Model           string   `yaml:"model"`
}

// BatchSpec is `magpie batch`: the recipe IS the URL list (`urls` inline),
// so the --file flag is excluded on purpose.
type BatchSpec struct {
	URLs            []string `yaml:"urls"`
	Format          string   `yaml:"format"` // jsonl|json|csv|sqlite
	Concurrency     int      `yaml:"concurrency"`
	Out             string   `yaml:"out"` // against the cwd
	Render          string   `yaml:"render"`
	Profile         string   `yaml:"profile"` // request header bundle
	Browser         string   `yaml:"browser"`
	Cookies         string   `yaml:"cookies"`
	Lang            string   `yaml:"lang"`
	Include         []string `yaml:"include"`
	Exclude         []string `yaml:"exclude"`
	OnlyMainContent bool     `yaml:"only_main_content"`
	Schema          string   `yaml:"schema"`
	Vertical        string   `yaml:"vertical"`
	Headers         []string `yaml:"headers"`
	As              string   `yaml:"as"`
	CDP             string   `yaml:"cdp_url"`
	Provider        string   `yaml:"provider"`
	Model           string   `yaml:"model"`
}

// WatchSpec is `magpie watch`. Without `once` the loop repeats until
// Ctrl-C, exactly like the CLI — the scheduler is cron/systemd/GitHub
// Actions driving `once: true`.
type WatchSpec struct {
	URL      string `yaml:"url"`
	Every    string `yaml:"every"` // a duration, at least the CLI floor (30s)
	Webhook  string `yaml:"webhook"`
	Once     bool   `yaml:"once"`
	Render   string `yaml:"render"`
	Lang     string `yaml:"lang"`
	JQ       string `yaml:"jq"`
	JSONDiff bool   `yaml:"json_diff"`
}

// ResearchSpec is `magpie research`. A recipe never prompts for the plan:
// `yes` is implied and therefore not a key.
type ResearchSpec struct {
	Question       string   `yaml:"question"`
	Effort         string   `yaml:"effort"` // quick|standard|deep
	Provider       string   `yaml:"provider"`
	Model          string   `yaml:"model"`
	JudgeProvider  string   `yaml:"judge_provider"`
	JudgeModel     string   `yaml:"judge_model"`
	AllowDomain    []string `yaml:"allow_domain"`
	DenyDomain     []string `yaml:"deny_domain"`
	PreferDomain   []string `yaml:"prefer_domain"`
	SearchProvider []string `yaml:"search_provider"`
	From           string   `yaml:"from"` // YYYY-MM-DD
	To             string   `yaml:"to"`   // YYYY-MM-DD
	JSON           bool     `yaml:"json"`
}
