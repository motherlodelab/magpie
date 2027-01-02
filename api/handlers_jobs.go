// Async routes: POST /crawl (202, or 200 inline with wait:true), the run
// resource (GET/DELETE), and its records page. The job body is runCrawlJob
// — the api-side builder of crawl.Options under the D5 persistence rule
// (schema crawl → Format "sqlite" so the writer fills `records`; corpus
// crawl → jsonl to os.DevNull, each page record persisted through
// OnRecord). mcp's async branch is the other builder, bound to the same
// rule by a test each.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/motherlodelab/magpie/crawl"
	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/jobs"
	"github.com/motherlodelab/magpie/research"
	"github.com/motherlodelab/magpie/scrape"
	"github.com/motherlodelab/magpie/session"
	"github.com/motherlodelab/magpie/store"
)

// defaultCrawlMaxPages is the API's page budget (the CLI's is 100).
const defaultCrawlMaxPages = 50

// crawlJobResult is persisted as a completed crawl job's result.
type crawlJobResult struct {
	PagesOK  int `json:"pages_ok"`
	PagesErr int `json:"pages_err"`
	Records  int `json:"records"`
}

// failureResult is persisted beside the error of a failed job so the
// exit code survives a restart (the error text alone cannot carry it).
type failureResult struct {
	ExitCode int `json:"exit_code"`
}

