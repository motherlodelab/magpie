package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/motherlodelab/magpie/recipe"
)

// US-R2, cli side: one invalid recipe per kind, through --dry-run and the
// real run — the same stderr line, both exit 2, nothing fetched, no cache
// DB created. The row set is the plan's (unknown key per kind, bad
// version, bad kind, required keys, kind rules, formats, the watch floor).
func TestRun_InvalidRecipe_NoIO(t *testing.T) {
	site := newRecipeSite(t, 1)
	schema := priceSchema(t)
	cases := []struct {
		name, doc, want string
	}{
		{"scrape unknown key", "version: 1\nkind: scrape\nurl: " + site.url + "\nmax_pages: 5\n", `recipe: scrape: unknown field "max_pages"`},
		{"crawl unknown key", "version: 1\nkind: crawl\nurl: " + site.url + "\nschema: " + schema + "\nevery: 5m\n", `recipe: crawl: unknown field "every"`},
		{"batch unknown key", "version: 1\nkind: batch\nurls: [" + site.url + "]\nmax_depth: 1\n", `recipe: batch: unknown field "max_depth"`},
		{"watch unknown key", "version: 1\nkind: watch\nurl: " + site.url + "\nevery: 5m\nschema: x\n", `recipe: watch: unknown field "schema"`},
		{"research unknown key", "version: 1\nkind: research\nquestion: q\nurl: x\n", `recipe: research: unknown field "url"`},
		{"bad version", "version: 2\nkind: scrape\nurl: " + site.url + "\n", "recipe: unsupported version 2 (this binary supports 1)"},
		{"unknown kind", "version: 1\nkind: shopify\nurl: " + site.url + "\n", `recipe: kind must be one of scrape|crawl|batch|watch|research|pipeline (got "shopify")`},
		{"scrape missing url", "version: 1\nkind: scrape\n", "recipe: scrape: url is required"},
		{"crawl missing url", "version: 1\nkind: crawl\nschema: " + schema + "\n", "recipe: crawl: url or seeds_file is required"},
		{"batch missing urls", "version: 1\nkind: batch\n", "recipe: batch: urls is required (at least one)"},
		{"watch missing every", "version: 1\nkind: watch\nurl: " + site.url + "\n", "recipe: watch: every is required (e.g. 5m)"},
		{"research missing question", "version: 1\nkind: research\n", "recipe: research: question is required"},
		{"crawl url and seeds_file", "version: 1\nkind: crawl\nurl: " + site.url + "\nseeds_file: s.txt\nschema: " + schema + "\n", "recipe: crawl: url and seeds_file are mutually exclusive"},
		{"crawl corpus and schema", "version: 1\nkind: crawl\nurl: " + site.url + "\ncorpus: true\nschema: " + schema + "\n", "crawl: --corpus and --schema are mutually exclusive"},
		{"crawl chunk without corpus", "version: 1\nkind: crawl\nurl: " + site.url + "\nschema: " + schema + "\nchunk: true\n", "crawl: --chunk needs --corpus"},
		{"crawl corpus csv", "version: 1\nkind: crawl\nurl: " + site.url + "\ncorpus: true\nformat: csv\n", "crawl: corpus mode requires --format jsonl"},
		{"crawl bad format", "version: 1\nkind: crawl\nurl: " + site.url + "\nschema: " + schema + "\nformat: xml\n", "crawl: --format must be jsonl|json|csv|sqlite|xlsx|parquet"},
		{"scrape bad format", "version: 1\nkind: scrape\nurl: " + site.url + "\nformat: csv\n", `format "csv" must be json|jsonl`},
		{"scrape bad render", "version: 1\nkind: scrape\nurl: " + site.url + "\nrender: turbo\n", `scrape: render "turbo" must be auto|static|browser`},
		{"batch bad format", "version: 1\nkind: batch\nurls: [" + site.url + "]\nformat: xml\n", `batch: --format "xml" must be jsonl|json|csv|sqlite`},
		{"batch csv without schema", "version: 1\nkind: batch\nurls: [" + site.url + "]\nformat: csv\n", "batch: --format csv needs --schema or --vertical"},
		{"watch below floor", "version: 1\nkind: watch\nurl: " + site.url + "\nevery: 5s\n", "watch: --every 5s is below the 30s floor"},
		{"watch bad duration", "version: 1\nkind: watch\nurl: " + site.url + "\nevery: soon\n", `watch: --every "soon" is not a duration`},
		{"research bad effort", "version: 1\nkind: research\nquestion: q\neffort: max\n", `research: effort: "max"`},
		{"research bad from", "version: 1\nkind: research\nquestion: q\nfrom: 2026-13-01\n", "research: --from"},
		{"research unknown provider", "version: 1\nkind: research\nquestion: q\nprovider: nope\n", "research: provider:"},
		{"crawl bad vertical", "version: 1\nkind: crawl\nurl: " + site.url + "\nschema: " + schema + "\nvertical: nope\n", `scrape: vertical "nope" unknown`},
		{"type mismatch", "version: 1\nkind: crawl\nurl: " + site.url + "\nschema: " + schema + "\nmax_pages: many\n", "recipe: crawl: line 5: cannot unmarshal"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dbPath := testEnv(t, "cache.db")
			t.Setenv("MAGPIE_OPENAI_API_KEY", "")
			resetGlobals()
			path := writeRecipe(t, t.TempDir(), "r.yaml", tc.doc)

			_, dryErr, dryRunErr := runRecipeRoot(t, path, "--dry-run")
			_, runErr, runErr2 := runRecipeRoot(t, path)
			for _, e := range []error{dryRunErr, runErr2} {
				if codeOf(e) != 2 || !strings.Contains(e.Error(), tc.want) {
					t.Errorf("exit %d (%v), want 2 naming %q", codeOf(e), e, tc.want)
				}
			}
			if dryErr != runErr || !strings.Contains(dryErr, tc.want) {
				t.Errorf("--dry-run and the run disagree:\ndry:  %q\nrun:  %q", dryErr, runErr)
			}
			if n := site.hits.Load(); n != 0 {
				t.Errorf("a refused recipe made %d fixture requests", n)
			}
			if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
				t.Errorf("a refused recipe created the cache DB %s (stat err=%v)", dbPath, err)
			}
		})
	}
}

