package cli

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/research"
	"github.com/motherlodelab/magpie/store"
)

// taskProvider is an OpenAI-shaped fake that answers by the "TASK: <name>"
// tag each research instruction block carries (the request body has it in
// the system prompt for the writer, after the material for the rest).
type taskProvider struct {
	mu    sync.Mutex
	tasks []string
}

var taskTag = regexp.MustCompile(`TASK: (\w+)`)

func newTaskProvider(t *testing.T, answer func(task, body string) string) *taskProvider {
	t.Helper()
	t.Setenv("MAGPIE_ANTHROPIC_API_KEY", "")
	tp := &taskProvider{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body) //nolint:errcheck // test fake
		task := ""
		if m := taskTag.FindStringSubmatch(string(b)); m != nil {
			task = m[1]
		}
		tp.mu.Lock()
		tp.tasks = append(tp.tasks, task)
		tp.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, openAIEnvelope(answer(task, string(b)))) //nolint:errcheck // test fake
	}))
	t.Cleanup(srv.Close)
	t.Setenv("MAGPIE_BASE_URL", srv.URL)
	return tp
}

func (tp *taskProvider) calls() []string {
	tp.mu.Lock()
	defer tp.mu.Unlock()
	return append([]string(nil), tp.tasks...)
}

// researchPage is a static, browser-free fixture page.
func researchPage(t *testing.T, para string) string {
	t.Helper()
	var b strings.Builder
	b.WriteString("<!doctype html><html><head><title>Fixture</title></head><body><article><h1>Fixture</h1><p>" + para + "</p>")
	for i := range 6 {
		fmt.Fprintf(&b, "<p>Background paragraph %d explains the survey method, the sample size and how respondents were chosen across regions.</p>", i)
	}
	b.WriteString(`</article><footer><a href="/a">About</a> <a href="/h">Help</a> <a href="/p">Privacy</a></footer></body></html>`)
	if s, _ := fetch.ScoreJSRequired([]byte(b.String()), http.Header{"Content-Type": {"text/html"}}); fetch.NeedsBrowser(s) {
		t.Fatalf("fixture would launch Chrome (JS score %d)", s)
	}
	return b.String()
}

func runRoot(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	resetGlobals()
	stdout, stderr = captureOutput(t, func() {
		root := rootCmd()
		root.SetArgs(args)
		_, err = executeFor(root) // the process edge: the error reaches stderr once
	})
	return stdout, stderr, err
}

// TestResearchCmd_Validation: every misconfiguration is refused before any
// spend — on the existing exit codes, with zero requests at the model.
func TestResearchCmd_Validation(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		pipe bool // stdin is a pipe, not a terminal
		key  bool
		want int
		msg  string
	}{
		{"bad effort", []string{"--effort", "max"}, false, true, 2, "effort"},
		{"bad date", []string{"--from", "2026-13-01"}, false, true, 2, "--from"},
		{"from after to", []string{"--from", "2026-02-01", "--to", "2026-01-01"}, false, true, 2, "sources.from"},
		{"unknown search backend", []string{"--search-provider", "bing"}, false, true, 2, "search"},
		{"unknown export format", []string{"--export", "rtf"}, false, true, 2, "rtf"},
		{"export and json conflict", []string{"--export", "md", "--json"}, false, true, 2, "--export"},
		{"no --yes without a terminal", nil, true, true, 2, "--yes is required"},
		{"missing key", nil, false, false, 7, "missing API key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testEnv(t, "cache.db")
			tp := newTaskProvider(t, func(string, string) string { return "{}" })
			key := ""
			if tc.key {
				key = "test-key"
			}
			t.Setenv("MAGPIE_OPENAI_API_KEY", key)
			if tc.pipe {
				r, w, err := os.Pipe()
				if err != nil {
					t.Fatal(err)
				}
				old := os.Stdin
				os.Stdin = r
				t.Cleanup(func() { os.Stdin = old; _ = r.Close(); _ = w.Close() }) //nolint:errcheck // test cleanup
			} else {
				tc.args = append(tc.args, "--yes")
			}
			args := append([]string{"research", "--provider", "openai", "--search-provider", "duckduckgo"}, tc.args...)
			_, _, err := runRoot(t, append(args, "what changed?")...)
			if got := codeOf(err); got != tc.want || err == nil || !strings.Contains(err.Error(), tc.msg) {
				t.Errorf("exit %d (%v), want %d naming %q", got, err, tc.want, tc.msg)
			}
			if n := len(tp.calls()); n != 0 {
				t.Errorf("a refused run made %d model requests", n)
			}
		})
	}
}

