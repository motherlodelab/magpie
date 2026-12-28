package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/store"
)

func runArchiveCLI(t *testing.T, args ...string) (string, string, int, error) {
	t.Helper()
	resetGlobals()
	t.Cleanup(resetGlobals)
	root := rootCmd()
	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs(args)
	code, err := executeFor(root)
	return stdout.String(), stderr.String(), code, err
}

func TestArchiveCmd_SearchJSON(t *testing.T) {
	dbPath := testEnv(t, "cache.db")
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.PutSnapshot("https://shop.test/a", "h1", "# Deal\n\nMajor price drop on grinders.", true); err != nil {
		t.Fatal(err)
	}
	if err := db.BeginRun("run-rec", "crawl"); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertRecord("run-rec", "https://shop.test/item", `{"Title":"Price Drop Mug","Cost":12}`); err != nil {
		t.Fatal(err)
	}
	if err := db.BeginRun("run-rep", "research"); err != nil {
		t.Fatal(err)
	}
	if err := db.PutResearchRun(store.ResearchRun{RunID: "run-rep", Question: "Pricing study", Plan: "{}", Options: "{}"}); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishResearchRun("run-rep", "done", "# Findings\n\nObserved a sharp price drop in Q4."); err != nil {
		t.Fatal(err)
	}
	_ = db.Close() //nolint:errcheck // test fixture flush

	stdout, _, code, err := runArchiveCLI(t, "archive", "search", "price drop", "--json")
	if err != nil || code != 0 {
		t.Fatalf("archive search --json failed: code=%d err=%v out=%q", code, err, stdout)
	}
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	if len(lines) != 3 {
		t.Fatalf("NDJSON lines = %d (%q), want 3", len(lines), stdout)
	}
	wantKeys := []string{"checked_at", "kind", "rank", "run_id", "snippet", "title", "url"}
	for i, line := range lines {
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			t.Fatalf("line %d invalid JSON: %v (%q)", i, err, line)
		}
		gotKeys := make([]string, 0, len(obj))
		for k := range obj {
			gotKeys = append(gotKeys, k)
		}
		slices.Sort(gotKeys)
		if !slices.Equal(gotKeys, wantKeys) {
			t.Errorf("line %d keys = %v, want exact %v", i, gotKeys, wantKeys)
		}
	}

	// Filter by --kind and --run and --limit.
	stdout, _, code, err = runArchiveCLI(t, "archive", "search", "price drop", "--kind", "record", "--run", "run-rec", "--limit", "5", "--json")
	if err != nil || code != 0 {
		t.Fatalf("filtered search failed: code=%d err=%v", code, err)
	}
	filtered := strings.Split(strings.TrimSpace(stdout), "\n")
	if len(filtered) != 1 {
		t.Fatalf("filtered lines = %d (%q), want 1", len(filtered), stdout)
	}

	// Empty query exits 2.
	_, _, code, err = runArchiveCLI(t, "archive", "search", "   ")
	if err == nil || code != 2 {
		t.Errorf("empty query: code=%d err=%v, want exit 2", code, err)
	}

	// Invalid --kind exits 2.
	_, _, code, err = runArchiveCLI(t, "archive", "search", "price", "--kind", "bogus")
	if err == nil || code != 2 {
		t.Errorf("bad --kind: code=%d err=%v, want exit 2", code, err)
	}
}

func TestArchiveCmd_ReindexFull(t *testing.T) {
	dbPath := testEnv(t, "cache.db")
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	// Seed 25 unindexed snapshots directly into snapshots (leaving archive_docs empty).
	for i := 0; i < 25; i++ {
		stmt := fmt.Sprintf(`INSERT INTO snapshots(url_hash, url, content_hash, markdown, checked_at, changed, source)
			VALUES('uh-%d', 'https://reindex.test/%d', 'ch-%d', '# Page %d\n\nReindexable body %d.', '2026-01-01T00:00:%02dZ', 0, 'watch')`,
			i, i, i, i, i, i)
		if err := db.ExecRaw(stmt); err != nil {
			t.Fatal(err)
		}
	}
	stBefore, err := db.ArchiveStats()
	if err != nil {
		t.Fatal(err)
	}
	if stBefore.Indexed != 0 || stBefore.Pending != 25 {
		t.Fatalf("before reindex stats = %+v, want indexed=0 pending=25", stBefore)
	}
	_ = db.Close() //nolint:errcheck // flush before CLI opens

	stdout, _, code, err := runArchiveCLI(t, "archive", "reindex", "--full")
	if err != nil || code != 0 {
		t.Fatalf("archive reindex --full failed: code=%d err=%v out=%q", code, err, stdout)
	}
	if !strings.Contains(stdout, "25") {
		t.Errorf("reindex --full output %q missing progress count 25", stdout)
	}

	statsOut, _, code, err := runArchiveCLI(t, "archive", "stats")
	if err != nil || code != 0 {
		t.Fatalf("archive stats failed: code=%d err=%v", code, err)
	}
	if !strings.Contains(statsOut, "docs indexed: 25") || !strings.Contains(statsOut, "pending: 0") {
		t.Errorf("stats after reindex --full = %q, want docs indexed: 25 and pending: 0", statsOut)
	}
}

func TestArchiveCmd_Stats(t *testing.T) {
	dbPath := testEnv(t, "cache.db")
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.RecordSnapshot("https://stats.test/1", "# One\n\nFirst doc."); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RecordSnapshot("https://stats.test/2", "# Two\n\nSecond doc."); err != nil {
		t.Fatal(err)
	}
	_ = db.Close() //nolint:errcheck // flush

	stdout, _, code, err := runArchiveCLI(t, "archive", "stats")
	if err != nil || code != 0 {
		t.Fatalf("archive stats failed: code=%d err=%v", code, err)
	}
	for _, want := range []string{"docs indexed: 2", "pending: 0", "db bytes:"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("archive stats output lacks %q:\n%s", want, stdout)
		}
	}
}

func TestDoctor_ArchiveIndexLine(t *testing.T) {
	var out bytes.Buffer
	deps, _ := newHealthyDoctorDeps(t, &out)

	db, err := store.Open(deps.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.RecordSnapshot("https://doc.test/1", "# Doc\n\nBody text."); err != nil {
		t.Fatal(err)
	}
	closeDB(db)

	if err := runDoctor(deps, false); err != nil {
		t.Fatalf("runDoctor error = %v", err)
	}
	if !strings.Contains(out.String(), "archive index: 1 of 1 documents") {
		t.Errorf("doctor output missing archive index line:\n%s", out.String())
	}
}
