// The records table: every item an async crawl extracted, read back
// through GET /runs/{id}/records. Written by crawl's sqlite-format writer
// (InsertRecord) and by the registry's corpus path; read only through
// ListRecords/CountRecords — the one paging contract.
package store

import "fmt"

// Page bounds for ListRecords, enforced in the store (the trust boundary
// for library callers; the API applies the same defaults before calling
// so it can echo the effective page).
const (
	MaxRecordPage     = 1000 // the cap
	DefaultRecordPage = 100  // limit <= 0
)

// Record is one stored item: the frontier URL, the record JSON verbatim,
// and the write timestamp (RFC3339 UTC).
type Record struct {
	URL        string
	RecordJSON string
	TS         string
}

// InsertRecord appends one crawl record and indexes it in archive_docs in the
// same transaction.
func (d *DB) InsertRecord(runID, url, recordJSON string) error {
	ts := nowUTC()
	tx, err := d.db.Begin()
	if err != nil {
		return fmt.Errorf("store: insert record: %w", err)
	}
	defer func() { _ = tx.Rollback() }() //nolint:errcheck // Rollback after Commit is a no-op
	res, err := tx.Exec(`INSERT INTO records(run_id, url, record_json, ts) VALUES(?,?,?,?)`,
		runID, url, recordJSON, ts)
	if err != nil {
		return fmt.Errorf("store: insert record: %w", err)
	}
	rowid, err := res.LastInsertId()
	if err != nil {
		return fmt.Errorf("store: insert record: %w", err)
	}
	if err := indexArchiveDocTx(tx, "record", recordSourceKey(runID, rowid), url, runID, ts, urlHost(url), formatRecordBody(recordJSON)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: insert record: %w", err)
	}
	return nil
}

// ListRecords pages one run's records, ordered ts, url, rowid — the
// rowid is the final tie-break so a list schema's N records per page
// (same url, same second) still page as a stable partition. offset < 0
// reads as 0; limit is clamped to [1, MaxRecordPage] (<= 0 → the
// default). An empty run is an empty slice, never nil.
func (d *DB) ListRecords(runID string, offset, limit int) ([]Record, error) {
	if offset < 0 {
		offset = 0
	}
	if limit <= 0 {
		limit = DefaultRecordPage
	}
	if limit > MaxRecordPage {
		limit = MaxRecordPage
	}
	rows, err := d.db.Query(`SELECT url, record_json, ts FROM records WHERE run_id=? ORDER BY ts, url, rowid LIMIT ? OFFSET ?`,
		runID, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("store: list records: %w", err)
	}
	defer func() { _ = rows.Close() }() //nolint:errcheck // read-only; close error unactionable
	out := []Record{}
	for rows.Next() {
		var r Record
		if err := rows.Scan(&r.URL, &r.RecordJSON, &r.TS); err != nil {
			return nil, fmt.Errorf("store: list records: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list records: %w", err)
	}
	return out, nil
}

// CountRecords is the run's item count (the `total` of a records page).
func (d *DB) CountRecords(runID string) (int, error) {
	var n int
	if err := d.db.QueryRow(`SELECT COUNT(*) FROM records WHERE run_id=?`, runID).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count records: %w", err)
	}
	return n, nil
}
