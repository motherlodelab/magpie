package scrape

import (
	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/crawl"
	"github.com/motherlodelab/magpie/recipe"
)

// RecipeDryRunOut is the canonical dry-run output shared by `magpie run --dry-run`
// and `POST /api/v1/recipes/run` with `dry_run: true`.
type RecipeDryRunOut struct {
	Kind    string            `json:"kind"`
	Vars    map[string]string `json:"vars"`
	Options any               `json:"options"`
}

// ParseAndValidateRecipe parses YAML recipe bytes, substitutes vars, and
// validates structural constraints. Shared by CLI and REST surfaces.
func ParseAndValidateRecipe(data []byte, vars map[string]string) (*recipe.Recipe, error) {
	r, err := recipe.Parse(data)
	if err != nil {
		return nil, err
	}
	if err := r.Substitute(vars); err != nil {
		return nil, err
	}
	if err := r.Validate(); err != nil {
		return nil, err
	}
	return r, nil
}

// RecipeToScrapeOptions maps a recipe.ScrapeSpec onto scrape.Options.
func RecipeToScrapeOptions(s *recipe.ScrapeSpec) Options {
	return Options{
		Render:     s.Render,
		Provider:   s.Provider,
		Model:      s.Model,
		UseCache:   !s.NoCache,
		PageFormat: s.PageFormat,
		Scope: clean.Scope{
			Include:         s.Include,
			Exclude:         s.Exclude,
			OnlyMainContent: s.OnlyMainContent,
		},
		Profile:       s.HeaderProfile,
		Cookies:       s.Cookies,
		Browser:       s.Browser,
		Vertical:      s.Vertical,
		Viewport:      s.Viewport,
		Actions:       s.Actions,
		Lang:          s.Lang,
		Headers:       s.Headers,
		CaptureXHR:    s.CaptureXHR,
		CDP:           s.CDP,
		SuggestAPI:    s.SuggestAPI,
		BlockAssets:   s.BlockAssets,
		BlockTrackers: s.BlockTrackers,
		FullPage:      s.FullPage,
	}
}

// RecipeToCrawlOptions maps a recipe.CrawlSpec onto crawl.Options, applying
// the standard CLI/API defaults where the recipe omits optional fields.
func RecipeToCrawlOptions(s *recipe.CrawlSpec) crawl.Options {
	o := crawl.Options{
		SeedURL:         s.URL,
		Format:          s.Format,
		Out:             s.Out,
		MaxPages:        s.MaxPages,
		MaxDepth:        s.MaxDepth,
		FetchWorkers:    s.Concurrency,
		SameHost:        s.SameHost == nil || *s.SameHost,
		Rate:            s.Rate,
		IgnoreRobots:    s.IgnoreRobots,
		Provider:        s.Provider,
		Model:           s.Model,
		Corpus:          s.Corpus,
		PathPrefix:      s.PathPrefix,
		Include:         s.Include,
		Exclude:         s.Exclude,
		AllowSubdomains: s.AllowSubdomains,
		NoSitemap:       s.NoSitemap,
		SitemapOnly:     s.SitemapOnly,
		AutoThrottle:    s.AutoThrottle,
		Browser:         s.Browser,
		Lang:            s.Lang,
		Chunk:           s.Chunk,
		ChunkTokens:     s.ChunkTokens,
		ChunkOverlap:    s.ChunkOverlap,
		Vertical:        s.Vertical,
		Cookies:         s.Cookies,
		Headers:         s.Headers,
		CDP:             s.CDP,
		Render:          s.Render,
		BlockAssets:     s.BlockAssets,
		BlockTrackers:   s.BlockTrackers,
		Actions:         s.Actions,
	}
	if o.Format == "" {
		o.Format = "jsonl"
	}
	if o.MaxPages == 0 {
		o.MaxPages = 100
	}
	if o.MaxDepth == 0 {
		o.MaxDepth = 3
	}
	if o.FetchWorkers == 0 {
		o.FetchWorkers = 8
	}
	if o.Rate == 0 {
		o.Rate = 1
	}
	if o.ChunkTokens == 0 {
		o.ChunkTokens = clean.DefaultChunkTokens
	}
	return o
}

// RecipeToBatchOptions maps a recipe.BatchSpec onto scrape.BatchOptions,
// applying the standard concurrency default.
func RecipeToBatchOptions(s *recipe.BatchSpec) BatchOptions {
	o := BatchOptions{
		Concurrency: s.Concurrency,
		Render:      s.Render,
		Profile:     s.Profile,
		Cookies:     s.Cookies,
		Browser:     s.Browser,
		Lang:        s.Lang,
		Scope: clean.Scope{
			Include:         s.Include,
			Exclude:         s.Exclude,
			OnlyMainContent: s.OnlyMainContent,
		},
		Vertical: s.Vertical,
		Headers:  s.Headers,
		CDP:      s.CDP,
		Provider: s.Provider,
		Model:    s.Model,
	}
	if o.Concurrency == 0 {
		o.Concurrency = DefaultBatchConcurrency
	}
	return o
}
