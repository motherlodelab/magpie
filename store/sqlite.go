package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

const ddl = `
PRAGMA journal_mode=WAL;
PRAGMA foreign_keys=ON;

CREATE TABLE IF NOT EXISTS selector_cache (
    schema_hash    TEXT NOT NULL,
    domain         TEXT NOT NULL,
    fields_json    TEXT NOT NULL,
    samples_used   INTEGER NOT NULL,
    engine_version INTEGER NOT NULL DEFAULT 1,
    synthesized_at TEXT NOT NULL,
    updated_at     TEXT NOT NULL,
    PRIMARY KEY (domain, schema_hash)
);

CREATE TABLE IF NOT EXISTS crawl_state (
    run_id        TEXT NOT NULL,
    url           TEXT NOT NULL,
    url_hash      TEXT NOT NULL,
    status        TEXT NOT NULL CHECK(status IN ('pending','inflight','done','error')),
    depth         INTEGER NOT NULL DEFAULT 0,
    error_msg     TEXT,
    discovered_at TEXT NOT NULL,
    updated_at    TEXT NOT NULL,
    PRIMARY KEY (run_id, url_hash)
);
CREATE INDEX IF NOT EXISTS idx_crawl_status ON crawl_state(run_id, status);

CREATE TABLE IF NOT EXISTS dedup (
    run_id     TEXT NOT NULL,
    url_hash   TEXT NOT NULL,
    first_seen TEXT NOT NULL,
    PRIMARY KEY (run_id, url_hash)
);

CREATE TABLE IF NOT EXISTS run_history (
    run_id            TEXT PRIMARY KEY,
    command           TEXT NOT NULL,
    started_at        TEXT NOT NULL,
    finished_at       TEXT,
    pages_ok          INTEGER NOT NULL DEFAULT 0,
    pages_err         INTEGER NOT NULL DEFAULT 0,
    prompt_tokens     INTEGER NOT NULL DEFAULT 0,
    completion_tokens INTEGER NOT NULL DEFAULT 0,
    usd_estimate      REAL NOT NULL DEFAULT 0,
    fetch_pages       INTEGER NOT NULL DEFAULT 0,
    fetch_bytes       INTEGER NOT NULL DEFAULT 0,
    fetch_ms          INTEGER NOT NULL DEFAULT 0,
    proxy             TEXT NOT NULL DEFAULT '',
    status            TEXT NOT NULL DEFAULT 'running'
);

CREATE TABLE IF NOT EXISTS llm_calls (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    run_id            TEXT NOT NULL,
    provider          TEXT NOT NULL,
    model             TEXT NOT NULL,
    prompt_tokens     INTEGER NOT NULL,
    completion_tokens INTEGER NOT NULL,
    usd_estimate      REAL NOT NULL,
    purpose           TEXT NOT NULL,
    ts                TEXT NOT NULL,
    FOREIGN KEY(run_id) REFERENCES run_history(run_id)
);
CREATE INDEX IF NOT EXISTS idx_llm_calls_ts ON llm_calls(ts);

CREATE TABLE IF NOT EXISTS snapshots (
    url_hash     TEXT NOT NULL,
    url          TEXT NOT NULL,
    content_hash TEXT NOT NULL,
    markdown     TEXT NOT NULL,
    checked_at   TEXT NOT NULL,
    changed      INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (url_hash, checked_at)
);

CREATE TABLE IF NOT EXISTS research_runs (
    run_id      TEXT PRIMARY KEY,
    question    TEXT NOT NULL,
    plan        TEXT NOT NULL,
    options     TEXT NOT NULL,
    status      TEXT NOT NULL,
    steer       TEXT NOT NULL DEFAULT '',
    report      TEXT,
    started_at  TEXT NOT NULL,
    finished_at TEXT,
    FOREIGN KEY(run_id) REFERENCES run_history(run_id)
);

CREATE TABLE IF NOT EXISTS facts (
    run_id     TEXT NOT NULL,
    fact_id    TEXT NOT NULL,
    claim      TEXT NOT NULL,
    quote      TEXT NOT NULL,
    url_hash   TEXT NOT NULL,
    checked_at TEXT NOT NULL,
    published  TEXT NOT NULL DEFAULT '',
    confidence REAL NOT NULL DEFAULT 0,
    status     TEXT NOT NULL DEFAULT 'unverified',
    note       TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (run_id, fact_id),
    FOREIGN KEY(run_id) REFERENCES research_runs(run_id),
    FOREIGN KEY(url_hash, checked_at) REFERENCES snapshots(url_hash, checked_at)
);
CREATE INDEX IF NOT EXISTS idx_facts_pin ON facts(url_hash, checked_at);

-- run_snapshots links a research run to every page copy it stored
-- (RecordRunSnapshot), cited or not, so DeleteResearchRun can purge them
-- all. No FKs: a forget deletes the snapshots and these rows together.
CREATE TABLE IF NOT EXISTS run_snapshots (
    run_id     TEXT NOT NULL,
    url_hash   TEXT NOT NULL,
    checked_at TEXT NOT NULL,
    PRIMARY KEY (run_id, url_hash, checked_at)
);

-- jobs is the async Job Registry (serve --api, async MCP crawl_site).
-- Additive: a store shared with an older binary never had it, and the
-- status CHECK is the schema-level guarantee that only the six states
-- below are ever persisted. request_json is the verbatim request (no keys
-- ever ride a request); result_json the run's product; run_id the
-- run_history / research_runs row the job drove, for stats and --resume.
CREATE TABLE IF NOT EXISTS jobs (
    id              TEXT PRIMARY KEY,
    kind            TEXT NOT NULL,
    status          TEXT NOT NULL CHECK(status IN ('queued','running','completed','failed','cancelled','interrupted')),
    request_json    TEXT NOT NULL,
    run_id          TEXT NOT NULL DEFAULT '',
    result_json     TEXT,
    error           TEXT,
    cancel_requested INTEGER NOT NULL DEFAULT 0,
    created_at      TEXT NOT NULL,
    started_at      TEXT,
    finished_at     TEXT
);
CREATE INDEX IF NOT EXISTS idx_jobs_status ON jobs(status);

-- records holds every item an async crawl extracted ({url, record_json}),
-- the read side of GET /runs/{id}/records. It used to be created on
-- demand by crawl's sqlite-format writer; the statement is the same, now
-- applied at Open so ListRecords/CountRecords have a table to read.
CREATE TABLE IF NOT EXISTS records(run_id TEXT NOT NULL, url TEXT NOT NULL, record_json TEXT NOT NULL, ts TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS idx_records_run ON records(run_id, ts, url);

-- archive_docs + archive_fts: local full-text archive index (F-42a).
-- Additive: schemaVersion stays 1 so v0.3.1 binaries still open the store.
-- External-content triggers live strictly on archive_docs, never on source tables.
CREATE TABLE IF NOT EXISTS archive_docs (
    aid        INTEGER PRIMARY KEY,
    kind       TEXT NOT NULL,
    source_key TEXT NOT NULL,
    url        TEXT NOT NULL DEFAULT '',
    run_id     TEXT NOT NULL DEFAULT '',
    checked_at TEXT NOT NULL DEFAULT '',
    title      TEXT NOT NULL DEFAULT '',
    body       TEXT NOT NULL,
    indexed_at TEXT NOT NULL,
    UNIQUE(kind, source_key)
);
CREATE INDEX IF NOT EXISTS idx_archive_run ON archive_docs(run_id);
CREATE INDEX IF NOT EXISTS idx_archive_kind_url ON archive_docs(kind, url);

CREATE VIRTUAL TABLE IF NOT EXISTS archive_fts USING fts5(
    title,
    body,
    content='archive_docs',
    content_rowid='aid',
    tokenize='unicode61 remove_diacritics 2'
);

CREATE TRIGGER IF NOT EXISTS archive_docs_ai AFTER INSERT ON archive_docs BEGIN
    INSERT INTO archive_fts(rowid, title, body) VALUES (new.aid, new.title, new.body);
END;

CREATE TRIGGER IF NOT EXISTS archive_docs_ad AFTER DELETE ON archive_docs BEGIN
    INSERT INTO archive_fts(archive_fts, rowid, title, body) VALUES('delete', old.aid, old.title, old.body);
END;

CREATE TRIGGER IF NOT EXISTS archive_docs_au AFTER UPDATE ON archive_docs BEGIN
    INSERT INTO archive_fts(archive_fts, rowid, title, body) VALUES('delete', old.aid, old.title, old.body);
    INSERT INTO archive_fts(rowid, title, body) VALUES (new.aid, new.title, new.body);
END;

-- archive_embeddings: dense vectors for hybrid semantic archive search (F-53).
-- Additive: schemaVersion stays 1 so old and new binaries share a store.
CREATE TABLE IF NOT EXISTS archive_embeddings (
    aid          INTEGER NOT NULL,
    chunk_idx    INTEGER NOT NULL,
    model        TEXT NOT NULL,
    dims         INTEGER NOT NULL,
    vec          BLOB NOT NULL,
    norm         REAL NOT NULL,
    content_hash TEXT NOT NULL,
    indexed_at   TEXT NOT NULL,
    PRIMARY KEY (aid, chunk_idx, model)
);
CREATE INDEX IF NOT EXISTS idx_archive_embeddings_model ON archive_embeddings(model, aid);

-- webhook_deliveries is the durable write-ahead webhook queue (F-21).
-- Additive: schemaVersion stays 1 so old and new binaries share a store.
-- Rows never store signing secrets; endpoint holds an endpoint ID (resolved
-- by the caller at delivery time) or an unsigned raw URL.
CREATE TABLE IF NOT EXISTS webhook_deliveries (
    id            TEXT PRIMARY KEY,
    endpoint      TEXT NOT NULL,
    event         TEXT NOT NULL,
    msg_id        TEXT NOT NULL,
    payload       TEXT NOT NULL,
    status        TEXT NOT NULL CHECK(status IN ('pending','delivering','delivered','dead')),
    http_code     INTEGER NOT NULL DEFAULT 0,
    latency_ms    INTEGER NOT NULL DEFAULT 0,
    error         TEXT,
    attempts      INTEGER NOT NULL DEFAULT 0,
    next_retry_at TEXT NOT NULL,
    created_at    TEXT NOT NULL,
    finished_at   TEXT
);
CREATE INDEX IF NOT EXISTS idx_webhook_due ON webhook_deliveries(status, next_retry_at);

-- dataset_deltas persists typed row- and field-level diffs between consecutive
-- runs of a recurring dataset series (F-51).
-- Additive: schemaVersion stays 1 so old and new binaries share a store.
CREATE TABLE IF NOT EXISTS dataset_deltas (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    series_key  TEXT NOT NULL,
    run_id      TEXT NOT NULL,
    prev_run_id TEXT NOT NULL,
    row_key     TEXT NOT NULL,
    change_type TEXT NOT NULL,
    field       TEXT NOT NULL DEFAULT '',
    old_val     TEXT NOT NULL DEFAULT '',
    new_val     TEXT NOT NULL DEFAULT '',
    delta_num   REAL,
    delta_pct   REAL,
    ts          TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_dataset_deltas_run ON dataset_deltas(run_id, change_type, row_key);
CREATE INDEX IF NOT EXISTS idx_dataset_deltas_series ON dataset_deltas(series_key, ts DESC);
`

