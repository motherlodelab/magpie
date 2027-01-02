package store

import (
	"context"
	"fmt"
	"time"
)

// PruneConfig controls safe snapshot retention pruning and database compaction.
// At least one of KeepSnapshots > 0, OlderThan > 0, or Vacuum must be set.
// When both KeepSnapshots and OlderThan are set, conservative AND semantics
// apply: a snapshot is eligible for deletion only when it violates both rules.
type PruneConfig struct {
	KeepSnapshots int
	OlderThan     time.Duration
	Vacuum        bool
	DryRun        bool
	Now           time.Time
}

// PruneResult reports counts and on-disk byte delta from DB.Prune.
type PruneResult struct {
	SnapshotsDeleted         int64 `json:"snapshots_deleted"`
	SnapshotsPinned          int64 `json:"snapshots_pinned"`
	SnapshotsProtectedLatest int64 `json:"snapshots_protected_latest"`
	ArchiveDocsDeleted       int64 `json:"archive_docs_deleted"`
	EmbeddingsDeleted        int64 `json:"embeddings_deleted"`
	RunSnapshotsDeleted      int64 `json:"run_snapshots_deleted"`
	BytesBefore              int64 `json:"bytes_before"`
	BytesAfter               int64 `json:"bytes_after"`
	Vacuumed                 bool  `json:"vacuumed"`
	DryRun                   bool  `json:"dry_run"`
}

// Prune safely deletes aged/excess snapshots and optionally compacts cache.db.
//
// Hard safety invariants:
//   - Never deletes any snapshot referenced by a research fact (facts FK).
//   - Never deletes the newest snapshot per (url_hash, source), so research
//     "read" rows never evict a "watch" or "" baseline.
//   - Uses conservative AND semantics when both KeepSnapshots and OlderThan
//     are active.
//   - Never touches run_history or llm_calls.
func (d *DB) Prune(ctx context.Context, cfg PruneConfig) (PruneResult, error) {
	if cfg.KeepSnapshots < 0 {
		return PruneResult{}, fmt.Errorf("store: prune: keep_snapshots must not be negative")
	}
	if cfg.OlderThan < 0 {
		return PruneResult{}, fmt.Errorf("store: prune: older_than must not be negative")
	}
	if cfg.KeepSnapshots == 0 && cfg.OlderThan == 0 && !cfg.Vacuum {
		return PruneResult{}, fmt.Errorf("store: prune: at least one of keep_snapshots, older_than, or vacuum is required")
	}

	now := cfg.Now.UTC()
	if cfg.Now.IsZero() {
		now = time.Now().UTC()
	}

	bytesBefore, err := d.SizeBytes()
	if err != nil {
		return PruneResult{}, fmt.Errorf("store: prune: %w", err)
	}

	res := PruneResult{
		BytesBefore: bytesBefore,
		BytesAfter:  bytesBefore,
		DryRun:      cfg.DryRun,
	}

	if cfg.KeepSnapshots > 0 || cfg.OlderThan > 0 {
		if err := d.pruneSnapshots(ctx, cfg, now, &res); err != nil {
			return PruneResult{}, err
		}
	}

	if cfg.Vacuum && !cfg.DryRun {
		if _, err := d.db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
			return PruneResult{}, fmt.Errorf("store: prune: wal checkpoint: %w", err)
		}
		if _, err := d.db.ExecContext(ctx, `VACUUM`); err != nil {
			return PruneResult{}, fmt.Errorf("store: prune: vacuum: %w", err)
		}
		if _, err := d.db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
			return PruneResult{}, fmt.Errorf("store: prune: post-vacuum wal checkpoint: %w", err)
		}
		res.Vacuumed = true
	}

	if !cfg.DryRun {
		bytesAfter, err := d.SizeBytes()
		if err != nil {
			return PruneResult{}, fmt.Errorf("store: prune: %w", err)
		}
		res.BytesAfter = bytesAfter
	}

	return res, nil
}

