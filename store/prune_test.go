package store_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"path/filepath"
	"testing"
	"time"

	"github.com/motherlodelab/magpie/store"
)

func openPruneTestDB(t *testing.T) (*store.DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "cache.db")
	db, err := store.Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	return db, path
}

func openRawSQLite(t *testing.T, path string) *sql.DB {
	t.Helper()
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	t.Cleanup(func() {
		if err := raw.Close(); err != nil {
			t.Errorf("raw.Close: %v", err)
		}
	})
	return raw
}

func seedSnapshotAt(t *testing.T, raw *sql.DB, rawURL, markdown, source string, at time.Time, runID string) time.Time {
	t.Helper()
	at = at.UTC()
	h := sha256.Sum256([]byte(rawURL))
	urlHash := hex.EncodeToString(h[:])
	ch := sha256.Sum256([]byte(markdown))
	contentHash := hex.EncodeToString(ch[:])
	ts := at.Format(time.RFC3339Nano)
	if _, err := raw.Exec(
		`INSERT INTO snapshots(url_hash, url, content_hash, markdown, checked_at, changed, source) VALUES(?,?,?,?,?,?,?)`,
		urlHash, rawURL, contentHash, markdown, ts, 0, source,
	); err != nil {
		t.Fatalf("insert snapshot: %v", err)
	}
	sourceKey := urlHash + ":" + ts
	if _, err := raw.Exec(
		`INSERT INTO archive_docs(kind, source_key, url, run_id, checked_at, title, body, indexed_at) VALUES('snapshot',?,?,?,?,?,?,?)`,
		sourceKey, rawURL, runID, ts, rawURL, markdown, ts,
	); err != nil {
		t.Fatalf("insert archive_doc: %v", err)
	}
	if runID != "" {
		if _, err := raw.Exec(
			`INSERT INTO run_snapshots(run_id, url_hash, checked_at) VALUES(?,?,?)`,
			runID, urlHash, ts,
		); err != nil {
			t.Fatalf("insert run_snapshot: %v", err)
		}
	}
	return at
}

func assertForeignKeyCheckClean(t *testing.T, raw *sql.DB) {
	t.Helper()
	rows, err := raw.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatalf("PRAGMA foreign_key_check: %v", err)
	}
	defer func() {
		if err := rows.Close(); err != nil {
			t.Errorf("rows.Close: %v", err)
		}
	}()
	if rows.Next() {
		t.Fatalf("PRAGMA foreign_key_check reported foreign key violations")
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("PRAGMA foreign_key_check rows.Err: %v", err)
	}
}

func TestPrune_NeverDeletesFactPinnedSnapshot_AndConservativeAND(t *testing.T) {
	t.Parallel()
	db, path := openPruneTestDB(t)
	raw := openRawSQLite(t, path)

	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	u := "https://example.com/pricing"

	// Seed a research run + llm_call to verify run_history and llm_calls are never touched.
	beginResearch(t, db, "res-1")
	if err := db.LogLLMCall("res-1", store.LLMCall{
		Provider: "anthropic", Model: "claude-sonnet-4-6",
		PromptTokens: 100, CompletionTokens: 50, USDEstimate: 0.01, Purpose: "extract",
	}); err != nil {
		t.Fatalf("LogLLMCall: %v", err)
	}

	t100d := seedSnapshotAt(t, raw, u, "# Pricing v1\n$10", "watch", now.Add(-100*24*time.Hour), "")
	t95d := seedSnapshotAt(t, raw, u, "# Pricing v2\n$12", "watch", now.Add(-95*24*time.Hour), "")
	t50d := seedSnapshotAt(t, raw, u, "# Pricing v3\n$15", "watch", now.Add(-50*24*time.Hour), "")
	t10d := seedSnapshotAt(t, raw, u, "# Pricing v4\n$18", "watch", now.Add(-10*24*time.Hour), "")
	t1d := seedSnapshotAt(t, raw, u, "# Pricing v5\n$20", "watch", now.Add(-24*time.Hour), "")

	// Pin t-100d with a fact.
	if _, err := db.PutFacts("res-1", []store.Fact{{
		Claim: "Price was $10", Quote: "$10", URL: u, CheckedAt: t100d, Confidence: 0.9,
	}}); err != nil {
		t.Fatalf("PutFacts: %v", err)
	}

	res, err := db.Prune(context.Background(), store.PruneConfig{
		KeepSnapshots: 1,
		OlderThan:     30 * 24 * time.Hour,
		Vacuum:        true,
		Now:           now,
	})
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if res.SnapshotsDeleted != 2 {
		t.Errorf("SnapshotsDeleted = %d, want 2 (t-95d, t-50d)", res.SnapshotsDeleted)
	}
	if res.SnapshotsPinned != 1 {
		t.Errorf("SnapshotsPinned = %d, want 1 (t-100d)", res.SnapshotsPinned)
	}
	if !res.Vacuumed {
		t.Errorf("Vacuumed = false, want true")
	}

	// Verify exact survival set.
	for _, tc := range []struct {
		name string
		at   time.Time
		want bool
	}{
		{"t-100d (pinned)", t100d, true},
		{"t-95d (deleted)", t95d, false},
		{"t-50d (deleted)", t50d, false},
		{"t-10d (conservative AND)", t10d, true},
		{"t-1d (newest)", t1d, true},
	} {
		_, ok, err := db.SnapshotAt(u, tc.at)
		if err != nil {
			t.Fatalf("SnapshotAt(%s): %v", tc.name, err)
		}
		if ok != tc.want {
			t.Errorf("%s exists = %v, want %v", tc.name, ok, tc.want)
		}
	}

	assertForeignKeyCheckClean(t, raw)
	if got := countRows(t, db, "run_history"); got != 1 {
		t.Errorf("run_history count = %d, want 1", got)
	}
	if got := countRows(t, db, "llm_calls"); got != 1 {
		t.Errorf("llm_calls count = %d, want 1", got)
	}
}