// schemaVersion is bumped only by a NON-additive change (a dropped or
// retyped column). Additive migrations keep it, so old and new binaries
// share a store. An old binary refuses a newer store instead of guessing.
const schemaVersion = 1

// DB is a single-writer SQLite handle.
type DB struct {
	db   *sql.DB
	path string
}

// Open creates parent dirs, opens with WAL/foreign_keys pragmas in the DSN,
// refuses a store a newer magpie wrote (PRAGMA user_version), and applies
// the full DDL idempotently. The store is private (QA §3): dirs it creates
// are 0700 and the db file 0600 — an existing dir is never chmodded (the
// path is user-configurable, e.g. --db ~/projects/x.db).
func Open(path string) (*DB, error) {
	if path == "" {
		return nil, fmt.Errorf("store: empty db path")
	}
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("store: mkdir %s: %w", dir, err)
		}
	}
	// Created here, not by SQLite, so a new store is 0600 from the start —
	// SQLite gives the -wal/-shm files the db file's mode. O_EXCL: an
	// existing store is never touched before the version check below.
	if f, err := os.OpenFile(path, os.O_RDONLY|os.O_CREATE|os.O_EXCL, 0o600); err == nil {
		_ = f.Close() //nolint:errcheck // empty file, nothing written
	}
	// QA C10: `% ? #` are URI syntax (the driver opens with SQLITE_OPEN_URI, which decodes these).
	dsn := "file:" + strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23").Replace(path) +
		"?_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=secure_delete(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("store: open %s: %w", path, err)
	}
	db.SetMaxOpenConns(1)
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		_ = db.Close() //nolint:errcheck // error path; the read failure is the one to report
		return nil, fmt.Errorf("store: open %s: %w", path, err)
	}
	if version > schemaVersion {
		_ = db.Close() //nolint:errcheck // refusing; the version error is the one to report
		return nil, fmt.Errorf("store: %s was written by a newer magpie (schema %d, this build reads %d) — update magpie", path, version, schemaVersion)
	}
	if _, err := db.Exec(ddl); err != nil {
		if cerr := db.Close(); cerr != nil {
			return nil, errors.Join(
				fmt.Errorf("store: migrate: %w", err),
				fmt.Errorf("store: close: %w", cerr),
			)
		}
		return nil, fmt.Errorf("store: migrate: %w", err)
	}
	wdb := &DB{db: db, path: path}
	if err := wdb.migrateRunHistory(); err != nil {
		_ = db.Close() //nolint:errcheck // error path; close failure would mask the real error
		return nil, err
	}
	if err := wdb.addMissingColumns("snapshots", sourceColumn); err != nil {
		_ = db.Close() //nolint:errcheck // error path; close failure would mask the real error
		return nil, err
	}
	if err := wdb.addMissingColumns("research_runs", matrixColumn); err != nil {
		_ = db.Close() //nolint:errcheck // error path; close failure would mask the real error
		return nil, err
	}
	if version < schemaVersion {
		if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", schemaVersion)); err != nil {
			_ = db.Close() //nolint:errcheck // error path; close failure would mask the real error
			return nil, fmt.Errorf("store: stamp schema version: %w", err)
		}
	}
	if _, err := wdb.BackfillArchive(context.Background(), defaultBackfillLimit); err != nil {
		_ = db.Close() //nolint:errcheck // error path; close failure would mask the real error
		return nil, err
	}
	_ = os.Chmod(path, 0o600) //nolint:errcheck // best effort: a store from before QA §3 may be 0644
	return wdb, nil
}

