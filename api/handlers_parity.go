package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/motherlodelab/magpie/recipe"
	"github.com/motherlodelab/magpie/research"
	"github.com/motherlodelab/magpie/scrape"
	"github.com/motherlodelab/magpie/store"
	"github.com/motherlodelab/magpie/vertical"
)

// handleArchiveSearch is POST /api/v1/archive/search.
func (s *Server) handleArchiveSearch(w http.ResponseWriter, r *http.Request) {
	var req ArchiveSearchRequest
	if err := readJSON(w, r, true, &req); err != nil {
		writeError(w, r, err)
		return
	}
	if s.deps.DB == nil {
		writeError(w, r, errors.New("api: store not configured"))
		return
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	switch mode {
	case "", "fts", "hybrid", "semantic":
	default:
		writeError(w, r, badRequest("invalid mode %q (want fts|hybrid|semantic)", req.Mode))
		return
	}
	if mode == "" {
		mode = "fts"
	}
	if (mode == "hybrid" || mode == "semantic") && strings.TrimSpace(req.Q) == "" {
		writeError(w, r, badRequest("query q is required for %s mode", mode))
		return
	}
	q := store.ArchiveQuery{Kind: req.Kind, RunID: req.RunID, Limit: req.Limit}
	hits, err := s.deps.DB.SearchArchive(req.Q, q)
	if err != nil {
		writeError(w, r, err)
		return
	}
	if hits == nil {
		hits = []store.ArchiveHit{}
	}
	out := ArchiveSearchResponse{Hits: hits, Mode: "fts"}
	if mode != "fts" {
		out.Note = "archive embeddings unavailable over HTTP; fell back to FTS5"
	}
	writeJSON(w, r, http.StatusOK, out)
}

// handleVerticals is GET /api/v1/verticals.
func (s *Server) handleVerticals(w http.ResponseWriter, r *http.Request) {
	list := vertical.List()
	if list == nil {
		list = []vertical.Info{}
	}
	writeJSON(w, r, http.StatusOK, VerticalsResponse{Verticals: list})
}

// handleVerticalSchema is GET /api/v1/verticals/{name}/schema.
func (s *Server) handleVerticalSchema(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PathValue("name"))
	sch, ok := vertical.Schema(name)
	if !ok {
		writeError(w, r, fmt.Errorf("%w: vertical %q", errNotFound, name))
		return
	}
	writeJSON(w, r, http.StatusOK, VerticalSchemaResponse{Name: name, Schema: sch})
}

// handleBrand is POST /api/v1/brand.
func (s *Server) handleBrand(w http.ResponseWriter, r *http.Request) {
	var req BrandRequest
	if err := readJSON(w, r, true, &req); err != nil {
		writeError(w, r, err)
		return
	}
	if strings.TrimSpace(req.URL) == "" {
		writeError(w, r, badRequest("url is required"))
		return
	}
	res, err := scrape.BrandPage(r.Context(), s.deps.ScrapeDeps, req.URL)
	if err != nil {
		writeError(w, r, err)
		return
	}
	colors := res.Colors
	if colors == nil {
		colors = []string{}
	}
	fonts := res.Fonts
	if fonts == nil {
		fonts = []string{}
	}
	writeJSON(w, r, http.StatusOK, BrandResponse{
		URL:     res.URL,
		Title:   res.Title,
		Colors:  colors,
		Fonts:   fonts,
		Logo:    res.Logo,
		Favicon: res.Favicon,
	})
}

// handleSummarize is POST /api/v1/summarize.
func (s *Server) handleSummarize(w http.ResponseWriter, r *http.Request) {
	var req SummarizeRequest
	if err := readJSON(w, r, true, &req); err != nil {
		writeError(w, r, err)
		return
	}
	if strings.TrimSpace(req.URL) == "" {
		writeError(w, r, badRequest("url is required"))
		return
	}
	defs := s.runtimeDefaults()
	provider := req.Provider
	if provider == "" {
		provider = defs.DefaultProvider
	}
	model := req.Model
	if model == "" {
		model = defs.DefaultModel
	}
	res, err := scrape.Summarize(r.Context(), s.deps.ScrapeDeps, req.URL, scrape.SummarizeOptions{
		MaxSentences: req.MaxSentences,
		Provider:     provider,
		Model:        model,
		MaxCost:      defs.MaxCost,
	})
	s.tagRunSource(res.ScrapeRunID)
	s.tagRunSource(res.RunID)
	if err != nil {
		writeError(w, r, err)
		return
	}
	var usage *UsageOut
	if res.Usage.PromptTokens > 0 || res.Usage.CompletionTokens > 0 {
		usage = &UsageOut{
			Provider:         res.Provider,
			Model:            res.Model,
			PromptTokens:     res.Usage.PromptTokens,
			CompletionTokens: res.Usage.CompletionTokens,
			USDEstimate:      res.Usage.USDEstimate,
		}
	}
	writeJSON(w, r, http.StatusOK, SummarizeResponse{
		URL:     res.URL,
		Title:   res.Title,
		Summary: res.Summary,
		Usage:   usage,
	})
}