func TestPrune_ProtectsWatchBaselineAcrossResearchReads(t *testing.T) {
	t.Parallel()
	db, path := openPruneTestDB(t)
	raw := openRawSQLite(t, path)

	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	u := "https://example.com/watched"

	watch40d := seedSnapshotAt(t, raw, u, "# Baseline\nwatch body", "watch", now.Add(-40*24*time.Hour), "")
	read3d := seedSnapshotAt(t, raw, u, "# Read 1", "read", now.Add(-3*24*time.Hour), "")
	read2d := seedSnapshotAt(t, raw, u, "# Read 2", "read", now.Add(-2*24*time.Hour), "")
	read1d := seedSnapshotAt(t, raw, u, "# Read 3", "read", now.Add(-24*time.Hour), "")

	res, err := db.Prune(context.Background(), store.PruneConfig{
		KeepSnapshots: 1,
		OlderThan:     30 * 24 * time.Hour,
		Now:           now,
	})
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if res.SnapshotsDeleted != 0 {
		t.Errorf("SnapshotsDeleted = %d, want 0", res.SnapshotsDeleted)
	}
	if res.SnapshotsProtectedLatest != 1 {
		t.Errorf("SnapshotsProtectedLatest = %d, want 1 (watch baseline)", res.SnapshotsProtectedLatest)
	}

	// LatestWatchSnapshot must still return the t-40d watch baseline.
	latestWatch, ok, err := db.LatestWatchSnapshot(u)
	if err != nil {
		t.Fatalf("LatestWatchSnapshot: %v", err)
	}
	if !ok || !latestWatch.CheckedAt.Equal(watch40d) {
		t.Errorf("LatestWatchSnapshot = (%v, %v), want %v", latestWatch.CheckedAt, ok, watch40d)
	}
	// Newest read snapshot survives.
	if _, ok, err := db.SnapshotAt(u, read1d); err != nil || !ok {
		t.Errorf("read1d exists = (%v, %v), want true", ok, err)
	}
	// Also verify keep-only pruning with older reads deletes older reads while keeping watch40d and read1d.
	res2, err := db.Prune(context.Background(), store.PruneConfig{
		KeepSnapshots: 1,
		Now:           now,
	})
	if err != nil {
		t.Fatalf("Prune(keep-1): %v", err)
	}
	if res2.SnapshotsDeleted != 2 {
		t.Errorf("keep-1 SnapshotsDeleted = %d, want 2 (read3d, read2d)", res2.SnapshotsDeleted)
	}
	if res2.SnapshotsProtectedLatest != 1 {
		t.Errorf("keep-1 SnapshotsProtectedLatest = %d, want 1 (watch40d)", res2.SnapshotsProtectedLatest)
	}
	for _, tc := range []struct {
		name string
		at   time.Time
		want bool
	}{
		{"watch40d", watch40d, true},
		{"read3d", read3d, false},
		{"read2d", read2d, false},
		{"read1d", read1d, true},
	} {
		_, ok, err := db.SnapshotAt(u, tc.at)
		if err != nil {
			t.Fatalf("SnapshotAt(%s): %v", tc.name, err)
		}
		if ok != tc.want {
			t.Errorf("%s exists = %v, want %v", tc.name, ok, tc.want)
		}
	}
}