// fetchColumns are the Phase D telemetry columns plus Phase G's proxy
// record; pre-D/G database files gain them (zeroed) on open via PRAGMA
// table_info + ADD COLUMN.
var fetchColumns = []struct{ name, def string }{
	{"fetch_pages", "INTEGER NOT NULL DEFAULT 0"},
	{"fetch_bytes", "INTEGER NOT NULL DEFAULT 0"},
	{"fetch_ms", "INTEGER NOT NULL DEFAULT 0"},
	{"proxy", "TEXT NOT NULL DEFAULT ''"},
}

var matrixColumn = []struct{ name, def string }{
	{"matrix", "TEXT NOT NULL DEFAULT ''"},
}

// errorColumns record why a failed run failed (desktop D8's Failures
// panel): a caller-chosen kind bucket plus the verbatim, capped message.
// Additive like fetchColumns — older files gain them (empty) on open.
var errorColumns = []struct{ name, def string }{
	{"error_kind", "TEXT NOT NULL DEFAULT ''"},
	{"error_msg", "TEXT NOT NULL DEFAULT ''"},
}

// projectColumn tags a run with a workspace/project ID (F-45).
// Additive like fetchColumns/errorColumns — older files gain it empty on open.
var projectColumn = []struct{ name, def string }{
	{"project_id", "TEXT NOT NULL DEFAULT ''"},
}

