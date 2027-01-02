package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/jobs"
	"github.com/motherlodelab/magpie/research"
	"github.com/motherlodelab/magpie/scrape"
	"github.com/motherlodelab/magpie/store"
)

// jobsServer: a Server with a real registry (maxConcurrent slots) over
// the fake extractor, the fixture site (p2 gated when gated), and a
// loopback listener.
func jobsServer(t *testing.T, maxConcurrent int, gated bool) (*Server, *fixture, *httptest.Server) {
	t.Helper()
	s, db, _, _, _ := syncServer(t, "")
	// Rebuild with a registry (syncServer has none) — same DB, same deps.
	s = New(Deps{DB: db, ScrapeDeps: s.deps.ScrapeDeps, Jobs: mustRegistry(t, db, maxConcurrent), SchemaDir: s.deps.SchemaDir, Version: "test"})
	mux := http.NewServeMux()
	s.Mount(mux, passGuard)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return s, newGatedFixture(t, gated), ts
}

// pollJob reads GET /runs/{id} until status (or the default 10s deadline).
func pollJob(t *testing.T, ts *httptest.Server, id, status string) Job {
	t.Helper()
	return pollJobWithin(t, ts, id, status, 10*time.Second)
}

func pollJobWithin(t *testing.T, ts *httptest.Server, id, status string, wait time.Duration) Job {
	t.Helper()
	deadline := time.Now().Add(wait)
	var last Job
	for time.Now().Before(deadline) {
		code, body, _ := get(t, ts, "/api/v1/runs/"+id)
		if code != http.StatusOK {
			t.Fatalf("GET /runs/%s = %d %s", id, code, body)
		}
		if err := json.Unmarshal([]byte(body), &last); err != nil {
			t.Fatal(err)
		}
		if last.Status == status {
			return last
		}
		if isTerminal(last.Status) {
			break
		}
		time.Sleep(5 * time.Millisecond) // clock-bound: HTTP poll interval for async job status
	}
	t.Fatalf("job %s never reached %q (last %+v)", id, status, last)
	return Job{}
}

func TestJobs_CrawlAccepted(t *testing.T) {
	s, f, ts := jobsServer(t, 2, true)
	// no_sitemap pins the frontier to the four-page crawl tree.
	crawlReq := `{"url":"` + f.URL + `/crawl","schema":` + priceSchemaJSON + `,"max_pages":10,"no_sitemap":true}`
	start := time.Now()
	code, body, hdr := post(t, ts, "/api/v1/crawl", crawlReq)
	if code != http.StatusAccepted {
		t.Fatalf("status = %d %s", code, body)
	}
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Errorf("202 took %v; the handler must return before the crawl proceeds", elapsed)
	}
	assertResponse(t, s, http.MethodPost, "/api/v1/crawl", code, []byte(body))
	var acc JobAccepted
	if err := json.Unmarshal([]byte(body), &acc); err != nil {
		t.Fatal(err)
	}
	if acc.ID == "" || acc.RunID == "" || acc.Status != "queued" {
		t.Errorf("accepted = %s (want id, the run_id minted at submit, status queued)", body)
	}
	if acc.StatusURL != "/api/v1/runs/"+acc.ID || acc.EventsURL != "/api/v1/runs/"+acc.ID+"/events" || acc.RecordsURL != "/api/v1/runs/"+acc.ID+"/records" {
		t.Errorf("accepted urls = %+v", acc)
	}
	if loc := hdr.Get("Location"); loc != acc.StatusURL {
		t.Errorf("Location = %q, want %q", loc, acc.StatusURL)
	}
	// The gated page holds the crawl: the seed is done (its record is
	// readable — live stats) while p2 is still withheld.
	deadline := time.Now().Add(5 * time.Second)
	var j Job
	for time.Now().Before(deadline) {
		j = pollJobOnce(t, ts, acc.ID)
		if j.Status == "running" && j.Run != nil && j.Run.Records >= 1 {
			break
		}
		time.Sleep(2 * time.Millisecond) // clock-bound: HTTP poll interval for live crawl progress
	}
	if j.Status != "running" || j.RunID == "" || j.StartedAt == "" || j.Run == nil || j.Run.Records < 1 || j.Run.Records > 3 {
		t.Errorf("while gated = %+v run=%+v (want running, run_id set, 1..3 live records, p2 withheld)", j, j.Run)
	}
	assertResponse(t, s, http.MethodGet, "/api/v1/runs/{id}", http.StatusOK, mustGet(t, ts, "/api/v1/runs/"+acc.ID))
	f.release()
	done := pollJob(t, ts, acc.ID, "completed")
	if done.RunID == "" || done.FinishedAt == "" || done.Run.Records != 4 || done.Run.PagesOK != 4 || done.Run.PagesErr != 0 || done.Error != "" {
		t.Errorf("completed = %+v", done)
	}
	// The response object is the same whether polled or waited for.
	_, same, _ := post(t, ts, "/api/v1/crawl", `{"url":"`+f.URL+`/crawl","schema":`+priceSchemaJSON+`,"max_pages":10,"no_sitemap":true,"wait":true}`)
	var waited Job
	if err := json.Unmarshal([]byte(same), &waited); err != nil {
		t.Fatal(err)
	}
	if waited.Status != "completed" || waited.Run == nil || waited.Run.Records != 4 {
		t.Errorf("wait:true = %s", same)
	}
	code, same2, _ := post(t, ts, "/api/v1/crawl", `{"url":"`+f.URL+`/crawl","schema":`+priceSchemaJSON+`,"max_pages":10,"no_sitemap":true,"wait":true}`)
	if code != http.StatusOK {
		t.Errorf("wait:true status = %d", code)
	}
	assertResponse(t, s, http.MethodPost, "/api/v1/crawl", code, []byte(same2))
}

