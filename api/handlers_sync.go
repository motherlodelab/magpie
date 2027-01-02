// Synchronous routes: decode → validate pre-I/O → run → write. Errors
// only through writeError (the one envelope). Every handler is a row of
// Server.routes().
package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/crawl"
	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/scrape"
	"github.com/motherlodelab/magpie/session"
	"github.com/motherlodelab/magpie/store"
)

// handleScrape is POST /api/v1/scrape: one page through scrape.Run with
// the Deps defaults for provider/model (the route has no provider field).
func (s *Server) handleScrape(w http.ResponseWriter, r *http.Request) {
	var req ScrapeRequest
	if err := readJSON(w, r, true, &req); err != nil {
		writeError(w, r, err)
		return
	}
	if err := session.CheckHeadless(req.Session); err != nil {
		writeError(w, r, validation(err))
		return
	}
	sch, err := s.resolveSchema(r, req.Schema, req.SchemaName)
	if err != nil {
		writeError(w, r, err)
		return
	}
	defs := s.runtimeDefaults()
	res, err := scrape.Run(r.Context(), s.deps.ScrapeDeps, req.URL, scrape.Options{
		Schema: sch, Render: req.Render, PageFormat: req.PageFormat,
		Scope:    clean.Scope{Include: req.Include, Exclude: req.Exclude},
		Provider: defs.DefaultProvider, Model: defs.DefaultModel, MaxCost: defs.MaxCost,
		Vertical: req.Vertical, Actions: req.Actions, Lang: req.Lang,
		Headers: req.Headers, Cookies: req.Cookies, Session: req.Session, Browser: req.Browser, Profile: req.Profile,
		CaptureXHR: req.CaptureXHR, SuggestAPI: req.SuggestAPI != nil && *req.SuggestAPI,
		BlockAssets: boolOf(req.BlockAssets), BlockTrackers: boolOf(req.BlockTrackers),
		CDP: req.CDP, Proxy: req.Proxy, UseCache: true, Timeout: time.Duration(req.TimeoutMS) * time.Millisecond,
		Vision: req.Vision != nil && *req.Vision, MaxVisionPages: req.VisionPages,
		OCRCmd: defs.OCRCmd, PDFRasterCmd: defs.PDFRasterCmd,
	})
	s.tagRunSource(res.RunID)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, newScrapeResponse(res, sch))
}

// resolveSchema is the one schema resolver behind every `schema` /
// `schema_name` pair: inline wins (mutually exclusive — both set is a
// usage error), a name goes through the shared library.
func (s *Server) resolveSchema(r *http.Request, inline any, name string) (*extract.Schema, error) {
	if inline != nil {
		if name != "" {
			return nil, badRequest("schema and schema_name are mutually exclusive")
		}
		raw, err := json.Marshal(inline)
		if err != nil {
			return nil, badRequest("schema: %v", err)
		}
		sch, err := extract.ParseSchema(raw)
		if err != nil {
			return nil, badRequest("schema: %v", err)
		}
		return sch, nil
	}
	if name == "" {
		return nil, nil
	}
	sch, _, err := extract.ResolveSchema(s.deps.SchemaDir, name)
	if err != nil {
		return nil, badRequest("schema_name %q: %v", name, err)
	}
	return sch, nil
}

// structuredData turns the cleaner's raw JSON into a real value so the
// envelope carries objects, never byte arrays.
func structuredData(raw json.RawMessage) any {
	if len(raw) == 0 {
		return nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil
	}
	return v
}

// handleBatch is POST /api/v1/batch: scrape.Batch over the list (bounded by
// MaxBatchURLs, in input order). The cap and the empty list are checked
// here so they are 400s, not scrape.Batch's plain errors.
func (s *Server) handleBatch(w http.ResponseWriter, r *http.Request) {
	var req BatchRequest
	if err := readJSON(w, r, true, &req); err != nil {
		writeError(w, r, err)
		return
	}
	if len(req.URLs) == 0 {
		writeError(w, r, badRequest("at least one URL is required"))
		return
	}
	if err := session.CheckHeadless(req.Session); err != nil {
		writeError(w, r, validation(err))
		return
	}
	if len(req.URLs) > scrape.MaxBatchURLs {
		writeError(w, r, badRequest("%d URLs exceed the %d-URL cap", len(req.URLs), scrape.MaxBatchURLs))
		return
	}
	conc := req.Concurrency
	if conc == 0 {
		conc = scrape.DefaultBatchConcurrency
	}
	if conc < 0 {
		writeError(w, r, badRequest("concurrency %d must be positive", req.Concurrency))
		return
	}
	sch, err := s.resolveSchema(r, req.Schema, req.SchemaName)
	if err != nil {
		writeError(w, r, err)
		return
	}
	cookies, headers, err := s.profile(r, req.As, req.Cookies, req.Headers)
	if err != nil {
		writeError(w, r, err)
		return
	}
	if err := scrape.ValidateOptions(scrape.Options{Browser: req.Browser, Lang: req.Lang, Vertical: req.Vertical, Render: req.Render, Headers: headers, CDP: req.CDP}); err != nil {
		writeError(w, r, err)
		return
	}
	defs := s.runtimeDefaults()
	provider, model := defs.DefaultProvider, defs.DefaultModel
	if req.Provider != "" {
		provider = req.Provider
	}
	if req.Model != "" {
		model = req.Model
	}
	items, err := scrape.Batch(r.Context(), s.deps.ScrapeDeps, req.URLs, scrape.BatchOptions{
		Concurrency: conc, Render: req.Render, Profile: req.Profile, Browser: req.Browser,
		Cookies: cookies, Session: req.Session, Lang: req.Lang, Headers: headers, CDP: req.CDP,
		Scope:  clean.Scope{Include: req.Include, Exclude: req.Exclude, OnlyMainContent: req.OnlyMainContent != nil && *req.OnlyMainContent},
		Schema: sch, Vertical: req.Vertical,
		Provider: provider, Model: model, MaxCost: defs.MaxCost,
	})
	for _, it := range items {
		s.tagRunSource(it.RunID)
	}
	if err != nil {
		writeError(w, r, err)
		return
	}
	if items == nil {
		items = []scrape.BatchItem{}
	}
	writeJSON(w, r, http.StatusOK, BatchResponse{Results: items})
}

