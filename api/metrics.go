package api

import (
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/motherlodelab/magpie/core"
	"github.com/motherlodelab/magpie/store"
)

// PrometheusContentType is the Prometheus text exposition format 0.0.4 header.
const PrometheusContentType = "text/plain; version=0.0.4; charset=utf-8"

// maxRequestMetricKeys caps distinct {endpoint,status} pairs tracked in memory
// as defense-in-depth against label cardinality exhaustion.
const maxRequestMetricKeys = 512

type reqMetricKey struct {
	endpoint string
	status   string
}

// MetricsRegistry tracks HTTP and pipeline observability counters in memory
// and merges persisted run_history / llm_calls / jobs totals from an optional
// *store.DB when rendering Prometheus exposition text. Safe for concurrent use.
type MetricsRegistry struct {
	mu         sync.Mutex
	db         *store.DB
	requests   map[reqMetricKey]uint64
	pagesOK    uint64
	pagesErr   uint64
	cacheHit   uint64
	cacheMiss  uint64
	cacheHeal  uint64
	challenges uint64
	llmUSD     map[string]float64
	activeJobs atomic.Int64
}

// NewMetricsRegistry builds a registry optionally backed by db for persisted
// totals (pages, cache hits/heals, challenges, provider spend, active jobs).
func NewMetricsRegistry(db *store.DB) *MetricsRegistry {
	return &MetricsRegistry{
		db:       db,
		requests: map[reqMetricKey]uint64{},
		llmUSD:   map[string]float64{},
	}
}

// RecordRequest increments magpie_requests_total{endpoint,status}.
func (m *MetricsRegistry) RecordRequest(endpoint string, status int) {
	if endpoint == "" {
		endpoint = "/"
	}
	k := reqMetricKey{endpoint: endpoint, status: strconv.Itoa(status)}
	m.mu.Lock()
	if _, exists := m.requests[k]; !exists && len(m.requests) >= maxRequestMetricKeys {
		k.endpoint = "/_other"
	}
	m.requests[k]++
	m.mu.Unlock()
}

// RecordPage increments magpie_pages_total{status="ok|err"}.
func (m *MetricsRegistry) RecordPage(ok bool) {
	m.mu.Lock()
	if ok {
		m.pagesOK++
	} else {
		m.pagesErr++
	}
	m.mu.Unlock()
}

// RecordCache increments magpie_selector_cache_total{outcome="hit|miss|heal"}.
func (m *MetricsRegistry) RecordCache(outcome string) {
	m.mu.Lock()
	switch outcome {
	case "hit":
		m.cacheHit++
	case "miss":
		m.cacheMiss++
	case "heal":
		m.cacheHeal++
	}
	m.mu.Unlock()
}

// RecordChallenge increments magpie_challenges_total.
func (m *MetricsRegistry) RecordChallenge() {
	m.mu.Lock()
	m.challenges++
	m.mu.Unlock()
}

// RecordLLMUSD adds estimated spend to magpie_llm_usd_total{provider}.
func (m *MetricsRegistry) RecordLLMUSD(provider string, usd float64) {
	if provider == "" || usd == 0 {
		return
	}
	m.mu.Lock()
	m.llmUSD[provider] += usd
	m.mu.Unlock()
}

// SetActiveJobs sets the in-memory active jobs gauge offset.
func (m *MetricsRegistry) SetActiveJobs(n int64) { m.activeJobs.Store(n) }

// IncActiveJobs increments the in-memory active jobs gauge.
func (m *MetricsRegistry) IncActiveJobs() { m.activeJobs.Add(1) }

// DecActiveJobs decrements the in-memory active jobs gauge.
func (m *MetricsRegistry) DecActiveJobs() { m.activeJobs.Add(-1) }

