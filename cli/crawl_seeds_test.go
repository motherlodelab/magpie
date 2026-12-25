package cli

// --- Phase AA: crawl --seeds-file (multi-store runs in one invocation). ---

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
)

// swapStdin points os.Stdin at r for the rest of the test.
func swapStdin(t *testing.T, r *os.File) {
	t.Helper()
	old := os.Stdin
	os.Stdin = r
	t.Cleanup(func() { os.Stdin = old })
}

// feedStdin pipes content into os.Stdin for one call, the way
// `printf … |` would. The writer goroutine is joined before return.
func feedStdin(t *testing.T, content string, fn func()) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	swapStdin(t, r)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.WriteString(w, content) //nolint:errcheck // reader-side errors surface in readSeedsFile
		_ = w.Close()                     //nolint:errcheck // write end; close error unactionable
	}()
	fn()
	<-done
	if err := r.Close(); err != nil {
		t.Errorf("close stdin pipe: %v", err)
	}
}

// writeSeeds writes a seeds file and returns its path.
func writeSeeds(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "seeds.txt")
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// seedSite serves quality-clean pages behind a request counter, for
// zero-request and both-crawled proofs: /page links /page2 (a resumable
// frontier), robots 404 = allow.
func seedSite(t *testing.T) (string, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/page", func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, crawlPageHTML("/page2")) //nolint:errcheck // httptest local; short write unactionable
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path == "/robots.txt" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, crawlPageHTML()) //nolint:errcheck // httptest local; short write unactionable
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL, &hits
}

var runIDLine = regexp.MustCompile(`crawl: run_id=(\S+)`)

// TestCrawl_SeedsFileStdin — `printf 'A\nB\n' | magpie crawl --seeds-file -
// --corpus`: both seeds crawled in ONE run (one run id, one run row).
func TestCrawl_SeedsFileStdin(t *testing.T) {
	dbPath := testEnv(t, "cache.db") // keyless: no fakeLLM, no --schema
	base, _ := seedSite(t)
	out := filepath.Join(t.TempDir(), "c.jsonl")
	var err error
	var stderr string
	feedStdin(t, base+"/a\n"+base+"/b\n", func() {
		_, stderr = captureOutput(t, func() {
			err = runCrawl(t.Context(), "", crawlCLIOptions{
				Corpus: true, Format: "jsonl", Out: out, SeedsFile: "-",
				MaxPages: 10, MaxDepth: 0, Concurrency: 2, SameHost: true, Rate: 1000,
			})
		})
	})
	if err != nil {
		t.Fatalf("crawl: %v", err)
	}
	if n := strings.Count(stderr, "crawl: run_id="); n != 1 {
		t.Errorf("run_id lines = %d, want exactly 1 (one run):\n%s", n, stderr)
	}
	ids := runIDLine.FindStringSubmatch(stderr)
	if len(ids) != 2 {
		t.Fatalf("no run id in stderr:\n%s", stderr)
	}
	got := map[string]bool{}
	for _, ln := range strings.Split(strings.TrimSpace(string(mustRead(t, out))), "\n") {
		var rec map[string]any
		if jerr := json.Unmarshal([]byte(ln), &rec); jerr != nil {
			t.Fatalf("line not JSON: %v", jerr)
		}
		got[rec["url"].(string)] = true
	}
	if len(got) != 2 || !got[base+"/a"] || !got[base+"/b"] {
		t.Errorf("record urls = %v, want both seeds %s/a and %s/b", got, base, base)
	}
	db := mustOpenDB(t, dbPath)
	runs, rerr := db.ListRuns(10)
	if rerr != nil || len(runs) != 1 || runs[0].RunID != ids[1] {
		t.Fatalf("run rows = %+v (%v), want exactly one with id %s", runs, rerr, ids[1])
	}
	if _, _, done, errs, serr := db.CrawlStats(ids[1]); serr != nil || done != 2 || errs != 0 {
		t.Errorf("stats done/err = %d/%d (%v), want 2/0", done, errs, serr)
	}
}

