package store

import (
	"fmt"
	"time"
)

// DomainRunHealth aggregates per-domain run_history metrics over a current
// window [now-window, now] alongside prior-window challenges [now-2*window, now-window).
type DomainRunHealth struct {
	Domain          string
	Runs            int
	RunsOK          int
	RunsErr         int
	PagesOK         int
	PagesErr        int
	CacheHits       int
	CacheMisses     int
	CacheHeals      int
	Challenges      int
	PriorChallenges int
	LastRunAt       string
}

// DomainRunHealth summarizes run_history by domain for the current window
// [now-window, now] and compares bot challenges against the immediately
// preceding window [now-2*window, now-window). Watch checks, forgotten
// research tombstones, and synthetic/empty domains (”, 'file', 'invalid')
// are excluded. projectID follows projectFilter semantics ("" = all,
// UnassignedProjectID = empty project_id, otherwise exact match).
func (d *DB) DomainRunHealth(now time.Time, window time.Duration, projectID string) ([]DomainRunHealth, error) {
	if window <= 0 {
		window = 7 * 24 * time.Hour
	}
	nowUTC := now.UTC()
	curStart := nowUTC.Add(-window).Format(time.RFC3339)
	priorStart := nowUTC.Add(-2 * window).Format(time.RFC3339)
	nowStr := nowUTC.Format(time.RFC3339)

	clause, pArgs := projectFilter("project_id", projectID)
	args := []any{
		curStart, nowStr, // runs
		curStart, nowStr, // runs_ok
		curStart, nowStr, // runs_err
		curStart, nowStr, // pages_ok
		curStart, nowStr, // pages_err
		curStart, nowStr, // cache_hits
		curStart, nowStr, // cache_misses
		curStart, nowStr, // cache_heals
		curStart, nowStr, // challenges
		priorStart, curStart, // prior_challenges
		curStart, nowStr, // last_run_at
		priorStart, nowStr, // WHERE started_at bounds
	}
	args = append(args, pArgs...)

	q := `SELECT
		domain,
		SUM(CASE WHEN started_at >= ? AND started_at <= ? THEN 1 ELSE 0 END) AS runs,
		SUM(CASE WHEN started_at >= ? AND started_at <= ? AND status = 'finished' AND pages_err = 0 THEN 1 ELSE 0 END) AS runs_ok,
		SUM(CASE WHEN started_at >= ? AND started_at <= ? AND (status = 'error' OR pages_err > 0) THEN 1 ELSE 0 END) AS runs_err,
		SUM(CASE WHEN started_at >= ? AND started_at <= ? THEN pages_ok ELSE 0 END) AS pages_ok,
		SUM(CASE WHEN started_at >= ? AND started_at <= ? THEN pages_err ELSE 0 END) AS pages_err,
		SUM(CASE WHEN started_at >= ? AND started_at <= ? THEN cache_hits ELSE 0 END) AS cache_hits,
		SUM(CASE WHEN started_at >= ? AND started_at <= ? THEN cache_misses ELSE 0 END) AS cache_misses,
		SUM(CASE WHEN started_at >= ? AND started_at <= ? THEN cache_heals ELSE 0 END) AS cache_heals,
		SUM(CASE WHEN started_at >= ? AND started_at <= ? THEN challenges ELSE 0 END) AS challenges,
		SUM(CASE WHEN started_at >= ? AND started_at < ? THEN challenges ELSE 0 END) AS prior_challenges,
		MAX(CASE WHEN started_at >= ? AND started_at <= ? THEN started_at ELSE '' END) AS last_run_at
	FROM run_history
	WHERE command != 'watch'
		AND status != 'forgotten'
		AND domain NOT IN ('', 'file', 'invalid')
		AND started_at >= ?
		AND started_at <= ?` + clause + `
	GROUP BY domain
	HAVING runs > 0
	ORDER BY domain`

	rows, err := d.db.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("store: domain run health: %w", err)
	}
	defer func() { _ = rows.Close() }() //nolint:errcheck // read-only; close error unactionable

	var out []DomainRunHealth
	for rows.Next() {
		var r DomainRunHealth
		if err := rows.Scan(
			&r.Domain,
			&r.Runs,
			&r.RunsOK,
			&r.RunsErr,
			&r.PagesOK,
			&r.PagesErr,
			&r.CacheHits,
			&r.CacheMisses,
			&r.CacheHeals,
			&r.Challenges,
			&r.PriorChallenges,
			&r.LastRunAt,
		); err != nil {
			return nil, fmt.Errorf("store: domain run health: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
