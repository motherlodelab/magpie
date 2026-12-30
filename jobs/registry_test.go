package jobs

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/motherlodelab/magpie/store"
)

func openRegistry(t *testing.T, max int) (*Registry, *store.DB) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	reg, err := Open(Options{DB: db, MaxConcurrent: max, Base: t.Context()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := reg.Close(ctx); err != nil {
			t.Errorf("Close: %v", err)
		}
		if err := db.Close(); err != nil {
			t.Errorf("close db: %v", err)
		}
	})
	return reg, db
}

// waitFor polls the row until it reaches status (or the test deadline).
func waitFor(t *testing.T, r *Registry, id, status string) store.Job {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		j, err := r.Get(id)
		if err == nil && j.Status == status {
			return j
		}
		time.Sleep(2 * time.Millisecond) // clock-bound: poll interval for async job status transition
	}
	j, _ := r.Get(id) //nolint:errcheck // the row may be missing; Fatalf reports whatever we have
	t.Fatalf("job %s never reached %q (last: %+v)", id, status, j)
	return store.Job{}
}

// waitOneRunning polls until exactly one job is running and returns it —
// for the tests that submit several jobs before any starts: which one
// wins a slot is scheduler-dependent under sem + g.Go (amendment 6), so
// a test must never name the submission it expects to run.
func waitOneRunning(t *testing.T, r *Registry) store.Job {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		running, err := r.List(0, store.JobRunning)
		if err == nil && len(running) == 1 {
			return running[0]
		}
		time.Sleep(2 * time.Millisecond) // clock-bound: poll interval for async job slot acquisition
	}
	running, _ := r.List(0, store.JobRunning) //nolint:errcheck // Fatalf reports whatever we have
	t.Fatalf("no single running job within 5s (running: %d)", len(running))
	return store.Job{}
}

// blockUntilDone is a run that holds its slot until ctx ends, then
// reports the ctx error — the shape of a cancelled crawl.
func blockUntilDone(ctx context.Context, _ store.Job) (any, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestRegistry_SubmitRunsToCompletion(t *testing.T) {
	reg, _ := openRegistry(t, 1)
	var ran atomic.Int32
	// The request's own context is cancelled right after Submit returns —
	// the 202 contract: a job runs under the registry's context, never the
	// request's.
	reqCtx, cancelReq := context.WithCancel(t.Context())
	job, err := reg.Submit(reqCtx, "crawl", map[string]any{"url": "https://x"}, func(ctx context.Context, j store.Job) (any, error) {
		ran.Add(1)
		if j.ID == "" || j.RunID == "" {
			t.Errorf("run got job %+v; want ID and the persisted RunID", j)
		}
		select {
		case <-ctx.Done():
			t.Errorf("job context ended with the request's: %v", ctx.Err())
			return nil, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
		return map[string]any{"pages_ok": 3}, nil
	})
	cancelReq()
	if err != nil {
		t.Fatal(err)
	}
	if job.ID == "" || job.Status != store.JobQueued || job.Kind != "crawl" {
		t.Fatalf("Submit returned %+v; want a queued crawl job", job)
	}
	done := waitFor(t, reg, job.ID, store.JobCompleted)
	if ran.Load() != 1 || string(done.Result) != `{"pages_ok":3}` || done.RunID == "" || done.StartedAt == "" || done.FinishedAt == "" {
		t.Errorf("completed job = %+v (ran %d)", done, ran.Load())
	}
	if string(done.Request) != `{"url":"https://x"}` {
		t.Errorf("request = %s", done.Request)
	}
	// A cancelled request before Submit inserts nothing.
	dead, cancelDead := context.WithCancel(t.Context())
	cancelDead()
	if _, err := reg.Submit(dead, "crawl", nil, func(context.Context, store.Job) (any, error) { return nil, nil }); !errors.Is(err, context.Canceled) {
		t.Errorf("Submit on a dead request ctx = %v, want context.Canceled", err)
	}
	if all, err := reg.List(0, ""); err != nil || len(all) != 1 {
		t.Errorf("rows after the dead Submit = %d, want 1 (nothing inserted)", len(all))
	}
}

func TestRegistry_Bounded(t *testing.T) {
	reg, _ := openRegistry(t, 1)
	release := make(chan struct{})
	entered := make(chan struct{}, 3)
	var started, finished atomic.Int32
	run := func(ctx context.Context, _ store.Job) (any, error) {
		started.Add(1)
		entered <- struct{}{}
		select {
		case <-release:
		case <-ctx.Done():
		}
		finished.Add(1)
		return nil, nil
	}
	var ids []string
	for i := 0; i < 3; i++ {
		j, err := reg.Submit(t.Context(), "crawl", nil, run)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, j.ID)
	}
	// Observe while the first holds the only slot: never two running.
	stop := make(chan struct{})
	var violations atomic.Int32
	var obs sync.WaitGroup
	obs.Add(1)
	go func() {
		defer obs.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			running, _ := reg.List(0, store.JobRunning) //nolint:errcheck // a failed read is not a violation; the row test below covers store errors
			if len(running) > 1 {
				violations.Add(1)
			}
			time.Sleep(time.Millisecond) // clock-bound: poll interval for concurrency invariant observer
		}
	}()
	// Whichever job wins the slot is the holder — never assert it is ids[0].
	// Start order is scheduler-dependent under sem + g.Go (amendment 6):
	// under suite-wide load a later submission takes the slot first and
	// ids[0] then queues behind a holder that is never released — the
	// 5-second flake this line used to be.
	waitOneRunning(t, reg)
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("holder job never entered run")
	}
	if n := started.Load(); n != 1 {
		t.Errorf("started = %d with max=1 and the slot held; want 1", n)
	}
	if running, err := reg.List(0, store.JobRunning); err != nil || len(running) != 1 {
		t.Errorf("running rows = %d, %v; want exactly 1", len(running), err)
	}
	close(release)
	for _, id := range ids {
		waitFor(t, reg, id, store.JobCompleted)
	}
	close(stop)
	obs.Wait()
	if violations.Load() != 0 {
		t.Errorf("%d observations of more than one running job", violations.Load())
	}
	if finished.Load() != 3 {
		t.Errorf("finished = %d, want 3", finished.Load())
	}
}

