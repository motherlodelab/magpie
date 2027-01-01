package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
)

// ErrEmptyArchiveQuery is returned when a search query contains no searchable
// tokens after sanitising.
var ErrEmptyArchiveQuery = errors.New("store: archive: empty query")

const (
	defaultBackfillLimit = 2000
	defaultArchiveLimit  = 25
	maxArchiveLimit      = 100
)

// ArchiveQuery filters and pages a SearchArchive query.
type ArchiveQuery struct {
	Kind      string // "", "snapshot", "record", "report"
	RunID     string // optional run_id scope (joins run_snapshots for snapshots)
	Limit     int    // default 25, cap 100
	Offset    int    // default 0
	MarkStart string // optional highlight start marker for snippet() (default "")
	MarkEnd   string // optional highlight end marker for snippet() (default "")
}

// ArchiveHit is one ranked full-text or hybrid match from the local archive index.
type ArchiveHit struct {
	AID        int64   `json:"aid,omitempty"`
	Kind       string  `json:"kind"`
	URL        string  `json:"url"`
	RunID      string  `json:"run_id"`
	CheckedAt  string  `json:"checked_at"`
	Title      string  `json:"title"`
	Snippet    string  `json:"snippet"`
	Rank       float64 `json:"rank"`
	Score      float64 `json:"score,omitempty"`
	Similarity float64 `json:"similarity,omitempty"`
}

// ArchiveStats summarizes the state of the FTS5 archive index.
type ArchiveStats struct {
	Indexed int   `json:"indexed"`
	Pending int   `json:"pending"`
	DBBytes int64 `json:"db_bytes"`
}

var validArchiveKinds = map[string]bool{
	"":         true,
	"snapshot": true,
	"record":   true,
	"report":   true,
}

func indexArchiveDocTx(tx *sql.Tx, kind, sourceKey, rawURL, runID, checkedAt, title, body string) error {
	_, err := tx.Exec(`INSERT INTO archive_docs(kind, source_key, url, run_id, checked_at, title, body, indexed_at)
		VALUES(?,?,?,?,?,?,?,?)
		ON CONFLICT(kind, source_key) DO UPDATE SET
			url=excluded.url,
			run_id=excluded.run_id,
			checked_at=excluded.checked_at,
			title=excluded.title,
			body=excluded.body,
			indexed_at=excluded.indexed_at`,
		kind, sourceKey, rawURL, runID, checkedAt, title, body, nowUTC())
	if err != nil {
		return fmt.Errorf("store: index archive %s: %w", kind, err)
	}
	return nil
}

func snapshotSourceKey(urlHash, checkedAt string) string {
	return urlHash + ":" + checkedAt
}

func recordSourceKey(runID string, rowid int64) string {
	return runID + ":" + strconv.FormatInt(rowid, 10)
}

func urlHost(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	if u.Host != "" {
		return u.Host
	}
	if u.Path != "" {
		return filepath.Base(u.Path)
	}
	return rawURL
}

// snapshotTitle extracts the first markdown H1 heading when present, else falls
// back to the URL's host.
func snapshotTitle(rawURL, markdown string) string {
	for _, line := range strings.Split(markdown, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "# ") {
			if h := strings.TrimSpace(strings.TrimPrefix(trimmed, "# ")); h != "" {
				return h
			}
		}
		break
	}
	return urlHost(rawURL)
}

// formatRecordBody pretty-prints a record's JSON with all object keys
// lower-cased for case-uniform archive search. Non-JSON input passes through.
func formatRecordBody(recordJSON string) string {
	var v any
	if err := json.Unmarshal([]byte(recordJSON), &v); err != nil {
		return recordJSON
	}
	lowered := lowercaseJSONKeys(v)
	b, err := json.MarshalIndent(lowered, "", "  ")
	if err != nil {
		return recordJSON
	}
	return string(b)
}

func lowercaseJSONKeys(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[strings.ToLower(k)] = lowercaseJSONKeys(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = lowercaseJSONKeys(val)
		}
		return out
	default:
		return v
	}
}

