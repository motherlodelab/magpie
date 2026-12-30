package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/motherlodelab/magpie/store"
	"github.com/zalando/go-keyring"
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

func TestArchiveCmd_IndexAndHybridSearch(t *testing.T) {
	keyring.MockInit()
	dbPath := testEnv(t, "cache.db")
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.PutSnapshot("https://finance.test/q3", "h1", "# Q3 Update\n\nquarterly revenue dropped 12% across retail.", true); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PutSnapshot("https://weather.test/today", "h2", "# Forecast\n\nweather forecast sunny skies.", true); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PutSnapshot("https://bake.test/bread", "h3", "# Baking\n\nrecipe for sourdough bread.", true); err != nil {
		t.Fatal(err)
	}
	_ = db.Close() //nolint:errcheck // flush before CLI opens

	var embedCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/embeddings" {
			http.NotFound(w, r)
			return
		}
		embedCalls.Add(1)
		var req struct {
			Model string   `json:"model"`
			Input []string `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		data := make([]map[string]any, len(req.Input))
		for i, text := range req.Input {
			low := strings.ToLower(text)
			vec := []float32{0, 0, 1}
			switch {
			case strings.Contains(low, "revenue") || strings.Contains(low, "earnings"):
				vec = []float32{1, 0, 0}
			case strings.Contains(low, "weather") || strings.Contains(low, "sunny"):
				vec = []float32{0, 1, 0}
			}
			data[i] = map[string]any{"index": i, "embedding": vec}
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{"data": data}); err != nil {
			t.Errorf("encode embed response: %v", err)
		}
	}))
	t.Cleanup(srv.Close)

	// 1. Index embeddings via `magpie archive index --json`.
	stdout, _, code, err := runArchiveCLI(t, "archive", "index",
		"--provider", "ollama",
		"--model", "nomic-embed-text",
		"--base-url", srv.URL,
		"--json",
	)
	if err != nil || code != 0 {
		t.Fatalf("archive index --json failed: code=%d err=%v out=%q", code, err, stdout)
	}
	var st store.EmbedIndexStats
	if err := json.Unmarshal([]byte(stdout), &st); err != nil {
		t.Fatalf("parse archive index json: %v (%q)", err, stdout)
	}
	if st.Indexed != 3 || st.Skipped != 0 || st.Pending != 0 || st.Model != "nomic-embed-text" {
		t.Fatalf("index stats = %+v, want Indexed=3 Skipped=0 Pending=0", st)
	}

	// 2. Re-indexing unchanged docs makes 0 HTTP calls.
	callsBefore := embedCalls.Load()
	reidxOut, _, code, err := runArchiveCLI(t, "archive", "index",
		"--provider", "ollama",
		"--model", "nomic-embed-text",
		"--base-url", srv.URL,
		"--json",
	)
	if err != nil || code != 0 {
		t.Fatalf("re-index failed: code=%d err=%v out=%q", code, err, reidxOut)
	}
	var st2 store.EmbedIndexStats
	if err := json.Unmarshal([]byte(reidxOut), &st2); err != nil {
		t.Fatalf("parse re-index json: %v (%q)", err, reidxOut)
	}
	if st2.Indexed != 0 || st2.Skipped != 3 {
		t.Errorf("re-index stats = %+v, want Indexed=0 Skipped=3", st2)
	}
	if embedCalls.Load() != callsBefore {
		t.Errorf("re-index made %d HTTP calls, want 0", embedCalls.Load()-callsBefore)
	}

	// 3. Configure embed env for search.
	t.Setenv("MAGPIE_EMBED_PROVIDER", "ollama")
	t.Setenv("MAGPIE_EMBED_MODEL", "nomic-embed-text")
	t.Setenv("MAGPIE_EMBED_BASE_URL", srv.URL)

	// Default FTS5 returns 0 hits for paraphrase "earnings fell".
	stdout, _, code, err = runArchiveCLI(t, "archive", "search", "earnings fell", "--json")
	if err != nil || code != 0 {
		t.Fatalf("fts search failed: code=%d err=%v", code, err)
	}
	if strings.TrimSpace(stdout) != "" {
		t.Fatalf("default FTS5 paraphrase output = %q, want empty", stdout)
	}

	// Hybrid search ranks finance.test/q3 #1 with similarity > 0.8 and score > 0.
	stdout, _, code, err = runArchiveCLI(t, "archive", "search", "earnings fell", "--hybrid", "--json")
	if err != nil || code != 0 {
		t.Fatalf("hybrid search failed: code=%d err=%v out=%q", code, err, stdout)
	}
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	if len(lines) == 0 || lines[0] == "" {
		t.Fatalf("hybrid search returned 0 lines")
	}
	var top map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &top); err != nil {
		t.Fatalf("parse hybrid hit: %v", err)
	}
	if top["url"] != "https://finance.test/q3" {
		t.Errorf("hybrid top url = %v, want https://finance.test/q3", top["url"])
	}
	if sim, _ := top["similarity"].(float64); sim <= 0.8 {
		t.Errorf("hybrid top similarity = %v, want > 0.8", sim)
	}
	if score, _ := top["score"].(float64); score <= 0 {
		t.Errorf("hybrid top score = %v, want > 0", score)
	}

	// Semantic search also ranks finance.test/q3 #1.
	stdout, _, code, err = runArchiveCLI(t, "archive", "search", "earnings fell", "--semantic", "--json")
	if err != nil || code != 0 {
		t.Fatalf("semantic search failed: code=%d err=%v", code, err)
	}
	var semTop map[string]any
	if err := json.Unmarshal([]byte(strings.Split(strings.TrimSpace(stdout), "\n")[0]), &semTop); err != nil {
		t.Fatalf("parse semantic hit: %v", err)
	}
	if semTop["url"] != "https://finance.test/q3" {
		t.Errorf("semantic top url = %v, want https://finance.test/q3", semTop["url"])
	}

	// Mutually exclusive --hybrid + --semantic exits 2.
	_, _, code, err = runArchiveCLI(t, "archive", "search", "earnings fell", "--hybrid", "--semantic")
	if err == nil || code != 2 {
		t.Errorf("--hybrid + --semantic: code=%d err=%v, want exit 2", code, err)
	}
}
