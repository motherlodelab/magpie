package cli

// --- Phase AA: magpie shopify — the catalog fast path (zero LLM, zero
// per-product fetches, keyless). ---

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/spf13/cobra"
)

// shopifyFixture serves /products.json by ?limit&page behind a request
// counter; respond, when set, replaces the catalog answer (404, HTML…).
func shopifyFixture(t *testing.T, n int, respond func(w http.ResponseWriter, r *http.Request)) (string, *atomic.Int32) {
	t.Helper()
	products := make([]map[string]any, n)
	for i := range products {
		products[i] = map[string]any{
			"id": i + 1, "title": fmt.Sprintf("Product %d", i+1), "handle": fmt.Sprintf("product-%d", i+1),
			"vendor": "Demo Store", "product_type": "Apparel",
			"variants": []any{map[string]any{"id": i + 1, "price": fmt.Sprintf("%d.00", i+1)}},
			"images":   []any{map[string]any{"src": fmt.Sprintf("https://cdn.example/img%d.jpg", i+1)}},
		}
	}
	var hits atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/products.json", func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if respond != nil {
			respond(w, r)
			return
		}
		limit, lerr := strconv.Atoi(r.URL.Query().Get("limit"))
		page, perr := strconv.Atoi(r.URL.Query().Get("page"))
		if lerr != nil || perr != nil || limit < 1 || page < 1 {
			http.Error(w, "limit and page must be positive integers", http.StatusBadRequest)
			return
		}
		start := (page - 1) * limit
		out := []map[string]any{}
		if start < len(products) {
			out = products[start:min(start+limit, len(products))]
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"products": out}) //nolint:errcheck // httptest local; the client-side decode is under test
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL, &hits
}

func TestShopify_JSONLStreamAndSummary(t *testing.T) {
	store, _ := shopifyFixture(t, 3, nil)
	var err error
	var stdout, stderr string
	stdout, stderr = captureOutput(t, func() {
		err = runShopify(t.Context(), store, shopifyOptions{Limit: 2, MaxPages: 10})
	})
	if err != nil {
		t.Fatalf("shopify: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	if len(lines) != 3 {
		t.Fatalf("stdout lines = %d, want 3 (one JSONL record per product):\n%s", len(lines), stdout)
	}
	for i, ln := range lines {
		var rec map[string]any
		if jerr := json.Unmarshal([]byte(ln), &rec); jerr != nil {
			t.Errorf("line %d is not JSON: %v (%q)", i, jerr, ln)
			continue
		}
		if rec["title"] != fmt.Sprintf("Product %d", i+1) {
			t.Errorf("line %d title = %v", i, rec["title"])
		}
		for _, k := range []string{"vendor", "price", "type", "images", "url"} {
			if _, ok := rec[k]; !ok {
				t.Errorf("line %d missing key %q: %v", i, k, rec)
			}
		}
	}
	if want := "shopify: 3 products, 2 pages, store " + strings.TrimPrefix(store, "http://") + "\n"; stderr != want {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}
}

func TestShopify_FormatJSON(t *testing.T) {
	store, _ := shopifyFixture(t, 3, nil)
	var err error
	var stdout string
	stdout, _ = captureOutput(t, func() {
		err = runShopify(t.Context(), store, shopifyOptions{Limit: 2, MaxPages: 10, Format: "json"})
	})
	if err != nil {
		t.Fatalf("shopify --format json: %v", err)
	}
	var arr []map[string]any
	if jerr := json.Unmarshal([]byte(stdout), &arr); jerr != nil {
		t.Fatalf("stdout is not a JSON array: %v\n%s", jerr, stdout)
	}
	if len(arr) != 3 {
		t.Errorf("array elements = %d, want 3", len(arr))
	}
}

func TestShopify_Out(t *testing.T) {
	store, _ := shopifyFixture(t, 3, nil)
	path := t.TempDir() + "/catalog.jsonl"
	var err error
	var stdout, stderr string
	stdout, stderr = captureOutput(t, func() {
		err = runShopify(t.Context(), store, shopifyOptions{Limit: 2, MaxPages: 10, Out: path})
	})
	if err != nil {
		t.Fatalf("shopify --out: %v", err)
	}
	if strings.TrimSpace(stdout) != "" {
		t.Errorf("stdout = %q, want empty with --out", stdout)
	}
	if n := len(strings.Split(strings.TrimSpace(string(mustRead(t, path))), "\n")); n != 3 {
		t.Errorf("--out file lines = %d, want 3", n)
	}
	if !strings.Contains(stderr, "shopify: 3 products, 2 pages") {
		t.Errorf("stderr = %q, want the summary (it stays on stderr with --out)", stderr)
	}
}

// TestShopify_NoCatalogExit3 — /products.json is a 404: the run exits 3
// and the printed error names the missing catalog.
func TestShopify_NoCatalogExit3(t *testing.T) {
	store, _ := shopifyFixture(t, 0, func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })
	_, stderr, err := runRoot(t, "shopify", store)
	if codeOf(err) != 3 {
		t.Fatalf("exit = %d (err=%v), want 3", codeOf(err), err)
	}
	if !strings.Contains(stderr, "vertical: store catalog unavailable") {
		t.Errorf("stderr = %q, want the no-catalog message", stderr)
	}
}