// counterColumns record per-run cache hit, selector heal, and bot challenge
// counts (F-32 observability). Additive: schemaVersion stays 1 so older
// binaries keep opening the store.
var counterColumns = []struct{ name, def string }{
	{"cache_hits", "INTEGER NOT NULL DEFAULT 0"},
	{"cache_misses", "INTEGER NOT NULL DEFAULT 0"},
	{"cache_heals", "INTEGER NOT NULL DEFAULT 0"},
	{"challenges", "INTEGER NOT NULL DEFAULT 0"},
}

func (d *DB) migrateRunHistory() error {
	cols := make([]struct{ name, def string }, 0, len(fetchColumns)+len(errorColumns)+len(projectColumn)+len(counterColumns))
	cols = append(cols, fetchColumns...)
	cols = append(cols, errorColumns...)
	cols = append(cols, projectColumn...)
	cols = append(cols, counterColumns...)
	if err := d.addMissingColumns("run_history", cols); err != nil {
		return err
	}
	if _, err := d.db.Exec(`CREATE INDEX IF NOT EXISTS idx_run_history_project ON run_history(project_id, started_at DESC)`); err != nil {
		return fmt.Errorf("store: migrate run_history: index project_id: %w", err)
	}
	return nil
}

// sourceColumn tags who wrote a snapshot: 'watch' (PutSnapshot), 'read'
// (RecordSnapshot), or empty (rows from before the column; watch reads
// them as its own, so an existing watch keeps its baseline).
var sourceColumn = []struct{ name, def string }{{"source", "TEXT NOT NULL DEFAULT ''"}}

// addMissingColumns brings an older file up to the DDL: each column the
// table lacks (PRAGMA table_info) is added with its definition. Additive
// only — the one migration pattern this store uses.
func (d *DB) addMissingColumns(table string, cols []struct{ name, def string }) error {
	rows, err := d.db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return fmt.Errorf("store: migrate %s: %w", table, err)
	}
	has := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dflt any
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			_ = rows.Close() //nolint:errcheck // read-only; close error unactionable
			return fmt.Errorf("store: migrate %s: %w", table, err)
		}
		has[name] = true
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close() //nolint:errcheck // read-only; close error unactionable
		return fmt.Errorf("store: migrate %s: %w", table, err)
	}
	_ = rows.Close() //nolint:errcheck // read-only; close error unactionable
	for _, col := range cols {
		if has[col.name] {
			continue
		}
		if _, err := d.db.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + col.name + ` ` + col.def); err != nil {
			return fmt.Errorf("store: migrate %s: add %s: %w", table, col.name, err)
		}
	}
	return nil
}