// US-R5: --dry-run proves every kind's recipe without side effects — one
// JSON object whose options are exactly the mapped options struct — and
// never opens the cache DB or touches the network.
func TestRun_DryRun_AllKinds(t *testing.T) {
	site := newRecipeSite(t, 1)
	schema := priceSchema(t)
	for _, tc := range []struct {
		kind string
		doc  string
		opts any
	}{
		{"scrape", "version: 1\nkind: scrape\nurl: " + site.url + "\nschema: " + schema + "\nrender: static\n", toScrapeOptions(&recipe.ScrapeSpec{URL: site.url, Schema: schema, Render: "static"})},
		{"crawl", "version: 1\nkind: crawl\nurl: " + site.url + "\nschema: " + schema + "\nmax_pages: 5\nsame_host: false\nprovider: openai\nmodel: gpt-4o-mini\n", toCrawlOptions(&recipe.CrawlSpec{URL: site.url, Schema: schema, MaxPages: 5, SameHost: ptr(false), Provider: "openai", Model: "gpt-4o-mini"})},
		{"batch", "version: 1\nkind: batch\nurls: [" + site.url + "]\nformat: json\n", toBatchOptions(&recipe.BatchSpec{URLs: []string{site.url}, Format: "json"})},
		{"watch", "version: 1\nkind: watch\nurl: " + site.url + "\nevery: 30m\nonce: true\n", toWatchOptions(&recipe.WatchSpec{URL: site.url, Every: "30m", Once: true})},
		{"research", "version: 1\nkind: research\nquestion: what?\neffort: quick\nprovider: openai\nmodel: gpt-4o-mini\nsearch_provider: [duckduckgo]\n", toResearchOptions(&recipe.ResearchSpec{Question: "what?", Effort: "quick", Provider: "openai", Model: "gpt-4o-mini", SearchProvider: []string{"duckduckgo"}})},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			dbPath := testEnv(t, "cache.db")
			t.Setenv("MAGPIE_OPENAI_API_KEY", "test-key")
			path := writeRecipe(t, t.TempDir(), "r.yaml", tc.doc)
			stdout, stderr, err := runRecipeRoot(t, path, "--dry-run")
			if err != nil {
				t.Fatalf("dry-run: %v\nstderr:\n%s", err, stderr)
			}
			d := parseDryRun(t, stdout)
			if d.Kind != tc.kind {
				t.Errorf("kind = %q, want %q", d.Kind, tc.kind)
			}
			want, merr := json.Marshal(tc.opts)
			if merr != nil {
				t.Fatal(merr)
			}
			var got, exp any
			if err := json.Unmarshal(d.Options, &got); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(want, &exp); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, exp) {
				t.Errorf("options = %s, want the mapped struct %s", d.Options, want)
			}
			if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
				t.Errorf("--dry-run created the cache DB %s (stat err=%v)", dbPath, err)
			}
		})
	}
	if n := site.hits.Load(); n != 0 {
		t.Errorf("--dry-run made %d fixture requests", n)
	}
}

