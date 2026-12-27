package cli

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
)

// US-R1: a recipe does exactly what the flags do. Per kind, the same
// fixture is driven twice — once through the command's flags, once through
// `magpie run` on the equivalent recipe — each in a fresh environment
// (own cache DB, own fakes), and the two stdouts must be byte-equal, with
// the same exit code and the same number of fixture requests. The expected
// bytes are never written by hand: the flags run's output IS the oracle.

// runMode is one half of a parity check: the per-run setup, then either
// the flags or the recipe. Returns stdout, the exit code and the fixture
// hits the run caused.
type runMode struct {
	setup  func(t *testing.T) // env + fakes, inside the subtest (t.Setenv scoped to it)
	before func() int32       // fixture counter before the run
	after  func() int32       // … and after
}

func runFlagsMode(t *testing.T, m runMode, args ...string) (stdout string, code int, hits int32) {
	t.Run("flags", func(t *testing.T) {
		m.setup(t)
		b := m.before()
		resetGlobals()
		var err error
		stdout, _, err = runRoot(t, args...)
		code = codeOf(err)
		if err != nil && code != 0 {
			t.Fatalf("flags run: exit %d: %v", code, err)
		}
		hits = m.after() - b
	})
	return stdout, code, hits
}

func runRecipeMode(t *testing.T, m runMode, doc string, extra ...string) (stdout string, code int, hits int32) {
	t.Run("recipe", func(t *testing.T) {
		m.setup(t)
		b := m.before()
		resetGlobals()
		var err error
		stdout, _, err = runRecipeRoot(t, writeRecipe(t, t.TempDir(), "recipe.yaml", doc), extra...)
		code = codeOf(err)
		if err != nil && code != 0 {
			t.Fatalf("recipe run: exit %d: %v", code, err)
		}
		hits = m.after() - b
	})
	return stdout, code, hits
}

// assertIdentical is the US-R1 contract: byte-equal stdout, same exit code,
// same fixture traffic — and never vacuous (both outputs non-empty unless
// silentByDesign).
func assertIdentical(t *testing.T, kind string, flags, recipe runOutcome) {
	t.Helper()
	if flags.stdout != recipe.stdout {
		t.Errorf("%s: stdout differs between the flags run and the recipe run.\n--- flags (%d bytes) ---\n%s\n--- recipe (%d bytes) ---\n%s",
			kind, len(flags.stdout), flags.stdout, len(recipe.stdout), recipe.stdout)
	}
	if flags.code != recipe.code {
		t.Errorf("%s: exit flags %d, recipe %d", kind, flags.code, recipe.code)
	}
	if flags.hits == 0 {
		t.Errorf("%s: the flags run never reached the fixture — the comparison would be vacuous", kind)
	}
	if flags.hits != recipe.hits {
		t.Errorf("%s: fixture requests flags %d, recipe %d", kind, flags.hits, recipe.hits)
	}
}

type runOutcome struct {
	stdout string
	code   int
	hits   int32
}

func TestRun_ScrapeMatchesFlags(t *testing.T) {
	site := newRecipeSite(t, 1)
	page := strings.TrimSuffix(site.url, "/") + "/p0"
	schema := priceSchema(t)
	for _, tc := range []struct {
		name string
		args []string
		doc  string
	}{
		{"extracted", []string{"scrape", page, "--schema", schema, "--render", "static", "--provider", "openai", "--model", "gpt-4o-mini"},
			"version: 1\nkind: scrape\nurl: " + page + "\nschema: " + schema + "\nrender: static\nprovider: openai\nmodel: gpt-4o-mini\n"},
		{"markdown with selectors", []string{"scrape", page, "--render", "static", "--include", "h1", "--exclude", "nav"},
			"version: 1\nkind: scrape\nurl: " + page + "\nrender: static\ninclude: [h1]\nexclude: [nav]\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := runMode{
				setup:  func(t *testing.T) { testEnv(t, "cache.db"); fakeLLM(t, `{"name":"Widget","price":12.99}`) },
				before: site.hits.Load, after: site.hits.Load,
			}
			f := runOutcome{}
			f.stdout, f.code, f.hits = runFlagsMode(t, m, tc.args...)
			r := runOutcome{}
			r.stdout, r.code, r.hits = runRecipeMode(t, m, tc.doc)
			assertIdentical(t, "scrape/"+tc.name, f, r)
			if !strings.Contains(f.stdout, `"title"`) {
				t.Errorf("the oracle output does not look like a scrape document:\n%s", f.stdout)
			}
		})
	}
}

