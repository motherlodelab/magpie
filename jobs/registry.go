// Package jobs is the async Job Registry behind serve --api and async MCP
// crawl_site: a bounded, SQLite-persisted, restart-safe set of background
// runs. The registry owns every goroutine it starts (one errgroup), bounds
// concurrency with a semaphore, and persists each job's outcome verbatim —
// a failed job never cancels its siblings.
package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"

	"github.com/motherlodelab/magpie/store"

	"golang.org/x/sync/errgroup"
)

// Sentinels the edges map (409 / 500 at the REST edge).
var (
	// ErrFinished: Cancel on a terminal job.
	ErrFinished = errors.New("jobs: job already finished")
	// ErrClosed: Submit after Close.
	ErrClosed = errors.New("jobs: registry closed")
)

// Options configures Open.
type Options struct {
	DB *store.DB
	// MaxConcurrent bounds running jobs; <= 0 means 2.
	MaxConcurrent int
	// Base is the parent of every job's context — serve's signal context,
	// never a request's (a returned 202 must not cancel the job). nil =
	// context.Background().
	Base context.Context
	// OnFinished, when set, is called once per job after its row is
	// terminal (completed, failed, cancelled or interrupted) with the
	// stored row — from the job's own goroutine, or the Cancel caller for
	// a job cancelled while queued. The hook a surface uses to publish the
	// terminal frame; it must not block and must not call back into the
	// registry.
	OnFinished func(job store.Job)
}

// handle is a running job's live cancel, registered under mu from
// SetJobRunning until SetJobFinished so Cancel and the finish path can
// never see each other half-way.
type handle struct {
	cancel          context.CancelFunc
	cancelRequested bool
}

// Registry is safe for concurrent use.
type Registry struct {
	db         *store.DB
	sem        chan struct{}
	mu         sync.Mutex
	handles    map[string]*handle
	g          *errgroup.Group
	jobCtx     context.Context
	cancel     context.CancelFunc
	closed     bool
	onFinished func(store.Job)
}

// Open prepares the registry: stale queued|running rows from a dead
// process read interrupted from now on (resume is `crawl --resume
// <run_id>`, the user's path), the semaphore is sized, and the job
// context is derived from Base.
func Open(o Options) (*Registry, error) {
	if o.DB == nil {
		return nil, errors.New("jobs: open: nil DB")
	}
	if n, err := o.DB.InterruptStaleJobs(); err != nil {
		return nil, fmt.Errorf("jobs: open: %w", err)
	} else if n > 0 {
		fmt.Fprintf(os.Stderr, "jobs: %d job(s) from a previous process marked interrupted\n", n)
	}
	max := o.MaxConcurrent
	if max <= 0 {
		max = 2
	}
	base := o.Base
	if base == nil {
		base = context.Background()
	}
	base, cancel := context.WithCancel(base)
	g, jobCtx := errgroup.WithContext(base)
	return &Registry{
		db: o.DB, sem: make(chan struct{}, max),
		handles: map[string]*handle{}, g: g, jobCtx: jobCtx, cancel: cancel,
		onFinished: o.OnFinished,
	}, nil
}

// SetOnFinished installs (or clears, with nil) the OnFinished hook after
// Open — for a surface built after the registry it serves (api.New).
func (r *Registry) SetOnFinished(fn func(store.Job)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.onFinished = fn
}

// RunFunc is one job's body. It receives the job's own context (cancelled
// by Cancel or Close) and the stored row — ID for the bus, RunID for the
// run_history row the job drives. A returned error is persisted verbatim
// as the job's failure; it never propagates to the registry.
type RunFunc func(ctx context.Context, job store.Job) (result any, err error)