// Render formats all metrics in Prometheus exposition format 0.0.4.
func (m *MetricsRegistry) Render() string {
	m.mu.Lock()
	reqs := make([]reqMetricKey, 0, len(m.requests))
	reqVals := make(map[reqMetricKey]uint64, len(m.requests))
	for k, v := range m.requests {
		reqs = append(reqs, k)
		reqVals[k] = v
	}
	pagesOK := m.pagesOK
	pagesErr := m.pagesErr
	cacheHit := m.cacheHit
	cacheMiss := m.cacheMiss
	cacheHeal := m.cacheHeal
	challenges := m.challenges
	usdMap := make(map[string]float64, len(m.llmUSD))
	for p, v := range m.llmUSD {
		usdMap[p] = v
	}
	active := m.activeJobs.Load()
	db := m.db
	m.mu.Unlock()

	if db != nil {
		if sum, err := db.StatsSummary(time.Time{}); err == nil {
			pagesOK += uint64(max(sum.PagesOK, 0))
			pagesErr += uint64(max(sum.PagesErr, 0))
			cacheHit += uint64(max(sum.CacheHits, 0))
			cacheMiss += uint64(max(sum.CacheMisses, 0))
			cacheHeal += uint64(max(sum.CacheHeals, 0))
			challenges += uint64(max(sum.Challenges, 0))
			for _, ps := range sum.ByProvider {
				usdMap[ps.Provider] += ps.USDEstimate
			}
		} else {
			fmt.Fprintf(os.Stderr, "warning: metrics stats summary: %v\n", err)
		}
		if running, err := db.ListJobs(0, store.JobRunning); err == nil {
			active += int64(len(running))
		} else {
			fmt.Fprintf(os.Stderr, "warning: metrics list jobs: %v\n", err)
		}
	}

	sort.Slice(reqs, func(i, j int) bool {
		if reqs[i].endpoint != reqs[j].endpoint {
			return reqs[i].endpoint < reqs[j].endpoint
		}
		return reqs[i].status < reqs[j].status
	})
	providers := make([]string, 0, len(usdMap))
	for p := range usdMap {
		providers = append(providers, p)
	}
	sort.Strings(providers)

	var b strings.Builder
	b.WriteString("# HELP magpie_requests_total Total HTTP requests handled by magpie serve.\n")
	b.WriteString("# TYPE magpie_requests_total counter\n")
	for _, k := range reqs {
		fmt.Fprintf(&b, "magpie_requests_total{endpoint=%s,status=%s} %d\n",
			promQuote(k.endpoint), promQuote(k.status), reqVals[k])
	}

	b.WriteString("# HELP magpie_pages_total Total pages processed by outcome.\n")
	b.WriteString("# TYPE magpie_pages_total counter\n")
	fmt.Fprintf(&b, "magpie_pages_total{status=\"ok\"} %d\n", pagesOK)
	fmt.Fprintf(&b, "magpie_pages_total{status=\"err\"} %d\n", pagesErr)

	b.WriteString("# HELP magpie_selector_cache_total Selector cache outcomes.\n")
	b.WriteString("# TYPE magpie_selector_cache_total counter\n")
	fmt.Fprintf(&b, "magpie_selector_cache_total{outcome=\"hit\"} %d\n", cacheHit)
	fmt.Fprintf(&b, "magpie_selector_cache_total{outcome=\"miss\"} %d\n", cacheMiss)
	fmt.Fprintf(&b, "magpie_selector_cache_total{outcome=\"heal\"} %d\n", cacheHeal)

	b.WriteString("# HELP magpie_challenges_total Total bot challenges detected.\n")
	b.WriteString("# TYPE magpie_challenges_total counter\n")
	fmt.Fprintf(&b, "magpie_challenges_total %d\n", challenges)

	b.WriteString("# HELP magpie_llm_usd_total Cumulative estimated LLM spend in USD by provider.\n")
	b.WriteString("# TYPE magpie_llm_usd_total counter\n")
	for _, p := range providers {
		fmt.Fprintf(&b, "magpie_llm_usd_total{provider=%s} %s\n",
			promQuote(p), strconv.FormatFloat(usdMap[p], 'f', -1, 64))
	}

	b.WriteString("# HELP magpie_active_jobs Currently active background jobs.\n")
	b.WriteString("# TYPE magpie_active_jobs gauge\n")
	fmt.Fprintf(&b, "magpie_active_jobs %d\n", active)

	return b.String()
}

// Handler serves GET /metrics in Prometheus exposition format 0.0.4.
func (m *MetricsRegistry) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", PrometheusContentType)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(m.Render())) //nolint:errcheck // status sent; client disconnect unreportable
	})
}

