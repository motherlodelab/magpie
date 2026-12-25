package cli

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/config"
	"github.com/motherlodelab/magpie/extract"
)

// --schema resolution (cli.loadSchemaRef): a path-like ref loads from disk
// exactly as it always did; a bare name is a library entry. No t.Parallel
// in this file: XDG env and the cwd are test state.

const libraryNameMessage = "is not a file and not in the library"

// libraryDir points the schema library at a fresh config dir and returns it.
func libraryDir(t *testing.T) string {
	t.Helper()
	testEnv(t, "cache.db")
	return config.SchemaDir()
}

// priceLibraryText is the testdata price schema, read once at package
// init — before any test chdirs away — so library saves work from any cwd.
var priceLibraryText = func() string {
	b, err := os.ReadFile(filepath.Join("..", "testdata", "extract", "price.yaml"))
	if err != nil {
		panic(err)
	}
	return string(b)
}()

// saveLibrary writes the price schema into the library under name.
func saveLibrary(t *testing.T, name string) {
	t.Helper()
	if _, err := extract.SaveSchema(config.SchemaDir(), name, priceLibraryText, false); err != nil {
		t.Fatalf("SaveSchema(%s): %v", name, err)
	}
}

func TestLoadSchemaRef_PathForms(t *testing.T) {
	dir := libraryDir(t)
	saveLibrary(t, "s") // same stem as the path forms below: the path must win
	wd := t.TempDir()
	t.Chdir(wd)
	for _, name := range []string{"s.yaml", "s.yml", "s.json", "x.yaml", "x.json"} {
		if err := os.WriteFile(filepath.Join(wd, name), []byte(`{"type":"object","title":"path`+name+`","properties":{"from":{"type":"string"}}}`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, ref := range []string{"./s.yaml", "s.yml", "s.json", "x.yaml", "x.json", filepath.Join(wd, "x.json")} {
		sch, err := loadSchemaRef(ref)
		if err != nil {
			t.Fatalf("loadSchemaRef(%q): %v", ref, err)
		}
		if raw, _ := sch.Raw.(map[string]any); !strings.HasPrefix(raw["title"].(string), "path") {
			t.Errorf("loadSchemaRef(%q) loaded %v, want the file on disk (never the library entry %q)", ref, raw["title"], filepath.Join(dir, "s.yaml"))
		}
	}

	// Today's missing-file error, byte for byte, and its exit class (1):
	// a path-like ref never falls through to the library lookup.
	sch, err := loadSchemaRef("./missing.yaml")
	if sch != nil || err == nil {
		t.Fatalf("loadSchemaRef(./missing.yaml) = %v, %v; want an error", sch, err)
	}
	if got, want := err.Error(), "extract: read schema ./missing.yaml: open ./missing.yaml: no such file or directory"; got != want {
		t.Errorf("missing-path error = %q, want today's text %q", got, want)
	}
	if codeOf(err) != 1 {
		t.Errorf("missing-path exit = %d, want 1 (today's class)", codeOf(err))
	}
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing-path error does not wrap fs.ErrNotExist: %v", err)
	}
	if sch, err := loadSchemaRef(""); sch != nil || err != nil {
		t.Errorf(`loadSchemaRef("") = %v, %v; want nil, nil`, sch, err)
	}
}

func TestLoadSchemaRef_LibraryName(t *testing.T) {
	dir := libraryDir(t)
	t.Chdir(t.TempDir()) // no cwd file may shadow the name
	saveLibrary(t, "product")
	sch, err := loadSchemaRef("product")
	if err != nil {
		t.Fatalf("loadSchemaRef(product): %v", err)
	}
	if got := extract.SchemaFields(sch); len(got) != 2 || got[0] != "name" || got[1] != "price" {
		t.Errorf("fields = %v, want [name price] from the library entry", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "product.yaml")); err != nil {
		t.Errorf("library entry not at %s: %v", filepath.Join(dir, "product.yaml"), err)
	}

	// Extension order: a .json twin wins over the .yaml the save wrote.
	if err := os.WriteFile(filepath.Join(dir, "product.json"), []byte(`{"type":"object","title":"json","properties":{"winner":{"type":"string"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	sch, err = loadSchemaRef("product")
	if err != nil {
		t.Fatalf("loadSchemaRef(product) with twins: %v", err)
	}
	if raw, _ := sch.Raw.(map[string]any); raw["title"] != "json" || len(extract.SchemaFields(sch)) != 1 {
		t.Errorf("product resolved to %v, want product.json (.json before .yaml)", raw)
	}
}

func TestLoadSchemaRef_NotFound(t *testing.T) {
	dir := libraryDir(t)
	t.Chdir(t.TempDir())
	for _, ref := range []string{"nope", "Product", "a.b", ".hidden"} {
		sch, err := loadSchemaRef(ref)
		if codeOf(err) != 2 {
			t.Errorf("loadSchemaRef(%q) exit = %d, want 2 (err=%v)", ref, codeOf(err), err)
		}
		for _, want := range []string{ref, dir, "magpie schema ls"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("loadSchemaRef(%q) error = %q, want it to name %q", ref, err, want)
			}
		}
		if sch != nil {
			t.Errorf("loadSchemaRef(%q) returned a schema with an error", ref)
		}
	}
	// Guard: the same name resolves once it is in the library.
	saveLibrary(t, "nope")
	if _, err := loadSchemaRef("nope"); err != nil {
		t.Errorf("loadSchemaRef(nope) after saving it: %v, want resolved", err)
	}
}

// TestLoadSchemaRef_CwdDirDoesNotShadowLibrary — only a regular FILE in the
// cwd shadows a library name (README: "names an existing file"); a
// directory named like an entry must not hide it.
func TestLoadSchemaRef_CwdDirDoesNotShadowLibrary(t *testing.T) {
	libraryDir(t)
	wd := t.TempDir()
	t.Chdir(wd)
	saveLibrary(t, "product")
	if err := os.Mkdir(filepath.Join(wd, "product"), 0o755); err != nil {
		t.Fatal(err)
	}
	sch, err := loadSchemaRef("product")
	if err != nil {
		t.Fatalf("loadSchemaRef(product) with a cwd dir of that name = %v, want the library entry", err)
	}
	if got := extract.SchemaFields(sch); len(got) != 2 || got[0] != "name" || got[1] != "price" {
		t.Errorf("fields = %v, want [name price] from the library entry", got)
	}
}

func TestLoadSchemaRef_BareNameIsCwdFile(t *testing.T) {
	libraryDir(t)
	wd := t.TempDir()
	t.Chdir(wd)
	// A bare name with no extension that is a file in the cwd stays a path
	// (Hyrum: `--schema foo` where foo is a file keeps working).
	if err := os.WriteFile(filepath.Join(wd, "product"), []byte(`{"type":"object","title":"cwd file","properties":{"x":{"type":"string"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	sch, err := loadSchemaRef("product")
	if err != nil {
		t.Fatalf("loadSchemaRef(product): %v", err)
	}
	if raw, _ := sch.Raw.(map[string]any); raw["title"] != "cwd file" {
		t.Errorf("product resolved to %v, want the cwd file", raw)
	}
	// A directory that could never be a library name ("..") keeps today's
	// exit-1 read error rather than becoming a library lookup. (A directory
	// named like an entry does not shadow it — see CwdDirDoesNotShadowLibrary.)
	if _, err := loadSchemaRef(".."); codeOf(err) != 1 || !strings.HasPrefix(err.Error(), "extract: read schema ..: ") {
		t.Errorf("loadSchemaRef(..) = %d, %v; want today's exit-1 read error", codeOf(err), err)
	}
	// And a broken entry in the library surfaces its compile error (exit 1),
	// never the not-found usage error — the name IS in the library.
	if err := os.MkdirAll(config.SchemaDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(config.SchemaDir(), "broken.json"), []byte("type: ["), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = loadSchemaRef("broken")
	if codeOf(err) != 1 || strings.Contains(err.Error(), libraryNameMessage) || !strings.Contains(err.Error(), "extract: ") {
		t.Errorf("loadSchemaRef(broken) = %d, %v; want exit 1 with the compile error", codeOf(err), err)
	}
}

// TestSchemaRef_CallSites: every --schema call site resolves a bare library
// name (and rejects an unknown one with the exit-2 library message) —
// scrape, crawl, extract and cache heal each go through loadSchemaRef.
func TestSchemaRef_CallSites(t *testing.T) {
	srv := fixtureSite(t)
	fakeLLM(t, `{"name":"Widget","price":12.99}`)
	articleHTML := mustRead(t, "../testdata/clean/article.html") // before the subtests chdir

	t.Run("scrape", func(t *testing.T) {
		libraryDir(t)
		t.Chdir(t.TempDir())
		saveLibrary(t, "product")
		out := filepath.Join(t.TempDir(), "out.json")
		if err := runScrape(t.Context(), srv+"/page", scrapeOptions{Schema: "product", Format: "json", Out: out, Render: "static", Provider: "openai", Model: "gpt-4o-mini"}); err != nil {
			t.Fatalf("scrape --schema product: %v", err)
		}
		assertExtractedWidget(t, out)
		err := runScrape(t.Context(), srv+"/page", scrapeOptions{Schema: "nope", Format: "json", Out: out, Render: "static", Provider: "openai", Model: "gpt-4o-mini"})
		assertLibraryNameError(t, err)
	})

	t.Run("crawl", func(t *testing.T) {
		libraryDir(t)
		t.Chdir(t.TempDir())
		saveLibrary(t, "product")
		out := filepath.Join(t.TempDir(), "r.jsonl")
		if err := runCrawl(t.Context(), srv+"/page", crawlCLIOptions{
			Schema: "product", Format: "jsonl", Out: out, MaxPages: 1, MaxDepth: 1, Concurrency: 1, SameHost: true, Rate: 1000,
			Provider: "openai", Model: "gpt-4o-mini",
		}); err != nil {
			t.Fatalf("crawl --schema product: %v", err)
		}
		assertExtractedWidget(t, out)
		err := runCrawl(t.Context(), srv+"/page", crawlCLIOptions{
			Schema: "nope", Format: "jsonl", Out: out, MaxPages: 1, Provider: "openai", Model: "gpt-4o-mini",
		})
		assertLibraryNameError(t, err)
	})

	t.Run("extract", func(t *testing.T) {
		libraryDir(t)
		t.Chdir(t.TempDir())
		saveLibrary(t, "product")
		in := filepath.Join(t.TempDir(), "in.html")
		if err := os.WriteFile(in, articleHTML, 0o644); err != nil {
			t.Fatal(err)
		}
		out := filepath.Join(t.TempDir(), "out.json")
		if err := runExtract(t.Context(), extractOptions{Schema: "product", ContentType: "html", Provider: "openai", Model: "gpt-4o-mini", Out: out, File: in}); err != nil {
			t.Fatalf("extract --schema product: %v", err)
		}
		assertExtractedWidget(t, out)
		err := runExtract(t.Context(), extractOptions{Schema: "nope", ContentType: "html", Provider: "openai", Model: "gpt-4o-mini", Out: out, File: in})
		assertLibraryNameError(t, err)
	})

	t.Run("cache heal", func(t *testing.T) {
		libraryDir(t)
		t.Chdir(t.TempDir())
		saveLibrary(t, "product")
		host := strings.TrimPrefix(srv, "http://")
		for _, tc := range []struct {
			schema string
			want   string
		}{
			{"product", "at least 2"}, // resolved by name, then the real heal ran
			{"nope", libraryNameMessage},
		} {
			resetGlobals()
			root := rootCmd()
			root.SetArgs([]string{"cache", "heal", "--domain", host, "--schema", tc.schema, "--seed-url", srv + "/only", "--provider", "openai", "--model", "gpt-4o-mini"})
			_, stderr := captureOutput(t, func() {
				if _, err := executeFor(root); err == nil {
					t.Errorf("heal --schema %s = nil error, want %q", tc.schema, tc.want)
				}
			})
			if !strings.Contains(stderr, tc.want) {
				t.Errorf("heal --schema %s stderr = %q, want %q", tc.schema, stderr, tc.want)
			}
			if tc.want == libraryNameMessage && !strings.Contains(stderr, "magpie schema ls") {
				t.Errorf("heal --schema %s stderr = %q, want the library hint", tc.schema, stderr)
			}
		}
		resetGlobals()
	})
}

// fixtureSite serves one crawlable page (title, price, honest prose) on
// 127.0.0.1 — no network leaves the process.
func fixtureSite(t *testing.T) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(crawlPageHTML())) //nolint:errcheck // httptest local; short write unactionable
	})
	return newTestServer(t, mux)
}

// assertExtractedWidget decodes the scrape/extract envelope or the crawl
// JSONL line (both carry the record under "extracted") and requires the
// price-schema record the fake provider returns — proof the schema was
// resolved and drove extraction.
func assertExtractedWidget(t *testing.T, path string) {
	t.Helper()
	var doc struct {
		Extracted map[string]any `json:"extracted"`
	}
	if err := json.Unmarshal(mustRead(t, path), &doc); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	if rec := doc.Extracted; rec["name"] != "Widget" || rec["price"] != 12.99 {
		t.Errorf("%s record = %v, want name Widget / price 12.99 (schema resolved)", path, rec)
	}
}

func assertLibraryNameError(t *testing.T, err error) {
	t.Helper()
	if codeOf(err) != 2 || !strings.Contains(err.Error(), libraryNameMessage) || !strings.Contains(err.Error(), "nope") {
		t.Errorf("err = %d, %v; want exit 2 naming nope and the library", codeOf(err), err)
	}
}