func pollJobOnce(t *testing.T, ts *httptest.Server, id string) Job {
	t.Helper()
	code, body, _ := get(t, ts, "/api/v1/runs/"+id)
	if code != http.StatusOK {
		t.Fatalf("GET /runs/%s = %d %s", id, code, body)
	}
	var j Job
	if err := json.Unmarshal([]byte(body), &j); err != nil {
		t.Fatal(err)
	}
	return j
}

func mustGet(t *testing.T, ts *httptest.Server, path string) []byte {
	t.Helper()
	_, body, _ := get(t, ts, path)
	return []byte(body)
}

func TestJobs_Records(t *testing.T) {
	s, f, ts := jobsServer(t, 1, false)
	// Schema crawl: one record per page (4 pages, frontier pinned).
	_, body, _ := post(t, ts, "/api/v1/crawl", `{"url":"`+f.URL+`/crawl","schema":`+priceSchemaJSON+`,"max_pages":10,"no_sitemap":true,"wait":true}`)
	var j Job
	if err := json.Unmarshal([]byte(body), &j); err != nil {
		t.Fatal(err)
	}
	code, body, _ := get(t, ts, "/api/v1/runs/"+j.ID+"/records?limit=2&offset=1")
	if code != http.StatusOK {
		t.Fatalf("records = %d %s", code, body)
	}
	assertResponse(t, s, http.MethodGet, "/api/v1/runs/{id}/records", code, []byte(body))
	var page RecordsPage
	if err := json.Unmarshal([]byte(body), &page); err != nil {
		t.Fatal(err)
	}
	if page.RunID != j.RunID || page.Offset != 1 || page.Limit != 2 || page.Total != 4 || len(page.Records) != 2 {
		t.Errorf("records page = offset %d limit %d total %d n %d; want 1/2/4/2", page.Offset, page.Limit, page.Total, len(page.Records))
	}
	if len(page.Records) > 0 && (page.Records[0].URL == "" || page.Records[0].Record["name"] != "Widget" || page.Records[0].TS == "") {
		t.Errorf("record = %+v", page.Records[0])
	}
	// Stable across re-reads; clamped at 1000; defaults applied; empty is [].
	_, a, _ := get(t, ts, "/api/v1/runs/"+j.ID+"/records?offset=2&limit=10")
	_, b, _ := get(t, ts, "/api/v1/runs/"+j.ID+"/records?offset=2&limit=10")
	if a != b {
		t.Errorf("records paging is not stable:\n%s\n%s", a, b)
	}
	_, body, _ = get(t, ts, "/api/v1/runs/"+j.ID+"/records?limit=5000")
	var clamped RecordsPage
	if err := json.Unmarshal([]byte(body), &clamped); err != nil || clamped.Limit != 1000 || len(clamped.Records) != 4 {
		t.Errorf("limit 5000 → %s", body)
	}
	_, body, _ = get(t, ts, "/api/v1/runs/"+j.ID+"/records")
	var dflt RecordsPage
	if err := json.Unmarshal([]byte(body), &dflt); err != nil || dflt.Limit != 100 || dflt.Offset != 0 {
		t.Errorf("default page = %s", body)
	}
	// Corpus crawl: {url,title,depth,markdown} records, no LLM.
	_, body, _ = post(t, ts, "/api/v1/crawl", `{"url":"`+f.URL+`/page1","wait":true}`)
	var c Job
	if err := json.Unmarshal([]byte(body), &c); err != nil || c.Status != "completed" {
		t.Fatalf("corpus crawl = %s", body)
	}
	code, body, _ = get(t, ts, "/api/v1/runs/"+c.ID+"/records")
	if code != http.StatusOK || !strings.Contains(body, `"markdown":"`) || !strings.Contains(body, `"title":"Page One"`) {
		t.Errorf("corpus records = %d %s", code, body[:min(len(body), 200)])
	}
	// Unknown job → 404 envelope.
	code, body, _ = get(t, ts, "/api/v1/runs/nope/records")
	if code != http.StatusNotFound || !strings.Contains(body, `"not_found"`) {
		t.Errorf("records of unknown job = %d %s", code, body)
	}
	assertResponse(t, s, http.MethodGet, "/api/v1/runs/{id}/records", code, []byte(body))
}

