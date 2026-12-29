package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/motherlodelab/magpie/api"
	"github.com/motherlodelab/magpie/jobs"
	magpiemcp "github.com/motherlodelab/magpie/mcp"
	"github.com/motherlodelab/magpie/scrape"
	"github.com/motherlodelab/magpie/selector"
	"github.com/motherlodelab/magpie/store"
)

func TestStatsCmd_JSONMatchesDB(t *testing.T) {
	dbPath := testEnv(t, "cache.db")
	t.Cleanup(resetGlobals)
	resetGlobals()

	db := mustOpenDB(t, dbPath)
	now := time.Now().UTC()
	recentTS := now.Add(-24 * time.Hour).Format(time.RFC3339)
	oldTS := now.Add(-45 * 24 * time.Hour).Format(time.RFC3339)

	if err := db.BeginRun("r-recent-1", "crawl"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetRunProject("r-recent-1", "alpha"); err != nil {
		t.Fatal(err)
	}
	if err := db.IncrementRunCounters("r-recent-1", 6, 1, 2); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishRun("r-recent-1", 8, 2, "finished"); err != nil {
		t.Fatal(err)
	}
	if err := db.LogLLMCall("r-recent-1", store.LLMCall{
		Provider: "openai", Model: "gpt-4o-mini", PromptTokens: 100, CompletionTokens: 20, USDEstimate: 0.12, Purpose: "extract",
	}); err != nil {
		t.Fatal(err)
	}

	if err := db.BeginRun("r-recent-2", "scrape"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetRunProject("r-recent-2", "beta"); err != nil {
		t.Fatal(err)
	}
	if err := db.IncrementRunCounters("r-recent-2", 2, 0, 1); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishRun("r-recent-2", 2, 0, "finished"); err != nil {
		t.Fatal(err)
	}
	if err := db.LogLLMCall("r-recent-2", store.LLMCall{
		Provider: "anthropic", Model: "claude-sonnet-5", PromptTokens: 300, CompletionTokens: 50, USDEstimate: 0.30, Purpose: "extract",
	}); err != nil {
		t.Fatal(err)
	}

	if err := db.BeginRun("r-old", "scrape"); err != nil {
		t.Fatal(err)
	}
	if err := db.IncrementRunCounters("r-old", 50, 5, 5); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishRun("r-old", 50, 1, "finished"); err != nil {
		t.Fatal(err)
	}
	if err := db.LogLLMCall("r-old", store.LLMCall{
		Provider: "openai", Model: "gpt-4o-mini", PromptTokens: 900, CompletionTokens: 90, USDEstimate: 5.00, Purpose: "extract",
	}); err != nil {
		t.Fatal(err)
	}

	if err := db.ExecRaw("UPDATE run_history SET started_at='" + recentTS + "' WHERE run_id IN ('r-recent-1','r-recent-2')"); err != nil {
		t.Fatal(err)
	}
	if err := db.ExecRaw("UPDATE llm_calls SET ts='" + recentTS + "' WHERE run_id IN ('r-recent-1','r-recent-2')"); err != nil {
		t.Fatal(err)
	}
	if err := db.ExecRaw("UPDATE run_history SET started_at='" + oldTS + "' WHERE run_id='r-old'"); err != nil {
		t.Fatal(err)
	}
	if err := db.ExecRaw("UPDATE llm_calls SET ts='" + oldTS + "' WHERE run_id='r-old'"); err != nil {
		t.Fatal(err)
	}

	want, err := db.StatsSummary(now.Add(-7 * 24 * time.Hour))
	if err != nil {
		t.Fatal(err)
	}

	// JSON output matches DB summary.
	resetGlobals()
	root := rootCmd()
	root.SetArgs([]string{"stats", "--since", "7d", "--json"})
	var execErr error
	stdout, stderr := captureOutput(t, func() {
		_, execErr = executeFor(root)
	})
	if execErr != nil {
		t.Fatalf("magpie stats --since 7d --json failed: %v (stderr=%q)", execErr, stderr)
	}
	var got store.StatsSummary
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("stats --json invalid JSON: %v\nstdout=%q", err, stdout)
	}
	if got.Runs != want.Runs || got.PagesOK != want.PagesOK || got.PagesErr != want.PagesErr ||
		got.CacheHits != want.CacheHits || got.CacheHeals != want.CacheHeals || got.Challenges != want.Challenges ||
		got.CacheHitRatio != want.CacheHitRatio || got.USDTotal != want.USDTotal || len(got.ByProvider) != len(want.ByProvider) {
		t.Errorf("stats --json = %+v, want %+v", got, want)
	}
	if got.Runs != 2 || got.PagesOK != 10 || got.PagesErr != 2 || got.CacheHits != 8 || got.CacheHeals != 1 || got.Challenges != 3 {
		t.Errorf("unexpected literal totals: %+v", got)
	}
	if len(got.ByProvider) != 2 || got.ByProvider[0].Provider != "anthropic" || got.ByProvider[1].Provider != "openai" {
		t.Errorf("ByProvider = %+v, want [anthropic, openai]", got.ByProvider)
	}

	// Human table output renders metrics and provider breakdown.
	resetGlobals()
	rootTable := rootCmd()
	rootTable.SetArgs([]string{"stats", "--since", "7d"})
	var tableErr error
	tableOut, _ := captureOutput(t, func() {
		_, tableErr = executeFor(rootTable)
	})
	if tableErr != nil {
		t.Fatalf("magpie stats --since 7d failed: %v", tableErr)
	}
	for _, wantSub := range []string{"Runs", "Pages OK", "80.0%", "Cache Heals", "Challenges", "$0.42", "anthropic", "openai"} {
		if !strings.Contains(tableOut, wantSub) {
			t.Errorf("stats table missing %q:\n%s", wantSub, tableOut)
		}
	}

	// --project filters runs, pages, and spend accurately per project.
	runStatsJSON := func(args ...string) store.StatsSummary {
		t.Helper()
		resetGlobals()
		rootP := rootCmd()
		rootP.SetArgs(args)
		var perr error
		pout, perrOut := captureOutput(t, func() {
			_, perr = executeFor(rootP)
		})
		if perr != nil {
			t.Fatalf("magpie %v failed: %v (stderr=%q)", args, perr, perrOut)
		}
		var s store.StatsSummary
		if err := json.Unmarshal([]byte(pout), &s); err != nil {
			t.Fatalf("magpie %v invalid JSON: %v\nstdout=%q", args, err, pout)
		}
		return s
	}

	alphaStats := runStatsJSON("stats", "--since", "7d", "--project", "alpha", "--json")
	if alphaStats.Runs != 1 || alphaStats.PagesOK != 8 || alphaStats.PagesErr != 2 || alphaStats.CacheHits != 6 || alphaStats.USDTotal != 0.12 {
		t.Errorf("--project alpha = %+v, want Runs=1 PagesOK=8 PagesErr=2 CacheHits=6 USD=0.12", alphaStats)
	}
	if len(alphaStats.ByProvider) != 1 || alphaStats.ByProvider[0].Provider != "openai" {
		t.Errorf("--project alpha ByProvider = %+v, want [openai]", alphaStats.ByProvider)
	}

	betaStats := runStatsJSON("stats", "--since", "7d", "--project", "beta", "--json")
	if betaStats.Runs != 1 || betaStats.PagesOK != 2 || betaStats.PagesErr != 0 || betaStats.CacheHits != 2 || betaStats.USDTotal != 0.30 {
		t.Errorf("--project beta = %+v, want Runs=1 PagesOK=2 PagesErr=0 CacheHits=2 USD=0.30", betaStats)
	}
	if len(betaStats.ByProvider) != 1 || betaStats.ByProvider[0].Provider != "anthropic" {
		t.Errorf("--project beta ByProvider = %+v, want [anthropic]", betaStats.ByProvider)
	}

	// Invalid --since (including overflow > 36500d) fails with exit code 2.
	for _, badWindow := range []string{"not-a-window", "99999d"} {
		resetGlobals()
		rootBad := rootCmd()
		rootBad.SetArgs([]string{"stats", "--since", badWindow})
		var badCode int
		var badErr error
		captureOutput(t, func() {
			badCode, badErr = executeFor(rootBad)
		})
		if badCode != 2 || badErr == nil {
			t.Errorf("invalid --since %q exit code = %d (err=%v), want 2", badWindow, badCode, badErr)
		}
	}
}

func TestLogFormat_JSONAndTextIdentity(t *testing.T) {
	dbPath := testEnv(t, "cache.db")
	t.Cleanup(resetGlobals)
	resetGlobals()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(crawlPageHTML())) //nolint:errcheck // httptest local
	}))
	t.Cleanup(srv.Close)

	// Invalid --log-format rejected with exit code 2.
	resetGlobals()
	rootBad := rootCmd()
	rootBad.SetArgs([]string{"--log-format", "xml", "stats"})
	var badCode int
	var badErr error
	captureOutput(t, func() {
		badCode, badErr = executeFor(rootBad)
	})
	if badCode != 2 || badErr == nil {
		t.Fatalf("invalid --log-format exit code = %d (err=%v), want 2", badCode, badErr)
	}

	// Default (omitted) vs explicit --log-format text: byte-for-byte identical stdout and stderr.
	runArgs := func(args ...string) (string, string, int) {
		t.Helper()
		resetGlobals()
		root := rootCmd()
		root.SetArgs(args)
		var code int
		out, errOut := captureOutput(t, func() {
			code, _ = executeFor(root) //nolint:errcheck // exit code asserted by caller
		})
		return out, errOut, code
	}

	defOut, defErr, defCode := runArgs("scrape", "--render", "static", srv.URL)
	if defCode != 0 {
		t.Fatalf("default scrape exit = %d (stderr=%q)", defCode, defErr)
	}
	txtOut, txtErr, txtCode := runArgs("--log-format", "text", "scrape", "--render", "static", srv.URL)
	if txtCode != 0 {
		t.Fatalf("text scrape exit = %d (stderr=%q)", txtCode, txtErr)
	}
	if defOut != txtOut || defErr != txtErr {
		t.Fatalf("default vs --log-format text mismatch:\ndefOut=%q\ntxtOut=%q\ndefErr=%q\ntxtErr=%q", defOut, txtOut, defErr, txtErr)
	}

	// --log-format json preserves stdout byte-for-byte and emits valid NDJSON lifecycle events on stderr.
	jsonOut, jsonErr, jsonCode := runArgs("--log-format", "json", "scrape", "--render", "static", srv.URL)
	if jsonCode != 0 {
		t.Fatalf("json scrape exit = %d (stderr=%q)", jsonCode, jsonErr)
	}
	if jsonOut != defOut {
		t.Errorf("--log-format json altered stdout:\ngot=%q\nwant=%q", jsonOut, defOut)
	}
	lines := strings.Split(strings.TrimSpace(jsonErr), "\n")
	if len(lines) < 3 {
		t.Fatalf("expected >=3 NDJSON lines on stderr (run_start, fetch, run_finish), got %d:\n%s", len(lines), jsonErr)
	}
	seenEvents := map[string]bool{}
	for i, ln := range lines {
		var rec map[string]any
		if err := json.Unmarshal([]byte(ln), &rec); err != nil {
			t.Fatalf("stderr line %d not valid JSON: %v (%q)", i, err, ln)
		}
		if _, ok := rec["ts"]; !ok {
			t.Errorf("line %d missing ts: %v", i, rec)
		}
		if _, ok := rec["level"]; !ok {
			t.Errorf("line %d missing level: %v", i, rec)
		}
		ev, _ := rec["event"].(string)
		if ev == "" {
			t.Errorf("line %d missing event: %v", i, rec)
		}
		seenEvents[ev] = true
	}
	for _, wantEv := range []string{"run_start", "fetch", "run_finish"} {
		if !seenEvents[wantEv] {
			t.Errorf("missing lifecycle event %q in %v\nstderr:\n%s", wantEv, seenEvents, jsonErr)
		}
	}

	// Also verify cache_hit event appears under --log-format json when selector cache hits.
	db := mustOpenDB(t, dbPath)
	sch, err := loadSchemaRef(priceSchema(t))
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	doc := selector.SelectorDoc{
		Domain: u.Host,
		Fields: map[string]selector.FieldSelector{
			"name":  {Type: "css", Expr: "h1"},
			"price": {Type: "css", Expr: "span.price"},
		},
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.PutSelectors(u.Host, selector.SchemaHash(sch), string(raw), 3); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MAGPIE_OPENAI_API_KEY", "test-key")
	_, cacheErr, cacheCode := runArgs("--log-format", "json", "scrape", "--render", "static", "--schema", priceSchema(t), "--provider", "openai", "--model", "gpt-4o-mini", srv.URL)
	if cacheCode != 0 {
		t.Fatalf("cached json scrape exit = %d (stderr=%q)", cacheCode, cacheErr)
	}
	if !strings.Contains(cacheErr, `"event":"cache_hit"`) {
		t.Errorf("expected cache_hit NDJSON event on stderr, got:\n%s", cacheErr)
	}
}

