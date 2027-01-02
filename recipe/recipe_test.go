package recipe

import (
	"strings"
	"sync"
	"testing"
)

// Pure tables over the parser, substitution and validation — no I/O, so
// every test here runs in parallel. The cli side (path resolution, the
// validateXxx hand-off, dry-run, e2e) lives in cli/run_test.go.

// parseAll runs the whole chain the CLI runs: parse → substitute → validate.
func parseAll(t *testing.T, doc string, vars map[string]string) (*Recipe, error) {
	t.Helper()
	r, err := Parse([]byte(doc))
	if err != nil {
		return nil, err
	}
	if err := r.Substitute(vars); err != nil {
		return nil, err
	}
	return r, r.Validate()
}

func mustParseAll(t *testing.T, doc string, vars map[string]string) *Recipe {
	t.Helper()
	r, err := parseAll(t, doc, vars)
	if err != nil {
		t.Fatalf("parse %q: %v", doc, err)
	}
	return r
}

const (
	scrapeDoc   = "version: 1\nkind: scrape\nurl: https://example.com/p\n"
	crawlDoc    = "version: 1\nkind: crawl\nurl: https://example.com\nschema: price.yaml\n"
	batchDoc    = "version: 1\nkind: batch\nurls: [https://example.com/a, https://example.com/b]\n"
	watchDoc    = "version: 1\nkind: watch\nurl: https://example.com\nevery: 5m\nonce: true\n"
	researchDoc = "version: 1\nkind: research\nquestion: what changed?\neffort: quick\n"
)

// US-R2: a key owned by another kind is refused before anything runs, and
// the message names the kind and the key. The vacuity guard beside it: the
// same key is accepted by the kind that owns it.
func TestParse_UnknownFieldPerKind(t *testing.T) {
	t.Parallel()
	cases := []struct {
		kind, foreignKey string
		base             string
	}{
		{"scrape", "max_pages", scrapeDoc},
		{"scrape", "urls", scrapeDoc},
		{"scrape", "question", scrapeDoc},
		{"crawl", "urls", crawlDoc},
		{"crawl", "every", crawlDoc},
		{"crawl", "question", crawlDoc},
		{"batch", "max_depth", batchDoc},
		{"batch", "webhook", batchDoc},
		{"watch", "schema", watchDoc},
		{"watch", "urls", watchDoc},
		{"research", "url", researchDoc},
		{"research", "max_pages", researchDoc},
		{"research", "no_cache", researchDoc},
	}
	for _, tc := range cases {
		t.Run(tc.kind+"/"+tc.foreignKey, func(t *testing.T) {
			t.Parallel()
			_, err := Parse([]byte(tc.base + tc.foreignKey + ": 1\n"))
			if err == nil {
				t.Fatalf("Parse accepted %q on a %s recipe", tc.foreignKey, tc.kind)
			}
			want := `recipe: ` + tc.kind + `: unknown field "` + tc.foreignKey + `"`
			if err.Error() != want {
				t.Errorf("err = %q, want %q", err, want)
			}
		})
	}
	// The owning kinds accept their keys (the guard: the rows above are
	// not passing because the key check rejects everything).
	for _, tc := range []struct {
		kind, key, doc string
	}{
		{"crawl", "max_pages", crawlDoc + "max_pages: 7\n"},
		{"batch", "urls", batchDoc},
		{"research", "question", researchDoc},
		{"watch", "every", watchDoc},
	} {
		t.Run("owns/"+tc.kind+"/"+tc.key, func(t *testing.T) {
			t.Parallel()
			if _, err := parseAll(t, tc.doc, nil); err != nil {
				t.Errorf("a %s recipe carrying %q must parse: %v", tc.kind, tc.key, err)
			}
		})
	}
	// Common keys are never "unknown" (name/description are text; vars a map).
	for _, key := range []string{"name", "description"} {
		if _, err := parseAll(t, scrapeDoc+key+": x\n", nil); err != nil {
			t.Errorf("common key %q rejected: %v", key, err)
		}
	}
	if _, err := parseAll(t, scrapeDoc+"vars: {A: \"1\"}\n", nil); err != nil {
		t.Errorf("common key %q rejected: %v", "vars", err)
	}
}

