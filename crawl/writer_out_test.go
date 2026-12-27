package crawl

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/motherlodelab/magpie/core"
)

// outTestRecord is one extracted-mode record in the test schema's shape
// (price, title), so the csv pin can name its columns.
func outTestRecord(i int) core.PageResult {
	return core.PageResult{
		Task:   core.FetchTask{URL: fmt.Sprintf("https://x.example/%d", i)},
		Record: map[string]any{"price": float64(i), "title": fmt.Sprintf("t%d", i)},
	}
}

// mustOutRead is os.ReadFile with a fatal error (the lint-clean form of
// the discarded-error reads the tests below used to spell).
func mustOutRead(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestWriter_OutLazyUntilFirstRecord — --out is created on the first write:
// a writer that closes without a record leaves a pre-existing file untouched
// (a) and creates nothing (b); a happy path writes exactly the old bytes (c).
// jsonl and csv both: csv buffers until close, so its first write is at close.
func TestWriter_OutLazyUntilFirstRecord(t *testing.T) {
	preExisting := []byte("KEEP ME\n")
	for _, format := range []string{"jsonl", "csv"} {
		t.Run(format, func(t *testing.T) {
			dir := t.TempDir()
			keep := filepath.Join(dir, "keep."+format)
			if err := os.WriteFile(keep, preExisting, 0o644); err != nil {
				t.Fatal(err)
			}
			w, err := newWriter(keep, format, mustTestSchema(t), nil, "run", false)
			if err != nil {
				t.Fatalf("newWriter(keep): %v", err)
			}
			if err := w.close(); err != nil {
				t.Fatalf("close(keep): %v", err)
			}
			if got := mustOutRead(t, keep); got != string(preExisting) {
				t.Errorf("(a) pre-existing file = %q, want unchanged %q", got, preExisting)
			}

			fresh := filepath.Join(dir, "fresh."+format)
			w, err = newWriter(fresh, format, mustTestSchema(t), nil, "run", false)
			if err != nil {
				t.Fatalf("newWriter(fresh): %v", err)
			}
			if err := w.close(); err != nil {
				t.Fatalf("close(fresh): %v", err)
			}
			if _, serr := os.Stat(fresh); !os.IsNotExist(serr) {
				t.Errorf("(b) os.Stat(fresh) = %v, want not-exist: no record, no file", serr)
			}

			out := filepath.Join(dir, "out."+format)
			w, err = newWriter(out, format, mustTestSchema(t), nil, "run", false)
			if err != nil {
				t.Fatalf("newWriter(out): %v", err)
			}
			var want bytes.Buffer
			switch format {
			case "jsonl":
				enc := json.NewEncoder(&want)
				for i := 1; i <= 2; i++ {
					if err := enc.Encode(w.record(outTestRecord(i))); err != nil {
						t.Fatal(err)
					}
				}
			case "csv":
				cw := csv.NewWriter(&want)
				_ = cw.Write(w.cols) //nolint:errcheck // bytes.Buffer
				for i := 1; i <= 2; i++ {
					// One cell per column, absent keys empty — the writer's shape.
					rec := outTestRecord(i).Record
					row := make([]string, len(w.cols))
					for ci, c := range w.cols {
						if v, ok := rec[c]; ok {
							row[ci] = fmt.Sprintf("%v", v)
						}
					}
					_ = cw.Write(row) //nolint:errcheck // bytes.Buffer
				}
				cw.Flush()
			}
			for i := 1; i <= 2; i++ {
				if _, err := w.write(outTestRecord(i)); err != nil {
					t.Fatalf("write %d: %v", i, err)
				}
			}
			if err := w.close(); err != nil {
				t.Fatalf("close(out): %v", err)
			}
			if got := mustOutRead(t, out); got != want.String() {
				t.Errorf("(c) %s file = %q, want the streamed bytes %q", format, got, want.String())
			}
		})
	}
}

// TestWriter_OutJSONEmptyRunWritesEmptyArray — the json format writes the
// whole document at close, so an empty run still ends with "[]" (its
// valid empty document, exactly as before lazy creation).
func TestWriter_OutJSONEmptyRunWritesEmptyArray(t *testing.T) {
	p := filepath.Join(t.TempDir(), "empty.json")
	w, err := newWriter(p, "json", mustTestSchema(t), nil, "run", false)
	if err != nil {
		t.Fatalf("newWriter: %v", err)
	}
	if err := w.close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if got := mustOutRead(t, p); got != "[]\n" {
		t.Errorf("empty json run = %q, want \"[]\\n\"", got)
	}
}

// TestWriter_OutPathValidatedUpFront — creation is deferred, but a --out
// that could never be written still fails in newWriter, before the first
// page fetch: a missing parent directory, a directory target, and (on
// POSIX) a read-only existing file or an unwritable parent directory.
// The permission cases self-calibrate: root (and ACL setups) bypass mode
// bits, so each asks the filesystem whether the path is writable and then
// expects newWriter to agree — the doctor precedent (cli/doctor_test.go)
// of never assuming mode bits are enforced.
func TestWriter_OutPathValidatedUpFront(t *testing.T) {
	dir := t.TempDir()
	sch := mustTestSchema(t)
	cases := map[string]string{
		"missing parent dir": filepath.Join(dir, "nope", "out.jsonl"),
		"directory target":   dir,
	}
	var writableHere []string // paths this process may write despite the mode bits (root)
	var ro, lockedOut string
	if runtime.GOOS != "windows" {
		ro = filepath.Join(dir, "ro.jsonl")
		if err := os.WriteFile(ro, []byte("x"), 0o444); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(ro, 0o644) }) //nolint:errcheck // cleanup only
		if opensForWrite(ro) {
			writableHere = append(writableHere, ro)
		} else {
			cases["read-only file"] = ro
		}
		locked := filepath.Join(dir, "locked")
		if err := os.Mkdir(locked, 0o555); err != nil {
			t.Fatal(err)
		}
		// LIFO: runs before t.TempDir's RemoveAll, which needs the mode back.
		t.Cleanup(func() { _ = os.Chmod(locked, 0o755) }) //nolint:errcheck // cleanup only
		lockedOut = filepath.Join(locked, "out.jsonl")
		if createsIn(locked) {
			writableHere = append(writableHere, lockedOut)
		} else {
			cases["unwritable parent dir"] = lockedOut
		}
	}
	for name, path := range cases {
		w, err := newWriter(path, "jsonl", sch, nil, "run", false)
		if err == nil {
			_ = w.close() //nolint:errcheck
			t.Errorf("%s: newWriter succeeded, want a create-out error", name)
			continue
		}
		if !bytes.Contains([]byte(err.Error()), []byte("crawl: create out")) {
			t.Errorf("%s: err = %v, want the crawl: create out prefix", name, err)
		}
	}
	// Guards: the rejected paths are untouched — the read-only file keeps its
	// bytes and the locked directory holds nothing (not even the probe's temp file).
	if _, rejected := cases["read-only file"]; rejected && mustOutRead(t, ro) != "x" {
		t.Errorf("read-only file = %q, want untouched", mustOutRead(t, ro))
	}
	if _, ok := cases["unwritable parent dir"]; ok {
		if ents, err := os.ReadDir(filepath.Dir(lockedOut)); err != nil || len(ents) != 0 {
			t.Errorf("locked dir entries = %v (%v), want none", ents, err)
		}
	}
	// The other direction: where the filesystem allows the write, construction
	// must not refuse — and must not touch the target (no truncation, no file).
	for _, p := range writableHere {
		w, err := newWriter(p, "jsonl", sch, nil, "run", false)
		if err != nil {
			t.Errorf("%s: writable here (root?), newWriter = %v, want success", p, err)
			continue
		}
		_ = w.close() //nolint:errcheck // nothing written
		if p == ro && mustOutRead(t, ro) != "x" {
			t.Errorf("probed read-only file = %q, want untouched (no truncation)", mustOutRead(t, ro))
		}
		if p == lockedOut {
			if _, serr := os.Stat(lockedOut); !errors.Is(serr, fs.ErrNotExist) {
				t.Errorf("probed locked dir: stat %s = %v, want not-exist", lockedOut, serr)
			}
		}
	}
}