func TestResearchCmd_Happy(t *testing.T) {
	testEnv(t, "cache.db")
	const quote = "The alpha index rose 12 percent in 2025"
	pages := map[string]string{
		"/alpha": researchPage(t, quote+" across all surveyed regions, the annual report found."),
		"/beta":  researchPage(t, "Nothing here bears on the question, though the page is long enough to read."),
	}
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, pages[r.URL.Path]) //nolint:errcheck // test server
	}))
	t.Cleanup(site.Close)
	searx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `{"results":[{"title":"a","url":"%s/alpha","content":""},{"title":"b","url":"%s/beta","content":""}]}`, site.URL, site.URL) //nolint:errcheck // test server
	}))
	t.Cleanup(searx.Close)
	t.Setenv("MAGPIE_SEARXNG_URL", searx.URL)

	tp := newTaskProvider(t, func(task, body string) string {
		switch task {
		case "plan":
			return `{"brief":"How the alpha index moved.","angles":[{"question":"How did the alpha index move?","queries":["alpha index"]}]}`
		case "extract":
			if strings.Contains(body, site.URL+"/alpha") {
				return `{"facts":[{"claim":"The alpha index rose 12% in 2025.","quote":"` + quote + `","published":"","confidence":0.9,"pivotal":false,"counter_query":""}],"gaps":[],"stance":"none"}`
			}
			return `{"facts":[],"gaps":[],"stance":"none"}`
		case "judge":
			id := regexp.MustCompile(`(f\d+) \| `).FindStringSubmatch(body)
			return `{"verdicts":[{"id":"` + id[1] + `","verdict":"supported","claim":"","reason":"stated"}]}`
		case "replan":
			return `{"done":true,"reason":"answered","angles":[]}`
		case "write":
			id := regexp.MustCompile(`\[(f\d+)\] verified`).FindStringSubmatch(body)
			return "The alpha index rose 12% in 2025 [" + id[1] + "]."
		}
		return "{}"
	})
	t.Setenv("MAGPIE_OPENAI_API_KEY", "test-key")

	stdout, stderr, err := runRoot(t, "research", "--yes", "--json", "--search-provider", "searxng", "--effort", "quick",
		"--provider", "openai", "--model", "gpt-4o-mini", "How did the alpha index move in 2025?")
	if err != nil {
		t.Fatalf("research: %v\nstderr:\n%s", err, stderr)
	}
	var rep research.Report
	if err := json.Unmarshal([]byte(stdout), &rep); err != nil {
		t.Fatalf("stdout is not a Report: %v\n%s", err, stdout)
	}
	if rep.Status != "done" || len(rep.Cited) != 1 || !strings.Contains(rep.Markdown, site.URL+"/alpha") {
		t.Errorf("report = %s, cited %v:\n%s", rep.Status, rep.Cited, rep.Markdown)
	}
	est, search := strings.Index(stderr, "estimate:"), strings.Index(stderr, "search ")
	if est < 0 || search < 0 || est > search {
		t.Errorf("stderr must print the estimate before the first search:\n%s", stderr)
	}
	if calls := tp.calls(); !strings.Contains(strings.Join(calls, " "), "write") {
		t.Errorf("model tasks = %v, want a write", calls)
	}
}