func (s *Server) handleCrawl(w http.ResponseWriter, r *http.Request) {
	var req CrawlRequest
	if err := readJSON(w, r, true, &req); err != nil {
		writeError(w, r, err)
		return
	}
	sch, err := s.validateCrawl(r, req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	job, err := s.submit(r, "crawl", req, func(ctx context.Context, j store.Job) (any, error) {
		return s.runCrawlJob(ctx, j, req, sch)
	})
	if err != nil {
		writeError(w, r, err)
		return
	}
	if req.Wait == nil || !*req.Wait {
		acc := acceptedFor(job)
		w.Header().Set("Location", acc.StatusURL)
		writeJSON(w, r, http.StatusAccepted, acc)
		return
	}
	view, err := s.awaitJob(r.Context(), job.ID)
	if err != nil {
		if r.Context().Err() != nil {
			// The client went away: do not leave a job running for nobody.
			_ = s.deps.Jobs.Cancel(job.ID) //nolint:errcheck // best effort; a terminal job reports ErrFinished
		}
		writeError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, view)
}

// submit wraps Jobs.Submit with the registry-absent error.
func (s *Server) submit(r *http.Request, kind string, request any, run jobs.RunFunc) (store.Job, error) {
	if s.deps.Jobs == nil {
		return store.Job{}, errors.New("api: job registry is not available")
	}
	return s.deps.Jobs.Submit(r.Context(), kind, request, run)
}

// validateCrawl is the pre-I/O gate for a crawl request: the seed rule,
// the page budget, scrape's option switches, crawl's sitemap pair, and the
// schema (inline or library name).
func (s *Server) validateCrawl(r *http.Request, req CrawlRequest) (*extract.Schema, error) {
	if (req.URL == "") == (len(req.Seeds) == 0) {
		return nil, badRequest("exactly one of url or seeds is required (they are mutually exclusive)")
	}
	if req.MaxPages < 0 {
		return nil, badRequest("max_pages must not be negative")
	}
	if err := session.CheckHeadless(req.Session); err != nil {
		return nil, validation(err)
	}
	if err := scrape.ValidateOptions(scrape.Options{
		Browser: req.Browser, Lang: req.Lang, Vertical: req.Vertical, Render: req.Render,
		BlockAssets: boolOf(req.BlockAssets), BlockTrackers: boolOf(req.BlockTrackers),
		Actions: req.Actions, Headers: req.Headers, CDP: req.CDP,
	}); err != nil {
		return nil, err
	}
	if err := crawl.ValidateSitemapOnly(boolOf(req.SitemapOnly), boolOf(req.NoSitemap)); err != nil {
		return nil, validation(err)
	}
	return s.resolveSchema(r, req.Schema, req.SchemaName)
}

func boolOf(b *bool) bool { return b != nil && *b }

// runCrawlJob builds crawl.Options for one job under the D5 rule and runs
// it: Progress and every record feed the bus; a corpus crawl persists its
// page records itself. An empty sitemap-only crawl is data, not a failure.
func (s *Server) runCrawlJob(ctx context.Context, job store.Job, req CrawlRequest, sch *extract.Schema) (any, error) {
	corpus := sch == nil && req.Vertical == ""
	keyless := corpus || (req.Vertical != "" && req.Vertical != "auto")
	format, out := "sqlite", ""
	if corpus {
		format, out = "jsonl", os.DevNull
	}
	defs := s.runtimeDefaults()
	provider, model := defs.DefaultProvider, defs.DefaultModel
	var ex extract.Extractor
	if !keyless {
		key := ""
		if s.deps.ScrapeDeps.APIKeyFor != nil {
			key = s.deps.ScrapeDeps.APIKeyFor(provider)
		}
		var err error
		if ex, err = s.deps.ScrapeDeps.ExtractorFor(provider, key, model, sch, job.RunID); err != nil {
			return nil, err
		}
	}
	var records atomic.Int64
	onRecord := func(rec map[string]any) {
		records.Add(1)
		url, _ := rec["url"].(string)
		s.bus.publish(job.ID, event{evRecord, RecordOut{URL: url, Record: rec}})
		if !corpus {
			return
		}
		raw, err := json.Marshal(rec)
		if err != nil {
			fmt.Fprintf(os.Stderr, "warning: api: job %s: record: %v\n", job.ID, err) //nolint:errcheck // stderr warning; the record is the loss
			return
		}
		if err := s.deps.DB.InsertRecord(job.RunID, url, string(raw)); err != nil {
			fmt.Fprintf(os.Stderr, "warning: api: job %s: persist record: %v\n", job.ID, err) //nolint:errcheck // stderr warning; the record is the loss
		}
	}
	maxPages := req.MaxPages
	if maxPages == 0 {
		maxPages = defaultCrawlMaxPages
	}
	res, err := crawl.Run(ctx, crawl.Options{
		SeedURL: req.URL, Seeds: req.Seeds, Schema: sch, Corpus: corpus,
		MaxPages: maxPages, MaxDepth: req.MaxDepth,
		SameHost: req.SameHost == nil || *req.SameHost, FetchWorkers: req.Concurrency, Rate: req.Rate,
		PathPrefix: req.PathPrefix, Include: req.Include, Exclude: req.Exclude,
		AllowSubdomains: boolOf(req.AllowSubdomains), NoSitemap: boolOf(req.NoSitemap),
		SitemapOnly: boolOf(req.SitemapOnly), AutoThrottle: boolOf(req.AutoThrottle),
		Format: format, Out: out, RunID: job.RunID, IgnoreRobots: boolOf(req.IgnoreRobots),
		Browser: req.Browser, Lang: req.Lang, Vertical: req.Vertical, Cookies: req.Cookies, Session: req.Session,
		Headers: req.Headers, CDP: req.CDP, Render: req.Render,
		BlockAssets: boolOf(req.BlockAssets), BlockTrackers: boolOf(req.BlockTrackers), Actions: req.Actions,
		Provider: provider, Model: model, MaxCost: defs.MaxCost,
		DB: s.deps.DB, Extractor: ex, OnRecord: onRecord,
		Progress: func(done int) { s.bus.publish(job.ID, event{evProgress, ProgressEvent{Done: done}}) },
	})
	s.tagRunSource(job.RunID)
	if err != nil {
		if errors.Is(err, crawl.ErrSitemapOnlyEmpty) {
			return crawlJobResult{Records: int(records.Load())}, nil
		}
		return failureResult{ExitCode: scrape.ExitCode(err)}, err
	}
	// crawl.Run stops gracefully on a cancelled context (nil error, partial
	// counts): the registry decides cancelled/interrupted from the ctx, so
	// the outcome must carry it, not a "completed" that the user cancelled.
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return crawlJobResult{PagesOK: res.PagesOK, PagesErr: res.PagesErr, Records: res.Records}, nil
}

// awaitJob blocks until the job is terminal (polling the row — the one
// truth) or ctx ends.
func (s *Server) awaitJob(ctx context.Context, id string) (Job, error) {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		j, err := s.deps.Jobs.Get(id)
		if err != nil {
			return Job{}, err
		}
		if isTerminal(j.Status) {
			return s.jobView(j)
		}
		select {
		case <-ctx.Done():
			return Job{}, fmt.Errorf("api: wait: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}

func acceptedFor(j store.Job) JobAccepted {
	base := "/api/v1/runs/" + j.ID
	return JobAccepted{ID: j.ID, RunID: j.RunID, Status: j.Status, StatusURL: base, EventsURL: base + "/events", RecordsURL: base + "/records"}
}

func isTerminal(status string) bool {
	switch status {
	case store.JobCompleted, store.JobFailed, store.JobCancelled, store.JobInterrupted:
		return true
	}
	return false
}

// jobView is the API's Job for a stored row: never the request; run stats
// once a run_id exists; result parsed; exit code from the failure record.
func (s *Server) jobView(j store.Job) (Job, error) {
	v := Job{ID: j.ID, Kind: j.Kind, Status: j.Status, CancelRequested: j.CancelRequested,
		CreatedAt: j.CreatedAt, StartedAt: j.StartedAt, FinishedAt: j.FinishedAt, RunID: j.RunID, Error: j.Error}
	if len(j.Result) > 0 {
		if err := json.Unmarshal(j.Result, &v.Result); err != nil {
			return Job{}, fmt.Errorf("api: job %s: result: %w", j.ID, err)
		}
		if j.Status == store.JobFailed {
			var f failureResult
			if json.Unmarshal(j.Result, &f) == nil {
				v.ExitCode = f.ExitCode
			}
		}
	}
	if j.RunID != "" {
		if rs, err := s.runStats(j.RunID); err == nil {
			v.Run = rs
		} else if !errors.Is(err, errNoRun) {
			return Job{}, err
		}
	}
	return v, nil
}

// errNoRun: the run_history row does not exist (yet).
var errNoRun = errors.New("api: no run row")

func (s *Server) runStats(runID string) (*RunStats, error) {
	info, err := s.deps.DB.GetRun(runID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errNoRun, err)
	}
	pending, inflight, done, errs, err := s.deps.DB.CrawlStats(runID)
	if err != nil {
		return nil, err
	}
	records, err := s.deps.DB.CountRecords(runID)
	if err != nil {
		return nil, err
	}
	rs := &RunStats{PagesOK: done, PagesErr: errs, Pending: pending, Inflight: inflight, Records: records, Status: info.Status,
		Usage: &RunUsage{PromptTokens: info.PromptTokens, CompletionTokens: info.CompletionTokens, USDEstimate: info.USDEstimate,
			FetchPages: info.FetchPages, FetchBytes: info.FetchBytes, FetchMs: info.FetchMs}}
	return rs, nil
}

func (s *Server) handleRunGet(w http.ResponseWriter, r *http.Request) {
	j, err := s.deps.Jobs.Get(r.PathValue("id"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	view, err := s.jobView(j)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, view)
}

func (s *Server) handleRunCancel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.deps.Jobs.Cancel(id); err != nil {
		writeError(w, r, err)
		return
	}
	j, err := s.deps.Jobs.Get(id)
	if err != nil {
		writeError(w, r, err)
		return
	}
	view, err := s.jobView(j)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusAccepted, view)
}

func (s *Server) handleRunRecords(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	j, err := s.deps.Jobs.Get(id)
	if err != nil {
		writeError(w, r, err)
		return
	}
	q := r.URL.Query()
	offset, limit := 0, store.DefaultRecordPage
	if v := q.Get("offset"); v != "" {
		if offset, err = strconv.Atoi(v); err != nil || offset < 0 {
			writeError(w, r, badRequest("offset must be a non-negative integer"))
			return
		}
	}
	if v := q.Get("limit"); v != "" {
		if limit, err = strconv.Atoi(v); err != nil || limit <= 0 {
			writeError(w, r, badRequest("limit must be a positive integer"))
			return
		}
	}
	if limit > store.MaxRecordPage {
		limit = store.MaxRecordPage
	}
	total, err := s.deps.DB.CountRecords(j.RunID)
	if err != nil {
		writeError(w, r, err)
		return
	}
	rows, err := s.deps.DB.ListRecords(j.RunID, offset, limit)
	if err != nil {
		writeError(w, r, err)
		return
	}
	page := RecordsPage{RunID: j.RunID, Offset: offset, Limit: limit, Total: total, Records: make([]RecordOut, 0, len(rows))}
	for _, row := range rows {
		rec := map[string]any{}
		if err := json.Unmarshal([]byte(row.RecordJSON), &rec); err != nil {
			writeError(w, r, fmt.Errorf("api: job %s: record %s: %w", id, row.URL, err))
			return
		}
		page.Records = append(page.Records, RecordOut{URL: row.URL, Record: rec, TS: row.TS})
	}
	writeJSON(w, r, http.StatusOK, page)
}

// handleResearch is POST /api/v1/research: validate (Normalized is the
// one research validator), default the operator context from the server,
// submit. The plan always runs — nothing prompts over HTTP.
func (s *Server) handleResearch(w http.ResponseWriter, r *http.Request) {
	var req ResearchRequest
	if err := readJSON(w, r, true, &req); err != nil {
		writeError(w, r, err)
		return
	}
	if strings.TrimSpace(req.Question) == "" {
		writeError(w, r, validation(errors.New("research: question: required")))
		return
	}
	defs := s.runtimeDefaults()
	opts := req.Options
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
	if err := research.CheckHeadlessCorpus(opts.Corpus); err != nil {
		writeError(w, r, validation(err))
		return
	}
	norm, err := opts.Normalized()
	if err != nil {
		writeError(w, r, validation(err))
		return
	}
	job, err := s.submit(r, "research", req, func(ctx context.Context, j store.Job) (any, error) {
		return s.runResearchJob(ctx, j, req.Question, norm)
	})
	if err != nil {
		writeError(w, r, err)
		return
	}
	acc := acceptedFor(job)
	w.Header().Set("Location", acc.StatusURL)
	writeJSON(w, r, http.StatusAccepted, acc)
}

// runResearchJob runs one research job; the loop's activity lines feed the
// bus as research_event frames. A stopped run on a cancelled context is
// the registry's call (cancelled/interrupted), not a completed report.
func (s *Server) runResearchJob(ctx context.Context, job store.Job, question string, opts research.Options) (any, error) {
	rep, err := research.Run(ctx, s.deps.ScrapeDeps, research.Job{
		RunID: job.RunID, Question: question, Options: opts, // Approve nil: run the draft
		OnEvent: func(ev research.Event) {
			s.bus.publish(job.ID, event{evResearch, ResearchEvent{Stage: ev.Stage, Detail: ev.Detail, URL: ev.URL, Issue: ev.Issue,
				Session: ev.Session, SpentUSD: ev.SpentUSD, CapUSD: ev.CapUSD, Facts: ev.Facts, Usable: ev.Usable}})
		},
	})
	s.tagRunSource(job.RunID)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return failureResult{ExitCode: scrape.ExitCode(err)}, err
	}
	return researchResult(rep)
}

// researchResult is what a completed research job persists: the report
// whole when it fits the result cap, otherwise a run_id summary — the
// report stays reachable through the research tables.
// ponytail: a result-by-reference (a file under the cache dir) is the
// next step if reports routinely exceed 4 MiB.
func researchResult(rep research.Report) (any, error) {
	raw, err := json.Marshal(rep)
	if err != nil {
		return nil, fmt.Errorf("api: research report: %w", err)
	}
	if len(raw) <= MaxBodyBytes {
		return rep, nil
	}
	return researchSummary{RunID: rep.RunID, Status: rep.Status, SpentUSD: rep.SpentUSD}, nil
}