func TestJobs_Cancel(t *testing.T) {
	s, f, ts := jobsServer(t, 1, true)
	// Holder occupies the only slot (gated p2 keeps it running).
	_, body, _ := post(t, ts, "/api/v1/crawl", `{"url":"`+f.URL+`/crawl","max_pages":10,"no_sitemap":true}`)
	var holder JobAccepted
	if err := json.Unmarshal([]byte(body), &holder); err != nil {
		t.Fatal(body)
	}
	waitStatus(t, ts, holder.ID, "running")

	// Queued: cancelled at once; its crawl never fetches.
	_, body, _ = post(t, ts, "/api/v1/crawl", `{"url":"`+f.URL+`/page3","max_pages":10}`)
	var queued JobAccepted
	if err := json.Unmarshal([]byte(body), &queued); err != nil {
		t.Fatal(body)
	}
	req, _ := http.NewRequest(http.MethodDelete, ts.URL+"/api/v1/runs/"+queued.ID, nil) //nolint:errcheck // static URL
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body = readAll(t, resp)
	if resp.StatusCode != http.StatusAccepted || !strings.Contains(body, `"status":"cancelled"`) || !strings.Contains(body, `"cancel_requested":true`) {
		t.Errorf("DELETE queued = %d %s, want 202 cancelled", resp.StatusCode, body)
	}
	assertResponse(t, s, http.MethodDelete, "/api/v1/runs/{id}", resp.StatusCode, []byte(body))
	f.release()
	waitStatus(t, ts, holder.ID, "completed")
	time.Sleep(50 * time.Millisecond) // clock-bound: negative-assertion settle window verifying cancelled queued job does not start after slot opens
	// started_at is stamped only by SetJobRunning and a run row only by
	// crawl.Run: both absent means the slot skip won.
	if j := pollJobOnce(t, ts, queued.ID); j.Status != "cancelled" || j.StartedAt != "" || j.Run != nil {
		t.Errorf("cancelled queued job = %+v (must never have run)", j)
	}

	// Running: cancel_requested, then cancelled.
	_, body, _ = post(t, ts, "/api/v1/crawl", `{"url":"`+f.URL+`/slow","max_pages":1}`)
	var running JobAccepted
	if err := json.Unmarshal([]byte(body), &running); err != nil {
		t.Fatal(body)
	}
	waitStatus(t, ts, running.ID, "running")
	req, _ = http.NewRequest(http.MethodDelete, ts.URL+"/api/v1/runs/"+running.ID, nil) //nolint:errcheck // static URL
	resp, err = ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body = readAll(t, resp)
	if resp.StatusCode != http.StatusAccepted || !strings.Contains(body, `"cancel_requested":true`) {
		t.Errorf("DELETE running = %d %s, want 202 with cancel_requested", resp.StatusCode, body)
	}
	assertResponse(t, s, http.MethodDelete, "/api/v1/runs/{id}", resp.StatusCode, []byte(body))
	if j := pollJob(t, ts, running.ID, "cancelled"); !j.CancelRequested {
		t.Errorf("cancelled running job = %+v", j)
	}
	// Terminal → 409 conflict; unknown → 404 not_found.
	req, _ = http.NewRequest(http.MethodDelete, ts.URL+"/api/v1/runs/"+running.ID, nil) //nolint:errcheck // static URL
	resp, err = ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body = readAll(t, resp)
	if resp.StatusCode != http.StatusConflict || !strings.Contains(body, `"conflict"`) {
		t.Errorf("DELETE terminal = %d %s, want 409", resp.StatusCode, body)
	}
	assertResponse(t, s, http.MethodDelete, "/api/v1/runs/{id}", resp.StatusCode, []byte(body))
	code, body, _ := get(t, ts, "/api/v1/runs/nope")
	if code != http.StatusNotFound || !strings.Contains(body, `"not_found"`) {
		t.Errorf("GET unknown = %d %s", code, body)
	}
	assertResponse(t, s, http.MethodGet, "/api/v1/runs/{id}", code, []byte(body))
	req, _ = http.NewRequest(http.MethodDelete, ts.URL+"/api/v1/runs/nope", nil) //nolint:errcheck // static URL
	resp, err = ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body = readAll(t, resp)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("DELETE unknown = %d %s, want 404", resp.StatusCode, body)
	}
	assertResponse(t, s, http.MethodDelete, "/api/v1/runs/{id}", resp.StatusCode, []byte(body))
}

