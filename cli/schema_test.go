package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/vertical"
	"github.com/zalando/go-keyring"
)

// `magpie schema` — the five forms, driven through the real root command
// (Cobra dispatch, flag parsing and output included). No t.Parallel: every
// test points the schema library at a temp config dir.

func runSchemaCmd(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	resetGlobals()
	root := rootCmd()
	root.SetArgs(append([]string{"schema"}, args...))
	stdout, stderr = captureOutput(t, func() { err = root.Execute() })
	return
}

func verticalNameList() []string {
	var names []string
	for _, info := range vertical.List() {
		names = append(names, info.Name)
	}
	return names
}

func TestSchema_VerticalPrintsGolden(t *testing.T) {
	libraryDir(t)
	names := verticalNameList()
	if len(names) != 27 {
		t.Fatalf("vertical.List() = %d, want 27", len(names))
	}
	for _, name := range names {
		stdout, _, err := runSchemaCmd(t, name)
		if err != nil {
			t.Errorf("schema %s: %v", name, err)
			continue
		}
		want := string(mustRead(t, filepath.Join("..", "testdata", "vertical", "schema", name+".json")))
		if stdout != want {
			t.Errorf("schema %s output differs from its golden (%d vs %d bytes):\n%s", name, len(stdout), len(want), stdout)
		}
	}
}

func TestSchema_VerticalSave(t *testing.T) {
	dir := libraryDir(t)
	stdout, stderr, err := runSchemaCmd(t, "arxiv", "--save", "arxiv-base")
	if err != nil {
		t.Fatalf("schema arxiv --save arxiv-base: %v", err)
	}
	if !strings.Contains(stdout, `"title": "arXiv"`) {
		t.Errorf("--save swallowed the schema on stdout:\n%s", stdout)
	}
	if want := filepath.Join(dir, "arxiv-base.json"); !strings.Contains(stderr, want) {
		t.Errorf("stderr = %q, want the saved path %s", stderr, want)
	}
	if _, _, err := extract.ResolveSchema(dir, "arxiv-base"); err != nil {
		t.Errorf("ResolveSchema(arxiv-base): %v", err)
	}
	if out, _, err := runSchemaCmd(t, "ls"); err != nil || !strings.Contains(out, "arxiv-base") {
		t.Errorf("ls = %q, %v; want arxiv-base listed", out, err)
	}
	if out, _, err := runSchemaCmd(t, "validate", "arxiv-base"); err != nil || !strings.Contains(out, "ok: 5 fields (4 cacheable)") {
		t.Errorf("validate arxiv-base = %q, %v; want ok: 5 fields (4 cacheable)", out, err)
	}
	// Round trip: the saved entry is what --schema arxiv-base now loads.
	sch, err := loadSchemaRef("arxiv-base")
	if err != nil || len(extract.SchemaFields(sch)) != 5 {
		t.Errorf("loadSchemaRef(arxiv-base) = %v, %v; want the 5-field arxiv schema", sch, err)
	}
	// Saving over an existing name is refused (no --replace on this form).
	if _, _, err := runSchemaCmd(t, "arxiv", "--save", "arxiv-base"); codeOf(err) != 2 || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("second --save arxiv-base = %d, %v; want exit 2 already exists", codeOf(err), err)
	}
}

func TestSchema_UnknownVerticalExit2(t *testing.T) {
	libraryDir(t)
	_, _, err := runSchemaCmd(t, "nope")
	if codeOf(err) != 2 {
		t.Fatalf("schema nope exit = %d, want 2 (err=%v)", codeOf(err), err)
	}
	if want := strings.Join(verticalNameList(), ", "); !strings.Contains(err.Error(), want) {
		t.Errorf("error = %q, want it to list every name: %s", err, want)
	}
	if _, _, err := runSchemaCmd(t); codeOf(err) != 2 {
		t.Errorf("bare `schema` exit = %d, want 2 (err=%v)", codeOf(err), err)
	}
	if _, _, err := runSchemaCmd(t, "arxiv", "extra"); err == nil {
		t.Error("schema with two positionals = nil error, want a usage error")
	}
}