// TestShopify_UsageExit2PreIO — every usage error dies before the first
// request; the valid-args row is the guard that the counter can move.
func TestShopify_UsageExit2PreIO(t *testing.T) {
	store, hits := shopifyFixture(t, 3, nil)
	for name, args := range map[string][]string{
		"no args":       {"shopify"},
		"two args":      {"shopify", store, store},
		"non-http URL":  {"shopify", "ftp://x"},
		"relative URL":  {"shopify", "shop.example.com"},
		"limit 251":     {"shopify", store, "--limit", "251"},
		"limit 0":       {"shopify", store, "--limit", "0"},
		"max-pages 0":   {"shopify", store, "--max-pages", "0"},
		"bad format":    {"shopify", store, "--format", "csv"},
		"bad browser":   {"shopify", store, "--browser", "netscape"},
		"lang ctrlchar": {"shopify", store, "--lang", "en\r\nX-Evil: 1"},
	} {
		_, _, err := runRoot(t, args...)
		if codeOf(err) != 2 {
			t.Errorf("%s: exit = %d (err=%v), want 2", name, codeOf(err), err)
		}
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("requests = %d, want 0 (every usage error is pre-I/O)", n)
	}
	if _, _, err := runRoot(t, "shopify", store, "--max-pages", "1"); err != nil {
		t.Fatalf("valid args: %v", err)
	}
	if n := hits.Load(); n < 1 {
		t.Errorf("requests = %d after a valid run, want ≥1 (the counter must be able to move)", n)
	}
}

func TestShopify_HelpListsFlags(t *testing.T) {
	root := rootCmd()
	var cmd *cobra.Command
	for _, c := range root.Commands() {
		if c.Name() == "shopify" {
			cmd = c
			break
		}
	}
	if cmd == nil {
		t.Fatal("root missing the shopify command")
	}
	for _, flag := range []string{"limit", "max-pages", "out", "format", "browser", "lang"} {
		if cmd.Flags().Lookup(flag) == nil {
			t.Errorf("shopify is missing --%s", flag)
		}
	}
	if got := cmd.Flags().Lookup("format").DefValue; got != "jsonl" {
		t.Errorf("--format default = %q, want jsonl", got)
	}
}

// TestShopify_CompletesFormat — the shared completions registry knows the
// shopify --format enum.
func TestShopify_CompletesFormat(t *testing.T) {
	got, directive := runComplete(t, "shopify", "--format", "")
	if directive != ":4" {
		t.Errorf("directive = %q, want \":4\"", directive)
	}
	if strings.Join(got, ",") != "jsonl,json" {
		t.Errorf("__complete shopify --format = %v, want [jsonl json]", got)
	}
}

