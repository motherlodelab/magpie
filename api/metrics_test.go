package api

import (
	"bytes"
	"crypto/subtle"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/motherlodelab/magpie/loopback"
	"github.com/motherlodelab/magpie/store"
)

func TestMetrics_PrometheusFormat(t *testing.T) {
	t.Parallel()
	db, err := store.Open(filepath.Join(t.TempDir(), "metrics.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() }) //nolint:errcheck // test teardown

	// Seed persisted DB counters + LLM spend + one running job.
	if err := db.BeginRun("r1", "crawl"); err != nil {
		t.Fatal(err)
	}
	if err := db.IncrementRunCounters("r1", 4, 1, 2); err != nil {
		t.Fatal(err)
	}
	if err := db.LogLLMCall("r1", store.LLMCall{
		Provider: "openai", Model: "gpt-4o-mini", PromptTokens: 100, CompletionTokens: 20, USDEstimate: 0.0125, Purpose: "extract",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishRun("r1", 10, 3, "finished"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.InsertJob("j1", "crawl", "r1", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetJobRunning("j1", "r1"); err != nil {
		t.Fatal(err)
	}

	reg := NewMetricsRegistry(db)
	reg.RecordRequest("/api/v1/scrape", http.StatusOK)
	reg.RecordRequest("/api/v1/scrape", http.StatusOK)
	reg.RecordRequest("/api/v1/scrape", http.StatusUnprocessableEntity)
	reg.RecordCache("miss")
	reg.RecordLLMUSD("anthropic", 0.05)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	reg.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /metrics status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != PrometheusContentType {
		t.Errorf("Content-Type = %q, want %q", ct, PrometheusContentType)
	}

	body := rec.Body.String()
	wantLines := []string{
		"# HELP magpie_requests_total ",
		"# TYPE magpie_requests_total counter",
		`magpie_requests_total{endpoint="/api/v1/scrape",status="200"} 2`,
		`magpie_requests_total{endpoint="/api/v1/scrape",status="422"} 1`,
		"# HELP magpie_pages_total ",
		"# TYPE magpie_pages_total counter",
		`magpie_pages_total{status="ok"} 10`,
		`magpie_pages_total{status="err"} 3`,
		"# HELP magpie_selector_cache_total ",
		"# TYPE magpie_selector_cache_total counter",
		`magpie_selector_cache_total{outcome="hit"} 4`,
		`magpie_selector_cache_total{outcome="miss"} 1`,
		`magpie_selector_cache_total{outcome="heal"} 1`,
		"# HELP magpie_challenges_total ",
		"# TYPE magpie_challenges_total counter",
		"magpie_challenges_total 2",
		"# HELP magpie_llm_usd_total ",
		"# TYPE magpie_llm_usd_total counter",
		`magpie_llm_usd_total{provider="anthropic"} 0.05`,
		`magpie_llm_usd_total{provider="openai"} 0.0125`,
		"# HELP magpie_active_jobs ",
		"# TYPE magpie_active_jobs gauge",
		"magpie_active_jobs 1",
	}
	for _, want := range wantLines {
		if !strings.Contains(body, want) {
			t.Errorf("metrics output missing %q\nfull output:\n%s", want, body)
		}
	}

	// Verify Middleware normalizes run IDs and records requests.
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/runs/{id}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	wrapped := reg.Middleware(mux)
	mrec := httptest.NewRecorder()
	wrapped.ServeHTTP(mrec, httptest.NewRequest(http.MethodGet, "/api/v1/runs/abc-999", nil))
	if !strings.Contains(reg.Render(), `magpie_requests_total{endpoint="/api/v1/runs/{id}",status="200"} 1`) {
		t.Errorf("middleware did not normalize run id path; got:\n%s", reg.Render())
	}
}

func TestMetrics_OpenAPIUnchanged(t *testing.T) {
	t.Parallel()
	s, _, _, _ := newTestServer(t, "")
	want, err := os.ReadFile(filepath.Join("testdata", "openapi.json"))
	if err != nil {
		t.Fatalf("read golden openapi.json: %v", err)
	}
	if !bytes.Equal(want, s.openapi) {
		t.Fatal("openapi.json drifted from golden; /metrics must stay outside api.Server.routes()")
	}
	if strings.Contains(string(s.openapi), "/metrics") {
		t.Fatal("openapi.json must not include /metrics")
	}
}

func TestMetrics_AuthGuard(t *testing.T) {
	t.Parallel()
	const tok = "metrics-secret-token"
	reg := NewMetricsRegistry(nil)

	guard := func(next http.Handler) http.Handler {
		authH := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if r.Header.Get("Authorization") == "" || subtle.ConstantTimeCompare([]byte(got), []byte(tok)) != 1 {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			next.ServeHTTP(w, r)
		})
		return loopback.HostGuard(authH)
	}

	mux := http.NewServeMux()
	mux.Handle("GET /metrics", guard(reg.Handler()))
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	// Missing Bearer -> 401.
	resp, err := ts.Client().Get(ts.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close() //nolint:errcheck // read-only
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("no auth status = %d, want 401", resp.StatusCode)
	}

	// Foreign Host even with valid Bearer -> 403 (DNS rebinding guard).
	reqRebind, err := http.NewRequest(http.MethodGet, ts.URL+"/metrics", nil)
	if err != nil {
		t.Fatal(err)
	}
	reqRebind.Host = "evil.example:8080"
	reqRebind.Header.Set("Authorization", "Bearer "+tok)
	respRebind, err := ts.Client().Do(reqRebind)
	if err != nil {
		t.Fatal(err)
	}
	_ = respRebind.Body.Close() //nolint:errcheck // read-only
	if respRebind.StatusCode != http.StatusForbidden {
		t.Errorf("foreign Host status = %d, want 403", respRebind.StatusCode)
	}

	// Valid Bearer over loopback -> 200 with Prometheus exposition format.
	reqOK, err := http.NewRequest(http.MethodGet, ts.URL+"/metrics", nil)
	if err != nil {
		t.Fatal(err)
	}
	reqOK.Header.Set("Authorization", "Bearer "+tok)
	respOK, err := ts.Client().Do(reqOK)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(respOK.Body) //nolint:errcheck // read-only
	_ = respOK.Body.Close()         //nolint:errcheck // read-only
	if respOK.StatusCode != http.StatusOK {
		t.Fatalf("valid Bearer status = %d, want 200", respOK.StatusCode)
	}
	if !strings.Contains(string(b), "# TYPE magpie_requests_total counter") {
		t.Errorf("body missing Prometheus format: %s", string(b))
	}
}

func TestMetricsRegistry_ConcurrentRace(t *testing.T) {
	t.Parallel()
	reg := NewMetricsRegistry(nil)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				reg.RecordRequest("/api/v1/scrape", 200)
				reg.RecordPage(j%2 == 0)
				reg.RecordCache("hit")
				reg.RecordCache("miss")
				reg.RecordCache("heal")
				reg.RecordChallenge()
				reg.RecordLLMUSD("openai", 0.001)
				reg.IncActiveJobs()
				_ = reg.Render()
				reg.DecActiveJobs()
			}
		}(i)
	}
	wg.Wait()

	out := reg.Render()
	if !strings.Contains(out, `magpie_requests_total{endpoint="/api/v1/scrape",status="200"} 400`) {
		t.Errorf("requests_total mismatch:\n%s", out)
	}
	if !strings.Contains(out, `magpie_pages_total{status="ok"} 200`) || !strings.Contains(out, `magpie_pages_total{status="err"} 200`) {
		t.Errorf("pages_total mismatch:\n%s", out)
	}
	if !strings.Contains(out, "magpie_challenges_total 400") {
		t.Errorf("challenges_total mismatch:\n%s", out)
	}
	if !strings.Contains(out, "magpie_active_jobs 0") {
		t.Errorf("active_jobs mismatch:\n%s", out)
	}
}