func (d *DB) pruneSnapshots(ctx context.Context, cfg PruneConfig, now time.Time, res *PruneResult) error {
	var ruleCond string
	var ruleArgs []any
	switch {
	case cfg.KeepSnapshots > 0 && cfg.OlderThan > 0:
		cutoff := now.Add(-cfg.OlderThan).UTC().Format(time.RFC3339Nano)
		ruleCond = `rn_url > ? AND checked_at < ?`
		ruleArgs = []any{cfg.KeepSnapshots, cutoff}
	case cfg.KeepSnapshots > 0:
		ruleCond = `rn_url > ?`
		ruleArgs = []any{cfg.KeepSnapshots}
	default:
		cutoff := now.Add(-cfg.OlderThan).UTC().Format(time.RFC3339Nano)
		ruleCond = `checked_at < ?`
		ruleArgs = []any{cutoff}
	}

	rankedCTE := `WITH ranked AS (
		SELECT
			s.url_hash,
			s.checked_at,
			ROW_NUMBER() OVER (PARTITION BY s.url_hash, s.source ORDER BY s.checked_at DESC) AS rn_src,
			ROW_NUMBER() OVER (PARTITION BY s.url_hash ORDER BY s.checked_at DESC) AS rn_url,
			EXISTS (
				SELECT 1 FROM facts f
				WHERE f.url_hash = s.url_hash AND f.checked_at = s.checked_at
			) AS is_pinned
		FROM snapshots s
	),
	eligible AS (
		SELECT url_hash, checked_at, rn_src, is_pinned
		FROM ranked
		WHERE ` + ruleCond + `
	),
	targets AS (
		SELECT url_hash, checked_at
		FROM eligible
		WHERE rn_src > 1 AND is_pinned = 0
	) `

	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: prune: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }() //nolint:errcheck // Rollback after Commit is a no-op

	var eligibleDelete, pinned, protectedLatest int64
	summaryQuery := rankedCTE + `SELECT
		COALESCE(SUM(CASE WHEN rn_src > 1 AND is_pinned = 0 THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN is_pinned = 1 THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN rn_src = 1 AND is_pinned = 0 THEN 1 ELSE 0 END), 0)
	FROM eligible`
	if err := tx.QueryRowContext(ctx, summaryQuery, ruleArgs...).Scan(&eligibleDelete, &pinned, &protectedLatest); err != nil {
		return fmt.Errorf("store: prune: classify snapshots: %w", err)
	}
	res.SnapshotsPinned = pinned
	res.SnapshotsProtectedLatest = protectedLatest

	if eligibleDelete == 0 {
		return nil
	}

	if cfg.DryRun {
		res.SnapshotsDeleted = eligibleDelete
		countQueries := []struct {
			dst   *int64
			label string
			sql   string
		}{
			{
				dst:   &res.EmbeddingsDeleted,
				label: "count archive_embeddings",
				sql: rankedCTE + `SELECT COUNT(*) FROM archive_embeddings WHERE aid IN (
					SELECT aid FROM archive_docs
					WHERE kind = 'snapshot' AND source_key IN (SELECT url_hash || ':' || checked_at FROM targets)
				)`,
			},
			{
				dst:   &res.ArchiveDocsDeleted,
				label: "count archive_docs",
				sql: rankedCTE + `SELECT COUNT(*) FROM archive_docs
					WHERE kind = 'snapshot' AND source_key IN (SELECT url_hash || ':' || checked_at FROM targets)`,
			},
			{
				dst:   &res.RunSnapshotsDeleted,
				label: "count run_snapshots",
				sql:   rankedCTE + `SELECT COUNT(*) FROM run_snapshots WHERE (url_hash, checked_at) IN (SELECT url_hash, checked_at FROM targets)`,
			},
		}
		for _, q := range countQueries {
			if err := tx.QueryRowContext(ctx, q.sql, ruleArgs...).Scan(q.dst); err != nil {
				return fmt.Errorf("store: prune: %s: %w", q.label, err)
			}
		}
		return nil
	}

	// Delete in strict dependency order:
	// archive_embeddings -> archive_docs (auto-syncs archive_fts via trigger) -> run_snapshots -> snapshots.
	deleteSteps := []struct {
		dst   *int64
		label string
		sql   string
	}{
		{
			dst:   &res.EmbeddingsDeleted,
			label: "delete archive_embeddings",
			sql: rankedCTE + `DELETE FROM archive_embeddings WHERE aid IN (
				SELECT aid FROM archive_docs
				WHERE kind = 'snapshot' AND source_key IN (SELECT url_hash || ':' || checked_at FROM targets)
			)`,
		},
		{
			dst:   &res.ArchiveDocsDeleted,
			label: "delete archive_docs",
			sql: rankedCTE + `DELETE FROM archive_docs
				WHERE kind = 'snapshot' AND source_key IN (SELECT url_hash || ':' || checked_at FROM targets)`,
		},
		{
			dst:   &res.RunSnapshotsDeleted,
			label: "delete run_snapshots",
			sql:   rankedCTE + `DELETE FROM run_snapshots WHERE (url_hash, checked_at) IN (SELECT url_hash, checked_at FROM targets)`,
		},
		{
			dst:   &res.SnapshotsDeleted,
			label: "delete snapshots",
			sql:   rankedCTE + `DELETE FROM snapshots WHERE (url_hash, checked_at) IN (SELECT url_hash, checked_at FROM targets)`,
		},
	}
	for _, step := range deleteSteps {
		execRes, err := tx.ExecContext(ctx, step.sql, ruleArgs...)
		if err != nil {
			return fmt.Errorf("store: prune: %s: %w", step.label, err)
		}
		n, err := execRes.RowsAffected()
		if err != nil {
			return fmt.Errorf("store: prune: %s rows affected: %w", step.label, err)
		}
		*step.dst = n
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: prune: commit: %w", err)
	}
	return nil
}
