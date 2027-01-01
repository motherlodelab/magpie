package store_test

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/motherlodelab/magpie/store"
	_ "modernc.org/sqlite"
)

func TestRunHistory_SourceColumn(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "legacy.db")

	// Simulate a pre-H9 run_history table without the `source` column.
	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`
		CREATE TABLE schema_meta (version INTEGER NOT NULL);
		INSERT INTO schema_meta(version) VALUES (1);
		CREATE TABLE run_history (
			run_id TEXT PRIMARY KEY,
			command TEXT NOT NULL,
			started_at TEXT NOT NULL,
			finished_at TEXT,
			status TEXT NOT NULL,
			pages_ok INTEGER NOT NULL DEFAULT 0,
			pages_err INTEGER NOT NULL DEFAULT 0,
			prompt_tokens INTEGER NOT NULL DEFAULT 0,
			completion_tokens INTEGER NOT NULL DEFAULT 0,
			usd_estimate REAL NOT NULL DEFAULT 0
		);
		INSERT INTO run_history(run_id, command, started_at, status)
		VALUES ('legacy-1', 'scrape', '2026-01-01T00:00:00Z', 'finished');
	`); err != nil {
		if closeErr := raw.Close(); closeErr != nil {
			t.Errorf("close raw db: %v", closeErr)
		}
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("Open legacy db: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close db: %v", err)
		}
	})

	legacy, err := db.GetRun("legacy-1")
	if err != nil {
		t.Fatalf("GetRun legacy-1: %v", err)
	}
	if legacy.Source != "" {
		t.Errorf("legacy source = %q, want empty string", legacy.Source)
	}

	if err := db.BeginRun("cli-1", "scrape"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetRunSource("cli-1", "cli"); err != nil {
		t.Fatalf("SetRunSource: %v", err)
	}
	got, err := db.GetRun("cli-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Source != "cli" {
		t.Errorf("GetRun source = %q, want cli", got.Source)
	}

	runs, err := db.ListRuns(10)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]string{}
	for _, r := range runs {
		seen[r.RunID] = r.Source
	}
	if seen["cli-1"] != "cli" || seen["legacy-1"] != "" {
		t.Errorf("ListRuns sources = %+v, want cli-1=cli and legacy-1=''", seen)
	}
}

func TestDB_SizeBytes(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "size.db")
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close db: %v", err)
		}
	})

	if err := db.BeginRun("sz-1", "scrape"); err != nil {
		t.Fatal(err)
	}

	got, err := db.SizeBytes()
	if err != nil {
		t.Fatalf("SizeBytes: %v", err)
	}
	var want int64
	if fi, err := os.Stat(dbPath); err == nil {
		want += fi.Size()
	}
	if fi, err := os.Stat(dbPath + "-wal"); err == nil {
		want += fi.Size()
	}
	if got <= 0 || got != want {
		t.Errorf("SizeBytes = %d, want %d (>0)", got, want)
	}
}