// The walk stopping at --max-pages is reported (stderr only, stdout
// untouched) — the shopify twin of crawl's budget warning. A walk that
// ends on a short page before the cap says nothing (guard).
func TestShopify_MaxPagesNotice(t *testing.T) {
	t.Run("stopped at the cap", func(t *testing.T) {
		store, hits := shopifyFixture(t, 10, nil)
		var err error
		var stdout, stderr string
		stdout, stderr = captureOutput(t, func() {
			err = runShopify(t.Context(), store, shopifyOptions{Limit: 2, MaxPages: 2})
		})
		if err != nil {
			t.Fatalf("shopify: %v", err)
		}
		if n := hits.Load(); n != 2 {
			t.Fatalf("requests = %d, want 2 (the cap); the notice would be untested", n)
		}
		if n := strings.Count(strings.TrimSpace(stdout), "\n") + 1; n != 4 {
			t.Fatalf("stdout records = %d, want 4 (two full pages of 2)", n)
		}
		want := "shopify: 4 products, 2 pages, store " + strings.TrimPrefix(store, "http://") + "\n" +
			"shopify: --max-pages 2 reached; the catalog may have more pages — raise --max-pages to continue\n"
		if stderr != want {
			t.Errorf("stderr = %q, want summary + notice %q", stderr, want)
		}
	})
	t.Run("short page landing on the cap", func(t *testing.T) {
		// 3 products at limit 2 with max-pages 2: page 2 is the short last
		// page AND the cap — the walk is complete, nothing may be said about
		// more pages (the review repro).
		store, hits := shopifyFixture(t, 3, nil)
		var err error
		var stderr string
		_, stderr = captureOutput(t, func() {
			err = runShopify(t.Context(), store, shopifyOptions{Limit: 2, MaxPages: 2})
		})
		if err != nil {
			t.Fatalf("shopify: %v", err)
		}
		if n := hits.Load(); n != 2 {
			t.Fatalf("requests = %d, want 2 (the walk reached its last page on the cap)", n)
		}
		if want := "shopify: 3 products, 2 pages, store " + strings.TrimPrefix(store, "http://") + "\n"; stderr != want {
			t.Errorf("stderr = %q, want only the summary %q (a complete walk is not a capped one)", stderr, want)
		}
	})
	t.Run("exactly at the cap", func(t *testing.T) {
		// 4 products at limit 2 with max-pages 2: two full pages and no way
		// to know whether a third exists — "may have more" is honest here.
		store, hits := shopifyFixture(t, 4, nil)
		var err error
		var stderr string
		_, stderr = captureOutput(t, func() {
			err = runShopify(t.Context(), store, shopifyOptions{Limit: 2, MaxPages: 2})
		})
		if err != nil {
			t.Fatalf("shopify: %v", err)
		}
		if n := hits.Load(); n != 2 {
			t.Fatalf("requests = %d, want 2 (the cap)", n)
		}
		want := "shopify: 4 products, 2 pages, store " + strings.TrimPrefix(store, "http://") + "\n" +
			"shopify: --max-pages 2 reached; the catalog may have more pages — raise --max-pages to continue\n"
		if stderr != want {
			t.Errorf("stderr = %q, want summary + notice %q", stderr, want)
		}
	})
	t.Run("short page before the cap", func(t *testing.T) {
		store, hits := shopifyFixture(t, 3, nil)
		var err error
		var stderr string
		_, stderr = captureOutput(t, func() {
			err = runShopify(t.Context(), store, shopifyOptions{Limit: 2, MaxPages: 10})
		})
		if err != nil {
			t.Fatalf("shopify: %v", err)
		}
		if n := hits.Load(); n != 2 {
			t.Fatalf("requests = %d, want 2 (full page + short page)", n)
		}
		if want := "shopify: 3 products, 2 pages, store " + strings.TrimPrefix(store, "http://") + "\n"; stderr != want {
			t.Errorf("stderr = %q, want only the summary %q", stderr, want)
		}
	})
}

