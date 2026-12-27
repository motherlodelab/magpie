package store_test

import (
	"database/sql"
	"errors"
	"fmt"
	"testing"

	"github.com/motherlodelab/magpie/store"
)

func insertJob(t *testing.T, db *store.DB, id, kind string) store.Job {
	t.Helper()
	j, err := db.InsertJob(id, kind, "run-"+id, []byte(`{"url":"https://x"}`))
	if err != nil {
		t.Fatalf("InsertJob(%s): %v", id, err)
	}
	return j
}

// Round-trip through every state transition the registry drives.
func TestJob_RoundTrip(t *testing.T) {
	db := openTempDB(t)
	j := insertJob(t, db, "j1", "crawl")
	if j.ID != "j1" || j.Kind != "crawl" || j.Status != store.JobQueued || j.CancelRequested ||
		j.RunID != "run-j1" || j.Error != "" || len(j.Result) != 0 || j.CreatedAt == "" || j.StartedAt != "" || j.FinishedAt != "" {
		t.Fatalf("fresh job = %+v, want a queued row with its run_id and created_at", j)
	}
	if string(j.Request) != `{"url":"https://x"}` {
		t.Errorf("request = %s, want the stored JSON verbatim", j.Request)
	}

	// queued → running is conditional: a second call does not re-run it.
	ok, err := db.SetJobRunning("j1", "run-1")
	if err != nil || !ok {
		t.Fatalf("SetJobRunning = %v, %v; want true, nil", ok, err)
	}
	if ok, err := db.SetJobRunning("j1", "run-2"); err != nil || ok {
		t.Errorf("second SetJobRunning = %v, %v; want false (already running)", ok, err)
	}
	got, err := db.GetJob("j1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != store.JobRunning || got.RunID != "run-1" || got.StartedAt == "" || got.FinishedAt != "" {
		t.Errorf("running job = %+v", got)
	}

	// running → completed with a result.
	ok, err = db.SetJobFinished("j1", store.JobCompleted, []byte(`{"ok":true}`), "")
	if err != nil || !ok {
		t.Fatalf("SetJobFinished = %v, %v; want true, nil", ok, err)
	}
	got, err = db.GetJob("j1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != store.JobCompleted || string(got.Result) != `{"ok":true}` || got.Error != "" || got.FinishedAt == "" {
		t.Errorf("completed job = %+v", got)
	}
	// Terminal is terminal: a second finish and a cancel request are refused.
	if ok, err := db.SetJobFinished("j1", store.JobFailed, nil, "late"); err != nil || ok {
		t.Errorf("finish after terminal = %v, %v; want false", ok, err)
	}
	if ok, err := db.RequestJobCancel("j1"); err != nil || ok {
		t.Errorf("RequestJobCancel on terminal = %v, %v; want false", ok, err)
	}

	// failed keeps the error verbatim.
	insertJob(t, db, "j2", "research")
	if _, err := db.SetJobRunning("j2", "run-2"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetJobFinished("j2", store.JobFailed, nil, "scrape: provider openai: missing key"); err != nil {
		t.Fatal(err)
	}
	got, err = db.GetJob("j2")
	if err != nil {
		t.Fatal(err)
	}
	if got.Error != "scrape: provider openai: missing key" || got.Status != store.JobFailed {
		t.Errorf("failed job = %+v", got)
	}

	// Cancel request on a live job sets the flag only.
	insertJob(t, db, "j3", "crawl")
	if ok, err := db.RequestJobCancel("j3"); err != nil || !ok {
		t.Fatalf("RequestJobCancel(queued) = %v, %v; want true, nil", ok, err)
	}
	got, err = db.GetJob("j3")
	if err != nil {
		t.Fatal(err)
	}
	if !got.CancelRequested || got.Status != store.JobQueued {
		t.Errorf("cancel-requested job = %+v; want flag set, status unchanged", got)
	}
	if ok, err := db.SetJobFinished("j3", store.JobCancelled, nil, ""); err != nil || !ok {
		t.Fatalf("queued → cancelled = %v, %v; want true (the queued-cancel path)", ok, err)
	}
}

func TestJob_UnknownID(t *testing.T) {
	db := openTempDB(t)
	_, err := db.GetJob("nope")
	if !errors.Is(err, store.ErrNoJob) {
		t.Fatalf("GetJob(unknown) = %v, want ErrNoJob", err)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("GetJob(unknown) must wrap sql.ErrNoRows too, got %v", err)
	}
	if ok, err := db.SetJobRunning("nope", "r"); err != nil || ok {
		t.Errorf("SetJobRunning(unknown) = %v, %v; want false, nil", ok, err)
	}
	if ok, err := db.RequestJobCancel("nope"); err != nil || ok {
		t.Errorf("RequestJobCancel(unknown) = %v, %v; want false, nil", ok, err)
	}
}

// The CHECK constraint is the schema-level guarantee: a bogus status can
// never be persisted, by the registry or by a raw statement.
func TestJob_StatusCheck(t *testing.T) {
	db := openTempDB(t)
	err := db.ExecRaw(`INSERT INTO jobs(id, kind, status, request_json, created_at) VALUES('bogus', 'crawl', 'paused', '{}', '2026-12-27T00:00:00Z')`)
	if err == nil {
		t.Fatal("INSERT with status 'paused' succeeded; the CHECK constraint must refuse it")
	}
	for _, s := range []string{store.JobQueued, store.JobRunning, store.JobCompleted, store.JobFailed, store.JobCancelled, store.JobInterrupted} {
		if err := db.ExecRaw(fmt.Sprintf(`INSERT INTO jobs(id, kind, status, request_json, created_at) VALUES('%s', 'crawl', '%s', '{}', '2026-12-27T00:00:00Z')`, s, s)); err != nil {
			t.Errorf("INSERT status %s: %v (must be accepted by the CHECK)", s, err)
		}
	}
}

// Open's restart-safety step: only in-flight rows are interrupted; terminal
// rows keep their status and timestamps (a completed job is still completed).
func TestJob_InterruptStale(t *testing.T) {
	db := openTempDB(t)
	insertJob(t, db, "q", "crawl")
	insertJob(t, db, "r", "crawl")
	if _, err := db.SetJobRunning("r", "run-r"); err != nil {
		t.Fatal(err)
	}
	insertJob(t, db, "d", "crawl")
	if _, err := db.SetJobRunning("d", "run-d"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetJobFinished("d", store.JobCompleted, []byte(`{}`), ""); err != nil {
		t.Fatal(err)
	}
	n, err := db.InterruptStaleJobs()
	if err != nil || n != 2 {
		t.Fatalf("InterruptStaleJobs = %d, %v; want 2", n, err)
	}
	for _, id := range []string{"q", "r"} {
		got, err := db.GetJob(id)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != store.JobInterrupted || got.FinishedAt == "" {
			t.Errorf("job %s after interrupt = status %q finished %q", id, got.Status, got.FinishedAt)
		}
	}
	got, err := db.GetJob("d")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != store.JobCompleted || string(got.Result) != `{}` {
		t.Errorf("terminal job changed by interrupt: %+v", got)
	}
	// Idempotent: nothing left to interrupt.
	if n, err := db.InterruptStaleJobs(); err != nil || n != 0 {
		t.Errorf("second InterruptStaleJobs = %d, %v; want 0", n, err)
	}
}

func TestJob_List(t *testing.T) {
	db := openTempDB(t)
	for i, kind := range []string{"crawl", "research", "crawl"} {
		insertJob(t, db, fmt.Sprintf("j%d", i), kind)
	}
	if _, err := db.SetJobRunning("j1", "run"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetJobFinished("j1", store.JobFailed, nil, "x"); err != nil {
		t.Fatal(err)
	}
	all, err := db.ListJobs(0, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 {
		t.Fatalf("ListJobs(all) = %d, want 3", len(all))
	}
	// Newest first; same-second inserts break ties on rowid.
	if all[0].ID != "j2" || all[2].ID != "j0" {
		t.Errorf("ListJobs order = %s,%s,%s; want newest first", all[0].ID, all[1].ID, all[2].ID)
	}
	queued, err := db.ListJobs(0, store.JobQueued)
	if err != nil {
		t.Fatal(err)
	}
	if len(queued) != 2 || queued[0].ID != "j2" || queued[1].ID == "j1" {
		t.Errorf("ListJobs(queued) = %+v", queued)
	}
	limited, err := db.ListJobs(1, "")
	if err != nil || len(limited) != 1 || limited[0].ID != "j2" {
		t.Errorf("ListJobs(1) = %+v, %v; want just j2", limited, err)
	}
	if empty, err := db.ListJobs(0, store.JobInterrupted); err != nil || len(empty) != 0 {
		t.Errorf("ListJobs(interrupted) = %d, %v; want 0", len(empty), err)
	}
}

// Paging must be deterministic when records share a timestamp (a list
// schema emits N records per page in one second) and when they share a
// URL: the final rowid tie-break makes offset/limit a stable partition.
func TestRecords_PagingStable(t *testing.T) {
	db := openTempDB(t)
	const total = 25
	for i := 0; i < total; i++ {
		// Every record: same url shape, same second — the worst case.
		if err := db.InsertRecord("run", "https://x/page", fmt.Sprintf(`{"n":%d}`, i)); err != nil {
			t.Fatal(err)
		}
	}
	n, err := db.CountRecords("run")
	if err != nil || n != total {
		t.Fatalf("CountRecords = %d, %v; want %d", n, err, total)
	}
	if n, err := db.CountRecords("other"); err != nil || n != 0 {
		t.Errorf("CountRecords(other run) = %d, %v; want 0", n, err)
	}
	seen := map[string]bool{}
	for off := 0; off < total; off += 7 {
		page, err := db.ListRecords("run", off, 7)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range page {
			if seen[r.RecordJSON] {
				t.Errorf("record %s returned twice (unstable paging)", r.RecordJSON)
			}
			seen[r.RecordJSON] = true
			if r.URL != "https://x/page" || r.TS == "" {
				t.Errorf("record = %+v; want url + ts", r)
			}
		}
	}
	if len(seen) != total {
		t.Errorf("paged over %d distinct records, want %d", len(seen), total)
	}
	// Re-reading one page twice gives the same rows (the real stability claim).
	a, err := db.ListRecords("run", 7, 7)
	if err != nil {
		t.Fatal(err)
	}
	b, err := db.ListRecords("run", 7, 7)
	if err != nil {
		t.Fatal(err)
	}
	for i := range a {
		if a[i].RecordJSON != b[i].RecordJSON {
			t.Fatalf("page 2 differs between reads: %v vs %v", a[i], b[i])
		}
	}
	// Clamps: limit ≤ 0 → the default, > 1000 → the cap, negative offset → 0.
	if page, err := db.ListRecords("run", -5, 0); err != nil || len(page) != total {
		t.Errorf("ListRecords(-5, 0) = %d rows, %v; want the default page from offset 0", len(page), err)
	}
	if page, err := db.ListRecords("run", 0, 5000); err != nil || len(page) != total {
		t.Errorf("ListRecords(0, 5000) = %d rows, %v; want the cap applied without error", len(page), err)
	}
	// Empty is an empty slice, never nil: the API must emit [] not null.
	if page, err := db.ListRecords("none", 0, 10); err != nil || page == nil || len(page) != 0 {
		t.Errorf("ListRecords(unknown run) = %#v, %v; want empty non-nil slice", page, err)
	}
}

// Both new tables exist from Open — no on-demand creation left anywhere.
func TestTablesExist_JobsAndRecords(t *testing.T) {
	db := openTempDB(t)
	for _, tbl := range []string{"jobs", "records"} {
		n, err := db.TableCount(tbl)
		if err != nil {
			t.Fatalf("table %s: %v", tbl, err)
		}
		if n != 0 {
			t.Errorf("table %s fresh count = %d, want 0", tbl, n)
		}
	}
}

// FindJobByRunID is the poll path's fallback: a queued job has its run_id
// but no run_history row yet.
func TestJob_FindByRunID(t *testing.T) {
	db := openTempDB(t)
	insertJob(t, db, "a", "crawl")
	insertJob(t, db, "b", "crawl")
	got, err := db.FindJobByRunID("run-b")
	if err != nil || got.ID != "b" {
		t.Fatalf("FindJobByRunID(run-b) = %+v, %v; want job b", got, err)
	}
	if _, err := db.FindJobByRunID("nope"); !errors.Is(err, store.ErrNoJob) {
		t.Errorf("FindJobByRunID(unknown) = %v, want ErrNoJob", err)
	}
}