func TestParse_BadVersion(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, doc, want string
	}{
		{"version 2", "version: 2\nkind: scrape\nurl: x\n", "recipe: unsupported version 2 (this binary supports 1)"},
		{"version 0", "version: 0\nkind: scrape\nurl: x\n", "recipe: unsupported version 0 (this binary supports 1)"},
		{"missing version", "kind: scrape\nurl: x\n", "recipe: version is required (this binary supports 1)"},
		{"version is a string", "version: \"1\"\nkind: scrape\nurl: x\n", "recipe: version:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := Parse([]byte(tc.doc))
			if err == nil || !strings.HasPrefix(err.Error(), tc.want) {
				t.Errorf("err = %v, want prefix %q", err, tc.want)
			}
		})
	}
}

func TestParse_UnknownKind(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, doc, want string
	}{
		{"unknown", "version: 1\nkind: shopify\nurl: x\n", `recipe: kind must be one of scrape|crawl|batch|watch|research|pipeline (got "shopify")`},
		{"missing", "version: 1\nurl: x\n", "recipe: kind is required (one of scrape|crawl|batch|watch|research|pipeline)"},
		{"case sensitive", "version: 1\nkind: Scrape\nurl: x\n", `recipe: kind must be one of scrape|crawl|batch|watch|research|pipeline (got "Scrape")`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := Parse([]byte(tc.doc))
			if err == nil || err.Error() != tc.want {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestParse_Shape(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, doc, want string
	}{
		{"empty", "", "recipe: empty recipe"},
		{"comment only", "# nothing\n", "recipe: empty recipe"},
		{"a list", "- version: 1\n", "recipe: expected a mapping at line 1"},
		{"a scalar", "hello\n", "recipe: expected a mapping at line 1"},
		{"syntax", "version: 1\nkind: [scrape\nurl: x\n", "recipe: line "},
		{"duplicate key", scrapeDoc + "url: https://other\n", `recipe: duplicate key "url" at line 4`},
		{"vars not a map", scrapeDoc + "vars: 5\n", "recipe: vars:"},
		{"unknown common-looking key", scrapeDoc + "variable: 1\n", `recipe: scrape: unknown field "variable"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := Parse([]byte(tc.doc))
			if err == nil || !strings.HasPrefix(err.Error(), tc.want) {
				t.Errorf("err = %v, want prefix %q", err, tc.want)
			}
		})
	}
}

func TestParse_RequiredKeys(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, doc, want string
	}{
		{"scrape url", "version: 1\nkind: scrape\n", "recipe: scrape: url is required"},
		{"scrape url blank", "version: 1\nkind: scrape\nurl: \"  \"\n", "recipe: scrape: url is required"},
		{"crawl neither", "version: 1\nkind: crawl\nschema: p.yaml\n", "recipe: crawl: url or seeds_file is required"},
		{"batch urls", "version: 1\nkind: batch\n", "recipe: batch: urls is required (at least one)"},
		{"batch empty list", "version: 1\nkind: batch\nurls: []\n", "recipe: batch: urls is required (at least one)"},
		{"watch url", "version: 1\nkind: watch\nevery: 5m\n", "recipe: watch: url is required"},
		{"watch every", "version: 1\nkind: watch\nurl: https://x\n", "recipe: watch: every is required (e.g. 5m)"},
		{"research question", "version: 1\nkind: research\n", "recipe: research: question is required"},
		{"research blank question", "version: 1\nkind: research\nquestion: \" \"\n", "recipe: research: question is required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := parseAll(t, tc.doc, nil)
			if err == nil || err.Error() != tc.want {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

// Kind rules that live on the recipe side (the cobra Args validator owns
// url-vs-seeds-file on the CLI; the rest ride the shared validateXxx).
func TestParse_KindRules(t *testing.T) {
	t.Parallel()
	doc := crawlDoc + "seeds_file: seeds.txt\n"
	_, err := parseAll(t, doc, nil)
	if err == nil || err.Error() != "recipe: crawl: url and seeds_file are mutually exclusive (seeds_file takes no url)" {
		t.Errorf("url + seeds_file: err = %v", err)
	}
	if r := mustParseAll(t, "version: 1\nkind: crawl\nseeds_file: seeds.txt\nschema: p.yaml\n", nil); r.Crawl == nil || r.Crawl.SeedsFile != "seeds.txt" {
		t.Errorf("seeds_file alone must parse: %+v", r.Crawl)
	}
}

// Typed decode: ints, floats, bools, a pointer bool (the one key whose
// CLI default is not its zero value) and lists, with and without vars.
func TestParse_TypedDecode(t *testing.T) {
	t.Parallel()
	r := mustParseAll(t, crawlDoc+`
max_pages: 200
max_depth: 2
concurrency: 3
rate: 2.5
same_host: false
chunk: true
include: ["**/docs/**", "**/api/**"]
ignore_robots: true
`, nil)
	c := r.Crawl
	if c.MaxPages != 200 || c.MaxDepth != 2 || c.Concurrency != 3 || c.Rate != 2.5 || !c.Chunk || !c.IgnoreRobots {
		t.Errorf("scalars decoded wrong: %+v", c)
	}
	if c.SameHost == nil || *c.SameHost {
		t.Errorf("same_host: false must decode as an explicit false, got %+v", c.SameHost)
	}
	if len(c.Include) != 2 || c.Include[0] != "**/docs/**" || c.Include[1] != "**/api/**" {
		t.Errorf("include = %q", c.Include)
	}
	if r := mustParseAll(t, crawlDoc, nil); r.Crawl.SameHost != nil {
		t.Errorf("an absent same_host must stay nil (the CLI default applies), got %v", *r.Crawl.SameHost)
	}
	// A value that cannot decode into the field names the kind and the line.
	_, err := parseAll(t, crawlDoc+"max_pages: abc\n", nil)
	if err == nil || !strings.HasPrefix(err.Error(), "recipe: crawl: line ") || !strings.Contains(err.Error(), "cannot unmarshal") {
		t.Errorf("type error = %v, want recipe: crawl: line N: cannot unmarshal …", err)
	}
	_, err = parseAll(t, researchDoc+"json: [a]\n", nil)
	if err == nil || !strings.Contains(err.Error(), "cannot unmarshal") {
		t.Errorf("bool type error = %v", err)
	}
}

func TestSubstitute_DefaultAndOverride(t *testing.T) {
	t.Parallel()
	doc := crawlDoc + "max_pages: ${PAGES:-50}\n"
	if r := mustParseAll(t, doc, nil); r.Crawl.MaxPages != 50 {
		t.Errorf("default: max_pages = %d, want 50", r.Crawl.MaxPages)
	}
	if r := mustParseAll(t, doc, map[string]string{"PAGES": "200"}); r.Crawl.MaxPages != 200 {
		t.Errorf("override: max_pages = %d, want 200", r.Crawl.MaxPages)
	}
	// A declared default is used when the override is absent, and the
	// override wins when present.
	doc = crawlDoc + "max_pages: ${PAGES}\nvars:\n  PAGES: \"7\"\n"
	if r := mustParseAll(t, doc, nil); r.Crawl.MaxPages != 7 {
		t.Errorf("declared default: max_pages = %d, want 7", r.Crawl.MaxPages)
	}
	if r := mustParseAll(t, doc, map[string]string{"PAGES": "9"}); r.Crawl.MaxPages != 9 {
		t.Errorf("declared + override: max_pages = %d, want 9", r.Crawl.MaxPages)
	}
	// An empty default resolves to the empty string (a key may be cleared).
	r := mustParseAll(t, scrapeDoc+"out: ${OUT:-}\n", nil)
	if r.Scrape.Out != "" {
		t.Errorf("empty default: out = %q, want empty", r.Scrape.Out)
	}
	// The whole value, not just a prefix: a reference embedded in text.
	r = mustParseAll(t, scrapeDoc+"out: ${DIR}/r.json\n", map[string]string{"DIR": "out"})
	if r.Scrape.Out != "out/r.json" {
		t.Errorf("embedded reference: out = %q, want out/r.json", r.Scrape.Out)
	}
}

func TestSubstitute_TypedFieldsAndLists(t *testing.T) {
	t.Parallel()
	// A quoted template resolves to an int (the scalar is re-resolved after
	// substitution, whatever its quoting); a var may hold a bool; references
	// work inside lists and in the common text keys.
	doc := scrapeDoc + `
description: Notes on ${Q}
name: run-${Q}
render: static
include: ["${SEL}", ".other"]
actions:
  - wait ${MS}
  - click ${SEL}
`
	vars := map[string]string{"Q": "widgets", "SEL": ".main", "MS": "250"}
	r := mustParseAll(t, doc, vars)
	if r.Description != "Notes on widgets" || r.Name != "run-widgets" {
		t.Errorf("text keys: name=%q description=%q", r.Name, r.Description)
	}
	if len(r.Scrape.Include) != 2 || r.Scrape.Include[0] != ".main" || r.Scrape.Include[1] != ".other" {
		t.Errorf("include = %q, want the substituted element and the literal one", r.Scrape.Include)
	}
	if len(r.Scrape.Actions) != 2 || r.Scrape.Actions[0] != "wait 250" || r.Scrape.Actions[1] != "click .main" {
		t.Errorf("actions = %q", r.Scrape.Actions)
	}
	// A bool from a var, quoted or not; an int from a quoted template.
	r = mustParseAll(t, researchDoc+"json: ${J}\n", map[string]string{"J": "true"})
	if !r.Research.JSON {
		t.Errorf("json: ${J=true} must decode true")
	}
	r = mustParseAll(t, researchDoc+`json: "${J}"`+"\n", map[string]string{"J": "false"})
	if r.Research.JSON {
		t.Errorf(`json: "${J=false}" must decode false`)
	}
	r = mustParseAll(t, crawlDoc+`max_pages: "${N}"`+"\n", map[string]string{"N": "12"})
	if r.Crawl.MaxPages != 12 {
		t.Errorf(`quoted "${N}" into int = %d, want 12`, r.Crawl.MaxPages)
	}
	// A var that reads like a bool stays a string in a string field.
	r = mustParseAll(t, scrapeDoc+"out: ${O}\n", map[string]string{"O": "true"})
	if r.Scrape.Out != "true" {
		t.Errorf("out = %q, want the literal string true", r.Scrape.Out)
	}
}

func TestSubstitute_Undefined(t *testing.T) {
	t.Parallel()
	_, err := parseAll(t, crawlDoc+"max_pages: ${PAGES}\n", nil)
	want := `recipe: undefined variable "PAGES" (pass --var PAGES=… or declare vars.PAGES)`
	if err == nil || err.Error() != want {
		t.Errorf("err = %v, want %q", err, want)
	}
	// The first undefined name is reported; a defined one beside it is fine.
	_, err = parseAll(t, crawlDoc+"max_pages: ${A:-1}\nmax_depth: ${B}\n", map[string]string{"A": "5"})
	if err == nil || !strings.Contains(err.Error(), `undefined variable "B"`) {
		t.Errorf("err = %v, want B named", err)
	}
}

func TestSubstitute_UnusedOverride(t *testing.T) {
	t.Parallel()
	_, err := parseAll(t, crawlDoc+"max_pages: ${PAGES:-50}\n", map[string]string{"PAGS": "3"})
	want := "recipe: --var PAGS is not used by this recipe"
	if err == nil || err.Error() != want {
		t.Errorf("err = %v, want %q", err, want)
	}
	// Vacuity guard: the same name declared in vars is accepted (an override
	// of a declared default nothing references is not a typo).
	if _, err := parseAll(t, crawlDoc+"vars:\n  PAGS: \"3\"\n", map[string]string{"PAGS": "4"}); err != nil {
		t.Errorf("declared name overridden: %v", err)
	}
	// version, kind and the vars defaults are literal: a reference there is
	// neither substituted nor an undefined-variable error.
	r := mustParseAll(t, "version: 1\nkind: scrape\nurl: x\ndescription: ${D}\nvars:\n  D: \"${E}\"\n", nil)
	if r.Description != "${E}" {
		t.Errorf("a default is a literal value: description = %q, want ${E} verbatim", r.Description)
	}
}

// US-R4: a hostile --var value cannot add keys — substitution touches
// scalar nodes only, after the document's structure is fixed.
func TestSubstitute_NoStructureInjection(t *testing.T) {
	t.Parallel()
	hostile := "x\nmax_pages: 9999\n"
	r := mustParseAll(t, crawlDoc+"max_pages: 7\ndescription: ${NOTE}\n", map[string]string{"NOTE": hostile})
	if r.Crawl.MaxPages != 7 {
		t.Errorf("max_pages = %d, want the recipe's 7 (injected %d)", r.Crawl.MaxPages, 9999)
	}
	if r.Description != hostile {
		t.Errorf("description = %q, want the raw text %q", r.Description, hostile)
	}
	// Into a list element: still exactly one element, the raw text.
	r = mustParseAll(t, crawlDoc+"include: [\"${X}\"]\n", map[string]string{"X": "a\"]\nmax_pages: 1\n#"})
	if len(r.Crawl.Include) != 1 || r.Crawl.Include[0] != "a\"]\nmax_pages: 1\n#" {
		t.Errorf("include = %q, want one raw element", r.Crawl.Include)
	}
	if r.Crawl.MaxPages != 0 {
		t.Errorf("max_pages = %d, want the zero value (nothing was injected)", r.Crawl.MaxPages)
	}
	// A value shaped like a nested mapping stays one string.
	r = mustParseAll(t, scrapeDoc+"description: ${NOTE}\n", map[string]string{"NOTE": "a:\n  b: 1\n  - x"})
	if r.Description != "a:\n  b: 1\n  - x" || r.Scrape == nil || r.Scrape.URL != "https://example.com/p" {
		t.Errorf("mapping-shaped value changed the document: %+v / %+v", r.Description, r.Scrape)
	}
	// A typed field cannot be turned into a list either: the decode refuses.
	_, err := parseAll(t, crawlDoc+"max_pages: ${N}\n", map[string]string{"N": "1\n- 2"})
	if err == nil || !strings.Contains(err.Error(), "cannot unmarshal") {
		t.Errorf("list-shaped value into an int field: err = %v, want a decode error", err)
	}
}

func TestSubstitute_Malformed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, line, want string
	}{
		{"unclosed", "description: \"${X\"\n", `recipe: malformed variable reference "${X" at line 4`},
		{"bad name", "description: ${1X}\n", `recipe: malformed variable reference "${1X}" at line 4`},
		{"nested default", "description: \"${X:${Y}}\"\n", `recipe: malformed variable reference "${X:${Y}" at line 4`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, err := Parse([]byte(scrapeDoc + tc.line))
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			err = r.Substitute(nil)
			if err == nil || err.Error() != tc.want {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
	// "$NAME" without braces and "$100" are plain text.
	r := mustParseAll(t, scrapeDoc+"description: $HOME costs $100\n", nil)
	if r.Description != "$HOME costs $100" {
		t.Errorf("description = %q, want the literal text", r.Description)
	}
}

// Validate on a Recipe that never went through Substitute names the
// missing step instead of dereferencing a nil spec.
func TestValidate_BeforeSubstitute(t *testing.T) {
	t.Parallel()
	err := (&Recipe{}).Validate()
	if err == nil || err.Error() != "recipe: substitute before validate" {
		t.Errorf("zero Recipe Validate = %v", err)
	}
	r, err := Parse([]byte(scrapeDoc))
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Validate(); err == nil || err.Error() != "recipe: substitute before validate" {
		t.Errorf("parsed-but-not-substituted Validate = %v", err)
	}
	// Substituting twice is harmless (idempotent: the same document).
	r.Substitute(nil) //nolint:errcheck // asserted below
	if err := r.Substitute(map[string]string{}); err != nil {
		t.Errorf("second Substitute: %v", err)
	}
	if r.Scrape == nil || r.Scrape.URL != "https://example.com/p" {
		t.Errorf("spec after a second Substitute = %+v", r.Scrape)
	}
}

func TestResolvedVars(t *testing.T) {
	t.Parallel()
	r := mustParseAll(t, crawlDoc+"max_pages: ${PAGES:-50}\ndescription: ${NOTE}\nvars:\n  UNUSED: \"1\"\n", map[string]string{"NOTE": "n"})
	got := r.ResolvedVars()
	want := map[string]string{"PAGES": "50", "NOTE": "n", "UNUSED": "1"}
	if len(got) != len(want) {
		t.Fatalf("ResolvedVars = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("ResolvedVars[%s] = %q, want %q", k, got[k], v)
		}
	}
	if r := mustParseAll(t, scrapeDoc, nil); r.ResolvedVars() == nil {
		t.Error("ResolvedVars must never be nil (it is printed as a JSON object)")
	}
}

// SpecKeys is the reflection the cli parity test needs: every yaml key of
// a kind's spec, and nothing else.
func TestSpecKeys(t *testing.T) {
	t.Parallel()
	for kind, want := range map[Kind][]string{
		KindScrape:   {"url", "schema", "vertical", "render", "page_format", "format", "out", "no_cache", "include", "exclude", "only_main_content", "header_profile", "as", "cookies", "browser", "viewport", "lang", "actions", "capture_xhr", "suggest_api", "cdp_url", "headers", "block_assets", "block_trackers", "full_page", "provider", "model"},
		KindWatch:    {"url", "every", "webhook", "once", "render", "lang", "jq", "json_diff"},
		KindResearch: {"question", "effort", "provider", "model", "judge_provider", "judge_model", "allow_domain", "deny_domain", "prefer_domain", "search_provider", "from", "to", "json"},
	} {
		got, err := SpecKeys(kind)
		if err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%s keys = %v, want %v", kind, got, want)
		}
	}
	if _, err := SpecKeys(Kind("shopify")); err == nil {
		t.Error("an unknown kind must error")
	}
}

// The chain keeps no shared state: concurrent parses under -race are the
// evidence (nothing in the package is a package-level mutable).
func TestParse_Concurrent(t *testing.T) {
	t.Parallel()
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			if _, err := parseAll(t, crawlDoc, nil); err != nil {
				t.Errorf("concurrent parse: %v", err)
			}
		})
	}
	wg.Wait()
}
