package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/motherlodelab/magpie/jobs"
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

// pollJob reads GET /runs/{id} until status (or the deadline).
func pollJob(t *testing.T, ts *httptest.Server, id, status string) Job {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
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
		time.Sleep(5 * time.Millisecond)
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
	if acc.ID == "" || acc.RunID != "" || acc.Status != "queued" {
		t.Errorf("accepted = %s", body)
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
		time.Sleep(2 * time.Millisecond)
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
	time.Sleep(50 * time.Millisecond)
	// RunID is set only by SetJobRunning: empty means the slot skip won.
	if j := pollJobOnce(t, ts, queued.ID); j.Status != "cancelled" || j.RunID != "" || j.Run != nil {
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
		time.Sleep(3 * time.Millisecond)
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
		{"unknown field", `{"url":"` + f.URL + `/crawl","block_assets":true}`, "block_assets"},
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
