// The async Job Registry's persistence: one row per job, six states, the
// transitions the registry (jobs/) drives and nothing else. One shape —
// Job — crosses store → registry → REST envelope → MCP.
package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Job statuses (the CHECK list on jobs.status, in lifecycle order).
const (
	JobQueued      = "queued"      // inserted, waiting for a slot
	JobRunning     = "running"     // owns a slot; run_id set
	JobCompleted   = "completed"   // run returned nil; result_json set
	JobFailed      = "failed"      // run returned an error; error verbatim
	JobCancelled   = "cancelled"   // a cancel request won (queued, or run returned a ctx error after it)
	JobInterrupted = "interrupted" // found queued|running by a later Open (the previous process died)
)

// ErrNoJob is the unknown-id sentinel (404 at every edge); it wraps
// sql.ErrNoRows so a caller matching either sees it.
var ErrNoJob = errors.New("store: unknown job")

// Job is one registry row. Timestamps are RFC3339 UTC; started_at and
// finished_at are "" until the transition that sets them. Request is the
// verbatim request JSON (observability — a job is never re-run from it;
// resume is `crawl --resume <run_id>`); Result the run's product; Error
// the run's error text verbatim.
type Job struct {
	ID              string          `json:"id"`
	Kind            string          `json:"kind"`
	Status          string          `json:"status"`
	Request         json.RawMessage `json:"request,omitempty"`
	RunID           string          `json:"run_id"`
	Result          json.RawMessage `json:"result,omitempty"`
	Error           string          `json:"error,omitempty"`
	CancelRequested bool            `json:"cancel_requested"`
	CreatedAt       string          `json:"created_at"`
	StartedAt       string          `json:"started_at,omitempty"`
	FinishedAt      string          `json:"finished_at,omitempty"`
}

const jobCols = "id, kind, status, request_json, run_id, result_json, error, cancel_requested, created_at, started_at, finished_at"

func nowUTC() string { return time.Now().UTC().Format(time.RFC3339) }

// scanJob reads jobCols in order — one home so GetJob and ListJobs cannot
// drift apart.
func scanJob(sc interface {
	Scan(dest ...any) error
}) (Job, error) {
	var j Job
	// TEXT columns scan as strings; json.RawMessage is converted here (the
	// sql package will not store a driver string into it on every toolchain).
	var request, result, errText, started, finished sql.NullString
	var cancel int
	if err := sc.Scan(&j.ID, &j.Kind, &j.Status, &request, &j.RunID, &result, &errText, &cancel,
		&j.CreatedAt, &started, &finished); err != nil {
		return Job{}, err
	}
	j.Request, j.Result, j.Error = json.RawMessage(request.String), json.RawMessage(result.String), errText.String
	j.CancelRequested = cancel != 0
	j.StartedAt, j.FinishedAt = started.String, finished.String
	return j, nil
}

// InsertJob stores a queued job with the run_id it will drive (the
// registry mints both ids — a client polls the run from the start).
// Returns the row as stored.
func (d *DB) InsertJob(id, kind, runID string, request []byte) (Job, error) {
	if id == "" {
		return Job{}, fmt.Errorf("store: insert job: empty id")
	}
	created := nowUTC()
	if _, err := d.db.Exec(`INSERT INTO jobs(id, kind, status, run_id, request_json, created_at) VALUES(?,?,?,?,?,?)`,
		id, kind, JobQueued, runID, string(request), created); err != nil {
		return Job{}, fmt.Errorf("store: insert job: %w", err)
	}
	return Job{ID: id, Kind: kind, Status: JobQueued, RunID: runID, Request: request, CreatedAt: created}, nil
}