func TestResearchCmd_MatrixAndExport(t *testing.T) {
	testEnv(t, "cache.db")
	const quote = "The alpha index rose 12 percent in 2025"
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, researchPage(t, quote+" across all surveyed regions, the annual report found.")) //nolint:errcheck // test server
	}))
	t.Cleanup(site.Close)
	searx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `{"results":[{"title":"a","url":"%s/alpha","content":""}]}`, site.URL) //nolint:errcheck // test server
	}))
	t.Cleanup(searx.Close)
	t.Setenv("MAGPIE_SEARXNG_URL", searx.URL)
	t.Setenv("MAGPIE_OPENAI_API_KEY", "test-key")

	newTaskProvider(t, func(task, body string) string {
		switch task {
		case "plan":
			return `{"brief":"Compare options.","angles":[{"question":"How did alpha move?","queries":["alpha index"]}]}`
		case "extract":
			return `{"facts":[{"claim":"The alpha index rose 12% in 2025.","quote":"` + quote + `","published":"2025-12-01","confidence":0.9,"pivotal":false,"counter_query":""}],"gaps":[],"stance":"none"}`
		case "judge":
			id := regexp.MustCompile(`(f\d+) \| `).FindStringSubmatch(body)
			return `{"verdicts":[{"id":"` + id[1] + `","verdict":"supported","claim":"","reason":"stated"}]}`
		case "replan":
			return `{"done":true,"reason":"answered","angles":[]}`
		case "write":
			id := regexp.MustCompile(`\[(f\d+)\] verified`).FindStringSubmatch(body)
			return "Alpha rose 12% [" + id[1] + "]."
		case "matrix":
			id := regexp.MustCompile(`\[(f\d+)\] verified`).FindStringSubmatch(body)
			return `{"rows":[{"option":"Alpha","cells":[{"column":"Growth","text":"12% in 2025","facts":["` + id[1] + `"]},{"column":"Pricing","text":"","facts":[]}]}]}`
		}
		return "{}"
	})

	dir := t.TempDir()
	risPath := filepath.Join(dir, "report.ris")
	_, stderr, err := runRoot(t, "research", "--yes", "--effort", "quick",
		"--search-provider", "searxng", "--provider", "openai", "--model", "gpt-4o-mini",
		"--matrix", "Growth", "--matrix", "Pricing",
		"--export", "ris", "--out", risPath,
		"Compare Alpha options")
	if err != nil {
		t.Fatalf("research --export ris: %v\nstderr:\n%s", err, stderr)
	}
	risBytes, err := os.ReadFile(risPath)
	if err != nil {
		t.Fatalf("read ris: %v", err)
	}
	if s := string(risBytes); !strings.Contains(s, "TY  - ELEC") || !strings.Contains(s, "ER  - ") || !strings.Contains(s, site.URL+"/alpha") {
		t.Errorf("ris output unexpected:\n%s", s)
	}

	docxPath := filepath.Join(dir, "report.docx")
	_, stderr, err = runRoot(t, "research", "--yes", "--effort", "quick",
		"--search-provider", "searxng", "--provider", "openai", "--model", "gpt-4o-mini",
		"--matrix", "Growth,Pricing",
		"--export", "docx", "--out", docxPath,
		"Compare Alpha options")
	if err != nil {
		t.Fatalf("research --export docx: %v\nstderr:\n%s", err, stderr)
	}
	docxBytes, err := os.ReadFile(docxPath)
	if err != nil {
		t.Fatalf("read docx: %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(docxBytes), int64(len(docxBytes)))
	if err != nil {
		t.Fatalf("open docx zip: %v", err)
	}
	foundDoc := false
	for _, f := range zr.File {
		if f.Name == "word/document.xml" {
			foundDoc = true
		}
	}
	if !foundDoc {
		t.Errorf("docx missing word/document.xml")
	}

	stdout, stderr, err := runRoot(t, "research", "--yes", "--json", "--effort", "quick",
		"--search-provider", "searxng", "--provider", "openai", "--model", "gpt-4o-mini",
		"--matrix", "Growth,Pricing",
		"Compare Alpha options")
	if err != nil {
		t.Fatalf("research --matrix --json: %v\nstderr:\n%s", err, stderr)
	}
	var rep research.Report
	if err := json.Unmarshal([]byte(stdout), &rep); err != nil {
		t.Fatalf("unmarshal Report: %v\n%s", err, stdout)
	}
	if rep.Matrix == nil || !slices.Equal(rep.Matrix.Columns, []string{"Growth", "Pricing"}) {
		t.Errorf("Matrix = %+v, want columns [Growth Pricing]", rep.Matrix)
	}
}

// TestApprovePlan: a Ctrl-C while the plan was drafted or at the prompt
// declines it; --yes or "y" runs it (review of #60: the prompt must not
// turn a Ctrl-C into write-now).
func TestApprovePlan(t *testing.T) {
	plan := research.Plan{Brief: "b", Angles: []research.Angle{{Question: "q", Queries: []string{"q"}}}}
	interrupted := func() chan os.Signal {
		sig := make(chan os.Signal, 1)
		sig <- os.Interrupt
		return sig
	}
	stdin := func(t *testing.T, input string) {
		t.Helper()
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		if input != "" {
			if _, err := io.WriteString(w, input); err != nil {
				t.Fatal(err)
			}
		}
		old := os.Stdin
		os.Stdin = r
		t.Cleanup(func() { os.Stdin = old; _ = w.Close(); _ = r.Close() }) //nolint:errcheck // test cleanup
	}
	for _, tc := range []struct {
		name  string
		yes   bool
		input string
		sig   chan os.Signal
		run   bool
	}{
		{"--yes", true, "", make(chan os.Signal, 1), true},
		{"Ctrl-C while drafting, --yes", true, "", interrupted(), false},
		{"y at the prompt", false, "y\n", make(chan os.Signal, 1), true},
		{"no at the prompt", false, "n\n", make(chan os.Signal, 1), false},
		{"Ctrl-C at the prompt", false, "", interrupted(), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stdin(t, tc.input)
			var err error
			captureOutput(t, func() { _, err = approvePlan(plan, tc.yes, tc.sig) })
			if ran := err == nil; ran != tc.run || (err != nil && !errors.Is(err, errDeclined)) {
				t.Errorf("approvePlan = %v, want run %v (else errDeclined)", err, tc.run)
			}
		})
	}
}