// TestCrawl_SeedsFileStdinOverOneMiB — the cap fix: a seeds stream larger
// than 1 MiB is read in full (batch's --file reader wraps stdin in a
// 1 MiB LimitReader; the seeds reader must not). The per-LINE cap stays:
// one over-long line still fails loudly.
func TestCrawl_SeedsFileStdinOverOneMiB(t *testing.T) {
	var sb strings.Builder
	var want []string
	for i := 0; sb.Len() <= 11*1024*1024/10; i++ {
		u := fmt.Sprintf("http://127.0.0.1:1/store/%d", i)
		want = append(want, u)
		sb.WriteString(u + "\n")
	}
	p := writeSeeds(t, sb.String())
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() }) //nolint:errcheck // read-only; close unactionable
	swapStdin(t, f)
	got, err := readSeedsFile("-")
	if err != nil {
		t.Fatalf("readSeedsFile(-) over %d bytes: %v", sb.Len(), err)
	}
	if len(got) != len(want) {
		t.Fatalf("read %d of %d seed lines (%d bytes): a total-size cap is still in place", len(got), len(want), sb.Len())
	}
	if got[0] != want[0] || got[len(got)-1] != want[len(want)-1] {
		t.Errorf("first/last = %s / %s, want %s / %s", got[0], got[len(got)-1], want[0], want[len(want)-1])
	}

	// The 1 MiB line cap is the one that stays: a 2 MiB single line is a
	// read error (exit 1), not a silent truncation.
	big := writeSeeds(t, "http://127.0.0.1:1/"+strings.Repeat("x", 2<<20))
	_, err = readSeedsFile(big)
	if err == nil || err.Error() != "crawl: read "+big+": bufio.Scanner: token too long" {
		t.Fatalf("err = %v, want the token-too-long read error", err)
	}
	if code := codeOf(err); code != 1 {
		t.Errorf("exit = %d, want 1 (a read failure is not a usage error)", code)
	}
}

// TestCrawl_SeedsFilePlusArgExit2 — <url> and --seeds-file contradict:
// exit 2 from the Args rule, before the file is even opened. The 000-perm
// file proves the ordering: an open would surface as a permission error.
func TestCrawl_SeedsFilePlusArgExit2(t *testing.T) {
	testEnv(t, "cache.db")
	base, hits := seedSite(t)
	locked := filepath.Join(t.TempDir(), "locked.txt")
	if err := os.WriteFile(locked, []byte(base+"/a\n"), 0o000); err != nil {
		t.Fatal(err)
	}
	resetGlobals()
	root := rootCmd()
	var err error
	_, stderr := captureOutput(t, func() {
		root.SetArgs([]string{"crawl", base + "/a", "--seeds-file", locked, "--corpus"})
		_, err = executeFor(root)
	})
	if codeOf(err) != 2 {
		t.Fatalf("exit = %d (err=%v), want 2", codeOf(err), err)
	}
	if !strings.Contains(err.Error(), "--seeds-file takes no URL argument") {
		t.Errorf("err = %v, want the contradiction named (not a read/permission error)", err)
	}
	if !strings.Contains(stderr, "--seeds-file takes no URL argument") {
		t.Errorf("stderr %q does not carry the contradiction", stderr)
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("requests = %d, want 0", n)
	}
	resetGlobals()
}

// TestCrawl_SeedsFileBadLine — line 3 is not a URL: a line-numbered usage
// error, before any request (the two valid lines point at the counter).
func TestCrawl_SeedsFileBadLine(t *testing.T) {
	testEnv(t, "cache.db")
	base, hits := seedSite(t)
	p := writeSeeds(t, base+"/a\n\nnot a url\n")
	err := runCrawl(t.Context(), "", crawlCLIOptions{
		Corpus: true, Format: "jsonl", Out: filepath.Join(t.TempDir(), "c.jsonl"), SeedsFile: p,
		MaxPages: 10, Concurrency: 2, SameHost: true, Rate: 1000,
	})
	if codeOf(err) != 2 {
		t.Fatalf("exit = %d (err=%v), want 2", codeOf(err), err)
	}
	if err.Error() != "crawl: seeds file line 3: not an absolute http(s) URL" {
		t.Errorf("err = %q, want the line-numbered message", err)
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("requests = %d, want 0 (validation is pre-I/O)", n)
	}
}