// sanitizeArchiveQuery converts free-text words into literal double-quoted
// FTS5 tokens joined by spaces (implicit AND), neutralizing FTS5 operators
// (AND, OR, NOT, NEAR, *, -, parentheses, quotes).
func sanitizeArchiveQuery(q string) (string, error) {
	fields := strings.Fields(q)
	tokens := make([]string, 0, len(fields))
	for _, f := range fields {
		cleaned := strings.ReplaceAll(f, `"`, "")
		if cleaned == "" || !hasSearchableRune(cleaned) {
			continue
		}
		tokens = append(tokens, `"`+cleaned+`"`)
	}
	if len(tokens) == 0 {
		return "", ErrEmptyArchiveQuery
	}
	return strings.Join(tokens, " "), nil
}

func hasSearchableRune(s string) bool {
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return true
		}
	}
	return false
}

// SearchArchive searches the FTS5 archive index across snapshots, records, and
// research reports, ordered by BM25 relevance.
func (d *DB) SearchArchive(q string, o ArchiveQuery) ([]ArchiveHit, error) {
	limit, offset := normalizeArchivePaging(o.Limit, o.Offset)
	return d.searchArchiveFTS(q, o, limit, offset)
}

func normalizeArchivePaging(limit, offset int) (int, int) {
	if limit <= 0 {
		limit = defaultArchiveLimit
	}
	if limit > maxArchiveLimit {
		limit = maxArchiveLimit
	}
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}