func waitStatus(t *testing.T, ts *httptest.Server, id, status string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if j := pollJobOnce(t, ts, id); j.Status == status {
			return
		}
		time.Sleep(3 * time.Millisecond) // clock-bound: HTTP poll interval for async job status
	}
	t.Fatalf("job %s never reached %q", id, status)
}

func readAll(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer func() { _ = resp.Body.Close() }() //nolint:errcheck // read-only
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func mustRegistry(t *testing.T, db *store.DB, max int) *jobs.Registry {
	t.Helper()
	reg, err := jobs.Open(jobs.Options{DB: db, MaxConcurrent: max, Base: t.Context()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = reg.Close(ctx) //nolint:errcheck // test teardown
	})
	return reg
}

func TestJobs_FailedRobots(t *testing.T) {
	s, f, ts := jobsServer(t, 1, false)
	// The seed is robots-disallowed: the job fails with exit 5, verbatim.
	_, body, _ := post(t, ts, "/api/v1/crawl", `{"url":"`+f.URL+`/blocked","max_pages":5,"wait":true}`)
	var j Job
	if err := json.Unmarshal([]byte(body), &j); err != nil {
		t.Fatal(err)
	}
	if j.Status != "failed" || j.ExitCode != 5 || !strings.Contains(j.Error, "robots") || f.blocked.Load() != 0 {
		t.Errorf("robots crawl = %+v (blocked page fetched %d times)", j, f.blocked.Load())
	}
	assertResponse(t, s, http.MethodPost, "/api/v1/crawl", http.StatusOK, []byte(body))
}

func TestJobs_Validation(t *testing.T) {
	s, f, ts := jobsServer(t, 1, false)
	for _, tc := range []struct{ name, body, text string }{
		{"no url", `{"max_pages":5}`, "url or seeds"},
		{"both", `{"url":"` + f.URL + `/crawl","seeds":["` + f.URL + `/page1"]}`, "mutually exclusive"},
		{"bad render", `{"url":"` + f.URL + `/crawl","render":"bogus"}`, "render"},
		{"sitemap contradiction", `{"url":"` + f.URL + `/crawl","sitemap_only":true,"no_sitemap":true}`, "contradictory"},
		{"unknown field", `{"url":"` + f.URL + `/crawl","unknown_field":true}`, "unknown_field"},
		{"bad schema_name", `{"url":"` + f.URL + `/crawl","schema_name":"nope"}`, "schema_name"},
	} {
		code, body, _ := post(t, ts, "/api/v1/crawl", tc.body)
		if code != http.StatusBadRequest || !strings.Contains(body, tc.text) {
			t.Errorf("%s = %d %s, want 400 naming %q", tc.name, code, body, tc.text)
		}
		assertResponse(t, s, http.MethodPost, "/api/v1/crawl", code, []byte(body))
	}
	// Seeds mode and ignore_robots are honoured: /blocked is fetched when asked.
	_, body, _ := post(t, ts, "/api/v1/crawl", `{"seeds":["`+f.URL+`/blocked"],"ignore_robots":true,"max_pages":2,"wait":true}`)
	var j Job
	if err := json.Unmarshal([]byte(body), &j); err != nil || j.Status != "completed" || f.blocked.Load() == 0 {
		t.Errorf("seeds + ignore_robots = %s (blocked fetched %d)", body, f.blocked.Load())
	}
}

// --- research (API.8) -------------------------------------------------------

// researchLLM is every model in a research run: a one-angle plan for the
// plan/replan tasks, a short markdown for the writer, {} for the rest —
// enough for the loop to complete against an empty SERP.
type researchLLM struct{}

func (researchLLM) Name() string { return "research-fake" }
func (researchLLM) Extract(_ context.Context, in extract.ExtractInput) (extract.ExtractResult, error) {
	task, _, _ := strings.Cut(in.PromptExtra, "\n")
	var raw = `{}`
	if strings.HasPrefix(task, "TASK: plan") || strings.HasPrefix(task, "TASK: replan") {
		raw = `{"brief":"b","angles":[{"question":"What is it?","queries":["widget"]}]}`
	}
	return extract.ExtractResult{Raw: json.RawMessage(raw), Record: map[string]any{}, Provider: "fake", Model: "fake-1", Attempts: 1}, nil
}
func (researchLLM) PromptText(_ context.Context, system, _ string) (string, extract.TokenUsage, error) {
	if strings.HasPrefix(system, "TASK: write") {
		return "# Report\n\nNothing found.\n", extract.TokenUsage{USDEstimate: 0.001}, nil
	}
	return "{}", extract.TokenUsage{}, nil
}

// researchServer: a Server whose pipeline uses researchLLM, with a searxng
// fixture that returns nothing — after `gate` is released, so a test can
// attach its event stream while the run is in flight.
func researchServer(t *testing.T) (*Server, *httptest.Server, chan struct{}) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "api.db"))
	if err != nil {
		t.Fatal(err)
	}
	gate := make(chan struct{})
	release := func() {
		select {
		case <-gate:
		default:
			close(gate)
		}
	}
	t.Cleanup(release)
	searx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-gate
		_, _ = w.Write([]byte(`{"results":[]}`)) //nolint:errcheck // fixture
	}))
	t.Cleanup(searx.Close)
	t.Setenv("MAGPIE_SEARXNG_URL", searx.URL)
	reg := mustRegistry(t, db, 1)
	deps := scrape.Deps{DB: db, ExtractorFor: func(_, _, _ string, _ *extract.Schema, _ string) (extract.Extractor, error) {
		return researchLLM{}, nil
	}, APIKeyFor: func(string) string { return "k" }}
	s := New(Deps{DB: db, ScrapeDeps: deps, Jobs: reg, DefaultProvider: "openai", Version: "test"})
	mux := http.NewServeMux()
	s.Mount(mux, passGuard)
	ts := httptest.NewServer(mux)
	t.Cleanup(func() {
		ts.Close()
		if err := db.Close(); err != nil {
			t.Errorf("close db: %v", err)
		}
	})
	return s, ts, gate
}