func TestRun_CrawlMatchesFlags(t *testing.T) {
	// One sub-page: the seed (depth 0) necessarily precedes it, so the
	// record order is deterministic. Two same-depth pages would come out in
	// completion order — on the flag path too — and a byte comparison of
	// inherently unordered output would be a flake, not a contract.
	site := newRecipeSite(t, 1)
	schema := priceSchema(t)
	for _, tc := range []struct {
		name string
		args []string
		doc  string
	}{
		// Corpus over a multi-page site (the `paginate` action needs the
		// browser, which the default suite never launches).
		{"corpus", []string{"crawl", site.url, "--corpus", "--format", "jsonl", "--max-pages", "2", "--max-depth", "1", "--concurrency", "1", "--rate", "1000"},
			"version: 1\nkind: crawl\nurl: " + site.url + "\ncorpus: true\nformat: jsonl\nmax_pages: 2\nmax_depth: 1\nconcurrency: 1\nrate: 1000\n"},
		{"schema with fake extractor", []string{"crawl", site.url, "--schema", schema, "--format", "jsonl", "--max-pages", "2", "--max-depth", "1", "--concurrency", "1", "--rate", "1000", "--provider", "openai", "--model", "gpt-4o-mini"},
			"version: 1\nkind: crawl\nurl: " + site.url + "\nschema: " + schema + "\nformat: jsonl\nmax_pages: 2\nmax_depth: 1\nconcurrency: 1\nrate: 1000\nprovider: openai\nmodel: gpt-4o-mini\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := runMode{
				setup:  func(t *testing.T) { testEnv(t, "cache.db"); fakeLLM(t, `{"name":"Widget","price":12.99}`) },
				before: site.hits.Load, after: site.hits.Load,
			}
			f := runOutcome{}
			f.stdout, f.code, f.hits = runFlagsMode(t, m, tc.args...)
			r := runOutcome{}
			r.stdout, r.code, r.hits = runRecipeMode(t, m, tc.doc)
			assertIdentical(t, "crawl/"+tc.name, f, r)
			if n := strings.Count(f.stdout, "\n"); n != 2 {
				t.Errorf("the oracle output has %d records, want the seed and its one page", n)
			}
		})
	}
}

func TestRun_BatchMatchesFlags(t *testing.T) {
	site := newRecipeSite(t, 1)
	base := strings.TrimSuffix(site.url, "/")
	urls := []string{base + "/p0", base + "/"}
	args := []string{"batch", urls[0], urls[1], "--concurrency", "1", "--render", "static"}
	doc := "version: 1\nkind: batch\nurls: [" + urls[0] + ", " + urls[1] + "]\nconcurrency: 1\nrender: static\n"
	m := runMode{setup: func(t *testing.T) { testEnv(t, "cache.db") }, before: site.hits.Load, after: site.hits.Load}
	f := runOutcome{}
	f.stdout, f.code, f.hits = runFlagsMode(t, m, args...)
	r := runOutcome{}
	r.stdout, r.code, r.hits = runRecipeMode(t, m, doc)
	assertIdentical(t, "batch", f, r)
	if n := strings.Count(f.stdout, "\n"); n != 2 {
		t.Errorf("the oracle output has %d lines, want 2 records", n)
	}
}

// Watch: each run does the same two checks in its own store — a baseline
// (silent), then the reprice — and the second check's stdout is compared.
func TestRun_WatchOnceMatchesFlags(t *testing.T) {
	var flip atomic.Bool
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		price := "10"
		if flip.Load() {
			price = "20"
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, `<html><head><title>Watch Target</title></head><body><h1>Watch Target</h1><p>The price is `+price+` dollars today.</p><p>`+strings.Repeat("Honest filler prose keeps the gate satisfied. ", 8)+`</p></body></html>`) //nolint:errcheck // test server
	}))
	t.Cleanup(srv.Close)
	url := srv.URL
	const every = "30m"
	args := []string{"watch", url, "--every", every, "--once", "--render", "static"}
	doc := "version: 1\nkind: watch\nurl: " + url + "\nevery: " + every + "\nonce: true\nrender: static\n"
	setup := func(t *testing.T) {
		testEnv(t, "cache.db")
		resetGlobals()
		flip.Store(false)
		// Run 1 in this store: the baseline, silent on stdout.
		_, _, err := runRoot(t, args...)
		if err != nil {
			t.Fatalf("baseline watch: %v", err)
		}
		flip.Store(true)
	}
	f := runOutcome{}
	t.Run("flags", func(t *testing.T) {
		setup(t)
		resetGlobals()
		b := hits.Load()
		var err error
		f.stdout, _, err = runRoot(t, args...)
		f.code, f.hits = codeOf(err), hits.Load()-b
		if err != nil {
			t.Fatalf("flags watch: %v", err)
		}
	})
	r := runOutcome{}
	t.Run("recipe", func(t *testing.T) {
		setup(t)
		resetGlobals()
		b := hits.Load()
		var err error
		r.stdout, _, err = runRecipeRoot(t, writeRecipe(t, t.TempDir(), "recipe.yaml", doc))
		r.code, r.hits = codeOf(err), hits.Load()-b
		if err != nil {
			t.Fatalf("recipe watch: %v", err)
		}
	})
	assertIdentical(t, "watch once", f, r)
	if !strings.HasPrefix(f.stdout, "changed=true old=") {
		t.Errorf("the oracle output is not a change report:\n%s", f.stdout)
	}
}

