// Firecrawl v2 crawl compatibility: POST /v2/crawl (start), GET
// /v2/crawl/{id} (status), DELETE /v2/crawl/{id} (cancel → {status:
// "cancelled"}). The job is a registry crawl under the same persistence
// rule as /api/v1/crawl; this file only translates shapes.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/motherlodelab/magpie/jobs"
	"github.com/motherlodelab/magpie/store"
)

const kindFirecrawlCrawl = "firecrawl_crawl"

type fireCrawlRequest struct {
	URL               string            `json:"url"`
	Limit             int               `json:"limit"`
	MaxDiscoveryDepth int               `json:"maxDiscoveryDepth"`
	IncludePaths      []string          `json:"includePaths"`
	ExcludePaths      []string          `json:"excludePaths"`
	AllowSubdomains   *bool             `json:"allowSubdomains"`
	IgnoreRobotsTxt   *bool             `json:"ignoreRobotsTxt"`
	Sitemap           string            `json:"sitemap"`
	ScrapeOptions     fireScrapeOptions `json:"scrapeOptions"`
}

// fireScrapeOptions is the scrapeOptions object of a crawl request.
type fireScrapeOptions struct {
	Formats     []any           `json:"formats"`
	JSONOptions json.RawMessage `json:"jsonOptions"`
}

var fireCrawlKeys = jsonKeySet[fireCrawlRequest]()

type fireCrawlResponse struct {
	Success bool   `json:"success"`
	ID      string `json:"id"`
	URL     string `json:"url"`
}

func (s *Server) handleCompatCrawlStart(w http.ResponseWriter, r *http.Request) {
	var raw map[string]json.RawMessage
	if err := readJSON(w, r, false, &raw); err != nil {
		writeCompatError(w, r, err, http.StatusBadRequest)
		return
	}
	var req fireCrawlRequest
	if err := json.Unmarshal(mustJSON(raw), &req); err != nil {
		writeCompatError(w, r, fmt.Errorf("request: %v", err), http.StatusBadRequest)
		return
	}
	if req.URL == "" {
		writeCompatError(w, r, fmt.Errorf("url is required"), http.StatusBadRequest)
		return
	}
	ignored := unknownKeys(raw, fireCrawlKeys)
	if req.Sitemap != "" && req.Sitemap != "include" && req.Sitemap != "skip" && req.Sitemap != "only" {
		writeCompatError(w, r, fmt.Errorf("sitemap must be skip|include|only"), http.StatusBadRequest)
		return
	}
	cr := CrawlRequest{
		URL: req.URL, MaxPages: req.Limit, MaxDepth: req.MaxDiscoveryDepth,
		Include: req.IncludePaths, Exclude: req.ExcludePaths,
		AllowSubdomains: req.AllowSubdomains, IgnoreRobots: req.IgnoreRobotsTxt,
		NoSitemap: boolPtr(req.Sitemap == "skip"), SitemapOnly: boolPtr(req.Sitemap == "only"),
	}
	if ignoredScrape := applyFireScrapeOptions(&cr, req.ScrapeOptions); len(ignoredScrape) > 0 {
		ignored = append(ignored, ignoredScrape...)
	}
	sch, err := s.validateCrawl(r, cr)
	if err != nil {
		writeCompatError(w, r, err, 0)
		return
	}
	job, err := s.submit(r, kindFirecrawlCrawl, cr, func(ctx context.Context, j store.Job) (any, error) {
		return s.runCrawlJob(ctx, j, cr, sch)
	})
	if err != nil {
		writeCompatError(w, r, err, 0)
		return
	}
	// Firecrawl's start response has no warning field: the ignored options
	// ride the standard Warning header instead of staying silent.
	if len(ignored) > 0 {
		w.Header().Set("Warning", fireWarningHeader+strings.Join(ignored, ", ")+`"`)
	}
	writeJSON(w, r, http.StatusOK, fireCrawlResponse{Success: true, ID: job.ID, URL: "/v2/crawl/" + job.ID})
}

// applyFireScrapeOptions folds the parts of scrapeOptions magpie honours
// into the crawl request (a json schema for extraction) and names the rest.
func applyFireScrapeOptions(cr *CrawlRequest, opts fireScrapeOptions) []string {
	var ignored []string
	wantJSON := false
	for _, f := range decodeFormats(opts.Formats) {
		if f != "json" && f != "markdown" {
			ignored = append(ignored, "scrapeOptions.formats:"+f)
		}
		if f == "json" {
			wantJSON = true
		}
	}
	if wantJSON {
		if len(opts.JSONOptions) > 0 && len(opts.JSONOptions) < 64<<10 {
			var jo struct {
				Schema json.RawMessage `json:"schema"`
			}
			if json.Unmarshal(opts.JSONOptions, &jo) == nil && len(jo.Schema) > 0 && string(jo.Schema) != "null" {
				cr.Schema = jo.Schema
			} else {
				ignored = append(ignored, "scrapeOptions.jsonOptions (no schema)")
			}
		} else {
			ignored = append(ignored, "scrapeOptions.formats:json (no jsonOptions.schema)")
		}
	}
	return ignored
}