// GetJob reads one row; unknown ids return ErrNoJob.
func (d *DB) GetJob(id string) (Job, error) {
	j, err := scanJob(d.db.QueryRow(`SELECT `+jobCols+` FROM jobs WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, fmt.Errorf("%w %q: %w", ErrNoJob, id, sql.ErrNoRows)
	}
	if err != nil {
		return Job{}, fmt.Errorf("store: get job: %w", err)
	}
	return j, nil
}

// ListJobs returns up to limit jobs, newest first (created_at, then rowid
// for same-second inserts); status "" = every status, limit <= 0 = all.
func (d *DB) ListJobs(limit int, status string) ([]Job, error) {
	q := `SELECT ` + jobCols + ` FROM jobs`
	args := []any{}
	if status != "" {
		q += ` WHERE status=?`
		args = append(args, status)
	}
	q += ` ORDER BY created_at DESC, rowid DESC`
	if limit > 0 {
		q += fmt.Sprintf(` LIMIT %d`, limit)
	}
	rows, err := d.db.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list jobs: %w", err)
	}
	defer func() { _ = rows.Close() }() //nolint:errcheck // read-only; close error unactionable
	out := []Job{}
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, fmt.Errorf("store: list jobs: %w", err)
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// SetJobRunning moves queued → running and stamps started_at. Conditional
// on 'queued': false means a cancel won the race while the job waited for
// its slot, and the caller must skip it. (run_id was set at insert.)
func (d *DB) SetJobRunning(id, runID string) (bool, error) {
	res, err := d.db.Exec(`UPDATE jobs SET status=?, started_at=?, run_id=? WHERE id=? AND status=?`,
		JobRunning, nowUTC(), runID, id, JobQueued)
	if err != nil {
		return false, fmt.Errorf("store: set job running: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: set job running: %w", err)
	}
	return n > 0, nil
}

// SetJobFinished moves a live job (queued|running) to a terminal status
// with its result (nil = none) or verbatim error, and stamps finished_at.
// Conditional on the live statuses: false means the job was already
// terminal (a late finish after a cancel) and nothing changed.
func (d *DB) SetJobFinished(id, status string, result []byte, errMsg string) (bool, error) {
	var res sql.Result
	var err error
	if result == nil {
		res, err = d.db.Exec(`UPDATE jobs SET status=?, result_json=NULL, error=?, finished_at=? WHERE id=? AND status IN (?, ?)`,
			status, errMsg, nowUTC(), id, JobQueued, JobRunning)
	} else {
		res, err = d.db.Exec(`UPDATE jobs SET status=?, result_json=?, error=?, finished_at=? WHERE id=? AND status IN (?, ?)`,
			status, string(result), errMsg, nowUTC(), id, JobQueued, JobRunning)
	}
	if err != nil {
		return false, fmt.Errorf("store: set job finished: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: set job finished: %w", err)
	}
	return n > 0, nil
}

// RequestJobCancel flags a live job (queued|running) as cancel-requested —
// the observable bit the API reports while the cancel takes effect. It
// does not change the status: the registry completes the transition (a
// queued job straight to cancelled; a running one when its run returns).
// false: already terminal or unknown.
func (d *DB) RequestJobCancel(id string) (bool, error) {
	res, err := d.db.Exec(`UPDATE jobs SET cancel_requested=1 WHERE id=? AND status IN (?, ?)`, id, JobQueued, JobRunning)
	if err != nil {
		return false, fmt.Errorf("store: request job cancel: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: request job cancel: %w", err)
	}
	return n > 0, nil
}

// InterruptStaleJobs marks every queued|running row interrupted with a
// finished_at — the restart-safety step Open performs once per process,
// since the goroutines that owned those jobs died with the previous one.
// Terminal rows are untouched. Returns how many were interrupted.
func (d *DB) InterruptStaleJobs() (int, error) {
	res, err := d.db.Exec(`UPDATE jobs SET status=?, finished_at=? WHERE status IN (?, ?)`,
		JobInterrupted, nowUTC(), JobQueued, JobRunning)
	if err != nil {
		return 0, fmt.Errorf("store: interrupt stale jobs: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store: interrupt stale jobs: %w", err)
	}
	return int(n), nil
}

// FindJobByRunID reads the job driving runID; unknown → ErrNoJob.
func (d *DB) FindJobByRunID(runID string) (Job, error) {
	j, err := scanJob(d.db.QueryRow(`SELECT `+jobCols+` FROM jobs WHERE run_id=? ORDER BY rowid DESC LIMIT 1`, runID))
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, fmt.Errorf("%w for run %q: %w", ErrNoJob, runID, sql.ErrNoRows)
	}
	if err != nil {
		return Job{}, fmt.Errorf("store: find job by run: %w", err)
	}
	return j, nil
}
