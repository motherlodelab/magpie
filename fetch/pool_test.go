//go:build browser

package fetch // internal: the launch counter wraps launchBrowser; contexts are inspected on the warm browser

// Browser-tier proofs for the pool (Chrome needed): bounded launches,
// incognito isolation across sessions, context disposal, and the two
// package-level screenshot helpers riding the warm pool.

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/go-rod/rod/lib/launcher"
	"github.com/go-rod/rod/lib/proto"
)

// countLaunches wraps the launch seam for one test and restores it.
func countLaunches(t *testing.T) *atomic.Int32 {
	t.Helper()
	var n atomic.Int32
	old := launchBrowser
	launchBrowser = func(l *launcher.Launcher) (string, error) {
		n.Add(1)
		return old(l)
	}
	t.Cleanup(func() { launchBrowser = old })
	return &n
}

// echoCookies serves a page that echoes the ORIGIN's Cookie header, on
// 127.0.0.1 (the SSRF test hatch allows loopback under go test).
func echoCookies(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, "<html><head><title>ck</title></head><body><p>CK=%s</p></body></html>", r.Header.Get("Cookie")) //nolint:errcheck // httptest local
	}))
	t.Cleanup(srv.Close)
	return srv
}

func skipNoLaunch(t *testing.T, err error) {
	t.Helper()
	if err != nil && (strings.Contains(err.Error(), "launch browser") || strings.Contains(err.Error(), "connect browser")) {
		t.Skipf("no browser available: %v", err)
	}
}

// TestPool_BoundedLaunches: ten sequential reads over a size-3 pool launch
// exactly ONE browser (launches happen only under contention — the
// sequential case is the crawl escalation path). Ten CONCURRENT reads
// over the same size launch at most three. Today's per-read pattern is
// ten launches; the counter is the witness.
func TestPool_BoundedLaunches(t *testing.T) {
	launches := countLaunches(t)
	srv := echoCookies(t)
	p := NewPool(PoolOptions{Size: 3})
	t.Cleanup(func() { _ = p.Close() })

	do := func() {
		s := p.Fetcher()
		defer func() { _ = s.Close() }() //nolint:errcheck // teardown
		_, err := s.Fetch(t.Context(), FetchRequest{URL: srv.URL})
		skipNoLaunch(t, err)
		if err != nil {
			t.Fatalf("Fetch: %v", err)
		}
	}
	for i := 0; i < 10; i++ {
		do()
	}
	if n := launches.Load(); n != 1 {
		t.Errorf("10 sequential reads launched %d browsers, want 1 (warm reuse)", n)
	}
	before := launches.Load()
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); do() }()
	}
	wg.Wait()
	if n := launches.Load() - before; n < 1 || n > 3 {
		t.Errorf("10 concurrent reads launched %d more browsers, want 1..3 (size-capped, contention-driven)", n)
	}
}

