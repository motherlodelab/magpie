package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/motherlodelab/magpie/store"
)

// TestProjectFlag_TagsRunAndStats (US-T10-1) verifies the root --project flag
// tags runs in cache.db across scrape, crawl, batch, and research, scopes
// activity/spend rollups, and leaves project_id empty when omitted.
func TestProjectFlag_TagsRunAndStats(t *testing.T) {
	t.Cleanup(resetGlobals)
	dbPath := testEnv(t, "cache.db")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, crawlPageHTML()) //nolint:errcheck // local httptest fixture
	}))
	t.Cleanup(srv.Close)

	// 1. scrape with --project acme tags the run.
	if _, stderr, err := runRoot(t, "--project", "acme", "scrape", "--render", "static", srv.URL+"/tagged"); err != nil {
		t.Fatalf("scrape --project acme: %v\nstderr:\n%s", err, stderr)
	}

	// 2. scrape omitting --project leaves project_id == "".
	if _, stderr, err := runRoot(t, "scrape", "--render", "static", srv.URL+"/untagged"); err != nil {
		t.Fatalf("scrape without --project: %v\nstderr:\n%s", err, stderr)
	}

	// 3. crawl --corpus with --project acme tags the crawl run.
	crawlOut := filepath.Join(t.TempDir(), "crawl.jsonl")
	if _, stderr, err := runRoot(t, "--project", "acme", "crawl", "--corpus", "--no-sitemap",
		"--ignore-robots", "--max-pages", "1", "--max-depth", "0", "--out", crawlOut, srv.URL+"/seed"); err != nil {
		t.Fatalf("crawl --project acme: %v\nstderr:\n%s", err, stderr)
	}

	// 4. batch with --project acme tags every batch URL run without changing output format.
	batchOut := filepath.Join(t.TempDir(), "batch.jsonl")
	if _, stderr, err := runRoot(t, "--project", "acme", "batch", "--render", "static",
		"--out", batchOut, srv.URL+"/b1", srv.URL+"/b2"); err != nil {
		t.Fatalf("batch --project acme: %v\nstderr:\n%s", err, stderr)
	}
	batchRaw := string(mustRead(t, batchOut))
	if strings.Contains(batchRaw, "run_id") || strings.Contains(batchRaw, "RunID") {
		t.Errorf("batch output leaked run_id field:\n%s", batchRaw)
	}

	// 5. research with --project acme tags the research run and attributes its LLM spend.
	corpusDir := t.TempDir()
	const quote = "Local project corpus measured 42 percent faster turnaround"
	if err := os.WriteFile(filepath.Join(corpusDir, "note.md"), []byte("# Note\n\n"+quote+" in Q4.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	searx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"results":[]}`) //nolint:errcheck // local httptest fixture
	}))
	t.Cleanup(searx.Close)
	t.Setenv("MAGPIE_SEARXNG_URL", searx.URL)
	t.Setenv("MAGPIE_OPENAI_API_KEY", "test-key")
	newTaskProvider(t, func(task, body string) string {
		switch task {
		case "plan":
			return `{"brief":"Check turnaround.","angles":[{"question":"What turnaround improvement was measured?","queries":["turnaround improvement"]}]}`
		case "extract":
			if strings.Contains(body, quote) {
				return `{"facts":[{"claim":"Turnaround improved 42%.","quote":"` + quote + `","published":"","confidence":0.9,"pivotal":false,"counter_query":""}],"gaps":[],"stance":"none"}`
			}
			return `{"facts":[],"gaps":[],"stance":"none"}`
		case "judge":
			id := regexp.MustCompile(`(f\d+) \| `).FindStringSubmatch(body)
			return `{"verdicts":[{"id":"` + id[1] + `","verdict":"supported","claim":"","reason":"stated"}]}`
		case "replan":
			return `{"done":true,"reason":"answered","angles":[]}`
		case "write":
			id := regexp.MustCompile(`\[(f\d+)\] verified`).FindStringSubmatch(body)
			return "Turnaround improved 42% [" + id[1] + "]."
		}
		return "{}"
	})
	if _, stderr, err := runRoot(t, "--project", "acme", "research", "--yes", "--json",
		"--search-provider", "searxng", "--effort", "quick",
		"--provider", "openai", "--model", "gpt-4o-mini",
		"--corpus-dir", corpusDir, "What turnaround improvement was measured?"); err != nil {
		t.Fatalf("research --project acme: %v\nstderr:\n%s", err, stderr)
	}

	// Verify store state: runs, activity, and provider spend are accurately scoped.
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() {
		if cerr := db.Close(); cerr != nil {
			t.Errorf("close db: %v", cerr)
		}
	})

	acmeRuns, err := db.ListRunsByProject(0, "acme")
	if err != nil {
		t.Fatalf("ListRunsByProject(acme): %v", err)
	}
	// Expected acme runs: 1 scrape + 1 crawl + 2 batch scrapes + 1 research = 5.
	if len(acmeRuns) != 5 {
		t.Fatalf("acme runs = %d (%+v), want 5 (scrape + crawl + 2 batch + research)", len(acmeRuns), acmeRuns)
	}
	cmds := map[string]int{}
	for _, r := range acmeRuns {
		if r.ProjectID != "acme" {
			t.Errorf("acme run %s ProjectID = %q, want acme", r.RunID, r.ProjectID)
		}
		cmds[r.Command]++
	}
	if cmds["scrape"] != 3 || cmds["crawl"] != 1 || cmds["research"] != 1 {
		t.Errorf("acme command counts = %v, want scrape=3 crawl=1 research=1", cmds)
	}

	unassignedRuns, err := db.ListRunsByProject(0, store.UnassignedProjectID)
	if err != nil {
		t.Fatalf("ListRunsByProject(unassigned): %v", err)
	}
	if len(unassignedRuns) != 1 || unassignedRuns[0].Command != "scrape" || unassignedRuns[0].ProjectID != "" {
		t.Errorf("unassigned runs = %+v, want 1 untagged scrape run", unassignedRuns)
	}

	since := time.Now().UTC().Add(-time.Hour)
	acmeSpend, err := db.SpendByProviderByProject(since, "acme")
	if err != nil {
		t.Fatalf("SpendByProviderByProject(acme): %v", err)
	}
	if len(acmeSpend) != 1 || acmeSpend[0].Provider != "openai" || acmeSpend[0].Calls == 0 {
		t.Errorf("acme spend = %+v, want non-zero openai calls from research", acmeSpend)
	}
	unSpend, err := db.SpendByProviderByProject(since, store.UnassignedProjectID)
	if err != nil {
		t.Fatalf("SpendByProviderByProject(unassigned): %v", err)
	}
	if len(unSpend) != 0 {
		t.Errorf("unassigned spend = %+v, want empty", unSpend)
	}
}