func TestRegistry_MaxZeroIsTwo(t *testing.T) {
	reg, _ := openRegistry(t, 0)
	release := make(chan struct{})
	var started atomic.Int32
	var ids []string
	for i := 0; i < 2; i++ {
		j, err := reg.Submit(t.Context(), "crawl", nil, func(ctx context.Context, _ store.Job) (any, error) {
			started.Add(1)
			<-release
			return nil, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, j.ID)
	}
	for _, id := range ids {
		waitFor(t, reg, id, store.JobRunning)
	}
	if started.Load() != 2 {
		t.Errorf("started = %d; want 2 (max 0 behaves as 2)", started.Load())
	}
	close(release)
	for _, id := range ids {
		waitFor(t, reg, id, store.JobCompleted)
	}
}

func TestRegistry_CancelQueuedRunningTerminal(t *testing.T) {
	reg, _ := openRegistry(t, 1)
	release := make(chan struct{})
	holder, err := reg.Submit(t.Context(), "crawl", nil, func(ctx context.Context, _ store.Job) (any, error) {
		<-release
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, reg, holder.ID, store.JobRunning)

	// Queued: cancelled at once, and its run is never called.
	var ran atomic.Int32
	queued, err := reg.Submit(t.Context(), "crawl", nil, func(ctx context.Context, _ store.Job) (any, error) {
		ran.Add(1)
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Cancel(queued.ID); err != nil {
		t.Fatalf("Cancel(queued): %v", err)
	}
	j := waitFor(t, reg, queued.ID, store.JobCancelled)
	if !j.CancelRequested || j.FinishedAt == "" {
		t.Errorf("cancelled-from-queued job = %+v; want the flag and finished_at", j)
	}
	if err := reg.Cancel(queued.ID); !errors.Is(err, ErrFinished) {
		t.Errorf("Cancel(cancelled) = %v, want ErrFinished", err)
	}
	close(release)
	waitFor(t, reg, holder.ID, store.JobCompleted)
	if ran.Load() != 0 {
		t.Errorf("the cancelled queued job ran %d times; want 0 (skipped at the slot)", ran.Load())
	}

	// Running: the cancel reaches the run's context; status cancelled.
	running, err := reg.Submit(t.Context(), "crawl", nil, blockUntilDone)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, reg, running.ID, store.JobRunning)
	if err := reg.Cancel(running.ID); err != nil {
		t.Fatalf("Cancel(running): %v", err)
	}
	j = waitFor(t, reg, running.ID, store.JobCancelled)
	if !j.CancelRequested || j.Error != "" {
		t.Errorf("cancelled-from-running job = %+v; want flag set, no error text", j)
	}
	// Terminal: ErrFinished.
	if err := reg.Cancel(running.ID); !errors.Is(err, ErrFinished) {
		t.Errorf("Cancel(terminal) = %v, want ErrFinished", err)
	}
	// Unknown: ErrNoJob (404 at the edge).
	if err := reg.Cancel("nope"); !errors.Is(err, store.ErrNoJob) {
		t.Errorf("Cancel(unknown) = %v, want ErrNoJob", err)
	}
}

func TestRegistry_FailedJobKeepsSiblings(t *testing.T) {
	reg, _ := openRegistry(t, 2)
	boom := errors.New("scrape: provider openai: missing key")
	failing, err := reg.Submit(t.Context(), "research", nil, func(context.Context, store.Job) (any, error) {
		return nil, boom
	})
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	sibling, err := reg.Submit(t.Context(), "crawl", nil, func(ctx context.Context, _ store.Job) (any, error) {
		select {
		case <-release:
			return "done", nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	j := waitFor(t, reg, failing.ID, store.JobFailed)
	if j.Error != boom.Error() || len(j.Result) != 0 {
		t.Errorf("failed job = %+v; want the verbatim error and no result", j)
	}
	// The sibling still has a live context: the failure never cancelled it.
	// (It may still be waiting for its slot here — scheduler order is not
	// asserted — so wait for running, then prove it survives.)
	select {
	case <-release:
		t.Fatal("test bug")
	default:
	}
	_ = waitFor(t, reg, sibling.ID, store.JobRunning)
	close(release)
	sj := waitFor(t, reg, sibling.ID, store.JobCompleted)
	if string(sj.Result) != `"done"` {
		t.Errorf("sibling result = %s", sj.Result)
	}
}

func TestRegistry_OpenInterruptsStale(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() }) //nolint:errcheck // test teardown
	// A previous process left these behind.
	if _, err := db.InsertJob("stale-q", "crawl", "", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.InsertJob("stale-r", "crawl", "run-9", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetJobRunning("stale-r", "run-9"); err != nil {
		t.Fatal(err)
	}
	reg, err := Open(Options{DB: db, MaxConcurrent: 1, Base: t.Context()})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"stale-q", "stale-r"} {
		j, err := reg.Get(id)
		if err != nil || j.Status != store.JobInterrupted || j.FinishedAt == "" {
			t.Errorf("stale job %s after Open = %+v, %v; want interrupted with finished_at", id, j, err)
		}
	}
	if j, err := reg.Get("stale-r"); err != nil || j.RunID != "run-9" {
		t.Errorf("interrupt preserved run_id? got %q", j.RunID)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := reg.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestRegistry_CloseCancelsAndWaits_SubmitAfterCloseFails(t *testing.T) {
	reg, _ := openRegistry(t, 1)
	var returned atomic.Int32
	job, err := reg.Submit(t.Context(), "crawl", nil, func(ctx context.Context, _ store.Job) (any, error) {
		<-ctx.Done()
		returned.Add(1)
		return nil, ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, reg, job.ID, store.JobRunning)
	// A queued job behind it never gets a slot either.
	queued, err := reg.Submit(t.Context(), "crawl", nil, func(context.Context, store.Job) (any, error) {
		t.Error("queued job ran after Close")
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// Close outside the cleanup (the cleanup's second Close must be a no-op).
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := reg.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if returned.Load() != 1 {
		t.Errorf("the running job's run did not observe cancellation")
	}
	// Shutdown is an interruption, not a user cancel.
	if j, err := reg.Get(job.ID); err != nil || j.Status != store.JobInterrupted {
		t.Errorf("running job after Close = %+v, %v; want interrupted", j, err)
	}
	if j, err := reg.Get(queued.ID); err != nil || j.Status != store.JobInterrupted {
		t.Errorf("queued job after Close = %+v, %v; want interrupted", j, err)
	}
	if _, err := reg.Submit(t.Context(), "crawl", nil, func(context.Context, store.Job) (any, error) { return nil, nil }); !errors.Is(err, ErrClosed) {
		t.Errorf("Submit after Close = %v, want ErrClosed", err)
	}
	if err := reg.Close(ctx); err != nil {
		t.Errorf("second Close = %v, want nil (idempotent)", err)
	}
}

func TestRegistry_List(t *testing.T) {
	reg, _ := openRegistry(t, 2)
	var ids []string
	for i := 0; i < 3; i++ {
		j, err := reg.Submit(t.Context(), fmt.Sprintf("kind%d", i), nil, func(context.Context, store.Job) (any, error) { return nil, nil })
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, j.ID)
	}
	for _, id := range ids {
		waitFor(t, reg, id, store.JobCompleted)
	}
	all, err := reg.List(0, "")
	if err != nil || len(all) != 3 {
		t.Fatalf("List(all) = %d, %v; want 3", len(all), err)
	}
	done, err := reg.List(2, store.JobCompleted)
	if err != nil || len(done) != 2 {
		t.Errorf("List(2, completed) = %d, %v; want 2", len(done), err)
	}
	if none, err := reg.List(0, store.JobFailed); err != nil || len(none) != 0 {
		t.Errorf("List(failed) = %d, %v; want 0", len(none), err)
	}
}

// OnFinished sees every terminal row exactly once, after the store has
// it — the hook a REST surface uses to publish the terminal SSE frame.
func TestRegistry_OnFinished(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() }) //nolint:errcheck // test teardown
	var mu sync.Mutex
	seen := map[string]string{}
	doneCh := make(chan struct{}, 3)
	reg, err := Open(Options{DB: db, MaxConcurrent: 2, Base: t.Context(), OnFinished: func(j store.Job) {
		mu.Lock()
		seen[j.ID] = j.Status
		// The row is already terminal when the hook runs.
		if got, err := db.GetJob(j.ID); err != nil || got.Status != j.Status || got.FinishedAt == "" {
			t.Errorf("OnFinished for %s: row = %+v, %v; want the terminal row", j.ID, got, err)
		}
		mu.Unlock()
		doneCh <- struct{}{}
	}})
	if err != nil {
		t.Fatal(err)
	}
	ok := mustSubmit(t, reg, func(context.Context, store.Job) (any, error) { return "r", nil })
	bad := mustSubmit(t, reg, func(context.Context, store.Job) (any, error) { return nil, errors.New("x") })
	q := mustSubmit(t, reg, func(context.Context, store.Job) (any, error) { t.Error("cancelled job ran"); return nil, nil })
	if err := reg.Cancel(q.ID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, reg, ok.ID, store.JobCompleted)
	waitFor(t, reg, bad.ID, store.JobFailed)
	waitFor(t, reg, q.ID, store.JobCancelled)
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	for range 3 {
		select {
		case <-doneCh:
		case <-timer.C:
			t.Fatal("timed out waiting for OnFinished hooks")
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if seen[ok.ID] != store.JobCompleted || seen[bad.ID] != store.JobFailed || seen[q.ID] != store.JobCancelled {
		t.Errorf("OnFinished saw %v; want all three terminal rows exactly once", seen)
	}
}

// SetOnFinished installs the hook after Open (api.New runs after the
// registry it serves).
func TestRegistry_SetOnFinished(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() }) //nolint:errcheck // test teardown
	var seen atomic.Int32
	fired := make(chan struct{}, 1)
	reg, err := Open(Options{DB: db, MaxConcurrent: 1, Base: t.Context()})
	if err != nil {
		t.Fatal(err)
	}
	reg.SetOnFinished(func(store.Job) {
		seen.Add(1)
		select {
		case fired <- struct{}{}:
		default:
		}
	})
	job, err := reg.Submit(t.Context(), "crawl", nil, func(context.Context, store.Job) (any, error) { return nil, nil })
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, reg, job.ID, store.JobCompleted)
	select {
	case <-fired:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for SetOnFinished hook")
	}
	if seen.Load() != 1 {
		t.Errorf("hook fired %d times, want 1", seen.Load())
	}
}

// A run may return a product alongside its error (the API's failure
// record with the exit code): the registry persists both.
func TestRegistry_ResultAlongsideError(t *testing.T) {
	reg, _ := openRegistry(t, 1)
	job, err := reg.Submit(t.Context(), "crawl", nil, func(context.Context, store.Job) (any, error) {
		return map[string]any{"exit_code": 5}, errors.New("crawl: robots")
	})
	if err != nil {
		t.Fatal(err)
	}
	j := waitFor(t, reg, job.ID, store.JobFailed)
	if j.Error != "crawl: robots" || string(j.Result) != `{"exit_code":5}` {
		t.Errorf("failed job = error %q result %s; want both persisted", j.Error, j.Result)
	}
}

func mustSubmit(t *testing.T, reg *Registry, run RunFunc) store.Job {
	t.Helper()
	j, err := reg.Submit(t.Context(), "crawl", nil, run)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

// The run_id is minted at Submit, not when the slot frees: a client that
// starts a job (MCP async, REST 202) must be able to poll it at once.
func TestRegistry_RunIDMintedAtSubmit(t *testing.T) {
	reg, _ := openRegistry(t, 1)
	hold := make(chan struct{})
	t.Cleanup(func() { close(hold) })
	holder := mustSubmit(t, reg, func(ctx context.Context, _ store.Job) (any, error) {
		<-hold
		return nil, nil
	})
	waitFor(t, reg, holder.ID, store.JobRunning)
	queued := mustSubmit(t, reg, func(_ context.Context, j store.Job) (any, error) { return j.RunID, nil })
	if queued.RunID == "" {
		t.Fatal("Submit returned an empty run_id; the poll path needs it at once")
	}
	// The queued row carries it, and the run keeps it when it starts.
	if j, err := reg.Get(queued.ID); err != nil || j.RunID != queued.RunID || j.Status != store.JobQueued {
		t.Fatalf("queued row = %+v, %v; want run_id %q", j, err, queued.RunID)
	}
	hold <- struct{}{}
	done := waitFor(t, reg, queued.ID, store.JobCompleted)
	if string(done.Result) != `"`+queued.RunID+`"` {
		t.Errorf("the run saw run_id %s, want %s", done.Result, queued.RunID)
	}
}
