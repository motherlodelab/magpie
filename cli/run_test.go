package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/recipe"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// Recipes, cli side: the parity guard, the flag-default guard, --var,
// --dry-run, the pre-I/O rejections, path resolution and exit codes. The
// byte-equality e2e against the flag path is run_e2e_test.go. Suites here
// share fixture servers, resetGlobals and os.Chdir — serial by nature.

func writeRecipe(t *testing.T, dir, name, doc string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// runRecipeRoot runs `magpie run <path> …` the way the process edge does
// (one stderr line, paired with the exit code).
func runRecipeRoot(t *testing.T, path string, extra ...string) (stdout, stderr string, err error) {
	t.Helper()
	return runRoot(t, append([]string{"run", path}, extra...)...)
}

type dryRunDoc struct {
	Kind    string            `json:"kind"`
	Vars    map[string]string `json:"vars"`
	Options json.RawMessage   `json:"options"`
}

func parseDryRun(t *testing.T, stdout string) dryRunDoc {
	t.Helper()
	var d dryRunDoc
	dec := json.NewDecoder(strings.NewReader(stdout))
	if err := dec.Decode(&d); err != nil {
		t.Fatalf("--dry-run stdout is not one JSON object: %v\n%s", err, stdout)
	}
	if dec.More() {
		t.Fatalf("--dry-run printed more than one JSON object:\n%s", stdout)
	}
	if d.Kind == "" || d.Options == nil {
		t.Fatalf("--dry-run object lacks kind/options: %s", stdout)
	}
	return d
}

// yamlKeys is a spec struct's recipe keys, by reflection over its tags —
// the same walk recipe.SpecKeys does, from the cli side.
func yamlKeys(spec any) map[string]bool {
	t := reflect.TypeOf(spec)
	if t == nil || t.Kind() != reflect.Struct {
		panic("spec must be a struct")
	}
	keys := map[string]bool{}
	for i := range t.NumField() {
		keys[t.Field(i).Tag.Get("yaml")] = true
	}
	return keys
}

// parityGaps lists every flag without a recipe key and without a
// documented exclusion, every key without a flag or positional, and every
// stale exclusion. Empty means the surface is in parity.
func parityGaps(cmd *cobra.Command, spec any, excluded, positionals []string) []string {
	keys := yamlKeys(spec)
	flags := map[string]bool{}
	var gaps []string
	cmd.Flags().VisitAll(func(f *pflag.Flag) {
		raw := strings.ReplaceAll(f.Name, "-", "_")
		flags[raw] = true
		if slices.Contains(excluded, raw) {
			return
		}
		key := raw
		if key == "action" || key == "header" { // the repeatable singular flags are the plural list keys
			key = key + "s"
		}
		if !keys[key] {
			gaps = append(gaps, fmt.Sprintf("flag --%s has no recipe key and is not excluded", f.Name))
		}
	})
	for key := range keys {
		if (key == "actions" || key == "headers") || flags[key] || slices.Contains(positionals, key) {
			continue
		}
		gaps = append(gaps, fmt.Sprintf("recipe key %q matches no flag", key))
	}
	for _, ex := range excluded {
		if !flags[ex] {
			gaps = append(gaps, fmt.Sprintf("exclusion %q names no flag", ex))
		}
	}
	slices.Sort(gaps)
	return gaps
}

// US-R7: every flag of the five commands is a recipe key (snake_cased;
// the repeatable singular flags --action/--header fold into the `actions`/
// `headers` lists) or in the documented exclusion list — a new flag without
// a recipe decision fails here. The vacuity guard: a throwaway flag must
// flip the check red.
func TestRecipe_KeyParity(t *testing.T) {
	t.Parallel()
	positionals := map[string][]string{
		"scrape": {"url"}, "crawl": {"url"}, "batch": {"urls"}, "watch": {"url"}, "research": {"question"},
	}
	for _, tc := range []struct {
		name     string
		newCmd   func() *cobra.Command
		spec     any
		excluded []string
	}{
		{"scrape", newScrapeCmd, recipe.ScrapeSpec{}, []string{"actions", "session", "wasm", "no_wasm", "vision", "vision_pages"}}, // actions is file-only; session/wasm/vision are CLI-only in recipe v1
		{"crawl", newCrawlCmd, recipe.CrawlSpec{}, []string{"resume", "actions", "status", "session", "wasm", "no_wasm"}},
		{"batch", newBatchCmd, recipe.BatchSpec{}, []string{"file", "session", "wasm", "no_wasm"}},                                          // the recipe IS the URL list; session/wasm are CLI-only in recipe v1
		{"watch", newWatchCmd, recipe.WatchSpec{}, []string{"include", "exclude"}},                                                          // recipe v1 is frozen; watch CSS scope is CLI-only in v1
		{"research", newResearchCmd, recipe.ResearchSpec{}, []string{"yes", "resume", "matrix", "export", "out", "corpus_dir", "from_run"}}, // yes implied by `magpie run`; resume is a one-off CLI recovery; recipe v1 frozen for H2 flags
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cmd := tc.newCmd()
			if gaps := parityGaps(cmd, tc.spec, tc.excluded, positionals[tc.name]); len(gaps) > 0 {
				t.Errorf("%s:\n%s", tc.name, strings.Join(gaps, "\n"))
			}
			cmd.Flags().Bool("zz-throwaway", false, "a flag with no recipe decision")
			if gaps := parityGaps(cmd, tc.spec, tc.excluded, positionals[tc.name]); len(gaps) != 1 || !strings.Contains(gaps[0], "--zz-throwaway") {
				t.Fatalf("a throwaway flag did not flip the check red: %v", gaps)
			}
		})
	}
}