func TestResearchCmd_CorpusAndFromRun(t *testing.T) {
	t.Run("missing corpus-dir exits 2", func(t *testing.T) {
		testEnv(t, "cache.db")
		tp := newTaskProvider(t, func(string, string) string { return "{}" })
		t.Setenv("MAGPIE_OPENAI_API_KEY", "test-key")
		missing := filepath.Join(t.TempDir(), "nope")
		_, _, err := runRoot(t, "research", "--yes", "--provider", "openai", "--search-provider", "duckduckgo",
			"--corpus-dir", missing, "what changed?")
		if got := codeOf(err); got != 2 || err == nil || !strings.Contains(err.Error(), "corpus") {
			t.Errorf("exit %d (%v), want 2 naming corpus", got, err)
		}
		if len(tp.calls()) != 0 {
			t.Errorf("made %d model requests on bad --corpus-dir", len(tp.calls()))
		}
	})

	t.Run("unknown from-run errors naming id", func(t *testing.T) {
		testEnv(t, "cache.db")
		tp := newTaskProvider(t, func(string, string) string { return "{}" })
		t.Setenv("MAGPIE_OPENAI_API_KEY", "test-key")
		_, _, err := runRoot(t, "research", "--yes", "--provider", "openai", "--search-provider", "duckduckgo",
			"--from-run", "ghost-run-99", "what changed?")
		if err == nil || !strings.Contains(err.Error(), "ghost-run-99") {
			t.Errorf("err = %v, want error naming ghost-run-99", err)
		}
		if len(tp.calls()) != 0 {
			t.Errorf("made %d model requests on unknown --from-run", len(tp.calls()))
		}
	})

	t.Run("repeatable corpus-dir grounds report", func(t *testing.T) {
		testEnv(t, "cache.db")
		dirA := t.TempDir()
		dirB := t.TempDir()
		const quote = "Local CLI corpus recorded 31 percent throughput growth"
		if err := os.WriteFile(filepath.Join(dirA, "a.md"), []byte("# Notes A\n\n"+quote+" in 2025.\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dirB, "b.md"), []byte("# Notes B\n\nSupplementary benchmark notes.\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		badZip := filepath.Join(dirB, "extra.zip")
		if err := os.WriteFile(badZip, []byte("PK\x03\x04not-a-doc"), 0o600); err != nil {
			t.Fatal(err)
		}

		searx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"results":[]}`) //nolint:errcheck // test server
		}))
		t.Cleanup(searx.Close)
		t.Setenv("MAGPIE_SEARXNG_URL", searx.URL)

		newTaskProvider(t, func(task, body string) string {
			switch task {
			case "plan":
				return `{"brief":"Review throughput growth.","angles":[{"question":"What throughput growth was recorded?","queries":["throughput growth"]}]}`
			case "extract":
				if strings.Contains(body, quote) {
					return `{"facts":[{"claim":"Throughput grew 31% in 2025.","quote":"` + quote + `","published":"","confidence":0.9,"pivotal":false,"counter_query":""}],"gaps":[],"stance":"none"}`
				}
				return `{"facts":[],"gaps":[],"stance":"none"}`
			case "judge":
				id := regexp.MustCompile(`(f\d+) \| `).FindStringSubmatch(body)
				return `{"verdicts":[{"id":"` + id[1] + `","verdict":"supported","claim":"","reason":"stated"}]}`
			case "replan":
				return `{"done":true,"reason":"answered","angles":[]}`
			case "write":
				id := regexp.MustCompile(`\[(f\d+)\] verified`).FindStringSubmatch(body)
				return "Throughput grew 31% [" + id[1] + "]."
			}
			return "{}"
		})
		t.Setenv("MAGPIE_OPENAI_API_KEY", "test-key")

		stdout, stderr, err := runRoot(t, "research", "--yes", "--json", "--search-provider", "searxng", "--effort", "quick",
			"--provider", "openai", "--model", "gpt-4o-mini",
			"--corpus-dir", dirA, "--corpus-dir", dirB, "What throughput growth was recorded?")
		if err != nil {
			t.Fatalf("research --corpus-dir: %v\nstderr:\n%s", err, stderr)
		}
		var rep research.Report
		if err := json.Unmarshal([]byte(stdout), &rep); err != nil {
			t.Fatalf("unmarshal report: %v\n%s", err, stdout)
		}
		if rep.Status != "done" || rep.Plan.Local != 2 {
			t.Errorf("status=%q local=%d, want done / 2", rep.Status, rep.Plan.Local)
		}
		if !strings.Contains(rep.Markdown, "file://") {
			t.Errorf("report missing file:// citation:\n%s", rep.Markdown)
		}
		if !slices.Contains(rep.UnreadableLocal, badZip) {
			t.Errorf("UnreadableLocal = %v, want %q", rep.UnreadableLocal, badZip)
		}
	})
}

func TestResearchCLI_FailurePrintsRunID(t *testing.T) {
	testEnv(t, "cache.db")
	const quote = "The alpha index rose 12 percent in 2025"
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, researchPage(t, quote+" across all surveyed regions, the annual report found.")) //nolint:errcheck // test server
	}))
	t.Cleanup(site.Close)
	searx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"results":[{"title":"a","url":"%s/alpha","content":""}]}`, site.URL) //nolint:errcheck // test server
	}))
	t.Cleanup(searx.Close)
	t.Setenv("MAGPIE_SEARXNG_URL", searx.URL)
	t.Setenv("MAGPIE_OPENAI_API_KEY", "test-key")

	// Writer fails with HTTP 500 to simulate a provider timeout/error after facts are stored.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body) //nolint:errcheck // test fake
		body := string(b)
		task := ""
		if m := taskTag.FindStringSubmatch(body); m != nil {
			task = m[1]
		}
		if task == "write" {
			http.Error(w, "upstream timeout", http.StatusGatewayTimeout)
			return
		}
		var out string
		switch task {
		case "plan":
			out = `{"brief":"How the alpha index moved.","angles":[{"question":"How did alpha move?","queries":["alpha index"]}]}`
		case "extract":
			out = `{"facts":[{"claim":"The alpha index rose 12% in 2025.","quote":"` + quote + `","published":"","confidence":0.9,"pivotal":false,"counter_query":""}],"gaps":[],"stance":"none"}`
		case "judge":
			id := regexp.MustCompile(`(f\d+) \| `).FindStringSubmatch(body)
			out = `{"verdicts":[{"id":"` + id[1] + `","verdict":"supported","claim":"","reason":"stated"}]}`
		case "replan":
			out = `{"done":true,"reason":"answered","angles":[]}`
		default:
			out = "{}"
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, openAIEnvelope(out)) //nolint:errcheck // test fake
	}))
	t.Cleanup(srv.Close)
	t.Setenv("MAGPIE_BASE_URL", srv.URL)

	_, stderr, err := runRoot(t, "research", "--yes", "--effort", "quick",
		"--search-provider", "searxng", "--provider", "openai", "--model", "gpt-4o-mini",
		"How did the alpha index move?")
	if err == nil {
		t.Fatalf("expected failure when writer fails, got nil")
	}
	m := regexp.MustCompile(`run_id=(\S+)`).FindStringSubmatch(stderr)
	if m == nil {
		t.Fatalf("stderr missing run_id=... on failure:\n%s", stderr)
	}
	if !strings.Contains(stderr, "--resume "+m[1]) {
		t.Errorf("stderr missing resume hint for %s:\n%s", m[1], stderr)
	}
}