// handleStats is GET /api/v1/stats.
func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	if s.deps.DB == nil {
		writeError(w, r, errors.New("api: store not configured"))
		return
	}
	var since time.Time
	if raw := strings.TrimSpace(r.URL.Query().Get("since")); raw != "" {
		t, err := parseSinceParam(raw)
		if err != nil {
			writeError(w, r, badRequest("invalid since %q: %v", raw, err))
			return
		}
		since = t
	}
	projectID := strings.TrimSpace(r.URL.Query().Get("project_id"))
	var (
		sum store.StatsSummary
		err error
	)
	if projectID != "" {
		sum, err = s.deps.DB.StatsSummaryByProject(since, projectID)
	} else {
		sum, err = s.deps.DB.StatsSummary(since)
	}
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, sum)
}

func parseSinceParam(raw string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t, nil
	}
	if strings.HasSuffix(raw, "d") {
		n, err := strconv.Atoi(strings.TrimSuffix(raw, "d"))
		if err == nil && n > 0 {
			return time.Now().UTC().Add(-time.Duration(n) * 24 * time.Hour), nil
		}
	}
	if d, err := time.ParseDuration(raw); err == nil && d > 0 {
		return time.Now().UTC().Add(-d), nil
	}
	return time.Time{}, errors.New("want RFC3339 timestamp or positive duration (e.g. 24h, 7d)")
}

// handleRecipesRun is POST /api/v1/recipes/run (H10-D-G).
func (s *Server) handleRecipesRun(w http.ResponseWriter, r *http.Request) {
	var req RecipeRunRequest
	if err := readJSON(w, r, true, &req); err != nil {
		writeError(w, r, err)
		return
	}
	if strings.TrimSpace(req.Recipe) == "" {
		writeError(w, r, badRequest("recipe is required"))
		return
	}
	rec, err := scrape.ParseAndValidateRecipe([]byte(req.Recipe), req.Vars)
	if err != nil {
		writeError(w, r, badRequest("%v", err))
		return
	}
	switch rec.Kind {
	case recipe.KindWatch, recipe.KindPipeline:
		writeError(w, r, badRequest("recipe kind %q is not supported over HTTP (supported: scrape, batch, crawl, research)", rec.Kind))
		return
	case recipe.KindScrape:
		s.handleRecipeScrape(w, r, rec, req.DryRun)
	case recipe.KindBatch:
		s.handleRecipeBatch(w, r, rec, req.DryRun)
	case recipe.KindCrawl:
		s.handleRecipeCrawl(w, r, rec, req.DryRun)
	case recipe.KindResearch:
		s.handleRecipeResearch(w, r, rec, req.DryRun)
	default:
		writeError(w, r, badRequest("unsupported recipe kind %q", rec.Kind))
	}
}

func (s *Server) handleRecipeScrape(w http.ResponseWriter, r *http.Request, rec *recipe.Recipe, dryRun bool) {
	defs := s.runtimeDefaults()
	opts := scrape.RecipeToScrapeOptions(rec.Scrape)
	if opts.Provider == "" {
		opts.Provider = defs.DefaultProvider
	}
	if opts.Model == "" {
		opts.Model = defs.DefaultModel
	}
	opts.MaxCost = defs.MaxCost
	opts.OCRCmd = defs.OCRCmd
	opts.PDFRasterCmd = defs.PDFRasterCmd
	sch, err := s.resolveSchema(r, nil, rec.Scrape.Schema)
	if err != nil {
		writeError(w, r, err)
		return
	}
	opts.Schema = sch
	if err := scrape.ValidateOptions(opts); err != nil {
		writeError(w, r, err)
		return
	}
	if dryRun {
		writeJSON(w, r, http.StatusOK, RecipeRunResponse{
			Kind:    string(rec.Kind),
			Vars:    rec.ResolvedVars(),
			DryRun:  true,
			Options: rec.Scrape,
		})
		return
	}
	res, err := scrape.Run(r.Context(), s.deps.ScrapeDeps, rec.Scrape.URL, opts)
	s.tagRunSource(res.RunID)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, RecipeRunResponse{
		Kind:   string(rec.Kind),
		Vars:   rec.ResolvedVars(),
		Result: newScrapeResponse(res, sch),
	})
}