// execOne runs a write that must touch a row; 0 rows is the loud miss
// (store: <op>: <miss>).
func (d *DB) execOne(op, miss, q string, args ...any) error {
	res, err := d.db.Exec(q, args...)
	if err != nil {
		return fmt.Errorf("store: %s: %w", op, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: %s: %w", op, err)
	}
	if n == 0 {
		return fmt.Errorf("store: %s: %s", op, miss)
	}
	return nil
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// NewRunID mints a run_history key: 8 random bytes + pid, so concurrent
// processes never collide and the id stays readable in logs. Falls back
// to timestamp+pid when the RNG fails (collision then needs a same-ns
// fork + broken RNG). Single home — cli, scrape, and mcp all mint run
// ids through this.
func NewRunID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err == nil {
		return fmt.Sprintf("%x-%d", b, os.Getpid())
	}
	return fmt.Sprintf("%d-%d", time.Now().UnixNano(), os.Getpid())
}

func (d *DB) Close() error { return d.db.Close() }

// Path returns the backing file path.
func (d *DB) Path() string { return d.path }

// BeginRun inserts a running run_history row.
func (d *DB) BeginRun(runID, command string) error {
	_, err := d.db.Exec(`INSERT INTO run_history(run_id, command, started_at, status) VALUES(?,?,?, 'running')`,
		runID, command, time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		return fmt.Errorf("store: begin run: %w", err)
	}
	return nil
}

// FinishRun marks a run finished with page counters.
func (d *DB) FinishRun(runID string, pagesOK, pagesErr int, status string) error {
	_, err := d.db.Exec(`UPDATE run_history SET finished_at=?, pages_ok=?, pages_err=?, status=? WHERE run_id=?`,
		time.Now().UTC().Format(time.RFC3339), pagesOK, pagesErr, status, runID)
	if err != nil {
		return fmt.Errorf("store: finish run: %w", err)
	}
	return nil
}

// LLMCall records one provider call and rolls tokens/cost into run_history.
type LLMCall struct {
	Provider         string
	Model            string
	PromptTokens     int
	CompletionTokens int
	USDEstimate      float64
	Purpose          string // synth|extract|repair
}

// LogLLMCall inserts into llm_calls and accumulates run_history totals atomically.
func (d *DB) LogLLMCall(runID string, c LLMCall) error {
	ts := time.Now().UTC().Format(time.RFC3339)
	tx, err := d.db.Begin()
	if err != nil {
		return fmt.Errorf("store: log llm call: %w", err)
	}
	// ponytail: single deferred Rollback covers all error paths; harmless after Commit.
	defer func() { _ = tx.Rollback() }() //nolint:errcheck // Rollback after Commit is a no-op by design
	if _, err := tx.Exec(`INSERT INTO llm_calls(run_id, provider, model, prompt_tokens, completion_tokens, usd_estimate, purpose, ts) VALUES(?,?,?,?,?,?,?,?)`,
		runID, c.Provider, c.Model, c.PromptTokens, c.CompletionTokens, c.USDEstimate, c.Purpose, ts); err != nil {
		return fmt.Errorf("store: log llm call: %w", err)
	}
	if _, err := tx.Exec(`UPDATE run_history SET prompt_tokens=prompt_tokens+?, completion_tokens=completion_tokens+?, usd_estimate=usd_estimate+? WHERE run_id=?`,
		c.PromptTokens, c.CompletionTokens, c.USDEstimate, runID); err != nil {
		return fmt.Errorf("store: roll up run: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: log llm call: %w", err)
	}
	return nil
}

// RunInfo is the stored status row for a run (run_id polling).
type RunInfo struct {
	RunID            string
	Command          string
	StartedAt        string
	FinishedAt       string // "" while still running
	Status           string
	PagesOK          int
	PagesErr         int
	PromptTokens     int
	CompletionTokens int
	USDEstimate      float64
	FetchPages       int64
	FetchBytes       int64
	FetchMs          int64
	Proxy            string
	ErrorKind        string // "" unless SetRunError ran (failed runs only)
	ErrorMsg         string
	ProjectID        string `json:"project_id,omitempty"`
	CacheHits        int
	CacheMisses      int
	CacheHeals       int
	Challenges       int
}

// runCols is the run_history column list scanned into RunInfo — one home
// so GetRun and ListRuns cannot drift apart.
const runCols = "run_id, command, started_at, finished_at, status, pages_ok, pages_err, prompt_tokens, completion_tokens, usd_estimate, fetch_pages, fetch_bytes, fetch_ms, proxy, error_kind, error_msg, project_id, cache_hits, cache_misses, cache_heals, challenges"

// GetRun reads a run_history status row; unknown ids error loudly.
func (d *DB) GetRun(runID string) (RunInfo, error) {
	var r RunInfo
	var finished sql.NullString
	err := d.db.QueryRow(`SELECT `+runCols+` FROM run_history WHERE run_id=?`, runID).Scan(
		&r.RunID, &r.Command, &r.StartedAt, &finished, &r.Status, &r.PagesOK, &r.PagesErr, &r.PromptTokens, &r.CompletionTokens, &r.USDEstimate,
		&r.FetchPages, &r.FetchBytes, &r.FetchMs, &r.Proxy, &r.ErrorKind, &r.ErrorMsg, &r.ProjectID, &r.CacheHits, &r.CacheMisses, &r.CacheHeals, &r.Challenges)
	if err == sql.ErrNoRows {
		return RunInfo{}, fmt.Errorf("store: unknown run_id %q", runID)
	}
	if err != nil {
		return RunInfo{}, fmt.Errorf("store: get run: %w", err)
	}
	r.FinishedAt = finished.String
	return r, nil
}

// ListRuns returns up to limit recent runs, newest first. started_at has
// second granularity (RFC3339), so rowid (insertion order) breaks ties —
// same-second runs still sort deterministically. Feeds the desktop
// History screen; limit <= 0 means all. Watch checks (command "watch")
// never take a page: a check is not a run (QA ST8/C13) — GetRun still
// reads them. A forgotten research run (DeleteResearchRun's spend-only
// tombstone) isn't listed either.
// ponytail: the WHERE scans run_history in full (no index). Upgrade at
// ~10^6 rows: an index on started_at, or pruning watch rows.
func (d *DB) ListRuns(limit int) ([]RunInfo, error) {
	return d.ListRunsByProject(limit, "")
}

// LogFetch accumulates one successful page fetch (bytes, milliseconds)
// into the run row, so cost and volume questions have one answer.
func (d *DB) LogFetch(runID string, nBytes, ms int64) error {
	_, err := d.db.Exec(`UPDATE run_history SET fetch_pages=fetch_pages+1, fetch_bytes=fetch_bytes+?, fetch_ms=fetch_ms+? WHERE run_id=?`,
		nBytes, ms, runID)
	if err != nil {
		return fmt.Errorf("store: log fetch: %w", err)
	}
	return nil
}

// SetRunProxy records the redacted host:port of the proxy entry that
// served the run's page (Phase G pool surfacing; empty = direct).
func (d *DB) SetRunProxy(runID, proxy string) error {
	_, err := d.db.Exec(`UPDATE run_history SET proxy=? WHERE run_id=?`, proxy, runID)
	if err != nil {
		return fmt.Errorf("store: set run proxy: %w", err)
	}
	return nil
}

// maxErrorMsg caps run_history.error_msg (runes) so an unbounded error
// string can never bloat the row; the cap lives here so every caller
// inherits it.
const maxErrorMsg = 1000

// SetRunError records why a failed run failed. It is additive to
// FinishRun (whose signature many callers share) and is meant for failed
// exits only; unknown ids error loudly.
func (d *DB) SetRunError(runID, kind, msg string) error {
	if r := []rune(msg); len(r) > maxErrorMsg {
		msg = string(r[:maxErrorMsg])
	}
	return d.execOne("set run error", fmt.Sprintf("unknown run_id %q", runID),
		`UPDATE run_history SET error_kind=?, error_msg=? WHERE run_id=?`, kind, msg, runID)
}

// RunCost returns the accumulated usd_estimate for a run.
func (d *DB) RunCost(runID string) (float64, error) {
	var v float64
	err := d.db.QueryRow(`SELECT usd_estimate FROM run_history WHERE run_id=?`, runID).Scan(&v)
	if err != nil {
		return 0, fmt.Errorf("store: run cost: %w", err)
	}
	return v, nil
}

// LLMCallCount counts llm_calls rows (optionally filtered by run).
func (d *DB) LLMCallCount(runID string) (int, error) {
	var n int
	var err error
	if runID == "" {
		err = d.db.QueryRow(`SELECT COUNT(*) FROM llm_calls`).Scan(&n)
	} else {
		err = d.db.QueryRow(`SELECT COUNT(*) FROM llm_calls WHERE run_id=?`, runID).Scan(&n)
	}
	if err != nil {
		return 0, fmt.Errorf("store: count llm calls: %w", err)
	}
	return n, nil
}

// LLMCalls returns llm_calls rows for a run, oldest first (cost/provider assertions).
// Empty runID returns all rows, mirroring LLMCallCount.
func (d *DB) LLMCalls(runID string) ([]LLMCall, error) {
	q := `SELECT provider, model, prompt_tokens, completion_tokens, usd_estimate, purpose FROM llm_calls`
	var args []any
	if runID != "" {
		q += ` WHERE run_id=?`
		args = []any{runID}
	}
	q += ` ORDER BY id`
	rows, err := d.db.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list llm calls: %w", err)
	}
	defer func() { _ = rows.Close() }() //nolint:errcheck // read-only; close unactionable
	var out []LLMCall
	for rows.Next() {
		var c LLMCall
		if err := rows.Scan(&c.Provider, &c.Model, &c.PromptTokens, &c.CompletionTokens, &c.USDEstimate, &c.Purpose); err != nil {
			return nil, fmt.Errorf("store: scan llm call: %w", err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list llm calls: %w", err)
	}
	return out, nil
}

// ClaimedURL is one frontier row claimed for fetching.
type ClaimedURL struct {
	URL     string
	URLHash string
	Depth   int
}

// GetSelectors returns the cached selector doc for (domain, schemaHash).
func (d *DB) GetSelectors(domain, schemaHash string) (string, bool, error) {
	var doc string
	err := d.db.QueryRow(`SELECT fields_json FROM selector_cache WHERE domain=? AND schema_hash=?`, domain, schemaHash).Scan(&doc)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("store: get selectors: %w", err)
	}
	return doc, true, nil
}

// PutSelectors upserts a selector doc.
func (d *DB) PutSelectors(domain, schemaHash, fieldsJSON string, samplesUsed int) error {
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := d.db.Exec(`INSERT INTO selector_cache(domain, schema_hash, fields_json, samples_used, engine_version, synthesized_at, updated_at)
		VALUES(?,?,?,?,1,?,?)
		ON CONFLICT(domain, schema_hash) DO UPDATE SET fields_json=excluded.fields_json, samples_used=excluded.samples_used, updated_at=excluded.updated_at`,
		domain, schemaHash, fieldsJSON, samplesUsed, now, now)
	if err != nil {
		return fmt.Errorf("store: put selectors: %w", err)
	}
	return nil
}

// DeleteSelectors evicts cached selectors; empty hash clears the whole
// domain; both empty clears everything (magpie cache clear with no flags).
func (d *DB) DeleteSelectors(domain, schemaHash string) (int64, error) {
	var res sql.Result
	var err error
	if domain == "" && schemaHash == "" {
		res, err = d.db.Exec(`DELETE FROM selector_cache`)
	} else if schemaHash == "" {
		res, err = d.db.Exec(`DELETE FROM selector_cache WHERE domain=?`, domain)
	} else {
		res, err = d.db.Exec(`DELETE FROM selector_cache WHERE domain=? AND schema_hash=?`, domain, schemaHash)
	}
	if err != nil {
		return 0, fmt.Errorf("store: delete selectors: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store: delete selectors: %w", err)
	}
	return n, nil
}

// Enqueue inserts pending crawl_state rows + dedup marks; returns rows inserted.
func (d *DB) Enqueue(runID string, urls []string, depth int) (int, error) {
	tx, err := d.db.Begin()
	if err != nil {
		return 0, fmt.Errorf("store: enqueue: %w", err)
	}
	// ponytail: single deferred Rollback covers all error paths; harmless after Commit.
	defer func() { _ = tx.Rollback() }() //nolint:errcheck // Rollback after Commit is a no-op by design
	now := time.Now().UTC().Format(time.RFC3339)
	inserted := 0
	for _, u := range urls {
		h := sha256Hex(u)
		r, err := tx.Exec(`INSERT OR IGNORE INTO crawl_state(run_id, url, url_hash, status, depth, discovered_at, updated_at) VALUES(?,?,?,'pending',?,?,?)`,
			runID, u, h, depth, now, now)
		if err != nil {
			return 0, fmt.Errorf("store: enqueue: %w", err)
		}
		if n, err := r.RowsAffected(); err == nil && n > 0 {
			inserted++
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO dedup(run_id, url_hash, first_seen) VALUES(?,?,?)`, runID, h, now); err != nil {
			return 0, fmt.Errorf("store: enqueue: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("store: enqueue: %w", err)
	}
	return inserted, nil
}

// Claim atomically flips up to n pending rows to inflight and returns them.
// The claimed set is the earliest-inserted pending rows (ORDER BY rowid), a
// contract callers rely on: crawl enqueues seeds before their sitemap
// expansions so one seed's expansion cannot spend the whole --max-pages budget.
func (d *DB) Claim(runID string, n int) ([]ClaimedURL, error) {
	now := time.Now().UTC().Format(time.RFC3339)
	rows, err := d.db.Query(`UPDATE crawl_state SET status='inflight', updated_at=? WHERE run_id=? AND url_hash IN
		(SELECT url_hash FROM crawl_state WHERE run_id=? AND status='pending' ORDER BY rowid LIMIT ?)
		RETURNING url, url_hash, depth`, now, runID, runID, n)
	if err != nil {
		return nil, fmt.Errorf("store: claim: %w", err)
	}
	defer func() { _ = rows.Close() }() //nolint:errcheck // drain-only close; error unactionable
	var out []ClaimedURL
	for rows.Next() {
		var c ClaimedURL
		if err := rows.Scan(&c.URL, &c.URLHash, &c.Depth); err != nil {
			return nil, fmt.Errorf("store: claim: %w", err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: claim: %w", err)
	}
	return out, nil
}

// MarkDone marks a row done.
func (d *DB) MarkDone(runID, urlHash string) error {
	_, err := d.db.Exec(`UPDATE crawl_state SET status='done', updated_at=? WHERE run_id=? AND url_hash=?`,
		time.Now().UTC().Format(time.RFC3339), runID, urlHash)
	if err != nil {
		return fmt.Errorf("store: mark done: %w", err)
	}
	return nil
}

// MarkError marks a row errored with a message.
func (d *DB) MarkError(runID, urlHash, msg string) error {
	_, err := d.db.Exec(`UPDATE crawl_state SET status='error', error_msg=?, updated_at=? WHERE run_id=? AND url_hash=?`,
		msg, time.Now().UTC().Format(time.RFC3339), runID, urlHash)
	if err != nil {
		return fmt.Errorf("store: mark error: %w", err)
	}
	return nil
}

// CrawlStats returns pending/inflight/done/error counts for a run.
func (d *DB) CrawlStats(runID string) (pending, inflight, done, errors int, err error) {
	rows, err := d.db.Query(`SELECT status, COUNT(*) FROM crawl_state WHERE run_id=? GROUP BY status`, runID)
	if err != nil {
		return 0, 0, 0, 0, fmt.Errorf("store: crawl stats: %w", err)
	}
	defer func() { _ = rows.Close() }() //nolint:errcheck // drain-only close
	for rows.Next() {
		var status string
		var n int
		if err := rows.Scan(&status, &n); err != nil {
			return 0, 0, 0, 0, fmt.Errorf("store: crawl stats: %w", err)
		}
		switch status {
		case "pending":
			pending = n
		case "inflight":
			inflight = n
		case "done":
			done = n
		case "error":
			errors = n
		}
	}
	if err := rows.Err(); err != nil {
		return 0, 0, 0, 0, fmt.Errorf("store: crawl stats: %w", err)
	}
	return pending, inflight, done, errors, nil
}

// ResumeRun flips a finished/interrupted run back to running.
func (d *DB) ResumeRun(runID string) error {
	return d.execOne("resume run", fmt.Sprintf("unknown run_id %q", runID),
		`UPDATE run_history SET status='running', finished_at=NULL WHERE run_id=?`, runID)
}

// ResetInflight re-queues stranded inflight rows as pending.
func (d *DB) ResetInflight(runID string) (int64, error) {
	res, err := d.db.Exec(`UPDATE crawl_state SET status='pending' WHERE run_id=? AND status='inflight'`, runID)
	if err != nil {
		return 0, fmt.Errorf("store: reset inflight: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store: reset inflight: %w", err)
	}
	return n, nil
}

// Seen returns true if urlHash was already recorded for the run.
func (d *DB) Seen(runID, urlHash string) (bool, error) {
	res, err := d.db.Exec(`INSERT OR IGNORE INTO dedup(run_id, url_hash, first_seen) VALUES(?,?,?)`,
		runID, urlHash, time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		return false, fmt.Errorf("store: seen: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: seen: %w", err)
	}
	return n == 0, nil
}

// LoadHashes returns all dedup hashes for a run (bloom rebuild on resume).
func (d *DB) LoadHashes(runID string) ([]string, error) {
	rows, err := d.db.Query(`SELECT url_hash FROM dedup WHERE run_id=?`, runID)
	if err != nil {
		return nil, fmt.Errorf("store: load hashes: %w", err)
	}
	defer func() { _ = rows.Close() }() //nolint:errcheck // drain-only close
	var out []string
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			return nil, fmt.Errorf("store: load hashes: %w", err)
		}
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: load hashes: %w", err)
	}
	return out, nil
}

// ExecRaw runs one DDL/DML statement. Test and maintenance helper
// (the desktop's suite seeds rows through it); production code uses the
// typed methods below.
func (d *DB) ExecRaw(stmt string) error {
	if _, err := d.db.Exec(stmt); err != nil {
		return fmt.Errorf("store: exec: %w", err)
	}
	return nil
}

// SelectorEntry is one selector_cache row (inspect/export/import helper).
type SelectorEntry struct {
	Domain        string
	SchemaHash    string
	FieldsJSON    string
	SamplesUsed   int
	EngineVersion int
	SynthesizedAt string
}

// ListSelectors lists cached selector docs, optionally filtered by domain.
func (d *DB) ListSelectors(domain string) ([]SelectorEntry, error) {
	return d.ExportSelectors(domain, "")
}

// SelectorDomainRow aggregates one domain's selector_cache rows
// (cache-inspect helper).
type SelectorDomainRow struct {
	Domain          string
	Schemas         int    // distinct schema_hash count
	Selectors       int    // total selector keys across the domain's fields_json docs
	SamplesUsed     int    // max samples_used
	LastSynthesized string // max synthesized_at, RFC3339
}

// SelectorDomains reports one row per cached domain, ordered by domain.
// An empty cache returns a nil slice with a nil error.
func (d *DB) SelectorDomains() ([]SelectorDomainRow, error) {
	rows, err := d.db.Query(`
SELECT domain, COUNT(DISTINCT schema_hash), SUM(nkeys), MAX(samples_used), MAX(synthesized_at)
FROM (
  SELECT domain, schema_hash, samples_used, synthesized_at,
         (SELECT COUNT(*) FROM json_each(fields_json, '$.fields')) AS nkeys
  FROM selector_cache
)
GROUP BY domain ORDER BY domain`)
	if err != nil {
		return nil, fmt.Errorf("store: selector domains: %w", err)
	}
	defer func() { _ = rows.Close() }() //nolint:errcheck // drain-only close
	var out []SelectorDomainRow
	for rows.Next() {
		var r SelectorDomainRow
		if err := rows.Scan(&r.Domain, &r.Schemas, &r.Selectors, &r.SamplesUsed, &r.LastSynthesized); err != nil {
			return nil, fmt.Errorf("store: selector domains: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: selector domains: %w", err)
	}
	return out, nil
}

// allowlisted tables for the TableCount test helper.
var tables = map[string]bool{
	"selector_cache":     true,
	"crawl_state":        true,
	"dedup":              true,
	"run_history":        true,
	"llm_calls":          true,
	"snapshots":          true,
	"research_runs":      true,
	"facts":              true,
	"run_snapshots":      true,
	"jobs":               true, // async Job Registry (serve --api)
	"records":            true, // crawl records behind GET /runs/{id}/records
	"archive_docs":       true, // F-42a full-text archive index
	"archive_embeddings": true, // F-53 dense archive embeddings
	"dataset_deltas":     true, // F-51 dataset diffing & delta persistence
	"webhook_deliveries": true, // durable webhook queue (F-21)
}

// TableCount counts rows in a table (test helper).
func (d *DB) TableCount(table string) (int, error) {
	if !tables[table] {
		return 0, fmt.Errorf("store: unknown table %q", table)
	}
	var n int
	if err := d.db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

// Pragma reads an integer PRAGMA (test helper).
func (d *DB) Pragma(name string) (int, error) {
	switch name {
	case "foreign_keys":
	default:
		return 0, fmt.Errorf("store: unknown pragma %q", name)
	}
	var v int
	if err := d.db.QueryRow(`PRAGMA ` + name).Scan(&v); err != nil {
		return 0, err
	}
	return v, nil
}

// QuickCheck runs SQLite's PRAGMA quick_check and returns nil only when
// SQLite reports "ok".
func (d *DB) QuickCheck() error {
	rows, err := d.db.Query(`PRAGMA quick_check`)
	if err != nil {
		return fmt.Errorf("store: quick_check: %w", err)
	}
	defer func() { _ = rows.Close() }() //nolint:errcheck // read-only; close error unactionable
	var problems []string
	seen := 0
	for rows.Next() {
		seen++
		var s string
		if err := rows.Scan(&s); err != nil {
			return fmt.Errorf("store: quick_check: %w", err)
		}
		if s != "ok" {
			problems = append(problems, s)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("store: quick_check: %w", err)
	}
	if seen == 0 {
		return fmt.Errorf("store: quick_check: empty result")
	}
	if len(problems) > 0 {
		return fmt.Errorf("store: quick_check: %s", strings.Join(problems, "; "))
	}
	return nil
}