// profile applies `as` (a saved credential profile) through the Deps
// seam — cli owns the resolver; explicit cookies/headers win field-by-field.
func (s *Server) profile(r *http.Request, as, cookies string, headers []string) (string, []string, error) {
	if as == "" {
		return cookies, headers, nil
	}
	if s.deps.ResolveProfile == nil {
		return "", nil, badRequest("saved profiles (as) are not available on this server")
	}
	return s.deps.ResolveProfile(as, cookies, headers)
}

// handleMap is POST /api/v1/map: the sitemap-derived URL list.
func (s *Server) handleMap(w http.ResponseWriter, r *http.Request) {
	var req MapRequest
	if err := readJSON(w, r, true, &req); err != nil {
		writeError(w, r, err)
		return
	}
	urls, truncated, err := crawl.ListSitemapURLs(r.Context(), s.deps.ScrapeDeps.Fetcher, req.Site)
	if err != nil {
		writeError(w, r, err)
		return
	}
	if urls == nil {
		urls = []string{}
	}
	writeJSON(w, r, http.StatusOK, MapResponse{Site: req.Site, URLs: urls, Truncated: truncated})
}

// handleExtract is POST /api/v1/extract: the pipeline's no-fetch half —
// clean (html) or pass through (markdown), then schema extraction or a
// schema-less prompt, attributed to an api-extract run row.
func (s *Server) handleExtract(w http.ResponseWriter, r *http.Request) {
	var req ExtractRequest
	if err := readJSON(w, r, true, &req); err != nil {
		writeError(w, r, err)
		return
	}
	switch req.ContentType {
	case "", "html", "markdown":
	default:
		writeError(w, r, badRequest("content_type %q must be html|markdown", req.ContentType))
		return
	}
	if req.Prompt != "" && (req.Schema != nil || req.SchemaName != "") {
		writeError(w, r, badRequest("prompt and schema are mutually exclusive"))
		return
	}
	if req.Prompt == "" && req.Schema == nil && req.SchemaName == "" {
		writeError(w, r, badRequest("schema (or schema_name) is required unless prompt is set"))
		return
	}
	sch, err := s.resolveSchema(r, req.Schema, req.SchemaName)
	if err != nil {
		writeError(w, r, err)
		return
	}
	var cleaned clean.CleanedPage
	if req.ContentType != "markdown" {
		cleaned, err = clean.Clean(r.Context(), clean.RawPage{HTML: []byte(req.Content)})
		if err != nil {
			writeError(w, r, err)
			return
		}
	} else {
		cleaned = clean.CleanedPage{Markdown: req.Content}
	}
	defs := s.runtimeDefaults()
	provider, model := defs.DefaultProvider, defs.DefaultModel
	if req.Provider != "" {
		provider = req.Provider
	}
	if req.Model != "" {
		model = req.Model
	}
	deps := s.deps.ScrapeDeps
	runID := store.NewRunID()
	if err := s.deps.DB.BeginRun(runID, "api-extract"); err != nil {
		writeError(w, r, err)
		return
	}
	s.tagRunSource(runID)
	finish := func(ok int, status string) {
		if err := s.deps.DB.FinishRun(runID, ok, 0, status); err != nil {
			fmt.Fprintf(os.Stderr, "warning: api: finish run: %v\n", err) //nolint:errcheck // stderr warning; the response is the product
		}
	}
	if req.Prompt != "" {
		pr, err := scrape.Prompt(r.Context(), deps, runID, scrape.PromptOptions{
			Provider: provider, Model: model, MaxCost: defs.MaxCost,
			System: "Reply with plain text only, no JSON.",
			User:   req.Prompt + "\n\nContent:\n" + cleaned.Markdown, Purpose: "extract",
		})
		if err != nil {
			finish(0, "error")
			writeError(w, r, err)
			return
		}
		finish(1, "finished")
		writeJSON(w, r, http.StatusOK, ExtractResponse{Answer: pr.Text, Usage: usageOf(pr.Provider, model, pr.Usage), Provider: pr.Provider, Model: model})
		return
	}
	key := ""
	if deps.APIKeyFor != nil {
		key = deps.APIKeyFor(provider)
	}
	ex, err := deps.ExtractorFor(provider, key, model, sch, runID)
	if err != nil {
		finish(0, "error")
		writeError(w, r, err)
		return
	}
	res, err := ex.Extract(r.Context(), extract.ExtractInput{Markdown: cleaned.Markdown, StructuredData: cleaned.StructuredData, Schema: sch})
	if err != nil {
		finish(0, "error")
		writeError(w, r, err)
		return
	}
	finish(1, "finished")
	writeJSON(w, r, http.StatusOK, ExtractResponse{Extracted: res.Record, Usage: usageOf(res.Provider, res.Model, res.Usage), Provider: res.Provider, Model: res.Model})
}