// checkedAt is the one volatile token in a research report: the footnote's
// snapshot timestamp. Everything else is compared byte for byte.
var checkedAt = regexp.MustCompile(`\(checked [^)]+\)`)

func TestRun_ResearchMatchesFlags(t *testing.T) {
	testEnv(t, "cache.db")
	const quote = "The alpha index rose 12 percent in 2025"
	pages := map[string]string{
		"/alpha": researchPage(t, quote+" across all surveyed regions, the annual report found."),
		"/beta":  researchPage(t, "Nothing here bears on the question, though the page is long enough to read."),
	}
	var hits atomic.Int32
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, pages[r.URL.Path]) //nolint:errcheck // test server
	}))
	t.Cleanup(site.Close)
	searx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"results":[{"title":"a","url":"%s/alpha","content":""},{"title":"b","url":"%s/beta","content":""}]}`, site.URL, site.URL) //nolint:errcheck // test server
	}))
	t.Cleanup(searx.Close)
	answer := func(task, body string) string {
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
	}
	const question = "How did the alpha index move in 2025?"
	args := []string{"research", "--yes", "--search-provider", "searxng", "--effort", "quick", "--provider", "openai", "--model", "gpt-4o-mini", question}
	doc := "version: 1\nkind: research\nquestion: " + question + "\neffort: quick\nprovider: openai\nmodel: gpt-4o-mini\nsearch_provider: [searxng]\n"
	setup := func(t *testing.T) {
		testEnv(t, "cache.db")
		newTaskProvider(t, answer)
		t.Setenv("MAGPIE_SEARXNG_URL", searx.URL)
		t.Setenv("MAGPIE_OPENAI_API_KEY", "test-key")
	}
	m := runMode{setup: setup, before: hits.Load, after: hits.Load}
	f := runOutcome{}
	f.stdout, f.code, f.hits = runFlagsMode(t, m, args...)
	r := runOutcome{}
	r.stdout, r.code, r.hits = runRecipeMode(t, m, doc)
	f.stdout, r.stdout = checkedAt.ReplaceAllString(f.stdout, "(checked T)"), checkedAt.ReplaceAllString(r.stdout, "(checked T)")
	assertIdentical(t, "research", f, r)
	if !strings.Contains(f.stdout, "## Sources") || !strings.Contains(f.stdout, site.URL+"/alpha") {
		t.Errorf("the oracle output is not a cited report:\n%s", f.stdout)
	}
	if strings.Contains(f.stdout, "(checked T)") == false && strings.Contains(f.stdout, "(checked ") {
		t.Errorf("a timestamp escaped normalisation:\n%s", f.stdout)
	}
}

// The recipe is a file the user may commit; nothing in it leaks into the
// output that the flags would not (the question text rides both).
func TestRun_RecipeFileIsOnlyInput(t *testing.T) {
	site := newRecipeSite(t, 1)
	page := strings.TrimSuffix(site.url, "/") + "/p0"
	dir := t.TempDir()
	path := writeRecipe(t, dir, "x.yaml", "version: 1\nkind: scrape\nname: my-run\ndescription: committed\nurl: "+page+"\nrender: static\ninclude: [h1]\n")
	testEnv(t, "cache.db")
	t.Chdir(t.TempDir())
	stdout, stderr, err := runRecipeRoot(t, path)
	if err != nil {
		t.Fatalf("run: %v\n%s", err, stderr)
	}
	if strings.Contains(stdout, "my-run") || strings.Contains(stdout, "committed") || strings.Contains(stdout, dir) {
		t.Errorf("recipe metadata leaked into stdout:\n%s", stdout)
	}
}
