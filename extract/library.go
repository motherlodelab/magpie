package extract

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// The shared schema library: plain schema files in one directory, so a
// schema saved by the desktop app is a --schema <name> for the CLI and vice
// versa. Directory-parameterised on purpose — extract is a leaf and must
// not import config (which carries go-keyring); cli and the desktop pass
// config.SchemaDir(). The rules mirror the desktop's former copy exactly
// (name rule, extension order, replace-keeps-ext, atomic write, size cap).

// MaxSchemaBytes caps one library file, read or written: a schema is a few
// KiB, so anything this big is a mistake.
const MaxSchemaBytes = 256 << 10

// SchemaNameRe is the library's name rule. Names are file stems, so "/",
// "..", dots and hidden files are ruled out by construction.
var SchemaNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// SchemaExts are the extensions the library lists, in lookup order.
var SchemaExts = []string{".json", ".yaml", ".yml"}

// SchemaEntry is one library file. A file that doesn't compile is still
// listed, with Err set, so a picker can say why it can't be used.
type SchemaEntry struct {
	Name   string   `json:"name"`   // file stem: the key ResolveSchema and SaveSchema take
	Path   string   `json:"path"`   // the library file
	Text   string   `json:"text"`   // file contents; "" when the file is over the size cap
	Fields []string `json:"fields"` // top-level properties, sorted; never null
	Err    string   `json:"err"`    // compile error verbatim; "" = usable
}

// saveMu serializes SaveSchema's exists-check + write within one process:
// two concurrent first saves of one name would both pass the check (the
// desktop saves from several windows). The temp file is random-named, so
// processes sharing the library never contend on one .tmp.
var saveMu sync.Mutex

// ListSchemas lists the library — every regular .json/.yaml/.yml file in
// dir, sorted by file name. A missing dir is an empty library, not an
// error. Files that don't compile are listed with Err set: one broken file
// must not hide the rest.
//
// ponytail: reads and compiles every file per call; fine for a few hundred
// small files, the upgrade is an mtime-keyed cache.
func ListSchemas(dir string) ([]SchemaEntry, error) {
	ents, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return []SchemaEntry{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("extract: schemas: %w", err)
	}
	out := []SchemaEntry{}
	for _, e := range ents {
		if e.Type().IsRegular() && slices.Contains(SchemaExts, filepath.Ext(e.Name())) {
			out = append(out, schemaEntry(filepath.Join(dir, e.Name())))
		}
	}
	return out, nil
}

// ResolveSchema loads the library entry name (a file stem, trying .json,
// .yaml and .yml in that order) and returns the file it came from. A name
// with no entry returns "", and an error naming dir; an entry that fails
// to load still returns its path, so callers can tell "not in the library"
// from "in the library but broken".
func ResolveSchema(dir, name string) (*Schema, string, error) {
	path, ok := existingSchema(dir, name)
	if !ok {
		return nil, "", fmt.Errorf("extract: schemas: %q is not in the library %s", name, dir)
	}
	// The same cap schemaEntry enforces for `ls`: a file the listing
	// refuses must not load through --schema <name> either.
	if fi, serr := os.Stat(path); serr == nil && fi.Size() > MaxSchemaBytes {
		return nil, path, fmt.Errorf("extract: schemas: %s: larger than 256 KiB", path)
	}
	sch, err := LoadSchema(path)
	if err != nil {
		return nil, path, err
	}
	return sch, path, nil
}

