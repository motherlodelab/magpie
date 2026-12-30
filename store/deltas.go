package store

import (
	"database/sql"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/motherlodelab/magpie/recdiff"
)

const (
	defaultDeltaLimit        = 500
	maxDeltaLimit            = 5000
	defaultDeltaSummaryLimit = 50
	maxDeltaSummaryLimit     = 500
)

// DatasetDelta is one persisted row- or field-level change from a dataset diff.
type DatasetDelta struct {
	ID         int64    `json:"id"`
	SeriesKey  string   `json:"series_key"`
	RunID      string   `json:"run_id"`
	PrevRunID  string   `json:"prev_run_id"`
	RowKey     string   `json:"row_key"`
	ChangeType string   `json:"change_type"`
	Field      string   `json:"field"`
	OldVal     string   `json:"old_val"`
	NewVal     string   `json:"new_val"`
	DeltaNum   *float64 `json:"delta_num,omitempty"`
	DeltaPct   *float64 `json:"delta_pct,omitempty"`
	TS         string   `json:"ts"`
}

// DeltaQuery filters ListDatasetDeltas results.
type DeltaQuery struct {
	SeriesKey  string `json:"series_key,omitempty"`
	RunID      string `json:"run_id,omitempty"`
	ChangeType string `json:"change_type,omitempty"`
	Field      string `json:"field,omitempty"`
	Limit      int    `json:"limit,omitempty"`
	Offset     int    `json:"offset,omitempty"`
}

// DeltaRunSummary aggregates distinct added, changed, and gone row counts for
// one run within a dataset series timeline.
type DeltaRunSummary struct {
	SeriesKey string `json:"series_key"`
	RunID     string `json:"run_id"`
	PrevRunID string `json:"prev_run_id"`
	TS        string `json:"ts"`
	Added     int    `json:"added"`
	Changed   int    `json:"changed"`
	Gone      int    `json:"gone"`
}

