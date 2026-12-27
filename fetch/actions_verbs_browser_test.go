//go:build browser

package fetch_test

// Browser-tier proofs for the F-12 action DSL and settle (Chrome needed):
// wait-idle replacing the fixed 2 s, the select/press/hover verbs,
// --block-assets at the request router, and --full-page on the screenshot
// verb. The pool's proofs live in pool_test.go (package fetch, internal).

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/motherlodelab/magpie/fetch"
)

// pngDims parses the IHDR width/height (bytes 16–23) — the pixel-comparison
// ban (TestScreenshotPage) applies; dims are structure, not pixels.
func pngDims(t *testing.T, png []byte) (w, h int) {
	t.Helper()
	if len(png) < 24 || png[0] != 0x89 || png[1] != 'P' {
		t.Fatalf("not a PNG (%d bytes)", len(png))
	}
	return int(png[16])<<24 | int(png[17])<<16 | int(png[18])<<8 | int(png[19]),
		int(png[20])<<24 | int(png[21])<<16 | int(png[22])<<8 | int(png[23])
}

// TestWaitIdle_ReplacesFixedSettle: a subresource that resolves 3 s after
// navigation delays `load` to ~3 s; the fetch then returns ~500 ms after the
// wire goes quiet — well under the old fixed load+2 s (≈5 s), and never
// before the subresource landed (the >2.5 s floor keeps the row honest).
// The pool is warmed first so Chrome's launch stays OUTSIDE the timed
// window: with a fresh fetcher the 4.5 s bound was only a warm-launch away
// from a flake on a cold runner.
func TestWaitIdle_ReplacesFixedSettle(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow.png" {
			time.Sleep(3 * time.Second)
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte{0x89, 'P', 'N', 'G'}) //nolint:errcheck // test server
			return
		}
		_, _ = w.Write([]byte(`<html><body><p>body text</p><img src="/slow.png"></body></html>`)) //nolint:errcheck // test server
	}))
	t.Cleanup(srv.Close)
	p := fetch.NewPool(fetch.PoolOptions{Size: 1})
	t.Cleanup(func() { _ = p.Close() })
	do := func() (*fetch.FetchResponse, error) {
		s := p.Fetcher()
		defer func() { _ = s.Close() }() //nolint:errcheck // teardown
		return s.Fetch(t.Context(), fetch.FetchRequest{URL: srv.URL, Timeout: 30 * time.Second})
	}
	if _, err := do(); err != nil { // warm: the launch (or its download) is paid here
		if strings.Contains(err.Error(), "launch browser") {
			t.Skipf("no browser available: %v", err)
		}
		t.Fatalf("warm-up fetch: %v", err)
	}
	start := time.Now()
	resp, err := do()
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	elapsed := time.Since(start)
	t.Logf("network-quiet fetch of a 3 s-subresource page: %v (bound 4.5 s; launch excluded)", elapsed)
	if !strings.Contains(string(resp.HTML), "slow.png") {
		t.Fatal("page did not render")
	}
	if elapsed > 4500*time.Millisecond {
		t.Errorf("fetch took %v; the network-quiet settle should return ~3.5 s here (old fixed settle: ~5 s)", elapsed)
	}
	if elapsed < 2500*time.Millisecond {
		t.Errorf("fetch took %v; it returned before the 3 s subresource — the tracker missed it", elapsed)
	}
}