func TestPrune_CleansArchiveFTSAndEmbeddings(t *testing.T) {
	t.Parallel()
	db, path := openPruneTestDB(t)
	raw := openRawSQLite(t, path)

	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	u := "https://example.com/archive-clean"

	beginResearch(t, db, "res-arch")
	seedSnapshotAt(t, raw, u, "# UniqueOldTokenAlpha\nOld snapshot content", "read", now.Add(-60*24*time.Hour), "res-arch")
	seedSnapshotAt(t, raw, u, "# UniqueNewTokenBeta\nNew snapshot content", "read", now.Add(-1*24*time.Hour), "res-arch")

	// Insert embeddings for both archive_docs rows.
	rows, err := raw.Query(`SELECT aid FROM archive_docs WHERE kind = 'snapshot' ORDER BY aid`)
	if err != nil {
		t.Fatalf("select aids: %v", err)
	}
	var aids []int64
	for rows.Next() {
		var aid int64
		if err := rows.Scan(&aid); err != nil {
			t.Fatalf("scan aid: %v", err)
		}
		aids = append(aids, aid)
	}
	if err := rows.Close(); err != nil {
		t.Fatalf("rows.Close: %v", err)
	}
	if len(aids) != 2 {
		t.Fatalf("len(aids) = %d, want 2", len(aids))
	}
	for _, aid := range aids {
		if _, err := raw.Exec(
			`INSERT INTO archive_embeddings(aid, chunk_idx, model, dims, vec, norm, content_hash, indexed_at) VALUES(?, 0, 'test-model', 2, X'0000803F00000000', 1.0, 'h', ?)`,
			aid, now.Format(time.RFC3339Nano),
		); err != nil {
			t.Fatalf("insert embedding: %v", err)
		}
	}

	res, err := db.Prune(context.Background(), store.PruneConfig{
		OlderThan: 30 * 24 * time.Hour,
		Now:       now,
	})
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if res.SnapshotsDeleted != 1 || res.ArchiveDocsDeleted != 1 || res.EmbeddingsDeleted != 1 || res.RunSnapshotsDeleted != 1 {
		t.Errorf("PruneResult = %+v, want 1 deleted across snapshots/archive_docs/embeddings/run_snapshots", res)
	}

	// Verify 0 orphaned embeddings.
	var orphans int
	if err := raw.QueryRow(`SELECT COUNT(*) FROM archive_embeddings e WHERE NOT EXISTS (SELECT 1 FROM archive_docs d WHERE d.aid = e.aid)`).Scan(&orphans); err != nil {
		t.Fatalf("orphan check: %v", err)
	}
	if orphans != 0 {
		t.Errorf("orphaned embeddings = %d, want 0", orphans)
	}

	// Verify archive_fts auto-synced: old token gone, new token still searchable.
	oldHits, err := db.SearchArchive("UniqueOldTokenAlpha", store.ArchiveQuery{})
	if err != nil {
		t.Fatalf("SearchArchive old: %v", err)
	}
	if len(oldHits) != 0 {
		t.Errorf("old token FTS hits = %d, want 0", len(oldHits))
	}
	newHits, err := db.SearchArchive("UniqueNewTokenBeta", store.ArchiveQuery{})
	if err != nil {
		t.Fatalf("SearchArchive new: %v", err)
	}
	if len(newHits) != 1 {
		t.Errorf("new token FTS hits = %d, want 1", len(newHits))
	}
	assertForeignKeyCheckClean(t, raw)
}