const researchReq = `{"question":"What is a widget?","options":{"provider":"openai","model":"fake-1","max_cost_usd":1,"effort":"quick","search":["searxng"]}}`

func TestJobs_Research(t *testing.T) {
	s, ts, gate := researchServer(t)
	code, body, hdr := post(t, ts, "/api/v1/research", researchReq)
	if code != http.StatusAccepted {
		t.Fatalf("status = %d %s", code, body)
	}
	assertResponse(t, s, http.MethodPost, "/api/v1/research", code, []byte(body))
	var acc JobAccepted
	if err := json.Unmarshal([]byte(body), &acc); err != nil {
		t.Fatal(body)
	}
	if acc.ID == "" || acc.Status != "queued" || hdr.Get("Location") != acc.StatusURL {
		t.Errorf("accepted = %s Location=%q", body, hdr.Get("Location"))
	}
	// Attach while the run is held at its first search: the plan frame is
	// already in the ring, the rest arrives live.
	rd, _ := openSSE(t, ts.URL, acc.EventsURL)
	close(gate)
	j := pollJob(t, ts, acc.ID, "completed")
	if j.Kind != "research" || j.RunID == "" || j.Error != "" || j.ExitCode != 0 {
		t.Errorf("completed research job = %+v", j)
	}
	rep, ok := j.Result.(map[string]any)
	if !ok || rep["Status"] != "done" || rep["RunID"] != j.RunID || rep["Markdown"] == "" {
		t.Errorf("result = %s, want the research.Report (Status done, RunID, Markdown)", body)
	}
	// The research loop's activity lines ride research_event frames.
	frames := readSSE(t, rd, true, 100)
	var stages []string
	for _, fr := range frames {
		if fr.event == evResearch {
			st := fr.data["stage"].(string) //nolint:forcetypeassert // the frame's shape is under test
			stages = append(stages, st)
			if _, ok := fr.data["spent_usd"].(float64); !ok {
				t.Errorf("research_event %s lacks spent_usd: %v", st, fr.data)
			}
		}
	}
	if len(stages) < 3 || stages[0] != "plan" || stages[len(stages)-1] != "done" {
		t.Errorf("research_event stages = %v, want plan … done", stages)
	}
	if names := sseNames(frames); names[len(names)-1] != evDone {
		t.Errorf("stream ended with %v, want done", names[len(names)-1:])
	}
}