// TestWaitIdle_DefaultCap: a page whose post-load fetch() never resolves
// still returns — at the DefaultIdleWait ceiling, not forever. And a
// cancelled ctx mid-wait-idle surfaces the ctx error (no goroutine leak
// under -race). Vacuity guard: a quiescent page returns well under the cap.
func TestWaitIdle_DefaultCap(t *testing.T) {
	var hits sync.Map
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/hang":
			hits.Store("hang", true)
			<-r.Context().Done() // never answers
		case "/quiet":
			_, _ = w.Write([]byte(`<html><body><p>quiet page</p></body></html>`)) //nolint:errcheck // test server
		default:
			_, _ = w.Write([]byte(`<html><body><p>busy page</p><script>fetch('/hang')</script></body></html>`)) //nolint:errcheck // test server
		}
	}))
	t.Cleanup(srv.Close)
	p := fetch.NewPool(fetch.PoolOptions{Size: 1})
	t.Cleanup(func() { _ = p.Close() })
	do := func(url string) time.Duration {
		t.Helper()
		s := p.Fetcher()
		defer func() { _ = s.Close() }() //nolint:errcheck // teardown
		start := time.Now()
		_, err := s.Fetch(t.Context(), fetch.FetchRequest{URL: url, Timeout: 30 * time.Second})
		if err != nil {
			if strings.Contains(err.Error(), "launch browser") {
				t.Skipf("no browser available: %v", err)
			}
			t.Fatalf("Fetch: %v", err)
		}
		return time.Since(start)
	}
	do(srv.URL + "/quiet") // warm the browser so the timings below exclude launch
	busy := do(srv.URL)
	if _, ok := hits.Load("hang"); !ok {
		t.Fatal("the hanging fetch never started — the cap row proves nothing")
	}
	if busy > 4*time.Second {
		t.Errorf("never-idle page took %v; the settle must cap at DefaultIdleWait (2 s)", busy)
	}
	if quiet := do(srv.URL + "/quiet"); quiet > 1500*time.Millisecond {
		t.Errorf("quiescent page took %v; the settle should return ~500 ms after load", quiet)
	}

	// ctx cancelled mid wait-idle: the error wraps the ctx cause.
	s := p.Fetcher()
	defer func() { _ = s.Close() }() //nolint:errcheck // teardown
	acts, _ := fetch.ParseActions([]string{"wait-idle 10000"})
	ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := s.FetchWithActions(ctx, fetch.FetchRequest{URL: srv.URL, Timeout: 30 * time.Second}, acts)
	if err == nil || !strings.Contains(err.Error(), "wait-idle") || !strings.Contains(err.Error(), "context") {
		t.Errorf("cancelled wait-idle err = %v, want the ctx error wrapped by the action", err)
	}
	if time.Since(start) > 4*time.Second {
		t.Errorf("cancelled wait-idle took %v; cancellation must interrupt the wait", time.Since(start))
	}
}

// TestSelectPressHover_Verbs: each verb's effect is proven through the
// rendered DOM — a change listener stamps the chosen option, a keydown
// listener stamps the pressed key (the input stays focused after type),
// and a mouseenter listener stamps the hover.
func TestSelectPressHover_Verbs(t *testing.T) {
	page := htmlPage(t, `<html><body>
		<select id="country"><option value="">–</option><option value="DE">Germany</option><option value="FR">France</option></select>
		<input id="q">
		<div class="item" style="width:200px;height:40px;background:#ccc">hover me</div>
		<script>
			document.getElementById('country').addEventListener('change', e => document.body.dataset.country = e.target.value);
			document.getElementById('q').addEventListener('keydown', e => document.body.dataset.key = e.key);
			document.querySelector('.item').addEventListener('mouseenter', () => document.body.dataset.hovered = 'yes');
		</script></body></html>`)
	acts, err := fetch.ParseActions([]string{"select #country DE", "type #q hello", "press Enter", "hover .item"})
	if err != nil {
		t.Fatalf("ParseActions: %v", err)
	}
	r := fetch.NewRodFetcher()
	defer r.Close()
	resp, err := r.FetchWithActions(t.Context(), fetch.FetchRequest{URL: page, Timeout: 30 * time.Second}, acts)
	if err != nil {
		if strings.Contains(err.Error(), "launch browser") {
			t.Skipf("no browser available: %v", err)
		}
		t.Fatalf("FetchWithActions: %v", err)
	}
	body := string(resp.HTML)
	for _, want := range []string{`data-country="DE"`, `data-key="Enter"`, `data-hovered="yes"`} {
		if !strings.Contains(body, want) {
			t.Errorf("rendered DOM missing %s; body: %s", want, body)
		}
	}
	// Label match (Puppeteer semantics) and the no-match error.
	acts, _ = fetch.ParseActions([]string{"select #country France"})
	resp, err = r.FetchWithActions(t.Context(), fetch.FetchRequest{URL: page, Timeout: 30 * time.Second}, acts)
	if err != nil || !strings.Contains(string(resp.HTML), `data-country="FR"`) {
		t.Errorf("select by label: err=%v body=%s", err, resp.HTML)
	}
	acts, _ = fetch.ParseActions([]string{"select #country XX"})
	if _, err = r.FetchWithActions(t.Context(), fetch.FetchRequest{URL: page, Timeout: 30 * time.Second}, acts); err == nil || !strings.Contains(err.Error(), `no option "XX"`) {
		t.Errorf("select with no matching option: err = %v, want the no-option error", err)
	}
}