func TestSchema_LS(t *testing.T) {
	dir := libraryDir(t)
	saveLibrary(t, "product")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "broken.yaml"), []byte("type: ["), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("not a schema"), 0o644); err != nil {
		t.Fatal(err)
	}
	stdout, _, err := runSchemaCmd(t, "ls")
	if err != nil {
		t.Fatalf("ls: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	if len(lines) != 3 || !slices.Equal(strings.Fields(lines[0]), []string{"NAME", "FIELDS", "ERR"}) {
		t.Fatalf("ls table = %q, want a NAME FIELDS ERR header + 2 rows", stdout)
	}
	if !strings.Contains(lines[1], "broken") || !strings.Contains(lines[1], "extract: ") {
		t.Errorf("broken row = %q, want the entry's parse/compile error", lines[1])
	}
	if !strings.Contains(lines[2], "product") || !strings.Contains(lines[2], "name") || strings.Contains(lines[2], "notes") {
		t.Errorf("product row = %q, want its fields and no .txt entries", lines[2])
	}

	stdout, _, err = runSchemaCmd(t, "ls", "--json")
	if err != nil {
		t.Fatalf("ls --json: %v", err)
	}
	var ents []extract.SchemaEntry
	if err := json.Unmarshal([]byte(stdout), &ents); err != nil {
		t.Fatalf("ls --json = %q: %v", stdout, err)
	}
	if len(ents) != 2 || ents[0].Name != "broken" || ents[0].Err == "" || ents[1].Name != "product" || ents[1].Err != "" {
		t.Errorf("ls --json = %+v, want broken (with err) then product", ents)
	}
	// The human table and --json carry the same error text.
	if !strings.Contains(lines[1], ents[0].Err) {
		t.Errorf("broken row %q does not carry the JSON entry's err %q", lines[1], ents[0].Err)
	}
	if !slices.Equal(ents[1].Fields, []string{"name", "price"}) || ents[1].Path != filepath.Join(dir, "product.yaml") {
		t.Errorf("product entry = %+v", ents[1])
	}

	// An empty library is a quiet exit 0 with a hint, not an error.
	empty := libraryDir(t)
	_, stderr, err := runSchemaCmd(t, "ls")
	if err != nil || !strings.Contains(stderr, empty) {
		t.Errorf("empty ls = %q, %v; want exit 0 naming %s", stderr, err, empty)
	}
}

func TestSchema_New(t *testing.T) {
	dir := libraryDir(t)
	_, stderr, err := runSchemaCmd(t, "new", "product")
	if err != nil {
		t.Fatalf("new product: %v", err)
	}
	sch, err := extract.LoadSchema(filepath.Join(dir, "product.json"))
	if err != nil {
		t.Fatalf("the starter does not compile: %v", err)
	}
	if fields := extract.SchemaFields(sch); !slices.Equal(fields, []string{"name", "price"}) {
		t.Errorf("starter fields = %v, want [name price]", fields)
	}
	if !strings.Contains(stderr, filepath.Join(dir, "product.json")) {
		t.Errorf("stderr = %q, want the saved path", stderr)
	}

	if _, _, err := runSchemaCmd(t, "new", "paper-copy", "--from", "arxiv"); err != nil {
		t.Fatalf("new --from arxiv: %v", err)
	}
	sch, _, err = extract.ResolveSchema(dir, "paper-copy")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(sch.Raw, verticalSchemaDecoded(t, "arxiv")) {
		t.Errorf("new --from arxiv saved %v, want Schema(\"arxiv\") verbatim", sch.Raw)
	}

	for _, args := range [][]string{
		{"new", "Product"},
		{"new", "paper-copy", "--from", "nope"},
		{"new", "product"},
	} {
		before := librarySnapshot(t, dir)
		_, _, err := runSchemaCmd(t, args...)
		if codeOf(err) != 2 {
			t.Errorf("schema %v exit = %d, want 2 (err=%v)", args, codeOf(err), err)
		}
		if !reflect.DeepEqual(before, librarySnapshot(t, dir)) {
			t.Errorf("schema %v changed the library:\n%v", args, librarySnapshot(t, dir))
		}
	}
	if _, _, err := runSchemaCmd(t, "new", "product", "--replace"); err != nil {
		t.Errorf("new product --replace: %v", err)
	}
}

// verticalSchemaDecoded marshals a vertical schema and decodes it the way ParseSchema
// does, so DeepEqual compares like with like.
func verticalSchemaDecoded(t *testing.T, name string) map[string]any {
	t.Helper()
	sch, ok := vertical.Schema(name)
	if !ok {
		t.Fatalf("Schema(%q) missing", name)
	}
	raw, err := json.Marshal(sch)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func librarySnapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	ents, err := extract.ListSchemas(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		out[e.Name+filepath.Ext(e.Path)] = e.Text
	}
	return out
}

