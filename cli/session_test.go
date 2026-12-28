package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/motherlodelab/magpie/config"
	"github.com/motherlodelab/magpie/session"
	"github.com/spf13/cobra"
	"github.com/zalando/go-keyring"
)

func saveTestSession(t *testing.T, s session.Session) {
	t.Helper()
	st, err := session.Open(config.DefaultConfigDir())
	if err != nil {
		t.Fatalf("session.Open: %v", err)
	}
	if err := st.Save(s); err != nil {
		t.Fatalf("session.Save: %v", err)
	}
}

func runRootBuf(t *testing.T, args ...string) (stdout, stderr string, code int, err error) {
	t.Helper()
	resetGlobals()
	root := rootCmd()
	var outBuf, errBuf bytes.Buffer
	root.SetOut(&outBuf)
	root.SetErr(&errBuf)
	root.SetArgs(args)
	capOut, capErr := captureOutput(t, func() {
		code, err = executeFor(root)
	})
	return outBuf.String() + capOut, errBuf.String() + capErr, code, err
}

func TestSessionCmd_NamesOnly(t *testing.T) {
	keyring.MockInit()
	testEnv(t, "cache.db")

	const (
		sentinelA = "CLI_SENTINEL_COOKIE_VALUE_1111"
		sentinelB = "CLI_SENTINEL_COOKIE_VALUE_2222"
	)
	captured := time.Date(2026, 12, 15, 9, 30, 0, 0, time.UTC)
	saveTestSession(t, session.Session{
		Domain: "example.com",
		Cookies: []session.Cookie{
			{Name: "sid", Value: sentinelA, Domain: ".example.com", Path: "/"},
			{Name: "tok", Value: sentinelB, Domain: "example.com", Path: "/"},
		},
		UserAgent:  "TestUA/1.0",
		CapturedAt: captured,
	})
	// Vacuity guard: verify the stored session actually contains both sentinels.
	st, err := session.Open(config.DefaultConfigDir())
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := st.Get("example.com")
	if err != nil || len(loaded.Cookies) != 2 || loaded.Cookies[0].Value != sentinelA || loaded.Cookies[1].Value != sentinelB {
		t.Fatalf("vacuity guard failed: stored session missing sentinels: %+v err=%v", loaded, err)
	}
	if err := st.MarkExpired("example.com"); err != nil {
		t.Fatalf("MarkExpired: %v", err)
	}

	// Table output: prints domain, captured_at, expired flag; zero cookie values.
	stdout, stderr, code, err := runRootBuf(t, "session", "ls")
	if err != nil || code != 0 {
		t.Fatalf("session ls: code=%d err=%v stderr=%q", code, err, stderr)
	}
	for _, want := range []string{"example.com", "2026-12-15T09:30:00Z", "true"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("session ls stdout missing %q:\n%s", want, stdout)
		}
	}
	for _, s := range []string{sentinelA, sentinelB} {
		if strings.Contains(stdout, s) || strings.Contains(stderr, s) {
			t.Errorf("session ls leaked sentinel %q (stdout=%q stderr=%q)", s, stdout, stderr)
		}
	}

	// JSON output: metadata only, zero cookie values.
	jout, jerr, code, err := runRootBuf(t, "session", "ls", "--json")
	if err != nil || code != 0 {
		t.Fatalf("session ls --json: code=%d err=%v stderr=%q", code, err, jerr)
	}
	var metas []session.Meta
	if err := json.Unmarshal([]byte(jout), &metas); err != nil {
		t.Fatalf("session ls --json invalid JSON: %v\n%s", err, jout)
	}
	if len(metas) != 1 || metas[0].Domain != "example.com" || !metas[0].Expired || metas[0].CookieCount != 2 {
		t.Fatalf("metas = %+v", metas)
	}
	for _, s := range []string{sentinelA, sentinelB} {
		if strings.Contains(jout, s) || strings.Contains(jerr, s) {
			t.Errorf("session ls --json leaked sentinel %q", s)
		}
	}

	// session rm removes the session; a second rm exits 7.
	rmOut, rmErr, code, err := runRootBuf(t, "session", "rm", "example.com")
	if err != nil || code != 0 {
		t.Fatalf("session rm: code=%d err=%v stderr=%q", code, err, rmErr)
	}
	for _, s := range []string{sentinelA, sentinelB} {
		if strings.Contains(rmOut, s) || strings.Contains(rmErr, s) {
			t.Errorf("session rm leaked sentinel %q", s)
		}
	}
	_, rmErr2, code2, err2 := runRootBuf(t, "session", "rm", "example.com")
	if code2 != 7 || err2 == nil {
		t.Errorf("second session rm exit = %d (err=%v stderr=%q), want 7", code2, err2, rmErr2)
	}
}

// US-G1 under D-A = B: visible browser capture stays Desktop-only; no
// `magpie session capture` subcommand exists in the command tree or source.
func TestSessionCmd_NoCaptureSubcommand(t *testing.T) {
	resetGlobals()
	root := rootCmd()
	var sessCmd *cobra.Command
	for _, c := range root.Commands() {
		if c.Name() == "session" {
			sessCmd = c
			break
		}
	}
	if sessCmd == nil {
		t.Fatal("root command is missing `session`")
	}
	gotSubs := map[string]bool{}
	for _, sub := range sessCmd.Commands() {
		gotSubs[sub.Name()] = true
		if sub.Name() == "capture" {
			t.Error("`magpie session capture` must not exist under D-A = B")
		}
	}
	if !gotSubs["ls"] || !gotSubs["rm"] || len(gotSubs) != 2 {
		t.Errorf("session subcommands = %v, want exactly {ls, rm}", gotSubs)
	}

	for _, file := range []string{"root.go", "session.go"} {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		if strings.Contains(string(raw), `Use:   "capture"`) || strings.Contains(string(raw), `Use: "capture"`) || strings.Contains(string(raw), "newSessionCaptureCmd") {
			t.Errorf("%s defines a capture subcommand — forbidden under D-A = B", file)
		}
	}
}

