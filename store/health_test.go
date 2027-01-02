package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestRunHistory_DomainMigrationAndSetRunDomain(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "legacy.db")

	// Seed a pre-H12 database lacking run_history.domain.
	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = raw.Exec(`
		PRAGMA user_version = 1;
		CREATE TABLE run_history (
			run_id TEXT PRIMARY KEY,
			command TEXT NOT NULL,
			started_at TEXT NOT NULL,
			finished_at TEXT,
			pages_ok INTEGER NOT NULL DEFAULT 0,
			pages_err INTEGER NOT NULL DEFAULT 0,
			prompt_tokens INTEGER NOT NULL DEFAULT 0,
			completion_tokens INTEGER NOT NULL DEFAULT 0,
			usd_estimate REAL NOT NULL DEFAULT 0,
			status TEXT NOT NULL DEFAULT 'running'
		);
		INSERT INTO run_history(run_id, command, started_at, status)
		VALUES ('legacy-1', 'scrape', '2027-01-01T00:00:00Z', 'finished');
	`)
	if err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	db, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open legacy db: %v", err)
	}
	defer func() { _ = db.Close() }() //nolint:errcheck // test cleanup

	// user_version must remain 1 (additive migration invariant).
	var ver int
	if err := db.db.QueryRow(`PRAGMA user_version`).Scan(&ver); err != nil {
		t.Fatal(err)
	}
	if ver != 1 {
		t.Errorf("PRAGMA user_version = %d, want 1", ver)
	}

	// idx_run_history_domain must exist.
	var idxName string
	if err := db.db.QueryRow(`SELECT name FROM sqlite_master WHERE type='index' AND name='idx_run_history_domain'`).Scan(&idxName); err != nil {
		t.Fatalf("missing idx_run_history_domain: %v", err)
	}

	if err := db.SetRunDomain("legacy-1", "  Shop.Example "); err != nil {
		t.Fatalf("SetRunDomain: %v", err)
	}
	got, err := db.GetRun("legacy-1")
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if got.Domain != "shop.example" {
		t.Errorf("GetRun.Domain = %q, want shop.example", got.Domain)
	}
	runs, err := db.ListRuns(10)
	if err != nil || len(runs) != 1 || runs[0].Domain != "shop.example" {
		t.Errorf("ListRuns = (%+v, %v), want Domain=shop.example", runs, err)
	}
	if err := db.SetRunDomain("missing-run", "a.test"); !errors.Is(err, ErrUnknownRun) {
		t.Errorf("SetRunDomain unknown = %v, want ErrUnknownRun", err)
	}
}

func TestDomainRunHealth_CurrentVsPriorWindowAndProjectScope(t *testing.T) {
	t.Parallel()
	db, err := Open(filepath.Join(t.TempDir(), "health.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }() //nolint:errcheck // test cleanup

	now := time.Date(2027, 1, 15, 12, 0, 0, 0, time.UTC)
	curTS := now.Add(-2 * 24 * time.Hour).Format(time.RFC3339)
	priorTS := now.Add(-10 * 24 * time.Hour).Format(time.RFC3339)
	oldTS := now.Add(-20 * 24 * time.Hour).Format(time.RFC3339)

	seed := func(id, cmd, ts, status, dom, proj string, pOK, pErr, ch, cm, cheal, chal int) {
		t.Helper()
		_, err := db.db.Exec(`INSERT INTO run_history(
			run_id, command, started_at, status, domain, project_id,
			pages_ok, pages_err, cache_hits, cache_misses, cache_heals, challenges
		) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
			id, cmd, ts, status, dom, proj, pOK, pErr, ch, cm, cheal, chal)
		if err != nil {
			t.Fatalf("seed %s: %v", id, err)
		}
	}

	// proj-a current + prior + out-of-window
	seed("r1", "scrape", curTS, "finished", "alpha.example", "proj-a", 1, 0, 2, 1, 0, 3)
	seed("r2", "crawl", curTS, "error", "alpha.example", "proj-a", 4, 2, 3, 2, 1, 1)
	seed("r3", "scrape", priorTS, "finished", "alpha.example", "proj-a", 1, 0, 0, 0, 0, 2)
	seed("r4", "scrape", oldTS, "finished", "alpha.example", "proj-a", 1, 0, 0, 0, 0, 99)
	// proj-b
	seed("r5", "scrape", curTS, "finished", "beta.example", "proj-b", 1, 0, 1, 0, 0, 0)
	// unassigned
	seed("r6", "scrape", curTS, "finished", "free.example", "", 1, 0, 0, 0, 0, 0)
	// excluded rows: watch, forgotten, synthetic 'file', empty domain
	seed("r7", "watch", curTS, "finished", "alpha.example", "proj-a", 1, 0, 0, 0, 0, 50)
	seed("r8", "research", curTS, "forgotten", "alpha.example", "proj-a", 1, 0, 0, 0, 0, 50)
	seed("r9", "scrape", curTS, "finished", "file", "proj-a", 1, 0, 0, 0, 0, 0)
	seed("r10", "scrape", curTS, "finished", "", "proj-a", 1, 0, 0, 0, 0, 0)

	all, err := db.DomainRunHealth(now, 7*24*time.Hour, "")
	if err != nil {
		t.Fatalf("DomainRunHealth all: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("len(all) = %d (%+v), want 3", len(all), all)
	}
	a := all[0]
	if a.Domain != "alpha.example" || a.Runs != 2 || a.RunsOK != 1 || a.RunsErr != 1 ||
		a.PagesOK != 5 || a.PagesErr != 2 || a.CacheHits != 5 || a.CacheMisses != 3 ||
		a.CacheHeals != 1 || a.Challenges != 4 || a.PriorChallenges != 2 {
		t.Errorf("alpha.example = %+v, unexpected counts", a)
	}

	projA, err := db.DomainRunHealth(now, 7*24*time.Hour, "proj-a")
	if err != nil {
		t.Fatal(err)
	}
	if len(projA) != 1 || projA[0].Domain != "alpha.example" {
		t.Errorf("proj-a = %+v, want only alpha.example", projA)
	}

	unassigned, err := db.DomainRunHealth(now, 7*24*time.Hour, UnassignedProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if len(unassigned) != 1 || unassigned[0].Domain != "free.example" {
		t.Errorf("unassigned = %+v, want only free.example", unassigned)
	}
}