// US-R9: `magpie run` is on the root exactly once, with --var and --dry-run.
func TestRoot_HasRunCmd(t *testing.T) {
	resetGlobals()
	root := rootCmd()
	var run *cobra.Command
	n := 0
	for _, c := range root.Commands() {
		if c.Name() == "run" {
			run, n = c, n+1
		}
	}
	if n != 1 {
		t.Fatalf("root has %d `run` commands, want exactly 1", n)
	}
	var help bytes.Buffer
	root.SetOut(&help)
	root.SetArgs([]string{"run", "--help"})
	if err := root.Execute(); err != nil {
		t.Fatalf("run --help: %v", err)
	}
	for _, want := range []string{"--var", "--dry-run", "NAME=value"} {
		if !strings.Contains(help.String(), want) {
			t.Errorf("run --help lacks %q:\n%s", want, help.String())
		}
	}
	// The positional completes to recipe files only.
	completions, directive := run.ValidArgsFunction(run, nil, "")
	if !slices.Equal(completions, []string{"yaml", "yml"}) || directive&cobra.ShellCompDirectiveFilterFileExt == 0 {
		t.Errorf("run <TAB> = %v, %d; want yaml/yml file filtering", completions, directive)
	}
	// A recipe is the only positional.
	root = rootCmd()
	root.SetArgs([]string{"run"})
	if _, err := executeFor(root); err == nil {
		t.Error("run without a recipe file must be a usage error")
	}
}

// A key the recipe leaves out must behave like the flag's default: the
// mapped options are pinned against the cobra flag definitions so the two
// cannot drift.
func TestRecipe_DefaultsMatchFlags(t *testing.T) {
	t.Parallel()
	defInt := func(cmd *cobra.Command, flag string) int {
		v, err := strconv.Atoi(cmd.Flags().Lookup(flag).DefValue)
		if err != nil {
			t.Fatalf("%s --%s default: %v", cmd.Name(), flag, err)
		}
		return v
	}
	defFloat := func(cmd *cobra.Command, flag string) float64 {
		v, err := strconv.ParseFloat(cmd.Flags().Lookup(flag).DefValue, 64)
		if err != nil {
			t.Fatalf("%s --%s default: %v", cmd.Name(), flag, err)
		}
		return v
	}
	def := func(cmd *cobra.Command, flag string) string { return cmd.Flags().Lookup(flag).DefValue }

	crawl, c := newCrawlCmd(), toCrawlOptions(&recipe.CrawlSpec{})
	for _, tc := range []struct {
		flag string
		got  int
	}{{"max-pages", c.MaxPages}, {"max-depth", c.MaxDepth}, {"concurrency", c.Concurrency}, {"chunk-tokens", c.ChunkTokens}, {"chunk-overlap", c.ChunkOverlap}} {
		if want := defInt(crawl, tc.flag); tc.got != want {
			t.Errorf("crawl %s: recipe default %d, flag default %d", tc.flag, tc.got, want)
		}
	}
	if c.Rate != defFloat(crawl, "rate") || c.Format != def(crawl, "format") || strconv.FormatBool(c.SameHost) != def(crawl, "same-host") {
		t.Errorf("crawl rate/format/same-host: recipe %v/%s/%s, flags %v/%s/%s", c.Rate, c.Format, strconv.FormatBool(c.SameHost), defFloat(crawl, "rate"), def(crawl, "format"), def(crawl, "same-host"))
	}
	// The explicitly-set values survive untouched.
	if c := toCrawlOptions(&recipe.CrawlSpec{MaxPages: 7, SameHost: ptr(false)}); c.MaxPages != 7 || c.SameHost {
		t.Errorf("explicit values lost: %+v", c)
	}

	batch, b := newBatchCmd(), toBatchOptions(&recipe.BatchSpec{})
	if b.Concurrency != defInt(batch, "concurrency") || b.Format != def(batch, "format") {
		t.Errorf("batch concurrency/format: recipe %d/%s, flags %d/%s", b.Concurrency, b.Format, defInt(batch, "concurrency"), def(batch, "format"))
	}
	if toScrapeOptions(&recipe.ScrapeSpec{}).Format != def(newScrapeCmd(), "format") {
		t.Error("scrape format default differs from the flag's")
	}
	if toWatchOptions(&recipe.WatchSpec{}).Every != def(newWatchCmd(), "every") {
		t.Error("watch every default differs from the flag's (both must be empty: required)")
	}
	if toResearchOptions(&recipe.ResearchSpec{}).Effort != def(newResearchCmd(), "effort") {
		t.Error("research effort default differs from the flag's")
	}
	// Research never prompts from a recipe.
	if !toResearchOptions(&recipe.ResearchSpec{}).Yes {
		t.Error("a research recipe must imply --yes")
	}
}