func boolPtr(b bool) *bool { return &b }

// fireCrawlStatus is CrawlStatusResponseObj's shape.
type fireCrawlStatus struct {
	// Success is not in the published CrawlStatusResponseObj, but both
	// official SDKs refuse the body without it (firecrawl-py 4.63.0
	// `_parse_crawl_status_response`, firecrawl-js 4.61.0 `getCrawlStatus`).
	// The SDKs are the contract; the schema permits additional keys.
	Success     bool             `json:"success"`
	Status      string           `json:"status"`
	Total       int              `json:"total"`
	Completed   int              `json:"completed"`
	CreditsUsed int              `json:"creditsUsed"`
	CreatedAt   string           `json:"createdAt"`
	CompletedAt string           `json:"completedAt,omitempty"`
	Duration    float64          `json:"duration,omitempty"`
	ExpiresAt   string           `json:"expiresAt"`
	Data        []map[string]any `json:"data"`
}

func (s *Server) handleCompatCrawlStatus(w http.ResponseWriter, r *http.Request) {
	j, err := s.deps.Jobs.Get(r.PathValue("id"))
	if err != nil {
		writeCompatError(w, r, errors.New("Crawl job not found."), http.StatusNotFound) //nolint:staticcheck // Firecrawl's verbatim message, an external contract the SDKs display
		return
	}
	out := fireCrawlStatus{
		Success: true, Status: fireCrawlStatusOf(j), CreditsUsed: 0, CreatedAt: j.CreatedAt,
		ExpiresAt: time.Now().UTC().AddDate(100, 0, 0).Format(time.RFC3339), Data: []map[string]any{},
	}
	if j.RunID != "" {
		if rs, err := s.runStats(j.RunID); err == nil {
			out.Total = rs.PagesOK + rs.PagesErr + rs.Pending + rs.Inflight
			out.Completed = rs.PagesOK
			out.CreditsUsed = rs.PagesOK // local, nothing billed
		}
		rows, _ := s.deps.DB.ListRecords(j.RunID, 0, store.MaxRecordPage) //nolint:errcheck // a read failure yields an empty page; the status still answers
		for _, row := range rows {
			rec := map[string]any{}
			if json.Unmarshal([]byte(row.RecordJSON), &rec) != nil {
				continue
			}
			if md, ok := rec["markdown"].(string); ok && rec["depth"] != nil {
				// Corpus record {url,title,depth,markdown}.
				meta := map[string]any{"sourceURL": row.URL}
				if t, ok := rec["title"].(string); ok {
					meta["title"] = t
				}
				out.Data = append(out.Data, map[string]any{"markdown": md, "metadata": meta})
				continue
			}
			out.Data = append(out.Data, map[string]any{"metadata": map[string]any{"sourceURL": row.URL}, "json": rec})
		}
	}
	if j.StartedAt != "" && j.FinishedAt != "" {
		if a, err := time.Parse(time.RFC3339, j.StartedAt); err == nil {
			if b, err := time.Parse(time.RFC3339, j.FinishedAt); err == nil {
				out.Duration = b.Sub(a).Seconds()
			}
		}
	}
	out.CompletedAt = j.FinishedAt
	writeJSON(w, r, http.StatusOK, out)
}

// fireCrawlStatusOf maps the registry status onto Firecrawl's three
// (cancelled|interrupted → cancelled; the type names no `interrupted`).
func fireCrawlStatusOf(j store.Job) string {
	switch j.Status {
	case store.JobQueued, store.JobRunning:
		return "scraping"
	case store.JobCompleted:
		return "completed"
	case store.JobFailed:
		return "failed"
	default:
		return "cancelled"
	}
}

func (s *Server) handleCompatCrawlCancel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	j, err := s.deps.Jobs.Get(id)
	if err != nil {
		writeCompatError(w, r, errors.New("Crawl job not found."), http.StatusNotFound) //nolint:staticcheck // Firecrawl's verbatim message, an external contract the SDKs display
		return
	}
	if err := s.deps.Jobs.Cancel(id); err != nil {
		if err == jobs.ErrFinished { //nolint:errorlint // sentinel comparison; ErrFinished is never wrapped
			writeCompatError(w, r, fmt.Errorf("Crawl job already finished (status %s)", fireCrawlStatusOf(j)), http.StatusConflict) //nolint:staticcheck // Firecrawl-style message, an external contract the SDKs display
			return
		}
		writeCompatError(w, r, err, 0)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]string{"status": "cancelled"})
}
