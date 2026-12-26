package extract_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/motherlodelab/magpie/extract"
)

// The shared schema library (extract/library.go), parity table lifted from
// magpie-desktop/internal/service/schemas_test.go: the name rule, the
// extension order, replace-keeps-ext, the atomic write and the 256 KiB cap
// behave exactly as the desktop's copy did, so F-06b can delete that copy.
// The FS rows (each owns a t.TempDir() library) run serially; the pure
// rows (name rule, fields, slug) take t.Parallel().

const libraryBookSchema = `{"type":"object","title":"Book","properties":{"title":{"type":"string"},"price":{"type":"number"}}}`

func libraryNames(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

func writeLibraryFile(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSchemaNameRe(t *testing.T) {
	t.Parallel()
	for _, ok := range []string{"product", "a1", "x-y_z", strings.Repeat("a", 64)} {
		if !extract.SchemaNameRe.MatchString(ok) {
			t.Errorf("SchemaNameRe rejects %q", ok)
		}
	}
	for _, bad := range []string{"Product", "-lead", "a.b", "a/b", "..", strings.Repeat("a", 65), ""} {
		if extract.SchemaNameRe.MatchString(bad) {
			t.Errorf("SchemaNameRe accepts %q", bad)
		}
	}
}

func TestListSchemas(t *testing.T) {
	t.Run("missing dir is an empty library", func(t *testing.T) {
		got, err := extract.ListSchemas(filepath.Join(t.TempDir(), "nope"))
		if err != nil || got == nil || len(got) != 0 {
			t.Fatalf("ListSchemas(missing) = %#v, %v; want a non-nil empty list", got, err)
		}
		b, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		if string(b) != "[]" {
			t.Errorf("empty library marshals as %s, want []", b)
		}
	})

	t.Run("lists schemas sorted; a broken entry never hides the rest", func(t *testing.T) {
		dir := t.TempDir()
		for name, body := range map[string]string{
			"book.yaml":     libraryBookSchema, // JSON parses under every extension
			"broken.json":   "type: [",
			"notes.txt":     libraryBookSchema,
			"book.json.tmp": libraryBookSchema,
			"big.yml":       `{"type":"object"}` + strings.Repeat(" ", extract.MaxSchemaBytes),
			"a1.yaml":       "type: object\nproperties:\n  zebra: {type: string}\n  apple: {type: number}\n",
		} {
			writeLibraryFile(t, dir, name, body)
		}
		if err := os.Mkdir(filepath.Join(dir, "sub.json"), 0o755); err != nil {
			t.Fatal(err)
		}
		got, err := extract.ListSchemas(dir)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, e := range got {
			names = append(names, e.Name)
			if e.Fields == nil {
				t.Errorf("%s: Fields is nil, want [] (never null)", e.Name)
			}
			if !filepath.IsAbs(e.Path) && !strings.HasPrefix(e.Path, dir) {
				t.Errorf("%s: Path = %q, want inside %s", e.Name, e.Path, dir)
			}
		}
		if want := []string{"a1", "big", "book", "broken"}; !slices.Equal(names, want) {
			t.Fatalf("listed %v, want %v (.txt, .tmp, a dir and a bare name skipped; sorted)", names, want)
		}
		if got[0].Fields == nil || !reflect.DeepEqual(got[0].Fields, []string{"apple", "zebra"}) {
			t.Errorf("a1 fields = %v, want [apple zebra] sorted from properties", got[0].Fields)
		}
		if big := got[1]; big.Err != "larger than 256 KiB" || big.Text != "" {
			t.Errorf("big = err %q, %d bytes of text; want the size error and no text", big.Err, len(big.Text))
		}
		if book := got[2]; book.Err != "" || book.Text != libraryBookSchema || !slices.Equal(book.Fields, []string{"price", "title"}) {
			t.Errorf("book = %+v, want a usable entry with sorted fields", book)
		}
		if broken := got[3]; broken.Err == "" || broken.Text != "type: [" {
			t.Errorf("broken = %+v, want listed with its compile error", broken)
		}
	})
}

func TestResolveSchema(t *testing.T) {
	t.Run("json wins over yaml, then yml", func(t *testing.T) {
		dir := t.TempDir()
		writeLibraryFile(t, dir, "x.json", `{"type":"object","properties":{"from":{"type":"string"}},"title":"json"}`)
		writeLibraryFile(t, dir, "x.yaml", "type: object\ntitle: yaml\n")
		writeLibraryFile(t, dir, "x.yml", "type: object\ntitle: yml\n")
		writeLibraryFile(t, dir, "y.yaml", "type: object\ntitle: yaml\n")
		writeLibraryFile(t, dir, "y.yml", "type: object\ntitle: yml\n")
		sch, path, err := extract.ResolveSchema(dir, "x")
		if err != nil {
			t.Fatalf("ResolveSchema(x): %v", err)
		}
		if filepath.Base(path) != "x.json" || !strings.Contains(path, dir) {
			t.Errorf("x resolved to %q, want x.json inside %s", path, dir)
		}
		if raw, _ := sch.Raw.(map[string]any); raw["title"] != "json" {
			t.Errorf("x loaded %v, want the .json document", raw["title"])
		}
		if _, path, err = extract.ResolveSchema(dir, "y"); err != nil || filepath.Base(path) != "y.yaml" {
			t.Errorf("y resolved to %q, %v; want y.yaml before y.yml", path, err)
		}
	})

	t.Run("not found names the dir and the name", func(t *testing.T) {
		dir := t.TempDir()
		_, path, err := extract.ResolveSchema(dir, "nope")
		if err == nil || path != "" {
			t.Fatalf("ResolveSchema(nope) = %q, %v; want (\"\", error)", path, err)
		}
		if !strings.Contains(err.Error(), dir) || !strings.Contains(err.Error(), "nope") {
			t.Errorf("err = %v, want it to name %s and nope", err, dir)
		}
	})

	t.Run("an oversized entry is refused with ls's verdict", func(t *testing.T) {
		dir := t.TempDir()
		path := writeLibraryFile(t, dir, "big.yaml", `{"type":"object"}`+strings.Repeat(" ", extract.MaxSchemaBytes))
		sch, got, err := extract.ResolveSchema(dir, "big")
		if err == nil || sch != nil || got != path || !strings.Contains(err.Error(), "larger than 256 KiB") {
			t.Fatalf("ResolveSchema(big) = %v, %q, %v; want the path and the cap error", sch, got, err)
		}
		entries, lerr := extract.ListSchemas(dir)
		if lerr != nil || len(entries) != 1 || entries[0].Err != "larger than 256 KiB" {
			t.Errorf("ListSchemas = %+v, %v; want the same verdict", entries, lerr)
		}
	})

	t.Run("a broken library entry resolves with its compile error", func(t *testing.T) {
		dir := t.TempDir()
		path := writeLibraryFile(t, dir, "bad.json", "type: [")
		_, got, err := extract.ResolveSchema(dir, "bad")
		if err == nil || got != path {
			t.Errorf("ResolveSchema(bad) = %q, %v; want the entry's path and its compile error", got, err)
		}
	})

	t.Run("a name never escapes the library dir", func(t *testing.T) {
		root := t.TempDir()
		dir := filepath.Join(root, "schemas")
		outside := writeLibraryFile(t, root, "secret.json", libraryBookSchema)
		for _, name := range []string{"..", "../secret", filepath.Join("..", "secret")} {
			if _, path, err := extract.ResolveSchema(dir, name); err == nil || path != "" {
				t.Errorf("ResolveSchema(%q) = %q, %v; want not-found (outside file is %s)", name, path, err, outside)
			}
		}
	})
}

func TestSchemaFields(t *testing.T) {
	t.Parallel()
	sch, err := extract.ParseSchema([]byte(`{"type":"object","properties":{"b":{"type":"string"},"a":{"type":"number"},"c":{"type":"string"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := extract.SchemaFields(sch); !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Errorf("SchemaFields = %v, want [a b c] sorted", got)
	}
	for _, raw := range []string{`{"type":"string"}`, `{"type":"object"}`, `{"type":"object","properties":{}}`} {
		bare, err := extract.ParseSchema([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		if got := extract.SchemaFields(bare); got != nil {
			t.Errorf("SchemaFields(%s) = %v, want nil", raw, got)
		}
	}
}

func TestSaveSchema_New(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "schemas") // nothing created yet
	book, err := extract.SaveSchema(dir, "book", libraryBookSchema, false)
	if err != nil {
		t.Fatalf("SaveSchema(json): %v", err)
	}
	path := filepath.Join(dir, "book.json")
	if book.Name != "book" || book.Path != path || book.Text != libraryBookSchema || book.Err != "" {
		t.Errorf("saved entry = %+v, want book at %s", book, path)
	}
	if !slices.Equal(book.Fields, []string{"price", "title"}) {
		t.Errorf("fields = %v, want [price title] (sorted)", book.Fields)
	}
	yaml := "type: object\nproperties:\n  isbn:\n    type: string\n"
	job, err := extract.SaveSchema(dir, "  job  ", yaml, false)
	if err != nil || job.Path != filepath.Join(dir, "job.yaml") {
		t.Errorf("new YAML save = %s, %v; want job.yaml (trimmed name, YAML extension)", job.Path, err)
	}
	if got := libraryNames(t, dir); !slices.Equal(got, []string{"book.json", "job.yaml"}) {
		t.Errorf("library = %v, want exactly the two files and no *.tmp left", got)
	}
	if runtime.GOOS == "windows" {
		return // perms are not enforced on Windows
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("book.json mode = %v, %v; want 0600", fi, err)
	}
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("schemas dir mode = %v, %v; want 0700", fi, err)
	}
}

func TestSaveSchema_ReplaceKeepsExt(t *testing.T) {
	dir := t.TempDir()
	path := writeLibraryFile(t, dir, "x.yaml", "type: object\ntitle: old\n")
	re, err := extract.SaveSchema(dir, "x", libraryBookSchema, true)
	if err != nil {
		t.Fatalf("replace: %v", err)
	}
	if re.Path != path || !slices.Equal(re.Fields, []string{"price", "title"}) {
		t.Errorf("replace = %s %v, want the same path %s with the new fields", re.Path, re.Fields, path)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != libraryBookSchema {
		t.Errorf("replace left %q, %v; want the JSON text", b, err)
	}
	if got := libraryNames(t, dir); !slices.Equal(got, []string{"x.yaml"}) {
		t.Errorf("library = %v, want x.yaml only (no x.json twin, no *.tmp)", got)
	}
}

// TestSaveSchema_ConcurrentReplace is the regression guard for two saves
// of one name at once (the desktop saves from several windows; the CLI
// beside it): both succeed and leave one whole text — never a splice —
// and no *.tmp behind. It is GREEN on the old fixed-temp-name code too
// (the in-process saveMu already serialised these two); the RED proof of
// the random temp name is TestSaveSchema_OwnTempName, and across
// processes — where no mutex reaches — a barrier harness of simultaneous
// saves (old code: "rename book.json.tmp: no such file or directory").
func TestSaveSchema_ConcurrentReplace(t *testing.T) {
	dir := t.TempDir()
	texts := []string{
		libraryBookSchema,
		`{"type":"object","title":"Other","properties":{"asin":{"type":"string"}}}`,
	}
	var wg sync.WaitGroup
	errs := make([]error, len(texts))
	for i, text := range texts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = extract.SaveSchema(dir, "book", text, true)
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("save %d: %v", i, err)
		}
	}
	b, err := os.ReadFile(filepath.Join(dir, "book.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != texts[0] && string(b) != texts[1] {
		t.Errorf("book.json = %q, want one of the two texts byte-for-byte", b)
	}
	if got := libraryNames(t, dir); !slices.Equal(got, []string{"book.json"}) {
		t.Errorf("library = %v, want book.json only (no *.tmp left)", got)
	}
}

// TestSaveSchema_OwnTempName: a save's temp file is its own. The desktop
// and the CLI share the library with no lock between them, so a fixed
// <name>.<ext>.tmp is a peer's in-flight file: this save clobbered it and
// renamed it away (the peer's rename then failed, or its text was
// replaced). A file at that name is left exactly as found.
func TestSaveSchema_OwnTempName(t *testing.T) {
	dir := t.TempDir()
	const peerTemp = "book.json.tmp"
	const peerText = "type: object\ntitle: peer mid-save\n"
	writeLibraryFile(t, dir, peerTemp, peerText)
	if _, err := extract.SaveSchema(dir, "book", libraryBookSchema, false); err != nil {
		t.Fatalf("SaveSchema: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, peerTemp)); err != nil || string(b) != peerText {
		t.Errorf("%s = %q, %v; want a peer's in-flight temp file left untouched", peerTemp, b, err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "book.json")); err != nil || string(b) != libraryBookSchema {
		t.Errorf("book.json = %q, %v; want the saved text", b, err)
	}
}

func TestSaveSchema_ExistsNoReplace(t *testing.T) {
	dir := t.TempDir()
	path := writeLibraryFile(t, dir, "book.json", libraryBookSchema)
	_, err := extract.SaveSchema(dir, "book", `{"type":"object","properties":{"x":{"type":"string"}}}`, false)
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("second save without replace: err = %v, want already exists", err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != libraryBookSchema {
		t.Errorf("refused save changed the file: %q, %v", b, err)
	}
	if got := libraryNames(t, dir); !slices.Equal(got, []string{"book.json"}) {
		t.Errorf("library = %v, want book.json only", got)
	}
}

func TestSaveSchema_RefusesBadInput(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"", "Book", "../x", "a/b", ".h", strings.Repeat("a", 65)} {
		if _, err := extract.SaveSchema(dir, name, libraryBookSchema, false); err == nil || !strings.Contains(err.Error(), "extract: schemas: a name is") {
			t.Errorf("name %q: err = %v, want the name rule", name, err)
		}
	}
	for label, text := range map[string]string{
		"not a schema": "type: [",
		"blank":        "  \n",
		"too big":      `{"type":"object"}` + strings.Repeat(" ", extract.MaxSchemaBytes),
	} {
		if _, err := extract.SaveSchema(dir, "book", text, false); err == nil || !strings.HasPrefix(err.Error(), "extract: schemas: ") {
			t.Errorf("%s: err = %v, want an extract: schemas: refusal", label, err)
		}
	}
	if got := libraryNames(t, dir); len(got) != 0 {
		t.Errorf("library after refusals = %v, want nothing written", got)
	}

	// Guard for the fresh-path case below: valid text does create the dir.
	fresh := filepath.Join(t.TempDir(), "schemas", "nested")
	if _, err := extract.SaveSchema(fresh, "book", "type: [", false); err == nil {
		t.Error("non-compiling text on a fresh path: want refusal")
	}
	if _, err := os.Stat(filepath.Dir(fresh)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a refused save created %s", filepath.Dir(fresh))
	}
	if _, err := extract.SaveSchema(fresh, "book", libraryBookSchema, false); err != nil {
		t.Fatalf("valid text on the same path: %v", err)
	}
	if _, err := os.Stat(filepath.Join(fresh, "book.json")); err != nil {
		t.Errorf("valid save left no book.json: %v", err)
	}
}

func TestSlugName(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"Book":                   "book",
		"Job Listing!":           "job-listing",
		"Product Extract v2!":    "product-extract-v2",
		"  ":                     "",
		"!!!":                    "",
		"--Price_History 2 ":     "price-history-2",
		strings.Repeat("a", 80):  strings.Repeat("a", 64),
		strings.Repeat("a-", 50): strings.Repeat("a-", 31) + "a",
	} {
		got := extract.SlugName(in)
		if got != want {
			t.Errorf("SlugName(%q) = %q, want %q", in, got, want)
		}
		if got != "" && !extract.SchemaNameRe.MatchString(got) {
			t.Errorf("SlugName(%q) = %q, which SaveSchema would refuse", in, got)
		}
	}
}