func TestPrune_DryRunMutatesNothing(t *testing.T) {
	t.Parallel()
	db, path := openPruneTestDB(t)
	raw := openRawSQLite(t, path)

	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	u := "https://example.com/dryrun"

	beginResearch(t, db, "res-dry")
	seedSnapshotAt(t, raw, u, "# Old 1", "read", now.Add(-60*24*time.Hour), "res-dry")
	seedSnapshotAt(t, raw, u, "# Old 2", "read", now.Add(-45*24*time.Hour), "res-dry")
	seedSnapshotAt(t, raw, u, "# New", "read", now.Add(-1*24*time.Hour), "res-dry")

	var aid int64
	if err := raw.QueryRow(`SELECT aid FROM archive_docs WHERE kind='snapshot' ORDER BY aid LIMIT 1`).Scan(&aid); err != nil {
		t.Fatalf("select aid: %v", err)
	}
	if _, err := raw.Exec(
		`INSERT INTO archive_embeddings(aid, chunk_idx, model, dims, vec, norm, content_hash, indexed_at) VALUES(?, 0, 'test-model', 2, X'0000803F00000000', 1.0, 'h', ?)`,
		aid, now.Format(time.RFC3339Nano),
	); err != nil {
		t.Fatalf("insert embedding: %v", err)
	}

	sizeBefore, err := db.SizeBytes()
	if err != nil {
		t.Fatalf("SizeBytes before: %v", err)
	}

	res, err := db.Prune(context.Background(), store.PruneConfig{
		OlderThan: 30 * 24 * time.Hour,
		Vacuum:    true,
		DryRun:    true,
		Now:       now,
	})
	if err != nil {
		t.Fatalf("Prune DryRun: %v", err)
	}
	if !res.DryRun {
		t.Errorf("DryRun = false, want true")
	}
	if res.Vacuumed {
		t.Errorf("Vacuumed = true on DryRun, want false")
	}
	if res.SnapshotsDeleted != 2 || res.ArchiveDocsDeleted != 2 || res.RunSnapshotsDeleted != 2 || res.EmbeddingsDeleted != 1 {
		t.Errorf("DryRun counts = %+v, want snapshots=2 archive_docs=2 run_snapshots=2 embeddings=1", res)
	}
	if res.BytesBefore != sizeBefore || res.BytesAfter != sizeBefore {
		t.Errorf("DryRun bytes = (%d -> %d), want (%d -> %d)", res.BytesBefore, res.BytesAfter, sizeBefore, sizeBefore)
	}

	// Verify DB was not mutated.
	if got := countRows(t, db, "snapshots"); got != 3 {
		t.Errorf("snapshots count after DryRun = %d, want 3", got)
	}
	if got := countRows(t, db, "archive_docs"); got != 3 {
		t.Errorf("archive_docs count after DryRun = %d, want 3", got)
	}
	if got := countRows(t, db, "run_snapshots"); got != 3 {
		t.Errorf("run_snapshots count after DryRun = %d, want 3", got)
	}
	if got := countRows(t, db, "archive_embeddings"); got != 1 {
		t.Errorf("archive_embeddings count after DryRun = %d, want 1", got)
	}
	sizeAfter, err := db.SizeBytes()
	if err != nil {
		t.Fatalf("SizeBytes after: %v", err)
	}
	if sizeAfter != sizeBefore {
		t.Errorf("file size changed on DryRun: %d -> %d", sizeBefore, sizeAfter)
	}
}

func TestPrune_VacuumReclaimsDiskSpace(t *testing.T) {
	t.Parallel()
	db, path := openPruneTestDB(t)
	raw := openRawSQLite(t, path)

	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	u := "https://example.com/big"

	// Build >2 MiB of incompressible-ish text across 5 old snapshots + 1 small newest snapshot.
	chunk := make([]byte, 512*1024)
	for i := range chunk {
		chunk[i] = byte('a' + (i*31+i/7)%26)
	}
	bigBody := string(chunk)
	for i := 0; i < 5; i++ {
		seedSnapshotAt(t, raw, u, bigBody, "watch", now.Add(-time.Duration(60+i)*24*time.Hour), "")
	}
	seedSnapshotAt(t, raw, u, "# Latest small snapshot", "watch", now.Add(-24*time.Hour), "")

	// Checkpoint so all seeded bytes are flushed and measured cleanly before prune.
	if _, err := raw.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatalf("pre-checkpoint: %v", err)
	}

	res, err := db.Prune(context.Background(), store.PruneConfig{
		OlderThan: 30 * 24 * time.Hour,
		Vacuum:    true,
		Now:       now,
	})
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if res.SnapshotsDeleted != 5 {
		t.Errorf("SnapshotsDeleted = %d, want 5", res.SnapshotsDeleted)
	}
	if !res.Vacuumed {
		t.Errorf("Vacuumed = false, want true")
	}
	if res.BytesAfter >= res.BytesBefore {
		t.Errorf("expected VACUUM to reclaim space: BytesBefore=%d BytesAfter=%d", res.BytesBefore, res.BytesAfter)
	}
	if err := db.QuickCheck(); err != nil {
		t.Errorf("QuickCheck after VACUUM: %v", err)
	}
}

func TestPrune_ValidationAndVacuumOnly(t *testing.T) {
	t.Parallel()
	db, _ := openPruneTestDB(t)

	if _, err := db.Prune(context.Background(), store.PruneConfig{}); err == nil {
		t.Errorf("Prune with empty config succeeded, want error")
	}
	if _, err := db.Prune(context.Background(), store.PruneConfig{KeepSnapshots: -1}); err == nil {
		t.Errorf("Prune with negative KeepSnapshots succeeded, want error")
	}
	if _, err := db.Prune(context.Background(), store.PruneConfig{OlderThan: -time.Hour}); err == nil {
		t.Errorf("Prune with negative OlderThan succeeded, want error")
	}

	// Vacuum-only succeeds without deleting snapshots.
	res, err := db.Prune(context.Background(), store.PruneConfig{Vacuum: true})
	if err != nil {
		t.Fatalf("Prune(Vacuum only): %v", err)
	}
	if !res.Vacuumed || res.SnapshotsDeleted != 0 {
		t.Errorf("Vacuum-only result = %+v, want Vacuumed=true SnapshotsDeleted=0", res)
	}
}