// US-R6: input paths resolve against the recipe file's directory, so a
// recipe runs from any cwd; a library-name schema is never joined.
func TestRun_InputPathsRelativeToRecipe(t *testing.T) {
	dbPath := testEnv(t, "cache.db")
	site := newRecipeSite(t, 1)
	root := t.TempDir()
	// The schema sits beside the recipe, not beside the cwd.
	schemas := filepath.Join(root, "schemas")
	if err := os.MkdirAll(schemas, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(schemas, "p.yaml"), mustRead(t, priceSchema(t)), 0o600); err != nil {
		t.Fatal(err)
	}
	seedFile := filepath.Join(root, "seeds.txt")
	if err := os.WriteFile(seedFile, []byte(site.url+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := writeRecipe(t, filepath.Join(root, "recipes"), "scrape.yaml", "version: 1\nkind: scrape\nurl: "+site.url+"\nschema: ../schemas/p.yaml\nout: r.json\nrender: static\nprovider: openai\nmodel: gpt-4o-mini\n")
	crawlPath := writeRecipe(t, filepath.Join(root, "recipes"), "crawl.yaml", "version: 1\nkind: crawl\nseeds_file: ../seeds.txt\ncorpus: true\nmax_pages: 2\n")
	t.Chdir(t.TempDir()) // a third directory: neither the recipe's nor the schema's

	fakeLLM(t, `{"name":"Widget","price":12.99}`)
	if _, stderr, err := runRecipeRoot(t, path); err != nil {
		t.Fatalf("scrape from another cwd: %v\nstderr:\n%s", err, stderr)
	}
	if _, err := os.Stat("r.json"); err != nil {
		t.Errorf("out: r.json must land in the cwd (the compiler rule): %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "recipes", "r.json")); !os.IsNotExist(err) {
		t.Error("out must not land beside the recipe")
	}
	if !strings.Contains(string(mustRead(t, "r.json")), `"price": 12.99`) {
		t.Errorf("r.json does not carry the extraction:\n%s", mustRead(t, "r.json"))
	}
	if _, _, err := runRecipeRoot(t, crawlPath); err != nil {
		t.Fatalf("seeds_file beside the recipe, from another cwd: %v", err)
	}
	if n := site.hits.Load(); n == 0 {
		t.Error("the runs never reached the fixture")
	}
	if _, err := os.Stat(dbPath); err != nil {
		t.Errorf("a real run must have opened the cache DB: %v", err)
	}
}

// A library-name schema is never joined onto the recipe directory: the
// dry-run shows it verbatim, and a run resolves it through the library
// exactly as the CLI does (here: not in the library → the CLI's error).
func TestRun_LibrarySchemaNeverJoined(t *testing.T) {
	testEnv(t, "cache.db")
	site := newRecipeSite(t, 1)
	path := writeRecipe(t, filepath.Join(t.TempDir(), "recipes"), "x.yaml", "version: 1\nkind: scrape\nurl: "+site.url+"\nschema: product\n")
	stdout, _, err := runRecipeRoot(t, path, "--dry-run")
	if err != nil {
		t.Fatalf("dry-run: %v", err)
	}
	var opts scrapeOptions
	if err := json.Unmarshal(parseDryRun(t, stdout).Options, &opts); err != nil {
		t.Fatal(err)
	}
	if opts.Schema != "product" {
		t.Errorf("a library name must stay verbatim in the dry-run, got %q:\n%s", opts.Schema, stdout)
	}
	_, stderr, err := runRecipeRoot(t, path)
	if codeOf(err) != 2 || !strings.Contains(stderr, `schema "product" is not a file and not in the library`) {
		t.Errorf("library miss: exit %d stderr %q", codeOf(err), stderr)
	}
}

// US-R8: pipeline exit codes are unchanged through `magpie run`, with the
// pipeline's own error text — proven against the flag path on the same
// fixture.
func TestRun_ExitCodes(t *testing.T) {
	t.Run("recipe fault is 2", func(t *testing.T) {
		path := writeRecipe(t, t.TempDir(), "r.yaml", "version: 1\nkind: scrape\nurl: https://example.com\nnope: 1\n")
		_, stderr, err := runRecipeRoot(t, path)
		if codeOf(err) != 2 || !strings.Contains(stderr, `recipe: scrape: unknown field "nope"`) {
			t.Errorf("exit %d stderr %q", codeOf(err), stderr)
		}
	})
	t.Run("robots blocked is 5, verbatim", func(t *testing.T) {
		fakeLLM(t, `{"name":"Widget","price":12.99}`)
		seed, _ := robotsDenySite(t)
		schema := priceSchema(t)
		out := filepath.Join(t.TempDir(), "r.jsonl")
		_, _, flagsErr := runRoot(t, "crawl", seed, "--schema", schema, "--format", "jsonl", "--out", out, "--max-pages", "5", "--concurrency", "2", "--rate", "1000", "--provider", "openai", "--model", "gpt-4o-mini")
		path := writeRecipe(t, t.TempDir(), "r.yaml", "version: 1\nkind: crawl\nurl: "+seed+"\nschema: "+schema+"\nformat: jsonl\nout: "+out+"\nmax_pages: 5\nconcurrency: 2\nrate: 1000\nprovider: openai\nmodel: gpt-4o-mini\n")
		_, _, recipeErr := runRecipeRoot(t, path)
		if codeOf(flagsErr) != 5 || codeOf(recipeErr) != 5 {
			t.Fatalf("exit flags %d (%v), recipe %d (%v); want 5 both", codeOf(flagsErr), flagsErr, codeOf(recipeErr), recipeErr)
		}
		if flagsErr.Error() != recipeErr.Error() {
			t.Errorf("error text differs:\nflags:  %v\nrecipe: %v", flagsErr, recipeErr)
		}
	})
	t.Run("missing key is 7, verbatim", func(t *testing.T) {
		testEnv(t, "cache.db")
		t.Setenv("MAGPIE_OPENAI_API_KEY", "")
		site := newRecipeSite(t, 1)
		schema := priceSchema(t)
		_, _, flagsErr := runRoot(t, "scrape", site.url, "--schema", schema, "--render", "static", "--provider", "openai", "--model", "gpt-4o-mini")
		path := writeRecipe(t, t.TempDir(), "r.yaml", "version: 1\nkind: scrape\nurl: "+site.url+"\nschema: "+schema+"\nrender: static\nprovider: openai\nmodel: gpt-4o-mini\n")
		_, _, recipeErr := runRecipeRoot(t, path)
		if codeOf(flagsErr) != 7 || codeOf(recipeErr) != 7 {
			t.Fatalf("exit flags %d (%v), recipe %d (%v); want 7 both", codeOf(flagsErr), flagsErr, codeOf(recipeErr), recipeErr)
		}
		if flagsErr.Error() != recipeErr.Error() {
			t.Errorf("error text differs:\nflags:  %v\nrecipe: %v", flagsErr, recipeErr)
		}
	})
}

// recipeSite is a small static site with a request counter: robots allows
// all; the seed page links to n product pages. Browser-free by the
// crawlPageHTML prose pad.
type recipeSite struct {
	url  string
	hits atomic.Int32
}

func newRecipeSite(t *testing.T, n int) *recipeSite {
	t.Helper()
	s := &recipeSite{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /robots.txt", func(w http.ResponseWriter, _ *http.Request) {
		s.hits.Add(1)
		_, _ = w.Write([]byte("User-agent: *\nAllow: /\n")) //nolint:errcheck // test server
	})
	var links []string
	for i := range n {
		links = append(links, fmt.Sprintf("/p%d", i))
	}
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		s.hits.Add(1)
		_, _ = w.Write([]byte(crawlPageHTML(links...))) //nolint:errcheck // test server
	})
	for i := range n {
		mux.HandleFunc(fmt.Sprintf("GET /p%d", i), func(w http.ResponseWriter, _ *http.Request) {
			s.hits.Add(1)
			_, _ = w.Write([]byte(crawlPageHTML())) //nolint:errcheck // test server
		})
	}
	s.url = newTestServer(t, mux) + "/"
	return s
}

// robotsDenySite is a crawl seed whose robots.txt disallows everything.
func robotsDenySite(t *testing.T) (seed string, hits *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("GET /robots.txt", func(w http.ResponseWriter, _ *http.Request) {
		n.Add(1)
		_, _ = w.Write([]byte("User-agent: *\nDisallow: /\n")) //nolint:errcheck // test server
	})
	mux.HandleFunc("GET /page", func(w http.ResponseWriter, _ *http.Request) {
		n.Add(1)
		_, _ = w.Write([]byte(crawlPageHTML())) //nolint:errcheck // test server
	})
	return newTestServer(t, mux) + "/page", &n
}