func TestCrawl_SeedsFileEmpty(t *testing.T) {
	testEnv(t, "cache.db")
	p := writeSeeds(t, "\n   \n\t\n")
	err := runCrawl(t.Context(), "", crawlCLIOptions{
		Corpus: true, Format: "jsonl", Out: filepath.Join(t.TempDir(), "c.jsonl"), SeedsFile: p,
		MaxPages: 10, Concurrency: 2, SameHost: true, Rate: 1000,
	})
	if codeOf(err) != 2 {
		t.Fatalf("exit = %d (err=%v), want 2 (an empty seeds file is a usage error)", codeOf(err), err)
	}
}

// TestCrawl_SeedsFileWithStatus — --status polls a run and takes no
// source; --seeds-file beside it is a contradiction (Args rule → 2).
func TestCrawl_SeedsFileWithStatus(t *testing.T) {
	testEnv(t, "cache.db")
	p := writeSeeds(t, "http://127.0.0.1:1/a\n")
	resetGlobals()
	root := rootCmd()
	var err error
	captureOutput(t, func() {
		root.SetArgs([]string{"crawl", "--status", "some-run", "--seeds-file", p})
		err = root.Execute()
	})
	if codeOf(err) != 2 {
		t.Fatalf("exit = %d (err=%v), want 2", codeOf(err), err)
	}
	if !strings.Contains(err.Error(), "--seeds-file") || !strings.Contains(err.Error(), "--status") {
		t.Errorf("err = %v, want both flags named", err)
	}
	resetGlobals()
}

// TestCrawl_SeedsFileResumeReadsButIgnores — a resume still requires a
// source (interface stability) and the file is read, but its seeds are
// never consulted: a file naming a robots-blocked origin changes nothing.
func TestCrawl_SeedsFileResumeReadsButIgnores(t *testing.T) {
	dbPath := testEnv(t, "cache.db")
	base, _ := seedSite(t)
	var blockedHits atomic.Int32
	blocked := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		blockedHits.Add(1)
		if r.URL.Path == "/robots.txt" {
			_, _ = io.WriteString(w, "User-agent: *\nDisallow: /\n") //nolint:errcheck // httptest local
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(blocked.Close)
	seeds := writeSeeds(t, blocked.URL+"/x\n")

	o := crawlCLIOptions{
		Corpus: true, Format: "jsonl", Out: filepath.Join(t.TempDir(), "c.jsonl"),
		MaxPages: 1, MaxDepth: 1, Concurrency: 2, SameHost: true, Rate: 1000,
	}
	var err error
	var stderr string
	_, stderr = captureOutput(t, func() {
		err = runCrawl(t.Context(), base+"/page", o)
	})
	if err != nil {
		t.Fatalf("first run: %v", err)
	}
	ids := runIDLine.FindStringSubmatch(stderr)
	if len(ids) != 2 {
		t.Fatalf("no run id in stderr:\n%s", stderr)
	}
	db := mustOpenDB(t, dbPath)
	if pending, _, done, _, serr := db.CrawlStats(ids[1]); serr != nil || done != 1 || pending != 1 {
		t.Fatalf("after first run pending/done = %d/%d (%v), want 1/1", pending, done, serr)
	}

	o.Resume, o.SeedsFile, o.MaxPages = ids[1], seeds, 10
	_, stderr = captureOutput(t, func() {
		err = runCrawl(t.Context(), "", o)
	})
	if err != nil {
		t.Fatalf("resume: %v (the seeds file must not affect a resumed run)", err)
	}
	if pending, _, done, _, serr := db.CrawlStats(ids[1]); serr != nil || done != 2 || pending != 0 {
		t.Errorf("after resume pending/done = %d/%d (%v), want 0/2", pending, done, serr)
	}
	if n := blockedHits.Load(); n != 0 {
		t.Errorf("blocked-origin requests = %d, want 0 (seeds never consulted on resume)", n)
	}
	if strings.Contains(stderr, "robots disallows; skipping") {
		t.Errorf("resume stderr names a skipped seed:\n%s", stderr)
	}
}