func TestJobs_Research_Validation(t *testing.T) {
	s, ts, _ := researchServer(t)
	for _, tc := range []struct{ name, body, text string }{
		{"negative cap", strings.Replace(researchReq, `"max_cost_usd":1`, `"max_cost_usd":-1`, 1), "max_cost_usd"},
		{"no question", `{"question":"  ","options":{"provider":"openai","model":"m","max_cost_usd":1}}`, "question"},
		{"bad effort", strings.Replace(researchReq, `"effort":"quick"`, `"effort":"huge"`, 1), "effort"},
		{"unknown provider", strings.Replace(researchReq, `"provider":"openai"`, `"provider":"nope"`, 1), "provider"},
	} {
		code, body, _ := post(t, ts, "/api/v1/research", tc.body)
		if code != http.StatusBadRequest || !strings.Contains(body, `"validation"`) || !strings.Contains(body, tc.text) {
			t.Errorf("%s = %d %s, want 400 validation naming %q", tc.name, code, body, tc.text)
		}
		assertResponse(t, s, http.MethodPost, "/api/v1/research", code, []byte(body))
	}
	// Nothing was inserted for the rejected requests.
	if all, err := s.deps.Jobs.List(0, ""); err != nil || len(all) != 0 {
		t.Errorf("rejected research requests left %d rows (%v)", len(all), err)
	}
	// Defaults: an absent cap takes the server's; provider/model default to the server's.
	s2, ts2, gate := researchServer(t)
	code, body, _ := post(t, ts2, "/api/v1/research", `{"question":"q","options":{"effort":"quick","search":["searxng"]}}`)
	if code != http.StatusAccepted {
		t.Fatalf("defaults = %d %s", code, body)
	}
	var acc JobAccepted
	if err := json.Unmarshal([]byte(body), &acc); err != nil {
		t.Fatal(body)
	}
	close(gate)
	if j := pollJob(t, ts2, acc.ID, "completed"); j.Error != "" {
		t.Errorf("defaulted research = %+v", j)
	}
	_ = s2
}

// A report over the 4 MiB result cap is not stored whole — the job keeps
// its run_id so the report stays reachable through the research tables.
func TestJobs_Research_ResultCap(t *testing.T) {
	t.Parallel()
	small := research.Report{RunID: "r", Status: "done", Markdown: "ok"}
	if _, err := researchResult(small); err != nil {
		t.Fatalf("a small report must be stored whole: %v", err)
	}
	big := research.Report{RunID: "r", Status: "done", Markdown: strings.Repeat("a", MaxBodyBytes+1)}
	got, err := researchResult(big)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(got) //nolint:errcheck // a flat struct
	if len(b) > 200 || !strings.Contains(string(b), `"run_id":"r"`) {
		t.Errorf("oversized report stored as %d bytes: %s", len(b), b)
	}
}