func (d *DB) searchArchiveFTS(q string, o ArchiveQuery, limit, offset int) ([]ArchiveHit, error) {
	if !validArchiveKinds[o.Kind] {
		return nil, fmt.Errorf("store: archive: invalid kind %q (want snapshot|record|report)", o.Kind)
	}
	ftsQuery, err := sanitizeArchiveQuery(q)
	if err != nil {
		return nil, err
	}

	var b strings.Builder
	b.WriteString(`SELECT d.aid, d.kind, d.url, d.run_id, d.checked_at, d.title,
		snippet(archive_fts, 1, ?, ?, '…', 12),
		archive_fts.rank
		FROM archive_fts
		JOIN archive_docs d ON d.aid = archive_fts.rowid
		WHERE archive_fts MATCH ?`)
	args := []any{o.MarkStart, o.MarkEnd, ftsQuery}

	if o.Kind != "" {
		b.WriteString(` AND d.kind = ?`)
		args = append(args, o.Kind)
	}
	if o.RunID != "" {
		b.WriteString(` AND (d.run_id = ? OR (d.kind = 'snapshot' AND EXISTS (
			SELECT 1 FROM run_snapshots rs
			WHERE rs.run_id = ? AND d.source_key = rs.url_hash || ':' || rs.checked_at
		)))`)
		args = append(args, o.RunID, o.RunID)
	}
	b.WriteString(` ORDER BY archive_fts.rank LIMIT ? OFFSET ?`)
	args = append(args, limit, offset)

	rows, err := d.db.Query(b.String(), args...)
	if err != nil {
		return nil, fmt.Errorf("store: archive search: %w", err)
	}
	defer func() { _ = rows.Close() }() //nolint:errcheck // read-only; close error unactionable

	hits := []ArchiveHit{}
	for rows.Next() {
		var h ArchiveHit
		if err := rows.Scan(&h.AID, &h.Kind, &h.URL, &h.RunID, &h.CheckedAt, &h.Title, &h.Snippet, &h.Rank); err != nil {
			return nil, fmt.Errorf("store: archive search: %w", err)
		}
		if h.Snippet == "" {
			h.Snippet = h.Title
		}
		hits = append(hits, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: archive search: %w", err)
	}
	return hits, nil
}

// BackfillArchive indexes up to limitPerKind unindexed documents from each
// source table (snapshots, records, research_runs) using an idempotent
// anti-join. Returns the total number of documents newly indexed.
func (d *DB) BackfillArchive(ctx context.Context, limitPerKind int) (int, error) {
	if limitPerKind <= 0 {
		limitPerKind = defaultBackfillLimit
	}
	total := 0
	for _, fn := range []func(context.Context, int) (int, error){
		d.backfillSnapshots,
		d.backfillRecords,
		d.backfillReports,
	} {
		if err := ctx.Err(); err != nil {
			return total, fmt.Errorf("store: backfill archive: %w", err)
		}
		n, err := fn(ctx, limitPerKind)
		if err != nil {
			return total, err
		}
		total += n
	}
	return total, nil
}

type archiveRow struct {
	kind      string
	sourceKey string
	url       string
	runID     string
	checkedAt string
	title     string
	body      string
}

func (d *DB) insertArchiveBatch(ctx context.Context, batch []archiveRow) (int, error) {
	if len(batch) == 0 {
		return 0, nil
	}
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("store: backfill archive: %w", err)
	}
	defer func() { _ = tx.Rollback() }() //nolint:errcheck // Rollback after Commit is a no-op
	stmt, err := tx.PrepareContext(ctx, `INSERT OR IGNORE INTO archive_docs(kind, source_key, url, run_id, checked_at, title, body, indexed_at) VALUES(?,?,?,?,?,?,?,?)`)
	if err != nil {
		return 0, fmt.Errorf("store: backfill archive: %w", err)
	}
	defer func() { _ = stmt.Close() }() //nolint:errcheck // statement cleanup
	indexedAt := nowUTC()
	inserted := 0
	for _, row := range batch {
		res, err := stmt.ExecContext(ctx, row.kind, row.sourceKey, row.url, row.runID, row.checkedAt, row.title, row.body, indexedAt)
		if err != nil {
			return inserted, fmt.Errorf("store: backfill archive %s: %w", row.kind, err)
		}
		if n, rerr := res.RowsAffected(); rerr == nil && n > 0 {
			inserted++
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("store: backfill archive: %w", err)
	}
	return inserted, nil
}

func (d *DB) backfillSnapshots(ctx context.Context, limit int) (int, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT s.url_hash, s.url, s.markdown, s.checked_at
		FROM snapshots s
		WHERE NOT EXISTS (
			SELECT 1 FROM archive_docs a
			WHERE a.kind = 'snapshot' AND a.source_key = s.url_hash || ':' || s.checked_at
		)
		LIMIT ?`, limit)
	if err != nil {
		return 0, fmt.Errorf("store: backfill snapshots: %w", err)
	}
	var batch []archiveRow
	for rows.Next() {
		var urlHash, rawURL, md, checkedAt string
		if err := rows.Scan(&urlHash, &rawURL, &md, &checkedAt); err != nil {
			_ = rows.Close() //nolint:errcheck // read-only; close error unactionable
			return 0, fmt.Errorf("store: backfill snapshots: %w", err)
		}
		batch = append(batch, archiveRow{
			kind:      "snapshot",
			sourceKey: snapshotSourceKey(urlHash, checkedAt),
			url:       rawURL,
			checkedAt: checkedAt,
			title:     snapshotTitle(rawURL, md),
			body:      md,
		})
	}
	rerr := rows.Err()
	_ = rows.Close() //nolint:errcheck // must close before tx on single-conn DB
	if rerr != nil {
		return 0, fmt.Errorf("store: backfill snapshots: %w", rerr)
	}
	return d.insertArchiveBatch(ctx, batch)
}

func (d *DB) backfillRecords(ctx context.Context, limit int) (int, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT r.rowid, r.run_id, r.url, r.record_json, r.ts
		FROM records r
		WHERE NOT EXISTS (
			SELECT 1 FROM archive_docs a
			WHERE a.kind = 'record' AND a.source_key = r.run_id || ':' || r.rowid
		)
		LIMIT ?`, limit)
	if err != nil {
		return 0, fmt.Errorf("store: backfill records: %w", err)
	}
	var batch []archiveRow
	for rows.Next() {
		var rowid int64
		var runID, rawURL, recJSON, ts string
		if err := rows.Scan(&rowid, &runID, &rawURL, &recJSON, &ts); err != nil {
			_ = rows.Close() //nolint:errcheck // read-only; close error unactionable
			return 0, fmt.Errorf("store: backfill records: %w", err)
		}
		batch = append(batch, archiveRow{
			kind:      "record",
			sourceKey: recordSourceKey(runID, rowid),
			url:       rawURL,
			runID:     runID,
			checkedAt: ts,
			title:     urlHost(rawURL),
			body:      formatRecordBody(recJSON),
		})
	}
	rerr := rows.Err()
	_ = rows.Close() //nolint:errcheck // must close before tx on single-conn DB
	if rerr != nil {
		return 0, fmt.Errorf("store: backfill records: %w", rerr)
	}
	return d.insertArchiveBatch(ctx, batch)
}

