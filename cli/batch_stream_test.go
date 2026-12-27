package cli

import (
	"database/sql"
	"encoding/csv"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/motherlodelab/magpie/scrape"
	"github.com/motherlodelab/magpie/store"
)

// pageOrigin serves N distinct article-ish pages (/p1../pN) plus a prose
// pad so the quality gate passes.
func pageOrigin(t *testing.T, n int) (string, []string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><body><h1>Widget</h1><p>` + strings.Repeat("honest descriptive prose ", 20) + `</p></body></html>`)) //nolint:errcheck // httptest local
	}))
	t.Cleanup(srv.Close)
	urls := make([]string, n)
	for i := range urls {
		urls[i] = srv.URL + "/p" + itoaBatch(i+1)
	}
	return srv.URL, urls
}

func itoaBatch(n int) string { return strconv.Itoa(n) }

// TestBatch_Over100StreamsOnCLI — US-1, RED-first for the cap: 150 URLs
// stream to 150 jsonl lines on the CLI with no cap error.
func TestBatch_Over100StreamsOnCLI(t *testing.T) {
	testEnv(t, "cache.db")
	_, urls := pageOrigin(t, 150)
	// --out rather than a captured stdout: 150 markdown records overflow
	// the capture pipe's buffer and would deadlock the writers.
	out := filepath.Join(t.TempDir(), "b.jsonl")
	if err := runBatch(t.Context(), urls, batchOptions{Format: "jsonl", Out: out, Concurrency: 8}); err != nil {
		t.Errorf("150-URL batch: %v (the CLI path has no cap)", err)
	}
	if n := len(strings.Split(strings.TrimSpace(string(mustRead(t, out))), "\n")); n != 150 {
		t.Errorf("jsonl lines = %d, want 150", n)
	}
}

// TestBatch_MCPCapUnchanged — vacuity guard: scrape.Batch (the MCP path)
// still refuses at 101 with today's exact message.
func TestBatch_MCPCapUnchanged(t *testing.T) {
	urls := make([]string, 101)
	_, err := scrape.Batch(t.Context(), scrape.Deps{}, urls, scrape.BatchOptions{Concurrency: 2})
	const want = "scrape: batch of 101 URLs exceeds max 100"
	if err == nil || err.Error() != want {
		t.Errorf("err = %v, want %q", err, want)
	}
}

// TestBatch_FormatCSVOut — US-1: --schema --format csv --out streams a
// header from the schema columns + one row per URL, with formula-looking
// cells defused (the TestCSV_FormulaCellsDefused value).
func TestBatch_FormatCSVOut(t *testing.T) {
	testEnv(t, "cache.db")
	fakeLLM(t, `{"name":"=cmd()","price":12.99}`)
	_, urls := pageOrigin(t, 150)
	out := filepath.Join(t.TempDir(), "data.csv")
	_, stderr := captureOutput(t, func() {
		if err := runBatch(t.Context(), urls, batchOptions{Schema: priceSchema(t), Format: "csv", Out: out, Concurrency: 8, Render: "static", Provider: "openai", Model: "gpt-4o-mini"}); err != nil {
			t.Errorf("batch csv: %v", err)
		}
	})
	if !strings.Contains(stderr, "errors=0") {
		t.Fatalf("batch csv stderr: %s", stderr)
	}
	f, err := os.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }() //nolint:errcheck // read-only
	rows, err := csv.NewReader(f).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 151 {
		t.Fatalf("csv rows = %d, want 151 (header + 150)", len(rows))
	}
	if h := strings.Join(rows[0], ","); h != "name,price" {
		t.Errorf("header = %q, want name,price (schema required first)", h)
	}
	col := map[string]int{}
	for i, c := range rows[0] {
		col[c] = i
	}
	if got := rows[1][col["name"]]; got != "'=cmd()" {
		t.Errorf("name cell = %q, want '=cmd() (defused)", got)
	}
	if got := rows[150][col["price"]]; got != "12.99" {
		t.Errorf("price cell = %q, want 12.99", got)
	}
}

// TestBatch_FormatSQLiteOut — rows land in the records table; a run with
// 0 records creates no --out file (the lazy contract).
func TestBatch_FormatSQLiteOut(t *testing.T) {
	testEnv(t, "cache.db")
	fakeLLM(t, `{"name":"Widget","price":12.99}`)
	_, urls := pageOrigin(t, 30)
	dbPath := filepath.Join(t.TempDir(), "b.db")
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	// runBatch opens its own DB from the config; point the config at it.
	t.Setenv("MAGPIE_CACHE_DB", dbPath)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := runBatch(t.Context(), urls, batchOptions{Schema: priceSchema(t), Format: "sqlite", Concurrency: 8, Render: "static", Provider: "openai", Model: "gpt-4o-mini"}); err != nil {
		t.Fatalf("batch sqlite: %v", err)
	}
	sdb, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sdb.Close() }() //nolint:errcheck // read-only
	var n int
	if err := sdb.QueryRow(`SELECT count(*) FROM records`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 30 {
		t.Errorf("records table has %d rows, want 30", n)
	}

	// 0 records: every URL fails → errors on stderr, no --out file.
	missing := make([]string, 5)
	for i := range missing {
		missing[i] = "file:///nonexistent-batch-" + itoaBatch(i) + ".html"
	}
	out := filepath.Join(t.TempDir(), "none.jsonl")
	_, stderr := captureOutput(t, func() {
		if err := runBatch(t.Context(), missing, batchOptions{Schema: priceSchema(t), Format: "jsonl", Out: out, Concurrency: 2, Render: "static", Provider: "openai", Model: "gpt-4o-mini"}); err != nil {
			t.Errorf("all-failing batch: %v (errors are data)", err)
		}
	})
	if !strings.Contains(stderr, "errors=5") {
		t.Errorf("stderr lacks the error tally: %s", stderr)
	}
	if _, serr := os.Stat(out); serr == nil {
		t.Errorf("a 0-record run created %s (the lazy --out contract forbids it)", out)
	}
}

// TestBatch_NewFlags — the parity flags are accepted; --header without a
// colon is a usage error with scrape's message; csv without --schema exits 2.
func TestBatch_NewFlags(t *testing.T) {
	testEnv(t, "cache.db")
	_, urls := pageOrigin(t, 2)
	resetGlobals()
	root := rootCmd()
	for _, args := range [][]string{
		{"batch", "--schema", priceSchema(t), "--vertical", "auto", "--header", "X: y", "--cdp-url", "ws://127.0.0.1:1/x", "--help"},
	} {
		captureOutput(t, func() {
			root.SetArgs(args)
			if err := root.Execute(); err != nil {
				t.Errorf("%v: %v", args, err)
			}
		})
	}
	err := runBatch(t.Context(), urls, batchOptions{Format: "jsonl", Concurrency: 2, Headers: []string{"no-colon"}})
	if codeOf(err) != 2 || !strings.Contains(err.Error(), `must be "Name: value"`) {
		t.Errorf("colonless header: exit=%d err=%v, want 2 with scrape's message", codeOf(err), err)
	}
	err = runBatch(t.Context(), urls, batchOptions{Format: "csv", Concurrency: 2})
	if codeOf(err) != 2 || !strings.Contains(err.Error(), "needs --schema") {
		t.Errorf("csv without schema: exit=%d err=%v, want 2", codeOf(err), err)
	}
	err = runBatch(t.Context(), urls, batchOptions{Format: "xml", Concurrency: 2})
	if codeOf(err) != 2 || !strings.Contains(err.Error(), "jsonl|json|csv|sqlite") {
		t.Errorf("bad format: exit=%d err=%v, want 2 naming the set", codeOf(err), err)
	}
}

// TestBatch_ProfileHelpFixed — --profile's help names scrape's 7-profile
// set (it passed through unchanged; the help used to say 3).
func TestBatch_ProfileHelpFixed(t *testing.T) {
	resetGlobals()
	root := rootCmd()
	var batch *cobra.Command
	for _, c := range root.Commands() {
		if c.Name() == "batch" {
			batch = c
		}
	}
	h := batch.Flags().Lookup("profile").Usage
	for _, p := range []string{"safari", "edge", "ios", "chrome_android"} {
		if !strings.Contains(h, p) {
			t.Errorf("--profile help lacks %q: %s", p, h)
		}
	}
}