// Middleware wraps next to record magpie_requests_total{endpoint,status} and
// emit structured http_request events when JSON logging is enabled.
func (m *MetricsRegistry) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sr := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(sr, r)
		endpoint := normalizeEndpoint(r)
		m.RecordRequest(endpoint, sr.status)
		logHTTPRequest(r, endpoint, sr.status, time.Since(start).Milliseconds())
	})
}

// HTTPRequestLogMiddleware wraps next to emit structured http_request NDJSON
// events when JSON logging is active (for `serve --log-format json` without --metrics).
func HTTPRequestLogMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sr := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(sr, r)
		logHTTPRequest(r, normalizeEndpoint(r), sr.status, time.Since(start).Milliseconds())
	})
}

func logHTTPRequest(r *http.Request, endpoint string, status int, ms int64) {
	if !core.JSONLogging() {
		return
	}
	lvl := slog.LevelInfo
	if status >= http.StatusInternalServerError {
		lvl = slog.LevelError
	} else if status >= http.StatusBadRequest {
		lvl = slog.LevelWarn
	}
	core.LogEvent(lvl, core.EventHTTPRequest, core.LogFields{
		Method:   r.Method,
		Endpoint: endpoint,
		URL:      r.URL.Path,
		Status:   strconv.Itoa(status),
		MS:       ms,
		HasMS:    true,
	})
}

// statusRecorder captures the HTTP status code without breaking SSE Flusher or ResponseController.
type statusRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (s *statusRecorder) WriteHeader(code int) {
	if !s.wroteHeader {
		s.status = code
		s.wroteHeader = true
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	if !s.wroteHeader {
		s.wroteHeader = true
	}
	return s.ResponseWriter.Write(b)
}

func (s *statusRecorder) Flush() {
	if fl, ok := s.ResponseWriter.(http.Flusher); ok {
		fl.Flush()
	}
}

func (s *statusRecorder) Unwrap() http.ResponseWriter {
	return s.ResponseWriter
}

var knownStaticEndpoints = map[string]bool{
	"/":                true,
	"/mcp":             true,
	"/healthz":         true,
	"/metrics":         true,
	"/openapi.json":    true,
	"/api/v1/scrape":   true,
	"/api/v1/batch":    true,
	"/api/v1/map":      true,
	"/api/v1/extract":  true,
	"/api/v1/diff":     true,
	"/api/v1/search":   true,
	"/api/v1/probe":    true,
	"/api/v1/crawl":    true,
	"/api/v1/research": true,
	"/v2/scrape":       true,
	"/v2/crawl":        true,
	"/v2/map":          true,
	"/v2/search":       true,
}

// normalizeEndpoint returns a low-cardinality route label for r, preferring
// Go 1.22's mux pattern when specific and collapsing any unrecognized path to
// "/_other" to bound Prometheus label cardinality.
func normalizeEndpoint(r *http.Request) string {
	if pat := r.Pattern; pat != "" {
		if _, p, ok := strings.Cut(pat, " "); ok {
			pat = p
		}
		if pat != "/" && pat != "/api/v1/" && pat != "/v2/" {
			return pat
		}
	}
	p := r.URL.Path
	if p == "" {
		p = "/"
	}
	if knownStaticEndpoints[p] {
		return p
	}
	if strings.HasPrefix(p, "/api/v1/runs/") {
		rest := strings.TrimPrefix(p, "/api/v1/runs/")
		switch {
		case strings.HasSuffix(rest, "/events") && len(rest) > len("/events") && !strings.Contains(strings.TrimSuffix(rest, "/events"), "/"):
			return "/api/v1/runs/{id}/events"
		case strings.HasSuffix(rest, "/records") && len(rest) > len("/records") && !strings.Contains(strings.TrimSuffix(rest, "/records"), "/"):
			return "/api/v1/runs/{id}/records"
		case rest != "" && !strings.Contains(rest, "/"):
			return "/api/v1/runs/{id}"
		}
	}
	if strings.HasPrefix(p, "/v2/crawl/") {
		rest := strings.TrimPrefix(p, "/v2/crawl/")
		if rest != "" && !strings.Contains(rest, "/") {
			return "/v2/crawl/{id}"
		}
	}
	return "/_other"
}

var promLabelReplacer = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

// promQuote encodes a label value per Prometheus text exposition format 0.0.4.
func promQuote(s string) string {
	return `"` + promLabelReplacer.Replace(s) + `"`
}