// TestShopify_OutLazy — --out is created on the first write: a run that
// fails before any record (no catalog) leaves a pre-existing file
// untouched and creates nothing, for both formats (json buffers, so its
// writeOut is never reached on failure).
func TestShopify_OutLazy(t *testing.T) {
	for _, format := range []string{"jsonl", "json"} {
		t.Run(format, func(t *testing.T) {
			store, hits := shopifyFixture(t, 0, func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })
			dir := t.TempDir()
			keep := filepath.Join(dir, "keep.out")
			if err := os.WriteFile(keep, []byte("KEEP ME\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			fresh := filepath.Join(dir, "fresh.out")
			var err error
			captureOutput(t, func() {
				err = runShopify(t.Context(), store, shopifyOptions{Limit: 2, MaxPages: 3, Out: keep, Format: format})
			})
			if codeOf(err) != 3 {
				t.Fatalf("exit = %d (%v), want 3 (no catalog)", codeOf(err), err)
			}
			if hits.Load() == 0 {
				t.Fatal("guard: the catalog request must have been made")
			}
			if got := string(mustRead(t, keep)); got != "KEEP ME\n" {
				t.Errorf("(a) pre-existing --out = %q, want untouched", got)
			}
			captureOutput(t, func() {
				err = runShopify(t.Context(), store, shopifyOptions{Limit: 2, MaxPages: 3, Out: fresh, Format: format})
			})
			if codeOf(err) != 3 {
				t.Fatalf("exit = %d (%v), want 3", codeOf(err), err)
			}
			if _, serr := os.Stat(fresh); !os.IsNotExist(serr) {
				t.Errorf("(b) os.Stat(fresh) = %v, want not-exist: no record, no file", serr)
			}
		})
	}
}

// TestShopify_OutPathValidatedUpFront — creation is deferred, but a --out
// that could never be written still fails before the first request.
// Permission cases self-calibrate (root bypasses mode bits): each asks the
// filesystem first and expects the command to agree — the doctor precedent
// (cli/doctor_test.go) of never assuming mode bits are enforced.
func TestShopify_OutPathValidatedUpFront(t *testing.T) {
	store, hits := shopifyFixture(t, 1, nil)
	dir := t.TempDir()
	cases := map[string]string{
		"missing parent dir": filepath.Join(dir, "nope", "x.jsonl"),
		"directory target":   dir,
	}
	var writableHere []string // paths this process may write despite the mode bits (root)
	if runtime.GOOS != "windows" {
		ro := filepath.Join(dir, "ro.jsonl")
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
		lockedOut := filepath.Join(locked, "x.jsonl")
		if createsIn(locked) {
			writableHere = append(writableHere, lockedOut)
		} else {
			cases["unwritable parent dir"] = lockedOut
		}
	}
	for name, path := range cases {
		var err error
		captureOutput(t, func() {
			err = runShopify(t.Context(), store, shopifyOptions{Limit: 2, MaxPages: 3, Out: path})
		})
		if err == nil || !strings.Contains(err.Error(), "shopify: create out") {
			t.Errorf("%s: err = %v, want a shopify: create out error", name, err)
		}
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("requests = %d, want 0 (a bad --out fails before the first request)", n)
	}
	// The other direction: where the filesystem allows the write, the command
	// must not refuse it.
	for _, p := range writableHere {
		var err error
		captureOutput(t, func() {
			err = runShopify(t.Context(), store, shopifyOptions{Limit: 2, MaxPages: 3, Out: p})
		})
		if err != nil {
			t.Errorf("%s: writable here (root?), runShopify = %v, want success", p, err)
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