func TestSchema_Validate(t *testing.T) {
	dir := libraryDir(t)
	saveLibrary(t, "product")
	for _, tc := range []struct {
		ref  string
		want string
	}{
		{"product", "ok: 2 fields (2 cacheable)"},                                                           // library name
		{filepath.Join(dir, "product.yaml"), "ok: 2 fields (2 cacheable)"},                                  // path
		{filepath.Join("..", "testdata", "vertical", "schema", "arxiv.json"), "ok: 5 fields (4 cacheable)"}, // authors is an array: not cacheable
	} {
		stdout, _, err := runSchemaCmd(t, "validate", tc.ref)
		if err != nil || strings.TrimSpace(stdout) != tc.want {
			t.Errorf("validate %s = %q, %v; want %q", tc.ref, stdout, err, tc.want)
		}
	}

	good := filepath.Join(t.TempDir(), "good.json")
	writeRecord(t, good, `{"name":"Widget","price":12.99}`)
	bad := filepath.Join(t.TempDir(), "bad.json")
	writeRecord(t, bad, `{"name":"Widget","price":"12.99"}`)
	if out, _, err := runSchemaCmd(t, "validate", "product", "--record", good); err != nil || !strings.Contains(out, "record valid") {
		t.Errorf("validate --record good = %q, %v; want record valid", out, err)
	}
	_, _, err := runSchemaCmd(t, "validate", "product", "--record", bad)
	if codeOf(err) != 1 {
		t.Fatalf("validate --record bad exit = %d, want 1 (err=%v)", codeOf(err), err)
	}
	if want := "- at '/price': got string, want number"; !strings.Contains(err.Error(), want) {
		t.Errorf("error = %q, want the jsonschema/v6 text verbatim: %s", err, want)
	}
	if _, _, err := runSchemaCmd(t, "validate", "nope"); codeOf(err) != 2 {
		t.Errorf("validate nope exit = %d, want 2 (not in the library)", codeOf(err))
	}
	// An empty ref is a usage error, never a nil-schema panic: loadSchemaRef("")
	// returns (nil, nil) by contract.
	for _, ref := range []string{"", "  "} {
		_, _, err := runSchemaCmd(t, "validate", ref)
		if codeOf(err) != 2 || !strings.Contains(err.Error(), "name a schema file or a library name") {
			t.Errorf("validate %q exit = %d (%v), want 2 naming the rule", ref, codeOf(err), err)
		}
	}
	if _, _, err := runSchemaCmd(t, "validate", "", "--record", good); codeOf(err) != 2 {
		t.Errorf("validate \"\" --record exit = %d, want 2", codeOf(err))
	}
}

func writeRecord(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSchema_Draft(t *testing.T) {
	dir := libraryDir(t)
	fakeLLM(t, `{"type":"object","title":"Book Deal","properties":{"title":{"type":"string","description":"The title"}}}`)
	stdout, _, err := runSchemaCmd(t, "draft", "book title", "--provider", "openai", "--model", "gpt-4o-mini")
	if err != nil {
		t.Fatalf("draft: %v", err)
	}
	var drafted map[string]any
	if err := json.Unmarshal([]byte(stdout), &drafted); err != nil || drafted["title"] != "Book Deal" {
		t.Errorf("draft stdout = %q, want the drafted schema JSON", stdout)
	}
	ents, err := extract.ListSchemas(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 0 {
		t.Errorf("draft without --save wrote %v", ents)
	}

	_, stderr, err := runSchemaCmd(t, "draft", "book title", "--provider", "openai", "--model", "gpt-4o-mini", "--save")
	if err != nil {
		t.Fatalf("draft --save: %v", err)
	}
	sch, path, err := extract.ResolveSchema(dir, "book-deal")
	if err != nil || filepath.Base(path) != "book-deal.json" || len(extract.SchemaFields(sch)) != 1 {
		t.Errorf("--save = %s, %v; want book-deal.json (SlugName of the title) in the library", path, err)
	}
	if !strings.Contains(stderr, path) {
		t.Errorf("stderr = %q, want the saved path %s", stderr, path)
	}

	if _, _, err := runSchemaCmd(t, "draft", "  "); codeOf(err) != 2 {
		t.Errorf("blank description exit = %d, want 2 (err=%v)", codeOf(err), err)
	}

	// Missing key: exit 7 before any request (the extract/scrape class).
	keyring.MockInit()
	t.Setenv("MAGPIE_OPENAI_API_KEY", "")
	t.Setenv("MAGPIE_API_KEY", "")
	_, _, err = runSchemaCmd(t, "draft", "book title", "--provider", "openai", "--model", "gpt-4o-mini")
	if codeOf(err) != 7 || !strings.Contains(err.Error(), "MAGPIE_OPENAI_API_KEY") {
		t.Errorf("keyless draft = %d, %v; want exit 7 naming the env var", codeOf(err), err)
	}
}

func TestSchema_Completions(t *testing.T) {
	got, directive := runComplete(t, "schema", "")
	if directive != ":4" {
		t.Errorf("directive = %q, want :4 (ShellCompDirectiveNoFileComp)", directive)
	}
	var names []string
	for _, line := range got {
		name, _, _ := strings.Cut(line, "\t") // subcommands carry a description after a tab
		names = append(names, name)
	}
	// Cobra lists the registered subcommands (alphabetical) before ValidArgs;
	// the set is the contract: every vertical once, plus the four forms.
	want := append(verticalNameList(), "ls", "new", "validate", "draft")
	slices.Sort(names)
	slices.Sort(want)
	if !slices.Equal(names, want) {
		t.Errorf("__complete schema \"\" = %q, want the set %q (every vertical once + ls new validate draft)", names, want)
	}
	got, _ = runComplete(t, "schema", "ar")
	if !slices.Equal(got, []string{"arxiv", "article"}) && !slices.Equal(got, []string{"article", "arxiv"}) {
		t.Errorf("__complete schema ar = %q, want arxiv and article", got)
	}
	got, _ = runComplete(t, "schema", "new", "--from", "am")
	if !slices.Equal(got, []string{"amazon_product"}) {
		t.Errorf("__complete schema new --from am = %q, want amazon_product", got)
	}
}