// TestPool_NoCookieBleed — the isolation contract. A cookie the ORIGIN
// sets as persistent (Max-Age — remember-me logins, consent, tracking IDs)
// must not reach the NEXT session on the same pool and host; nor must
// localStorage. RED against a jar-sharing pool: the warm browser's profile
// carries both into every later page. (Session cookies are the wrong probe:
// rod launches with --no-startup-window, so closing a page ends Chrome's
// session and clears them even in a shared jar — injected run-cookies
// included.) Vacuity guard: the cookie is seen WITHIN its session.
func TestPool_NoCookieBleed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/login" {
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "s3cret", Path: "/", MaxAge: 3600})
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<html><body>CK=%s<script>document.body.dataset.ls = localStorage.getItem('t') || ''</script></body></html>`, r.Header.Get("Cookie")) //nolint:errcheck // httptest local
	}))
	t.Cleanup(srv.Close)
	p := NewPool(PoolOptions{Size: 1})
	t.Cleanup(func() { _ = p.Close() })
	get := func(path, script string) string {
		t.Helper()
		s := p.Fetcher()
		defer func() { _ = s.Close() }() //nolint:errcheck // teardown
		acts, err := ParseActions([]string{"eval-js " + script})
		if err != nil {
			t.Fatal(err)
		}
		resp, err := s.FetchWithActions(t.Context(), FetchRequest{URL: srv.URL + path}, acts)
		skipNoLaunch(t, err)
		if err != nil {
			t.Fatalf("FetchWithActions: %v", err)
		}
		return string(resp.HTML)
	}
	// Session A logs in and writes localStorage.
	// The eval-js is not a DOM script element, so "tok" can only reach the
	// serialized HTML through the data attribute the page read back.
	if b := get("/login", `() => { localStorage.setItem('t', 'tok'); document.body.dataset.ls = localStorage.getItem('t') }`); !strings.Contains(b, "tok") {
		t.Fatalf("session A never wrote its storage (%q) — the bleed probe proves nothing", b)
	}
	b := get("/", `() => { document.body.dataset.ls = localStorage.getItem('t') || '' }`)
	if strings.Contains(b, "sid=s3cret") {
		t.Errorf("session B saw session A's persistent cookie: %q — the pool shares a cookie jar", b)
	}
	if strings.Contains(b, "data-ls=\"tok\"") || strings.Contains(b, "data-ls=tok") {
		t.Errorf("session B saw session A's localStorage: %q — the pool shares a profile", b)
	}
}

// TestPool_ContextDestroyed: every closed session's incognito context is
// disposed — no context outlives its request across 20 reads.
func TestPool_ContextDestroyed(t *testing.T) {
	srv := echoCookies(t)
	p := NewPool(PoolOptions{Size: 1})
	t.Cleanup(func() { _ = p.Close() })
	for i := 0; i < 20; i++ {
		s := p.Fetcher()
		_, err := s.Fetch(t.Context(), FetchRequest{URL: srv.URL})
		skipNoLaunch(t, err)
		if err != nil {
			t.Fatalf("Fetch %d: %v", i, err)
		}
		if err := s.Close(); err != nil {
			t.Fatalf("Close %d: %v", i, err)
		}
	}
	p.mu.Lock()
	warm := p.live[0].b
	p.mu.Unlock()
	res, err := proto.TargetGetBrowserContexts{}.Call(warm)
	if err != nil {
		t.Fatalf("list contexts: %v", err)
	}
	if len(res.BrowserContextIDs) != 0 {
		t.Errorf("%d incognito context(s) survived 20 closed sessions", len(res.BrowserContextIDs))
	}
}

// TestPool_CDPDocumented — the honesty pin: the Pool doc comment states
// that CDP mode shares the remote browser's storage. Asserted on the
// source, not behavior (no remote browser in CI).
func TestPool_CDPDocumented(t *testing.T) {
	src, err := os.ReadFile("pool.go")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(src[:strings.Index(string(src), "type Pool struct")])
	if !strings.Contains(doc, "CDP mode") || !strings.Contains(doc, "shared") {
		t.Error("Pool doc comment must state that CDP mode shares the remote browser's storage")
	}
}

// TestPool_ScreenshotUsesPool: both package-level screenshot helpers ride
// the default pool — the launch counter stays at one after the first
// capture (both throwaway-browser ponytails are dead).
func TestPool_ScreenshotUsesPool(t *testing.T) {
	launches := countLaunches(t)
	srv := echoCookies(t)
	png, err := ScreenshotPage(t.Context(), srv.URL, 640, 480)
	skipNoLaunch(t, err)
	if err != nil {
		t.Fatalf("ScreenshotPage: %v", err)
	}
	if len(png) < 4 || png[1] != 'P' {
		t.Fatal("not a PNG")
	}
	after := launches.Load()
	png2, err := ScreenshotActions(t.Context(), srv.URL, 640, 480, nil)
	if err != nil {
		t.Fatalf("ScreenshotActions: %v", err)
	}
	if len(png2) < 4 || png2[1] != 'P' {
		t.Fatal("not a PNG")
	}
	if n := launches.Load(); n != after {
		t.Errorf("second screenshot launched a browser (%d → %d): the warm pool was not reused", after, n)
	}
	if err := ClosePool(); err != nil {
		t.Errorf("ClosePool: %v", err)
	}
}