// TestBlockAssets_RefusesSubresources: with BlockAssets the origin never
// sees the image or font request (the document still arrives — the SSRF
// document guard is untouched and still passes it); without it both are
// fetched. Vacuity guard by construction: the same page, same server.
func TestBlockAssets_RefusesSubresources(t *testing.T) {
	var mu sync.Mutex
	hits := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits[r.URL.Path]++
		mu.Unlock()
		switch r.URL.Path {
		case "/pixel.png":
			w.Header().Set("Content-Type", "image/png")
		case "/font.woff":
			w.Header().Set("Content-Type", "font/woff")
			w.Header().Set("Access-Control-Allow-Origin", "*")
		default:
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><head><style>@font-face{font-family:F;src:url('/font.woff')}</style></head>
				<body><p style="font-family:F">text in the webfont</p><img src="/pixel.png"></body></html>`)) //nolint:errcheck // test server
			return
		}
	}))
	t.Cleanup(srv.Close)
	count := func(path string) int {
		mu.Lock()
		defer mu.Unlock()
		return hits[path]
	}
	p := fetch.NewPool(fetch.PoolOptions{Size: 1})
	t.Cleanup(func() { _ = p.Close() })
	run := func(block bool) {
		t.Helper()
		s := p.Fetcher()
		defer func() { _ = s.Close() }() //nolint:errcheck // teardown
		resp, err := s.Fetch(t.Context(), fetch.FetchRequest{URL: srv.URL, BlockAssets: block, Timeout: 30 * time.Second})
		if err != nil {
			if strings.Contains(err.Error(), "launch browser") {
				t.Skipf("no browser available: %v", err)
			}
			t.Fatalf("Fetch(block=%v): %v", block, err)
		}
		if !strings.Contains(string(resp.HTML), "pixel.png") {
			t.Fatalf("document did not arrive with block=%v", block)
		}
	}
	run(true)
	if n := count("/pixel.png"); n != 0 {
		t.Errorf("image fetched %d× with BlockAssets set", n)
	}
	if n := count("/font.woff"); n != 0 {
		t.Errorf("font fetched %d× with BlockAssets set", n)
	}
	if n := count("/"); n != 1 {
		t.Errorf("document fetched %d×, want 1 (the SSRF guard must still pass it)", n)
	}
	run(false)
	if count("/pixel.png") == 0 || count("/font.woff") == 0 {
		t.Errorf("without BlockAssets the page fetched no image/font (img=%d font=%d) — the refusal above proves nothing", count("/pixel.png"), count("/font.woff"))
	}
}

// TestFullPageScreenshot: the screenshot VERB captures the viewport by
// default and the whole scrollable page under FullPage. Page-format
// captures are always full-page (TestScreenshotPage) — not asserted here.
func TestFullPageScreenshot(t *testing.T) {
	page := htmlPage(t, `<html><head><style>body{margin:0}</style></head><body><div style="height:5000px">tall</div></body></html>`)
	p := fetch.NewPool(fetch.PoolOptions{Size: 1})
	t.Cleanup(func() { _ = p.Close() })
	capture := func(full bool) int {
		t.Helper()
		path := filepath.Join(t.TempDir(), fmt.Sprintf("shot-%v.png", full))
		acts, _ := fetch.ParseActions([]string{"screenshot " + path})
		s := p.Fetcher()
		defer func() { _ = s.Close() }() //nolint:errcheck // teardown
		_, err := s.FetchWithActions(t.Context(), fetch.FetchRequest{URL: page, FullPage: full, Timeout: 30 * time.Second}, acts)
		if err != nil {
			if strings.Contains(err.Error(), "launch browser") {
				t.Skipf("no browser available: %v", err)
			}
			t.Fatalf("FetchWithActions(full=%v): %v", full, err)
		}
		png, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("verb wrote no file: %v", err)
		}
		_, h := pngDims(t, png)
		return h
	}
	if h := capture(false); h > 2000 {
		t.Errorf("default screenshot verb height = %d, want the viewport (~800), not the page", h)
	}
	if h := capture(true); h < 5000 {
		t.Errorf("--full-page screenshot verb height = %d, want ≥ the 5000px body", h)
	}
}