// SaveSchema writes text to the library and returns the saved entry. name
// is 1–64 lowercase letters, digits, - or _ (the file stem). An existing
// name is refused unless replace is true; a replace overwrites the same
// file (keeping its extension, so runs that point at it keep working). A
// new file is name.json when text is JSON, else name.yaml. The text must
// compile as a schema. Nothing is written — not even the directory —
// until every check has passed.
func SaveSchema(dir, name, text string, replace bool) (SchemaEntry, error) {
	name = strings.TrimSpace(name)
	if !SchemaNameRe.MatchString(name) {
		return SchemaEntry{}, fmt.Errorf("extract: schemas: a name is 1–64 lowercase letters, digits, - or _ and starts with a letter or digit (got %q)", name)
	}
	if len(text) > MaxSchemaBytes {
		return SchemaEntry{}, fmt.Errorf("extract: schemas: the schema is larger than 256 KiB")
	}
	if _, err := ParseSchema([]byte(text)); err != nil {
		return SchemaEntry{}, fmt.Errorf("extract: schemas: %w", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return SchemaEntry{}, fmt.Errorf("extract: schemas: %w", err)
	}
	saveMu.Lock()
	defer saveMu.Unlock()
	path, exists := existingSchema(dir, name)
	switch {
	case exists && !replace:
		return SchemaEntry{}, fmt.Errorf("extract: schemas: %q already exists — replace it or pick another name", name)
	case !exists && json.Valid([]byte(text)):
		path = filepath.Join(dir, name+".json")
	case !exists:
		path = filepath.Join(dir, name+".yaml")
	}
	// ponytail: a replace keeps the extension, so YAML text can land in a
	// .json file. ParseSchema YAML-parses every extension, so the desktop and
	// the CLI's --schema still load it, but jq and editors reject it; the
	// upgrade is converting YAML to indented JSON for .json targets.
	// One random-named temp file per save, in the target directory: the
	// desktop and the CLI share the library with no lock between them, so a
	// fixed <name>.<ext>.tmp was written and renamed by both at once.
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return SchemaEntry{}, fmt.Errorf("extract: schemas: write %s: %w", filepath.Base(path), err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }() //nolint:errcheck // cleanup on any failure below; a no-op once the rename moved the file
	_, err = tmp.WriteString(text)
	if err == nil {
		err = tmp.Chmod(0o600)
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return SchemaEntry{}, fmt.Errorf("extract: schemas: write %s: %w", filepath.Base(path), err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return SchemaEntry{}, fmt.Errorf("extract: schemas: save %s: %w", filepath.Base(path), err)
	}
	return schemaEntry(path), nil
}

// SlugName turns a schema title into a library name SaveSchema accepts:
// lowercase ASCII letters and digits, runs of anything else collapse to
// "-", trimmed, ≤64 runes. "" when nothing usable is left.
func SlugName(title string) string {
	var b strings.Builder
	gap := false
	for _, r := range strings.ToLower(title) {
		if !isLowerAlnum(r) {
			gap = true
			continue
		}
		if gap && b.Len() > 0 {
			b.WriteByte('-')
		}
		gap = false
		b.WriteRune(r)
	}
	s := b.String()
	if len(s) > 64 {
		s = strings.TrimRight(s[:64], "-")
	}
	return s
}

// isLowerAlnum reports whether r is an ASCII lowercase letter or digit.
func isLowerAlnum(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
}

// schemaEntry reads and compiles one library file. Problems land in Err,
// never as an error: one broken file must not hide the rest.
func schemaEntry(path string) SchemaEntry {
	e := SchemaEntry{Name: strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)), Path: path, Fields: []string{}}
	fi, err := os.Stat(path)
	if err != nil {
		e.Err = err.Error()
		return e
	}
	if fi.Size() > MaxSchemaBytes {
		e.Err = "larger than 256 KiB"
		return e
	}
	b, err := os.ReadFile(path)
	if err != nil {
		e.Err = err.Error()
		return e
	}
	e.Text = string(b)
	sch, err := ParseSchema(b)
	if err != nil {
		e.Err = err.Error()
		return e
	}
	if f := SchemaFields(sch); f != nil {
		e.Fields = f
	}
	return e
}

// existingSchema returns the library file already holding name, trying
// .json, .yaml and .yml in that order. The file must sit directly in dir:
// a name is a file stem, never a path.
func existingSchema(dir, name string) (string, bool) {
	for _, ext := range SchemaExts {
		p := filepath.Join(dir, name+ext)
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() && filepath.Dir(p) == filepath.Clean(dir) {
			return p, true
		}
	}
	return "", false
}