// opensForWrite reports whether this process can open path for writing
// right now — the oracle for the permission cases above.
func opensForWrite(path string) bool {
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return false
	}
	_ = f.Close() //nolint:errcheck // probe only
	return true
}

// createsIn reports whether this process can create a file in dir right
// now (a temp file is created and removed).
func createsIn(dir string) bool {
	tf, err := os.CreateTemp(dir, ".out-probe-*")
	if err != nil {
		return false
	}
	_ = tf.Close()           //nolint:errcheck // probe only
	_ = os.Remove(tf.Name()) //nolint:errcheck // probe only
	return true
}

// TestRun_OutUntouchedWhenNoPageSucceeds — end to end: every page fails
// (the origin 404s), the sink writes nothing, and a pre-existing --out
// keeps its bytes; a fresh --out is never created.
func TestRun_OutUntouchedWhenNoPageSucceeds(t *testing.T) {
	o := newSiteOrigin(t, map[string]string{}, "")
	dir := t.TempDir()
	keep := filepath.Join(dir, "keep.jsonl")
	if err := os.WriteFile(keep, []byte("KEEP ME\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fresh := filepath.Join(dir, "fresh.jsonl")
	run := func(out string) Result {
		res, err := Run(t.Context(), Options{
			SeedURL: o.srv.URL + "/0", Schema: mustTestSchema(t),
			MaxPages: 2, MaxDepth: 0, SameHost: true,
			FetchWorkers: 1, Rate: 1000, Format: "jsonl", Out: out,
			DB: openCrawlDB(t), Extractor: &fakeExtractor{script: map[string]map[string]any{"default": crawlTruth}},
		})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		return res
	}
	if res := run(keep); res.PagesOK != 0 {
		t.Fatalf("pages_ok = %d, want 0 (every page fails; the guard that nothing was written)", res.PagesOK)
	}
	if got := mustOutRead(t, keep); got != "KEEP ME\n" {
		t.Errorf("pre-existing --out = %q, want untouched", got)
	}
	_ = run(fresh)
	if _, serr := os.Stat(fresh); !os.IsNotExist(serr) {
		t.Errorf("os.Stat(fresh) = %v, want not-exist", serr)
	}
}