func TestResearchCLI_ResumeCompletesWithoutRefetch(t *testing.T) {
	dbPath := testEnv(t, "cache.db")
	const quote = "The alpha index rose 12 percent in 2025"

	var fetchCount atomic.Int32
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fetchCount.Add(1)
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, researchPage(t, quote+" across all surveyed regions, the annual report found.")) //nolint:errcheck // test server
	}))
	t.Cleanup(site.Close)
	searx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"results":[{"title":"a","url":"%s/alpha","content":""}]}`, site.URL) //nolint:errcheck // test server
	}))
	t.Cleanup(searx.Close)
	t.Setenv("MAGPIE_SEARXNG_URL", searx.URL)
	t.Setenv("MAGPIE_OPENAI_API_KEY", "test-key")

	// Seed a failed run directly in cache.db with plan, done crawl_url, snapshot, and verified fact.
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	const runID = "resume-test-1"
	pageURL := site.URL + "/alpha"
	if err := db.BeginRun(runID, "research"); err != nil {
		t.Fatal(err)
	}
	planJSON := `{"brief":"How alpha moved.","angles":[{"question":"How did alpha move?","queries":["alpha index"]}]}`
	optsJSON := `{"provider":"openai","model":"gpt-4o-mini","max_cost_usd":1,"effort":"quick","search":["searxng"]}`
	if err := db.PutResearchRun(store.ResearchRun{
		RunID: runID, Question: "How did the alpha index move?", Plan: planJSON, Options: optsJSON,
	}); err != nil {
		t.Fatal(err)
	}
	checkedAt, err := db.RecordSnapshot(pageURL, quote+" across all surveyed regions.")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Enqueue(runID, []string{pageURL}, 0); err != nil {
		t.Fatal(err)
	}
	if err := db.MarkDone(runID, store.URLHash(pageURL)); err != nil {
		t.Fatal(err)
	}
	ids, err := db.PutFacts(runID, []store.Fact{{
		Claim: "The alpha index rose 12% in 2025.", Quote: quote,
		URL: pageURL, CheckedAt: checkedAt, Confidence: 0.9,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetFactStatus(runID, ids[0], "verified", ""); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishResearchRun(runID, "failed", ""); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishRun(runID, 1, 0, "error"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	var extractCount, writeCount atomic.Int32
	newTaskProvider(t, func(task, body string) string {
		switch task {
		case "extract":
			extractCount.Add(1)
			return `{"facts":[],"gaps":[],"stance":"none"}`
		case "replan":
			return `{"done":true,"reason":"answered","angles":[]}`
		case "write":
			writeCount.Add(1)
			id := regexp.MustCompile(`\[(f\d+)\] verified`).FindStringSubmatch(body)
			return "The alpha index rose 12% in 2025 [" + id[1] + "]."
		}
		return "{}"
	})

	// Also prove non-TTY stdin without --yes succeeds on --resume.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdin
	os.Stdin = r
	t.Cleanup(func() { os.Stdin = old; _ = r.Close(); _ = w.Close() }) //nolint:errcheck // test cleanup

	stdout, stderr, err := runRoot(t, "research", "--json", "--resume", runID)
	if err != nil {
		t.Fatalf("research --resume: %v\nstderr:\n%s", err, stderr)
	}
	var rep research.Report
	if err := json.Unmarshal([]byte(stdout), &rep); err != nil {
		t.Fatalf("unmarshal report: %v\n%s", err, stdout)
	}
	if rep.Status != "done" || len(rep.Cited) != 1 || !strings.Contains(rep.Markdown, pageURL) {
		t.Errorf("resumed report = status %q cited %v:\n%s", rep.Status, rep.Cited, rep.Markdown)
	}
	if got := fetchCount.Load(); got != 0 {
		t.Errorf("fetchCount = %d, want 0 (page already done)", got)
	}
	if got := extractCount.Load(); got != 0 {
		t.Errorf("extractCount = %d, want 0", got)
	}
	if got := writeCount.Load(); got != 1 {
		t.Errorf("writeCount = %d, want 1", got)
	}
}

func TestResearchCLI_ResumeValidation(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want int
		msg  string
	}{
		{"resume with question", []string{"research", "--resume", "run-1", "some question"}, 2, "--resume"},
		{"neither question nor resume", []string{"research"}, 2, "required"},
		{"nonexistent run id", []string{"research", "--resume", "no-such-run-404"}, 2, "not found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dbPath := testEnv(t, "cache.db")
			tp := newTaskProvider(t, func(string, string) string { return "{}" })
			t.Setenv("MAGPIE_OPENAI_API_KEY", "test-key")
			_, _, err := runRoot(t, tc.args...)
			if got := codeOf(err); got != tc.want || err == nil || !strings.Contains(err.Error(), tc.msg) {
				t.Errorf("exit %d (%v), want %d naming %q", got, err, tc.want, tc.msg)
			}
			if n := len(tp.calls()); n != 0 {
				t.Errorf("refused call made %d model requests", n)
			}
			// Verify nonexistent resume never creates a fresh run row.
			if tc.name == "nonexistent run id" {
				db, err := store.Open(dbPath)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = db.Close() }() //nolint:errcheck // test cleanup
				if _, err := db.GetResearchRun("no-such-run-404"); err == nil {
					t.Errorf("nonexistent --resume unexpectedly created a run row")
				}
			}
		})
	}
}

func TestResearchCLI_ResumeAlreadyDone(t *testing.T) {
	dbPath := testEnv(t, "cache.db")
	tp := newTaskProvider(t, func(string, string) string { return "{}" })
	t.Setenv("MAGPIE_OPENAI_API_KEY", "test-key")

	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	const runID = "done-run-1"
	if err := db.BeginRun(runID, "research"); err != nil {
		t.Fatal(err)
	}
	if err := db.PutResearchRun(store.ResearchRun{
		RunID: runID, Question: "Q?", Plan: `{"brief":"b","angles":[]}`, Options: `{"provider":"openai","model":"gpt-4o-mini","max_cost_usd":1,"effort":"quick"}`,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishResearchRun(runID, "done", "# Stored Report\n\nAlready finished.\n"); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishRun(runID, 1, 0, "finished"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	stdout, stderr, err := runRoot(t, "research", "--resume", runID)
	if err != nil {
		t.Fatalf("resume already-done: %v\nstderr:\n%s", err, stderr)
	}
	if !strings.Contains(stdout, "Already finished.") {
		t.Errorf("stdout = %q, want stored report", stdout)
	}
	if !strings.Contains(stderr, "resumed=already_done") {
		t.Errorf("stderr = %q, want resumed=already_done", stderr)
	}
	if n := len(tp.calls()); n != 0 {
		t.Errorf("already-done resume made %d LLM calls, want 0", n)
	}
}