func ptr[T any](v T) *T { return &v }

// US-R3: --var overrides a reference, a declared default fills it, an
// undefined name and an unused override are both refused.
func TestRun_VarFlag(t *testing.T) {
	dir := t.TempDir()
	path := writeRecipe(t, dir, "crawl.yaml", "version: 1\nkind: crawl\nurl: https://example.com\nschema: "+priceSchema(t)+"\nmax_pages: ${PAGES:-50}\ndescription: top ${Q:-ten} pages\nprovider: openai\nmodel: gpt-4o-mini\n")
	t.Setenv("MAGPIE_OPENAI_API_KEY", "test-key")

	for _, tc := range []struct {
		name string
		vars []string
		want int
		q    string
	}{
		{"default", nil, 50, "ten"},
		{"override", []string{"--var", "PAGES=200", "--var", "Q=ten"}, 200, "ten"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testEnv(t, "cache.db")
			stdout, _, err := runRecipeRoot(t, path, append([]string{"--dry-run"}, tc.vars...)...)
			if err != nil {
				t.Fatalf("dry-run: %v", err)
			}
			d := parseDryRun(t, stdout)
			var opts crawlCLIOptions
			if err := json.Unmarshal(d.Options, &opts); err != nil {
				t.Fatalf("options: %v", err)
			}
			if opts.MaxPages != tc.want {
				t.Errorf("MaxPages = %d, want %d", opts.MaxPages, tc.want)
			}
			if d.Vars["Q"] != tc.q {
				t.Errorf("vars[Q] = %q, want %q", d.Vars["Q"], tc.q)
			}
		})
	}

	undefined := writeRecipe(t, dir, "undef.yaml", "version: 1\nkind: crawl\nurl: https://example.com\nschema: p.yaml\nmax_pages: ${PAGES}\n")
	_, stderr, err := runRecipeRoot(t, undefined)
	if codeOf(err) != 2 || !strings.Contains(stderr, `recipe: undefined variable "PAGES" (pass --var PAGES=… or declare vars.PAGES)`) {
		t.Errorf("undefined var: exit %d stderr %q", codeOf(err), stderr)
	}
	_, stderr, err = runRecipeRoot(t, path, "--var", "PAGS=3")
	if codeOf(err) != 2 || !strings.Contains(stderr, "recipe: --var PAGS is not used by this recipe") {
		t.Errorf("unused var: exit %d stderr %q", codeOf(err), stderr)
	}
	// Malformed --var values are usage errors naming the flag.
	for _, bad := range []string{"PAGES", "=5", ""} {
		_, stderr, err = runRecipeRoot(t, path, "--var", bad)
		if codeOf(err) != 2 || !strings.Contains(stderr, "run: --var ") || !strings.Contains(stderr, "NAME=value") {
			t.Errorf("--var %q: exit %d stderr %q", bad, codeOf(err), stderr)
		}
	}
	// Missing and oversized files.
	_, stderr, err = runRecipeRoot(t, filepath.Join(dir, "nope.yaml"))
	if codeOf(err) != 2 || !strings.Contains(stderr, "run: open recipe") {
		t.Errorf("missing file: exit %d stderr %q", codeOf(err), stderr)
	}
	big := writeRecipe(t, dir, "big.yaml", strings.Repeat("#", maxRecipeBytes+1))
	_, stderr, err = runRecipeRoot(t, big)
	if codeOf(err) != 2 || !strings.Contains(stderr, "exceeds") {
		t.Errorf("oversized file: exit %d stderr %q", codeOf(err), stderr)
	}
}