// InsertDatasetDeltas persists res.Rows into dataset_deltas atomically in a
// single transaction. For changed rows with field diffs, one row is written per
// FieldChange with numeric delta_num/delta_pct populated when both Old and New
// parse via recdiff.ParseNumeric (delta_pct stays NULL when old == 0 or non-finite).
// For added/gone rows (or changed rows without Fields), one row-level entry is
// written with field="".
func (d *DB) InsertDatasetDeltas(seriesKey, runID, prevRunID string, res recdiff.Result, ts time.Time) (int, error) {
	if strings.TrimSpace(seriesKey) == "" {
		return 0, fmt.Errorf("store: insert dataset deltas: empty series_key")
	}
	if strings.TrimSpace(runID) == "" {
		return 0, fmt.Errorf("store: insert dataset deltas: empty run_id")
	}
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	tsStr := ts.UTC().Format(time.RFC3339)

	tx, err := d.db.Begin()
	if err != nil {
		return 0, fmt.Errorf("store: insert dataset deltas: %w", err)
	}
	defer func() { _ = tx.Rollback() }() //nolint:errcheck // Rollback after Commit is a no-op

	stmt, err := tx.Prepare(`INSERT INTO dataset_deltas
		(series_key, run_id, prev_run_id, row_key, change_type, field, old_val, new_val, delta_num, delta_pct, ts)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return 0, fmt.Errorf("store: insert dataset deltas: prepare: %w", err)
	}
	defer func() { _ = stmt.Close() }() //nolint:errcheck // close after tx end

	inserted := 0
	for _, row := range res.Rows {
		if row.Change == "changed" && len(row.Fields) > 0 {
			for _, fc := range row.Fields {
				dNum, dPct := computeNumericDelta(fc)
				if _, err := stmt.Exec(
					seriesKey, runID, prevRunID, row.Key, row.Change,
					fc.Path, fc.Old, fc.New, dNum, dPct, tsStr,
				); err != nil {
					return 0, fmt.Errorf("store: insert dataset deltas: %w", err)
				}
				inserted++
			}
			continue
		}
		if _, err := stmt.Exec(
			seriesKey, runID, prevRunID, row.Key, row.Change,
			"", "", "", sql.NullFloat64{}, sql.NullFloat64{}, tsStr,
		); err != nil {
			return 0, fmt.Errorf("store: insert dataset deltas: %w", err)
		}
		inserted++
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("store: insert dataset deltas: commit: %w", err)
	}
	return inserted, nil
}

func computeNumericDelta(fc recdiff.FieldChange) (deltaNum, deltaPct sql.NullFloat64) {
	if fc.Long {
		return sql.NullFloat64{}, sql.NullFloat64{}
	}
	oldNum, okOld := recdiff.ParseNumeric(fc.Old)
	newNum, okNew := recdiff.ParseNumeric(fc.New)
	if !okOld || !okNew {
		return sql.NullFloat64{}, sql.NullFloat64{}
	}
	dn := newNum - oldNum
	if math.IsNaN(dn) || math.IsInf(dn, 0) {
		return sql.NullFloat64{}, sql.NullFloat64{}
	}
	deltaNum = sql.NullFloat64{Float64: dn, Valid: true}
	if oldNum != 0 {
		dp := (dn / math.Abs(oldNum)) * 100
		if !math.IsNaN(dp) && !math.IsInf(dp, 0) {
			deltaPct = sql.NullFloat64{Float64: dp, Valid: true}
		}
	}
	return deltaNum, deltaPct
}

// ListDatasetDeltas returns matching dataset_deltas ordered by id ASC.
// An empty result is always a non-nil empty slice.
func (d *DB) ListDatasetDeltas(q DeltaQuery) ([]DatasetDelta, error) {
	var conds []string
	var args []any
	if q.SeriesKey != "" {
		conds = append(conds, "series_key = ?")
		args = append(args, q.SeriesKey)
	}
	if q.RunID != "" {
		conds = append(conds, "run_id = ?")
		args = append(args, q.RunID)
	}
	if q.ChangeType != "" {
		conds = append(conds, "change_type = ?")
		args = append(args, q.ChangeType)
	}
	if q.Field != "" {
		conds = append(conds, "field = ?")
		args = append(args, q.Field)
	}

	limit := q.Limit
	if limit <= 0 {
		limit = defaultDeltaLimit
	}
	if limit > maxDeltaLimit {
		limit = maxDeltaLimit
	}
	offset := q.Offset
	if offset < 0 {
		offset = 0
	}

	query := `SELECT id, series_key, run_id, prev_run_id, row_key, change_type, field, old_val, new_val, delta_num, delta_pct, ts
		FROM dataset_deltas`
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}
	query += " ORDER BY id ASC LIMIT ? OFFSET ?"
	args = append(args, limit, offset)

	rows, err := d.db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list dataset deltas: %w", err)
	}
	defer func() { _ = rows.Close() }() //nolint:errcheck // read-only; close error unactionable

	out := []DatasetDelta{}
	for rows.Next() {
		var item DatasetDelta
		var dNum, dPct sql.NullFloat64
		if err := rows.Scan(
			&item.ID, &item.SeriesKey, &item.RunID, &item.PrevRunID,
			&item.RowKey, &item.ChangeType, &item.Field, &item.OldVal, &item.NewVal,
			&dNum, &dPct, &item.TS,
		); err != nil {
			return nil, fmt.Errorf("store: list dataset deltas: %w", err)
		}
		if dNum.Valid {
			v := dNum.Float64
			item.DeltaNum = &v
		}
		if dPct.Valid {
			v := dPct.Float64
			item.DeltaPct = &v
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list dataset deltas: %w", err)
	}
	return out, nil
}

// DatasetDeltaSeriesSummary returns per-run added/changed/gone row counts for a
// dataset series, ordered newest run first.
func (d *DB) DatasetDeltaSeriesSummary(seriesKey string, limit int) ([]DeltaRunSummary, error) {
	if strings.TrimSpace(seriesKey) == "" {
		return nil, fmt.Errorf("store: dataset delta summary: empty series_key")
	}
	if limit <= 0 {
		limit = defaultDeltaSummaryLimit
	}
	if limit > maxDeltaSummaryLimit {
		limit = maxDeltaSummaryLimit
	}

	rows, err := d.db.Query(`
		SELECT series_key, run_id, prev_run_id, MAX(ts) AS ts,
		       COUNT(DISTINCT CASE WHEN change_type = 'added' THEN row_key END) AS added,
		       COUNT(DISTINCT CASE WHEN change_type = 'changed' THEN row_key END) AS changed,
		       COUNT(DISTINCT CASE WHEN change_type = 'gone' THEN row_key END) AS gone
		FROM dataset_deltas
		WHERE series_key = ?
		GROUP BY series_key, run_id, prev_run_id
		ORDER BY ts DESC, MAX(id) DESC
		LIMIT ?`, seriesKey, limit)
	if err != nil {
		return nil, fmt.Errorf("store: dataset delta summary: %w", err)
	}
	defer func() { _ = rows.Close() }() //nolint:errcheck // read-only; close error unactionable

	out := []DeltaRunSummary{}
	for rows.Next() {
		var s DeltaRunSummary
		if err := rows.Scan(&s.SeriesKey, &s.RunID, &s.PrevRunID, &s.TS, &s.Added, &s.Changed, &s.Gone); err != nil {
			return nil, fmt.Errorf("store: dataset delta summary: %w", err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: dataset delta summary: %w", err)
	}
	return out, nil
}

// DeleteDatasetDeltasByRun removes all dataset_deltas rows belonging to runID.
func (d *DB) DeleteDatasetDeltasByRun(runID string) (int64, error) {
	if strings.TrimSpace(runID) == "" {
		return 0, nil
	}
	res, err := d.db.Exec(`DELETE FROM dataset_deltas WHERE run_id = ?`, runID)
	if err != nil {
		return 0, fmt.Errorf("store: delete dataset deltas by run: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store: delete dataset deltas by run: %w", err)
	}
	return n, nil
}