// Submit inserts a queued row on the request's behalf and hands the run
// to the registry. The row exists before Submit returns; the run starts
// when a slot frees up, under the registry's context. A dead request ctx
// inserts nothing.
func (r *Registry) Submit(ctx context.Context, kind string, request any, run RunFunc) (store.Job, error) {
	if run == nil {
		return store.Job{}, errors.New("jobs: submit: run is required")
	}
	if err := ctx.Err(); err != nil {
		return store.Job{}, err
	}
	req, err := json.Marshal(request)
	if err != nil {
		return store.Job{}, fmt.Errorf("jobs: submit: marshal request: %w", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return store.Job{}, ErrClosed
	}
	// Both ids are minted here: the run_id is in the 202/async reply so a
	// client can poll the run before the job ever gets its slot.
	job, err := r.db.InsertJob(store.NewRunID(), kind, store.NewRunID(), req)
	if err != nil {
		return store.Job{}, err
	}
	// The goroutine ALWAYS returns nil (D5): a job's error is persisted on
	// its row, never handed to the errgroup whose shared context the first
	// failure would otherwise cancel, killing every sibling.
	r.g.Go(func() error { r.execute(job.ID, run); return nil })
	return job, nil
}

// execute is one job's lifecycle: slot → running (+run_id, cancel
// registered) → run → outcome persisted. Every store transition is
// conditional, so a cancel that lands between two steps is honoured
// exactly once.
func (r *Registry) execute(id string, run RunFunc) {
	select {
	case r.sem <- struct{}{}:
	case <-r.jobCtx.Done():
		// Shut down while queued. Conditional: a cancel that won the race
		// first stays cancelled.
		if _, err := r.db.SetJobFinished(id, store.JobInterrupted, nil, ""); err != nil {
			r.warn(id, "finish interrupted", err)
		}
		r.notifyFinished(id)
		return
	}
	defer func() { <-r.sem }()

	r.mu.Lock()
	row, err := r.db.GetJob(id)
	if err != nil {
		r.warn(id, "load", err)
		r.mu.Unlock()
		return
	}
	runID := row.RunID
	ok, err := r.db.SetJobRunning(id, runID)
	if err != nil {
		r.warn(id, "set running", err)
	}
	if !ok {
		r.mu.Unlock()
		return // cancelled while it waited for the slot — skipped, never run
	}
	jobCtx, cancel := context.WithCancel(r.jobCtx)
	r.handles[id] = &handle{cancel: cancel}
	r.mu.Unlock()

	result, runErr := run(jobCtx, store.Job{ID: id, Kind: row.Kind, RunID: runID})

	// One critical section from "run returned" to the terminal row: Cancel
	// either gets here first (sets cancelRequested, cancels — run has or
	// will return a ctx error) or sees the terminal status afterwards.
	r.mu.Lock()
	req := r.handles[id].cancelRequested
	delete(r.handles, id)
	status, res, msg := outcome(result, runErr, jobCtx.Err(), req)
	r.finish(id, status, res, msg)
	r.mu.Unlock()
	cancel()
	r.notifyFinished(id)
}

// notifyFinished hands the terminal row to OnFinished (if set). A row
// that somehow is not terminal yet is reported, not hidden.
func (r *Registry) notifyFinished(id string) {
	if r.onFinished == nil {
		return
	}
	j, err := r.db.GetJob(id)
	if err != nil {
		r.warn(id, "notify finished", err)
		return
	}
	switch j.Status {
	case store.JobCompleted, store.JobFailed, store.JobCancelled, store.JobInterrupted:
		r.onFinished(j)
	default:
		r.warn(id, "notify finished", fmt.Errorf("row is %q, not terminal", j.Status))
	}
}

// outcome decides the terminal row. A job whose context ended did not
// finish on its own terms: cancelled when the user asked, interrupted when
// the registry shut down; any other error is a failure, verbatim.
func outcome(result any, runErr error, ctxErr error, cancelRequested bool) (status string, res []byte, msg string) {
	res, resErr := marshalResult(result)
	switch {
	case runErr == nil:
		if resErr != nil {
			return store.JobFailed, nil, fmt.Sprintf("jobs: marshal result: %v", resErr)
		}
		return store.JobCompleted, res, ""
	case ctxErr != nil && cancelRequested:
		return store.JobCancelled, nil, ""
	case ctxErr != nil:
		return store.JobInterrupted, nil, ""
	default:
		// A run may hand back a product with its error (the API's failure
		// record carrying the exit code): both are persisted.
		if resErr != nil {
			return store.JobFailed, nil, runErr.Error() + fmt.Sprintf(" (jobs: result not stored: %v)", resErr)
		}
		return store.JobFailed, res, runErr.Error()
	}
}

func marshalResult(result any) ([]byte, error) {
	if result == nil {
		return nil, nil
	}
	return json.Marshal(result)
}

// finish persists a terminal status; a refused transition (already
// terminal) is expected and silent, a store error is not.
func (r *Registry) finish(id, status string, res []byte, msg string) {
	if _, err := r.db.SetJobFinished(id, status, res, msg); err != nil {
		r.warn(id, "finish "+status, err)
	}
}

func (r *Registry) warn(id, what string, err error) {
	fmt.Fprintf(os.Stderr, "warning: jobs: %s: %s: %v\n", id, what, err) //nolint:errcheck // stderr warning; the row is the record
}

// Get reads one job; unknown ids return store.ErrNoJob.
func (r *Registry) Get(id string) (store.Job, error) { return r.db.GetJob(id) }

// List returns up to limit jobs, newest first; status "" = all.
func (r *Registry) List(limit int, status string) ([]store.Job, error) {
	return r.db.ListJobs(limit, status)
}

// Cancel stops a job: queued → cancelled at once (its run is never
// called); running → its context is cancelled and the row reads
// cancel_requested until the run returns; terminal → ErrFinished;
// unknown → store.ErrNoJob.
func (r *Registry) Cancel(id string) error {
	r.mu.Lock()
	job, err := r.db.GetJob(id)
	if err != nil {
		r.mu.Unlock()
		return err
	}
	var notify bool
	switch job.Status {
	case store.JobQueued:
		if _, err := r.db.RequestJobCancel(id); err != nil {
			r.mu.Unlock()
			return err
		}
		var ok bool
		if ok, err = r.db.SetJobFinished(id, store.JobCancelled, nil, ""); err == nil {
			notify = ok
		}
	case store.JobRunning:
		h := r.handles[id]
		if h == nil {
			r.mu.Unlock()
			return fmt.Errorf("jobs: job %s is running outside this registry", id)
		}
		h.cancelRequested = true
		if _, err := r.db.RequestJobCancel(id); err != nil {
			r.mu.Unlock()
			return err
		}
		h.cancel()
	default:
		err = ErrFinished
	}
	r.mu.Unlock()
	if notify {
		r.notifyFinished(id)
	}
	return err
}

// Close stops accepting jobs, cancels every live one (they end
// interrupted — shutdown is not a user cancel) and waits under ctx for
// every goroutine it owns. Idempotent.
func (r *Registry) Close(ctx context.Context) error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil
	}
	r.closed = true
	r.cancel()
	r.mu.Unlock()
	done := make(chan error, 1)
	go func() { done <- r.g.Wait() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return fmt.Errorf("jobs: close: %w", ctx.Err())
	}
}

// ByRunID reads the job driving a run_history id; store.ErrNoJob when none.
func (r *Registry) ByRunID(runID string) (store.Job, error) { return r.db.FindJobByRunID(runID) }
