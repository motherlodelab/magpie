package store

import "fmt"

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

type colDef struct{ name, def string }

// Additive columns added to pre-existing tables on Open via PRAGMA table_info + ADD COLUMN.
var (
	runHistoryColumns = []colDef{
		// Phase D telemetry + Phase G proxy record.
		{"fetch_pages", "INTEGER NOT NULL DEFAULT 0"},
		{"fetch_bytes", "INTEGER NOT NULL DEFAULT 0"},
		{"fetch_ms", "INTEGER NOT NULL DEFAULT 0"},
		{"proxy", "TEXT NOT NULL DEFAULT ''"},
		// Desktop D8 Failures panel error metadata.
		{"error_kind", "TEXT NOT NULL DEFAULT ''"},
		{"error_msg", "TEXT NOT NULL DEFAULT ''"},
		// Workspace/project ID (F-45).
		{"project_id", "TEXT NOT NULL DEFAULT ''"},
		// Per-run observability counters (F-32).
		{"cache_hits", "INTEGER NOT NULL DEFAULT 0"},
		{"cache_misses", "INTEGER NOT NULL DEFAULT 0"},
		{"cache_heals", "INTEGER NOT NULL DEFAULT 0"},
		{"challenges", "INTEGER NOT NULL DEFAULT 0"},
		// Invocation source attribution (F-65): "" | "app" | "cli" | "mcp" | "job".
		{"source", "TEXT NOT NULL DEFAULT ''"},
		// Primary target domain for per-domain health telemetry (F-82).
		{"domain", "TEXT NOT NULL DEFAULT ''"},
	}
	matrixColumn = []colDef{{"matrix", "TEXT NOT NULL DEFAULT ''"}}
	sourceColumn = []colDef{{"source", "TEXT NOT NULL DEFAULT ''"}}
)

func (d *DB) migrateRunHistory() error {
	if err := d.addMissingColumns("run_history", runHistoryColumns); err != nil {
		return err
	}
	if _, err := d.db.Exec(`CREATE INDEX IF NOT EXISTS idx_run_history_project ON run_history(project_id, started_at DESC)`); err != nil {
		return fmt.Errorf("store: migrate run_history: index project_id: %w", err)
	}
	if _, err := d.db.Exec(`CREATE INDEX IF NOT EXISTS idx_run_history_domain ON run_history(domain, started_at DESC)`); err != nil {
		return fmt.Errorf("store: migrate run_history: index domain: %w", err)
	}
	return nil
}

// addMissingColumns brings an older file up to the DDL: each column the
// table lacks (PRAGMA table_info) is added with its definition. Additive
// only — the one migration pattern this store uses.
func (d *DB) addMissingColumns(table string, cols []colDef) error {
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