func (s *Server) handleRecipeBatch(w http.ResponseWriter, r *http.Request, rec *recipe.Recipe, dryRun bool) {
	if len(rec.Batch.URLs) == 0 {
		writeError(w, r, badRequest("batch recipe requires at least one url"))
		return
	}
	if len(rec.Batch.URLs) > scrape.MaxBatchURLs {
		writeError(w, r, badRequest("%d URLs exceed the %d-URL cap", len(rec.Batch.URLs), scrape.MaxBatchURLs))
		return
	}
	defs := s.runtimeDefaults()
	opts := scrape.RecipeToBatchOptions(rec.Batch)
	if opts.Provider == "" {
		opts.Provider = defs.DefaultProvider
	}
	if opts.Model == "" {
		opts.Model = defs.DefaultModel
	}
	opts.MaxCost = defs.MaxCost
	sch, err := s.resolveSchema(r, nil, rec.Batch.Schema)
	if err != nil {
		writeError(w, r, err)
		return
	}
	opts.Schema = sch
	if err := scrape.ValidateOptions(scrape.Options{
		Render: opts.Render, Browser: opts.Browser, Vertical: opts.Vertical,
		Lang: opts.Lang, Headers: opts.Headers, CDP: opts.CDP,
	}); err != nil {
		writeError(w, r, err)
		return
	}
	if dryRun {
		writeJSON(w, r, http.StatusOK, RecipeRunResponse{
			Kind:    string(rec.Kind),
			Vars:    rec.ResolvedVars(),
			DryRun:  true,
			Options: rec.Batch,
		})
		return
	}
	items, err := scrape.Batch(r.Context(), s.deps.ScrapeDeps, rec.Batch.URLs, opts)
	for _, it := range items {
		s.tagRunSource(it.RunID)
	}
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, RecipeRunResponse{
		Kind:   string(rec.Kind),
		Vars:   rec.ResolvedVars(),
		Result: BatchResponse{Results: items},
	})
}

func (s *Server) handleRecipeCrawl(w http.ResponseWriter, r *http.Request, rec *recipe.Recipe, dryRun bool) {
	co := scrape.RecipeToCrawlOptions(rec.Crawl)
	sameHost := co.SameHost
	allowSub := co.AllowSubdomains
	noSitemap := co.NoSitemap
	sitemapOnly := co.SitemapOnly
	autoThrottle := co.AutoThrottle
	ignoreRobots := co.IgnoreRobots
	blockAssets := co.BlockAssets
	blockTrackers := co.BlockTrackers
	creq := CrawlRequest{
		URL:             co.SeedURL,
		MaxPages:        co.MaxPages,
		MaxDepth:        co.MaxDepth,
		SameHost:        &sameHost,
		PathPrefix:      co.PathPrefix,
		Include:         co.Include,
		Exclude:         co.Exclude,
		AllowSubdomains: &allowSub,
		NoSitemap:       &noSitemap,
		SitemapOnly:     &sitemapOnly,
		AutoThrottle:    &autoThrottle,
		Browser:         co.Browser,
		SchemaName:      rec.Crawl.Schema,
		Actions:         co.Actions,
		Vertical:        co.Vertical,
		Render:          co.Render,
		Cookies:         co.Cookies,
		Headers:         co.Headers,
		CDP:             co.CDP,
		Lang:            co.Lang,
		Rate:            co.Rate,
		Concurrency:     co.FetchWorkers,
		IgnoreRobots:    &ignoreRobots,
		BlockAssets:     &blockAssets,
		BlockTrackers:   &blockTrackers,
	}
	sch, err := s.validateCrawl(r, creq)
	if err != nil {
		writeError(w, r, err)
		return
	}
	if dryRun {
		writeJSON(w, r, http.StatusOK, RecipeRunResponse{
			Kind:    string(rec.Kind),
			Vars:    rec.ResolvedVars(),
			DryRun:  true,
			Options: creq,
		})
		return
	}
	job, err := s.submit(r, "crawl", creq, func(ctx context.Context, j store.Job) (any, error) {
		return s.runCrawlJob(ctx, j, creq, sch)
	})
	if err != nil {
		writeError(w, r, err)
		return
	}
	acc := acceptedFor(job)
	w.Header().Set("Location", acc.StatusURL)
	writeJSON(w, r, http.StatusAccepted, acc)
}

func (s *Server) handleRecipeResearch(w http.ResponseWriter, r *http.Request, rec *recipe.Recipe, dryRun bool) {
	defs := s.runtimeDefaults()
	rs := rec.Research
	opts := research.Options{
		Provider:      rs.Provider,
		Model:         rs.Model,
		JudgeProvider: rs.JudgeProvider,
		JudgeModel:    rs.JudgeModel,
		Effort:        rs.Effort,
	}
	if opts.Provider == "" {
		opts.Provider = defs.DefaultProvider
	}
	if opts.Model == "" {
		opts.Model = defs.DefaultModel
	}
	if opts.MaxCostUSD == 0 {
		opts.MaxCostUSD = defs.MaxCost
		if opts.MaxCostUSD == 0 {
			opts.MaxCostUSD = research.DefaultMaxCostUSD
		}
	}
	norm, err := opts.Normalized()
	if err != nil {
		writeError(w, r, validation(err))
		return
	}
	if dryRun {
		writeJSON(w, r, http.StatusOK, RecipeRunResponse{
			Kind:    string(rec.Kind),
			Vars:    rec.ResolvedVars(),
			DryRun:  true,
			Options: norm,
		})
		return
	}
	rreq := ResearchRequest{Question: rs.Question, Options: norm}
	job, err := s.submit(r, "research", rreq, func(ctx context.Context, j store.Job) (any, error) {
		return s.runResearchJob(ctx, j, rs.Question, norm)
	})
	if err != nil {
		writeError(w, r, err)
		return
	}
	acc := acceptedFor(job)
	w.Header().Set("Location", acc.StatusURL)
	writeJSON(w, r, http.StatusAccepted, acc)
}