func TestServe_MetricsFlagAndGuard(t *testing.T) {
	// --metrics flag is exposed on serve and requires HTTP transport.
	cmd := newServeCmd()
	if cmd.Flags().Lookup("metrics") == nil {
		t.Fatal("serve missing --metrics flag")
	}
	t.Run("metrics with stdio", func(t *testing.T) {
		testEnv(t, "cache.db")
		t.Cleanup(resetGlobals)
		resetGlobals()
		err := runServe(t.Context(), serveOptions{Transport: "stdio", Metrics: true})
		if codeOf(err) != 2 || !strings.Contains(err.Error(), "--metrics requires --transport http") {
			t.Errorf("--metrics with stdio = %d %v, want exit 2", codeOf(err), err)
		}
	})

	const tok = "serve-metrics-token"
	db, err := store.Open(filepath.Join(t.TempDir(), "metrics.db"))
	if err != nil {
		t.Fatal(err)
	}
	reg, err := jobs.Open(jobs.Options{DB: db, MaxConcurrent: 1, Base: t.Context()})
	if err != nil {
		t.Fatal(err)
	}
	deps := scrape.Deps{DB: db}
	mcpSrv := magpiemcp.NewServer(magpiemcp.Deps{DB: db, ScrapeDeps: deps})
	apiSrv := api.New(api.Deps{DB: db, ScrapeDeps: deps, Jobs: reg, Version: "test", SchemaDir: t.TempDir()})
	metricsReg := api.NewMetricsRegistry(db)
	ts := httptest.NewServer(buildServeHTTPHandler(serveHTTPDeps{
		mcp: mcpSrv, token: tok, api: apiSrv, metrics: metricsReg,
	}))
	t.Cleanup(func() {
		ts.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = reg.Close(ctx) //nolint:errcheck // test teardown
		_ = db.Close()     //nolint:errcheck // test teardown
	})

	// Missing Bearer -> 401; foreign Host -> 403; valid Bearer -> 200.
	if r := apiDo(t, ts, http.MethodGet, "/metrics", "", "", "", ""); r.status != http.StatusUnauthorized {
		t.Errorf("GET /metrics no bearer = %d, want 401", r.status)
	}
	if r := apiDo(t, ts, http.MethodGet, "/metrics", tok, "", "evil.example:8080", ""); r.status != http.StatusForbidden {
		t.Errorf("GET /metrics foreign host = %d, want 403", r.status)
	}

	// Hit /api/v1/scrape so middleware records a request metric.
	target := apiFixtureURL(t)
	if r := apiDo(t, ts, http.MethodPost, "/api/v1/scrape", tok, "", "", `{"url":"`+target+`"}`); r.status != http.StatusOK {
		t.Fatalf("POST /api/v1/scrape = %d %s, want 200", r.status, r.body)
	}

	mr := apiDo(t, ts, http.MethodGet, "/metrics", tok, "", "", "")
	if mr.status != http.StatusOK {
		t.Fatalf("GET /metrics valid bearer = %d, want 200", mr.status)
	}
	if ct := mr.hdr.Get("Content-Type"); ct != api.PrometheusContentType {
		t.Errorf("GET /metrics Content-Type = %q, want %q", ct, api.PrometheusContentType)
	}
	if !strings.Contains(mr.body, `magpie_requests_total{endpoint="/api/v1/scrape",status="200"} 1`) {
		t.Errorf("GET /metrics missing recorded scrape request:\n%s", mr.body)
	}

	// /openapi.json remains untouched (no /metrics route).
	oa := apiDo(t, ts, http.MethodGet, "/openapi.json", "", "", "", "")
	if strings.Contains(oa.body, "/metrics") {
		t.Error("/openapi.json must not contain /metrics")
	}

	// Without metrics enabled, /metrics is not mounted.
	noMetrics := apiHandler(t, "", nil, "")
	if r := apiDo(t, noMetrics, http.MethodGet, "/metrics", "", "", "", ""); r.status != http.StatusMethodNotAllowed {
		t.Errorf("GET /metrics without --metrics = %d, want 405 (unmounted)", r.status)
	}
}
