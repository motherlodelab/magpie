package store

import (
	"database/sql"
	"fmt"
)

// UnassignedProjectID is the query sentinel meaning "only runs with an
// empty project_id" (distinct from "" which means All Projects).
const UnassignedProjectID = "__unassigned__"

// SetRunProject tags an existing run_history row with a project ID (empty
// clears it back to unassigned). Unknown run IDs fail loudly.
func (d *DB) SetRunProject(runID, projectID string) error {
	return d.execOne("set run project", fmt.Sprintf("unknown run_id %q", runID),
		`UPDATE run_history SET project_id=? WHERE run_id=?`, projectID, runID)
}

// projectFilter returns an optional SQL AND predicate and bind args for a
// project_id column. Empty projectID = no filter (All Projects);
// UnassignedProjectID = empty project_id rows only; anything else matches
// exact project_id.
func projectFilter(col, projectID string) (string, []any) {
	switch projectID {
	case "":
		return "", nil
	case UnassignedProjectID:
		return " AND " + col + " = ''", nil
	default:
		return " AND " + col + " = ?", []any{projectID}
	}
}

// ListRunsByProject returns up to limit recent runs scoped by projectID,
// newest first. Empty projectID returns all runs; UnassignedProjectID
// returns runs with project_id = ”; any other value filters project_id = ?.
// Watch checks and forgotten research tombstones are excluded as in ListRuns.
func (d *DB) ListRunsByProject(limit int, projectID string) ([]RunInfo, error) {
	clause, args := projectFilter("project_id", projectID)
	q := `SELECT ` + runCols + ` FROM run_history WHERE command != 'watch' AND status != 'forgotten'` + clause + ` ORDER BY started_at DESC, rowid DESC`
	if limit > 0 {
		q += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := d.db.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list runs: %w", err)
	}
	defer func() { _ = rows.Close() }() //nolint:errcheck // read-only; close error unactionable
	var out []RunInfo
	for rows.Next() {
		var r RunInfo
		var finished sql.NullString
		if err := rows.Scan(&r.RunID, &r.Command, &r.StartedAt, &finished, &r.Status, &r.PagesOK, &r.PagesErr, &r.PromptTokens, &r.CompletionTokens, &r.USDEstimate,
			&r.FetchPages, &r.FetchBytes, &r.FetchMs, &r.Proxy, &r.ErrorKind, &r.ErrorMsg, &r.ProjectID, &r.CacheHits, &r.CacheMisses, &r.CacheHeals, &r.Challenges, &r.Source, &r.Domain); err != nil {
			return nil, fmt.Errorf("store: list runs: %w", err)
		}
		r.FinishedAt = finished.String
		out = append(out, r)
	}
	return out, rows.Err()
}