func (d *DB) backfillReports(ctx context.Context, limit int) (int, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT rr.run_id, rr.question, rr.report, COALESCE(rr.finished_at, rr.started_at)
		FROM research_runs rr
		WHERE rr.status = 'done' AND rr.report IS NOT NULL AND rr.report != ''
		AND NOT EXISTS (
			SELECT 1 FROM archive_docs a
			WHERE a.kind = 'report' AND a.source_key = rr.run_id
		)
		LIMIT ?`, limit)
	if err != nil {
		return 0, fmt.Errorf("store: backfill reports: %w", err)
	}
	var batch []archiveRow
	for rows.Next() {
		var runID, question, report, finishedAt string
		if err := rows.Scan(&runID, &question, &report, &finishedAt); err != nil {
			_ = rows.Close() //nolint:errcheck // read-only; close error unactionable
			return 0, fmt.Errorf("store: backfill reports: %w", err)
		}
		batch = append(batch, archiveRow{
			kind:      "report",
			sourceKey: runID,
			runID:     runID,
			checkedAt: finishedAt,
			title:     question,
			body:      report,
		})
	}
	rerr := rows.Err()
	_ = rows.Close() //nolint:errcheck // must close before tx on single-conn DB
	if rerr != nil {
		return 0, fmt.Errorf("store: backfill reports: %w", rerr)
	}
	return d.insertArchiveBatch(ctx, batch)
}

// ResetArchive clears archive_docs, archive_embeddings, and the external-content
// FTS index via triggers so a subsequent BackfillArchive loop rebuilds every
// document from scratch (`magpie archive reindex --full`).
func (d *DB) ResetArchive() error {
	tx, err := d.db.Begin()
	if err != nil {
		return fmt.Errorf("store: reset archive: %w", err)
	}
	defer func() { _ = tx.Rollback() }() //nolint:errcheck // Rollback after Commit is a no-op
	if _, err := tx.Exec(`DELETE FROM archive_embeddings`); err != nil {
		return fmt.Errorf("store: reset archive: %w", err)
	}
	if _, err := tx.Exec(`DELETE FROM archive_docs`); err != nil {
		return fmt.Errorf("store: reset archive: %w", err)
	}
	if _, err := tx.Exec(`INSERT INTO archive_fts(archive_fts) VALUES('rebuild')`); err != nil {
		return fmt.Errorf("store: reset archive: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: reset archive: %w", err)
	}
	return nil
}

// DeleteArchiveByURL removes archive_docs and corresponding archive_embeddings
// rows matching (kind, url) — used by snapshot/watch forget and retention paths
// so deletions never touch FTS rowids or leave orphaned vectors.
func (d *DB) DeleteArchiveByURL(kind, rawURL string) (int64, error) {
	if kind == "" || !validArchiveKinds[kind] {
		return 0, fmt.Errorf("store: delete archive by url: invalid kind %q", kind)
	}
	tx, err := d.db.Begin()
	if err != nil {
		return 0, fmt.Errorf("store: delete archive by url: %w", err)
	}
	defer func() { _ = tx.Rollback() }() //nolint:errcheck // Rollback after Commit is a no-op
	if _, err := tx.Exec(`DELETE FROM archive_embeddings WHERE aid IN (SELECT aid FROM archive_docs WHERE kind=? AND url=?)`, kind, rawURL); err != nil {
		return 0, fmt.Errorf("store: delete archive by url: %w", err)
	}
	res, err := tx.Exec(`DELETE FROM archive_docs WHERE kind=? AND url=?`, kind, rawURL)
	if err != nil {
		return 0, fmt.Errorf("store: delete archive by url: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store: delete archive by url: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("store: delete archive by url: %w", err)
	}
	return n, nil
}

// DeleteArchiveByRun removes all archive_docs and corresponding
// archive_embeddings rows scoped to runID.
func (d *DB) DeleteArchiveByRun(runID string) (int64, error) {
	tx, err := d.db.Begin()
	if err != nil {
		return 0, fmt.Errorf("store: delete archive by run: %w", err)
	}
	defer func() { _ = tx.Rollback() }() //nolint:errcheck // Rollback after Commit is a no-op
	if _, err := tx.Exec(`DELETE FROM archive_embeddings WHERE aid IN (SELECT aid FROM archive_docs WHERE run_id=?)`, runID); err != nil {
		return 0, fmt.Errorf("store: delete archive by run: %w", err)
	}
	res, err := tx.Exec(`DELETE FROM archive_docs WHERE run_id=?`, runID)
	if err != nil {
		return 0, fmt.Errorf("store: delete archive by run: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store: delete archive by run: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("store: delete archive by run: %w", err)
	}
	return n, nil
}

// ArchiveStats reports indexed count, pending count across all three source
// tables, and database size on disk in bytes.
func (d *DB) ArchiveStats() (ArchiveStats, error) {
	var st ArchiveStats
	if err := d.db.QueryRow(`SELECT COUNT(*) FROM archive_docs`).Scan(&st.Indexed); err != nil {
		return ArchiveStats{}, fmt.Errorf("store: archive stats: %w", err)
	}
	var pSnap, pRec, pRep int
	if err := d.db.QueryRow(`SELECT COUNT(*) FROM snapshots s
		WHERE NOT EXISTS (SELECT 1 FROM archive_docs a WHERE a.kind='snapshot' AND a.source_key = s.url_hash || ':' || s.checked_at)`).Scan(&pSnap); err != nil {
		return ArchiveStats{}, fmt.Errorf("store: archive stats: %w", err)
	}
	if err := d.db.QueryRow(`SELECT COUNT(*) FROM records r
		WHERE NOT EXISTS (SELECT 1 FROM archive_docs a WHERE a.kind='record' AND a.source_key = r.run_id || ':' || r.rowid)`).Scan(&pRec); err != nil {
		return ArchiveStats{}, fmt.Errorf("store: archive stats: %w", err)
	}
	if err := d.db.QueryRow(`SELECT COUNT(*) FROM research_runs rr
		WHERE rr.status='done' AND rr.report IS NOT NULL AND rr.report != ''
		AND NOT EXISTS (SELECT 1 FROM archive_docs a WHERE a.kind='report' AND a.source_key = rr.run_id)`).Scan(&pRep); err != nil {
		return ArchiveStats{}, fmt.Errorf("store: archive stats: %w", err)
	}
	st.Pending = pSnap + pRec + pRep
	st.DBBytes = d.dbFileBytes()
	return st, nil
}

// CacheDBWarnBytes is the cache.db (+ -wal) size threshold (256 MiB) above
// which doctor and Desktop Diagnostics warn and point to A28-T06 retention.
const CacheDBWarnBytes int64 = 256 << 20

// SizeBytes returns the combined on-disk byte size of the SQLite database
// file and its WAL sidecar (if present).
func (d *DB) SizeBytes() (int64, error) {
	if d == nil || d.path == "" {
		return 0, fmt.Errorf("store: size bytes: database path unavailable")
	}
	return d.dbFileBytes(), nil
}

func (d *DB) dbFileBytes() int64 {
	var total int64
	if fi, err := os.Stat(d.path); err == nil {
		total += fi.Size()
	}
	if fi, err := os.Stat(d.path + "-wal"); err == nil {
		total += fi.Size()
	}
	return total
}