func usageOf(provider, model string, u extract.TokenUsage) *UsageOut {
	return &UsageOut{Provider: provider, Model: model, PromptTokens: u.PromptTokens, CompletionTokens: u.CompletionTokens, USDEstimate: u.USDEstimate}
}

// handleDiff is POST /api/v1/diff: the live page's markdown against the
// inline snapshot, word level.
func (s *Server) handleDiff(w http.ResponseWriter, r *http.Request) {
	var req DiffRequest
	if err := readJSON(w, r, true, &req); err != nil {
		writeError(w, r, err)
		return
	}
	res, err := scrape.Run(r.Context(), s.deps.ScrapeDeps, req.URL, scrape.Options{})
	s.tagRunSource(res.RunID)
	if err != nil {
		writeError(w, r, err)
		return
	}
	diff, err := scrape.DiffWords(req.PreviousSnapshot, res.Markdown)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, DiffResponse{URL: res.URL, Diff: diff, Changed: diff != ""})
}

// handleSearch is POST /api/v1/search: one or more SERP queries across one
// or more providers, optionally reading the top hits through the pipeline.
func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	var req SearchRequest
	if err := readJSON(w, r, true, &req); err != nil {
		writeError(w, r, err)
		return
	}
	if req.Query != "" && len(req.Queries) > 0 {
		writeError(w, r, badRequest("query and queries are mutually exclusive"))
		return
	}
	if req.Provider != "" && len(req.Engines) > 0 {
		writeError(w, r, badRequest("provider and engines are mutually exclusive"))
		return
	}
	if req.Query == "" && len(req.Queries) == 0 {
		writeError(w, r, badRequest("query or queries is required"))
		return
	}
	if req.Limit < 0 || req.Limit > scrape.MaxSearchLimit {
		writeError(w, r, badRequest("limit %d must be between 1 and %d", req.Limit, scrape.MaxSearchLimit))
		return
	}
	if len(req.Queries) == 0 && len(req.Engines) == 0 && req.Merge == "" {
		hits, err := scrape.Search(r.Context(), s.deps.ScrapeDeps, req.Query, scrape.SearchOptions{Provider: req.Provider, Profile: req.Profile, Limit: req.Limit, ScrapeTop: req.ScrapeTop})
		if err != nil {
			writeError(w, r, err)
			return
		}
		for _, h := range hits {
			if h.Page != nil {
				s.tagRunSource(h.Page.RunID)
			}
		}
		if hits == nil {
			hits = []scrape.SearchRecord{}
		}
		writeJSON(w, r, http.StatusOK, SearchResponse{Query: req.Query, Hits: hits})
		return
	}
	queries := req.Queries
	if len(queries) == 0 {
		queries = []string{req.Query}
	}
	providers := req.Engines
	if len(providers) == 0 && req.Provider != "" {
		providers = []string{req.Provider}
	}
	res, err := scrape.SearchMulti(r.Context(), s.deps.ScrapeDeps, queries, providers, scrape.SearchMultiOptions{
		Profile: req.Profile, Limit: req.Limit, Merge: req.Merge, ScrapeTop: req.ScrapeTop,
	})
	if err != nil {
		writeError(w, r, err)
		return
	}
	hits := res.Records
	for _, h := range hits {
		if h.Page != nil {
			s.tagRunSource(h.Page.RunID)
		}
	}
	if hits == nil {
		hits = []scrape.SearchRecord{}
	}
	writeJSON(w, r, http.StatusOK, SearchResponse{Queries: queries, Hits: hits, Capped: res.Capped})
}

// handleProbe is POST /api/v1/probe: the zero-LLM pre-flight report. A
// transport failure is a finding (strategy "unreachable"), never an error;
// the one error is a bad URL.
func (s *Server) handleProbe(w http.ResponseWriter, r *http.Request) {
	var req ProbeRequest
	if err := readJSON(w, r, true, &req); err != nil {
		writeError(w, r, err)
		return
	}
	report, err := scrape.Probe(r.Context(), s.deps.ScrapeDeps, req.URL)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, report)
}
