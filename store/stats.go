package store

import (
	"fmt"
	"time"
)

// StatsSummary aggregates run_history and llm_calls over a lookback window
// for `magpie stats` and Prometheus metrics snapshots (F-32).
type StatsSummary struct {
	Since         string          `json:"since,omitempty"`
	Runs          int             `json:"runs"`
	PagesOK       int             `json:"pages_ok"`
	PagesErr      int             `json:"pages_err"`
	CacheHits     int             `json:"cache_hits"`
	CacheMisses   int             `json:"cache_misses"`
	CacheHeals    int             `json:"cache_heals"`
	Challenges    int             `json:"challenges"`
	CacheHitRatio float64         `json:"cache_hit_ratio"`
	USDTotal      float64         `json:"usd_total"`
	ByProvider    []ProviderSpend `json:"by_provider"`
}

// IncrementRunCounters atomically adds non-negative cache hit, selector
// heal, and challenge counts onto a run_history row.
func (d *DB) IncrementRunCounters(runID string, hits, heals, challenges int) error {
	if hits < 0 || heals < 0 || challenges < 0 {
		return fmt.Errorf("store: increment run counters: negative delta (%d, %d, %d)", hits, heals, challenges)
	}
	if runID == "" || (hits == 0 && heals == 0 && challenges == 0) {
		return nil
	}
	_, err := d.db.Exec(
		`UPDATE run_history SET cache_hits=cache_hits+?, cache_heals=cache_heals+?, challenges=challenges+? WHERE run_id=?`,
		hits, heals, challenges, runID,
	)
	if err != nil {
		return fmt.Errorf("store: increment run counters: %w", err)
	}
	return nil
}

// IncrementCacheMisses atomically adds a non-negative selector cache miss
// count onto a run_history row.
func (d *DB) IncrementCacheMisses(runID string, misses int) error {
	if misses < 0 {
		return fmt.Errorf("store: increment cache misses: negative delta (%d)", misses)
	}
	if runID == "" || misses == 0 {
		return nil
	}
	_, err := d.db.Exec(
		`UPDATE run_history SET cache_misses=cache_misses+? WHERE run_id=?`,
		misses, runID,
	)
	if err != nil {
		return fmt.Errorf("store: increment cache misses: %w", err)
	}
	return nil
}

// StatsSummary sums runs and LLM spend at or after since (zero = all time).
// Watch checks are excluded (QA ST8), matching Activity and ListRuns.
func (d *DB) StatsSummary(since time.Time) (StatsSummary, error) {
	return d.StatsSummaryByProject(since, "")
}

// StatsSummaryByProject sums runs and LLM spend at or after since scoped by
// projectID (empty = all projects, UnassignedProjectID = project_id == ”).
func (d *DB) StatsSummaryByProject(since time.Time, projectID string) (StatsSummary, error) {
	var out StatsSummary
	if !since.IsZero() {
		out.Since = since.UTC().Format(time.RFC3339)
	}
	sinceFilter := since.UTC().Format(time.RFC3339)
	clause, extra := projectFilter("project_id", projectID)
	args := append([]any{sinceFilter}, extra...)
	err := d.db.QueryRow(`SELECT
		COUNT(*),
		COALESCE(SUM(pages_ok), 0),
		COALESCE(SUM(pages_err), 0),
		COALESCE(SUM(cache_hits), 0),
		COALESCE(SUM(cache_misses), 0),
		COALESCE(SUM(cache_heals), 0),
		COALESCE(SUM(challenges), 0),
		COALESCE(SUM(usd_estimate), 0)
		FROM run_history
		WHERE command != 'watch' AND status != 'forgotten' AND started_at >= ?`+clause, args...).Scan(
		&out.Runs,
		&out.PagesOK,
		&out.PagesErr,
		&out.CacheHits,
		&out.CacheMisses,
		&out.CacheHeals,
		&out.Challenges,
		&out.USDTotal,
	)
	if err != nil {
		return StatsSummary{}, fmt.Errorf("store: stats summary: %w", err)
	}
	if out.PagesOK > 0 {
		out.CacheHitRatio = float64(out.CacheHits) / float64(out.PagesOK)
		if out.CacheHitRatio > 1 {
			out.CacheHitRatio = 1
		}
	}
	providers, err := d.SpendByProviderByProject(since, projectID)
	if err != nil {
		return StatsSummary{}, err
	}
	if providers == nil {
		providers = []ProviderSpend{}
	}
	out.ByProvider = providers
	return out, nil
}