func TestScrape_SessionFlag(t *testing.T) {
	keyring.MockInit()
	testEnv(t, "cache.db")

	const sentinel = "SCRAPE_SESSION_SENTINEL_4242"
	saveTestSession(t, session.Session{
		Domain: "127.0.0.1",
		Cookies: []session.Cookie{
			{Name: "sid", Value: sentinel, Domain: "127.0.0.1", Path: "/"},
		},
		UserAgent:  "SavedLoginUA/1.0",
		CapturedAt: time.Now().UTC(),
	})

	var (
		mu      sync.Mutex
		cookies []string
		uas     []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		cookies = append(cookies, r.Header.Get("Cookie"))
		uas = append(uas, r.Header.Get("User-Agent"))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><head><title>Logged In</title></head><body><article><h1>Dashboard</h1><p>` + strings.Repeat("Authenticated content for scrape session test. ", 15) + `</p></article></body></html>`)) //nolint:errcheck // test server
	}))
	t.Cleanup(srv.Close)

	// 1. scrape --session
	outPath := filepath.Join(t.TempDir(), "scrape.json")
	_, stderr, code, err := runRootBuf(t, "scrape", "--session", "127.0.0.1", "--render", "static", "--out", outPath, srv.URL+"/page")
	if err != nil || code != 0 {
		t.Fatalf("scrape --session: code=%d err=%v stderr=%q", code, err, stderr)
	}
	mu.Lock()
	if len(cookies) != 1 || cookies[0] != "sid="+sentinel {
		t.Errorf("scrape Cookie = %v, want [sid=%s]", cookies, sentinel)
	}
	if len(uas) != 1 || uas[0] != "SavedLoginUA/1.0" {
		t.Errorf("scrape User-Agent = %v, want [SavedLoginUA/1.0]", uas)
	}
	mu.Unlock()

	// 2. batch --session (markdown mode)
	batchOut := filepath.Join(t.TempDir(), "batch.jsonl")
	_, stderr, code, err = runRootBuf(t, "batch", "--session", "127.0.0.1", "--render", "static", "--out", batchOut, srv.URL+"/b1")
	if err != nil || code != 0 {
		t.Fatalf("batch --session: code=%d err=%v stderr=%q", code, err, stderr)
	}
	mu.Lock()
	if len(cookies) != 2 || cookies[1] != "sid="+sentinel {
		t.Errorf("batch Cookie = %v, want second entry sid=%s", cookies, sentinel)
	}
	mu.Unlock()

	// 3. crawl --session (corpus mode)
	crawlOut := filepath.Join(t.TempDir(), "crawl.jsonl")
	_, stderr, code, err = runRootBuf(t, "crawl", "--session", "127.0.0.1", "--corpus", "--render", "static", "--ignore-robots", "--no-sitemap", "--max-pages", "1", "--max-depth", "0", "--rate", "1000", "--out", crawlOut, srv.URL+"/c1")
	if err != nil || code != 0 {
		t.Fatalf("crawl --session: code=%d err=%v stderr=%q", code, err, stderr)
	}
	mu.Lock()
	if len(cookies) != 3 || cookies[2] != "sid="+sentinel {
		t.Errorf("crawl Cookie = %v, want third entry sid=%s", cookies, sentinel)
	}
	mu.Unlock()
}

func TestSession_ErrNoSessionExit7(t *testing.T) {
	keyring.MockInit()
	testEnv(t, "cache.db")

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	for _, tc := range []struct {
		name string
		args []string
	}{
		{"scrape", []string{"scrape", "--session", "missing.example", "--render", "static", srv.URL}},
		{"batch", []string{"batch", "--session", "missing.example", "--render", "static", srv.URL}},
		{"crawl", []string{"crawl", "--session", "missing.example", "--corpus", "--render", "static", "--ignore-robots", srv.URL}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, stderr, code, err := runRootBuf(t, tc.args...)
			if code != 7 {
				t.Fatalf("%s exit = %d (err=%v stderr=%q), want 7", tc.name, code, err, stderr)
			}
			if !strings.Contains(stderr, "magpie session ls") {
				t.Errorf("%s stderr = %q, want actionable hint naming `magpie session ls`", tc.name, stderr)
			}
		})
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("missing session made %d HTTP requests, want 0", n)
	}
}

func TestDocs_SessionsSurface(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../README.md")
	if err != nil {
		t.Fatalf("read README.md: %v", err)
	}
	readme := string(raw)
	for _, want := range []string{
		"magpie session ls",
		"magpie session rm",
		"--session",
		"MAGPIE_ALLOW_SESSIONS=1",
		"session.ErrNoSession",
	} {
		if !strings.Contains(readme, want) {
			t.Errorf("README.md missing %q", want)
		}
	}
	if strings.Contains(readme, "is a library surface only — the CLI and MCP refuse it") {
		t.Error("README.md still carries the outdated pre-F-15 sessions refusal sentence")
	}
}
