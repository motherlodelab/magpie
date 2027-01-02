//go:build browser

package fetch_test

// Pagination verbs e2e (LIST.10, Chrome needed): paginate across three
// JS-navigated pages, scroll-until-stable on an infinite list, and the
// no-verb pin — Pages nil, HTML byte-identical to the no-actions capture.

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/motherlodelab/magpie/fetch"
)

// catalogPager serves a 24-card page per ?page=N (1..3) whose button.next
// navigates to the next page and is absent on page 3. The URL changes per
// page so each snapshot's URL is distinguishable.
func catalogPager(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page := 1
		if v := r.URL.Query().Get("page"); v != "" {
			page, _ = strconv.Atoi(v)
		}
		var b strings.Builder
		b.WriteString("<html><head><title>catalog</title></head><body><ul id=\"products\">")
		for i := 0; i < 24; i++ {
			fmt.Fprintf(&b, `<li class="card"><h3>Widget %d</h3></li>`, 24*(page-1)+i+1)
		}
		b.WriteString("</ul>")
		if page < 3 {
			fmt.Fprintf(&b, `<button class="next" onclick="location.href='/?page=%d'">next</button>`, page+1)
		}
		b.WriteString("</body></html>")
		_, _ = w.Write([]byte(b.String())) //nolint:errcheck // test server
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestRod_PaginateThreePages(t *testing.T) {
	origin := catalogPager(t)
	p := fetch.NewPool(fetch.PoolOptions{Size: 1})
	t.Cleanup(func() { _ = p.Close() })
	run := func(lines []string) (*fetch.FetchResponse, error) {
		acts, err := fetch.ParseActions(lines)
		if err != nil {
			t.Fatal(err)
		}
		s := p.Fetcher()
		defer func() { _ = s.Close() }() //nolint:errcheck // teardown
		resp, err := s.FetchWithActions(t.Context(), fetch.FetchRequest{URL: origin, Timeout: 60 * time.Second}, acts)
		if err != nil && strings.Contains(err.Error(), "launch browser") {
			t.Skipf("no browser available: %v", err)
		}
		return resp, err
	}
	resp, err := run([]string{"paginate button.next"})
	if err != nil {
		t.Fatalf("paginate: %v", err)
	}
	if len(resp.Pages) != 3 {
		t.Fatalf("Pages = %d, want 3", len(resp.Pages))
	}
	if !strings.Contains(string(resp.Pages[0].HTML), "Widget 1") || !strings.Contains(string(resp.Pages[1].HTML), "Widget 25") {
		t.Errorf("snapshots 0/1 lack Widget 1 / Widget 25")
	}
	if !strings.Contains(string(resp.HTML), "Widget 49") || !bytes.Equal(resp.HTML, resp.Pages[2].HTML) {
		t.Errorf("HTML must be the LAST snapshot and contain Widget 49")
	}
	if !strings.HasSuffix(resp.Pages[2].URL, "page=3") || resp.FinalURL != resp.Pages[2].URL {
		t.Errorf("snapshot URLs = %q..%q FinalURL=%q, want page=3 last", resp.Pages[0].URL, resp.Pages[2].URL, resp.FinalURL)
	}
	// A budget caps the walk at 2 snapshots.
	resp, err = run([]string{"paginate button.next 2"})
	if err != nil {
		t.Fatalf("paginate 2: %v", err)
	}
	if len(resp.Pages) != 2 || !strings.Contains(string(resp.HTML), "Widget 25") {
		t.Errorf("paginate button.next 2: Pages=%d HTML lacks Widget 25 (the capped final page)", len(resp.Pages))
	}
}

func TestRod_ScrollUntilStable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// Rows are tall enough that the page scrolls (ten short rows would fit
		// the viewport and scrollTo would fire no scroll event).
		_, _ = w.Write([]byte(`<html><head><title>feed</title><style>li.row{display:block;height:300px}</style></head><body><ul id="list"></ul>
<script>
let n = 0;
function add() { for (let i = 0; i < 10; i++) { n++; const li = document.createElement('li'); li.className = 'row'; li.textContent = 'row ' + n; document.getElementById('list').appendChild(li); } }
add();
window.addEventListener('scroll', () => { if (window.scrollY + window.innerHeight >= document.body.scrollHeight - 2 && n < 30) setTimeout(add, 50); });
</script></body></html>`)) //nolint:errcheck // test server
	}))
	t.Cleanup(srv.Close)
	p := fetch.NewPool(fetch.PoolOptions{Size: 1})
	t.Cleanup(func() { _ = p.Close() })
	run := func(arg string) (*fetch.FetchResponse, error) {
		acts, err := fetch.ParseActions([]string{"scroll-until-stable" + arg})
		if err != nil {
			t.Fatal(err)
		}
		s := p.Fetcher()
		defer func() { _ = s.Close() }() //nolint:errcheck // teardown
		resp, err := s.FetchWithActions(t.Context(), fetch.FetchRequest{URL: srv.URL, Timeout: 60 * time.Second}, acts)
		if err != nil && strings.Contains(err.Error(), "launch browser") {
			t.Skipf("no browser available: %v", err)
		}
		return resp, err
	}
	resp, err := run("")
	if err != nil {
		t.Fatalf("scroll-until-stable: %v", err)
	}
	// Snapshots are cumulative: 10 rows, 20, 30 — then the list stops growing.
	if n := len(resp.Pages); n < 2 || n > 4 {
		t.Errorf("Pages = %d, want 2..4 cumulative snapshots (10/20/30 rows)", n)
	}
	if !strings.Contains(string(resp.HTML), "row 30") || strings.Count(string(resp.HTML), `class="row"`) != 30 {
		t.Errorf("final HTML lacks the grown list (30 rows): %d rows", strings.Count(string(resp.HTML), `class="row"`))
	}
	first := string(resp.Pages[0].HTML)
	if strings.Count(first, `class="row"`) != 10 {
		t.Errorf("first snapshot rows = %d, want 10 (the page the loop started on)", strings.Count(first, `class="row"`))
	}
	// Budget 1: exactly one scroll → at most 2 snapshots.
	resp, err = run(" 1")
	if err != nil {
		t.Fatalf("scroll-until-stable 1: %v", err)
	}
	if len(resp.Pages) > 2 {
		t.Errorf("scroll-until-stable 1 produced %d snapshots, want ≤ 2 (one scroll)", len(resp.Pages))
	}
}

// TestRod_NoVerbHTMLUnchanged — a run with no pagination verb leaves Pages
// nil and HTML byte-equal to the no-actions capture (the vacuity guard
// beside the 3-snapshot run).
func TestRod_NoVerbHTMLUnchanged(t *testing.T) {
	origin := catalogPager(t)
	p := fetch.NewPool(fetch.PoolOptions{Size: 1})
	t.Cleanup(func() { _ = p.Close() })
	get := func(acts []fetch.Action) *fetch.FetchResponse {
		s := p.Fetcher()
		defer func() { _ = s.Close() }() //nolint:errcheck // teardown
		resp, err := s.FetchWithActions(t.Context(), fetch.FetchRequest{URL: origin, Timeout: 60 * time.Second}, acts)
		if err != nil {
			if strings.Contains(err.Error(), "launch browser") {
				t.Skipf("no browser available: %v", err)
			}
			t.Fatal(err)
		}
		return resp
	}
	plain := get(nil)
	acts, _ := fetch.ParseActions([]string{"hover button.next"})
	clicked := get(acts)
	if clicked.Pages != nil {
		t.Errorf("Pages = %v without a pagination verb, want nil", clicked.Pages)
	}
	if !bytes.Equal(plain.HTML, clicked.HTML) {
		t.Error("HTML differs between the no-actions and hover-only runs")
	}
	if plain.Pages != nil {
		t.Error("no-actions run has Pages")
	}
}

func runPaginateAction(t *testing.T, origin string, action string) *fetch.FetchResponse {
	t.Helper()
	p := fetch.NewPool(fetch.PoolOptions{Size: 1})
	t.Cleanup(func() { _ = p.Close() })
	acts, err := fetch.ParseActions([]string{action})
	if err != nil {
		t.Fatal(err)
	}
	s := p.Fetcher()
	defer func() { _ = s.Close() }() //nolint:errcheck // teardown
	resp, err := s.FetchWithActions(t.Context(), fetch.FetchRequest{URL: origin, Timeout: 60 * time.Second}, acts)
	if err != nil {
		if strings.Contains(err.Error(), "launch browser") {
			t.Skipf("no browser available: %v", err)
		}
		t.Fatalf("FetchWithActions(%q): %v", action, err)
	}
	return resp
}

// TestBrowser_PaginateAJAX_InPlaceSPA verifies in-place JS DOM mutation
// without changing window.location.href, stopping when button.next gets disabled.
func TestBrowser_PaginateAJAX_InPlaceSPA(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<html><head><title>SPA</title></head><body>
<ul id="list"><li>Item 1</li><li>Item 2</li></ul>
<button class="next">Next</button>
<script>
let page = 1;
const btn = document.querySelector('button.next');
btn.addEventListener('click', () => {
  page++;
  const ul = document.getElementById('list');
  ul.innerHTML = '<li>Item ' + (page*2-1) + '</li><li>Item ' + (page*2) + '</li>';
  if (page >= 3) {
    btn.setAttribute('disabled', 'disabled');
  }
});
</script></body></html>`)) //nolint:errcheck // test server
	}))
	t.Cleanup(srv.Close)

	resp := runPaginateAction(t, srv.URL, "paginate button.next 10")
	if len(resp.Pages) != 3 {
		t.Fatalf("Pages = %d, want 3", len(resp.Pages))
	}
	if !strings.Contains(string(resp.Pages[0].HTML), "Item 1") ||
		!strings.Contains(string(resp.Pages[1].HTML), "Item 3") ||
		!strings.Contains(string(resp.Pages[2].HTML), "Item 5") {
		t.Errorf("SPA snapshots missing expected items: p0=%q p1=%q p2=%q",
			string(resp.Pages[0].HTML), string(resp.Pages[1].HTML), string(resp.Pages[2].HTML))
	}
}

// TestBrowser_PaginateAJAX_StickyNextNoOp verifies that a Next button that
// stays enabled on the final page but does nothing stops cleanly without duplicates.
func TestBrowser_PaginateAJAX_StickyNextNoOp(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<html><head><title>Sticky</title></head><body>
<ul id="list"><li>Alpha 1</li></ul>
<button class="next">Next</button>
<script>
let page = 1;
document.querySelector('button.next').addEventListener('click', () => {
  if (page < 2) {
    page++;
    document.getElementById('list').innerHTML = '<li>Alpha 2</li>';
  }
  // On page 2, button stays enabled and does nothing.
});
</script></body></html>`)) //nolint:errcheck // test server
	}))
	t.Cleanup(srv.Close)

	resp := runPaginateAction(t, srv.URL, "paginate button.next 5")
	if len(resp.Pages) != 2 {
		t.Fatalf("Pages = %d, want 2 (sticky no-op must stop cleanly)", len(resp.Pages))
	}
	if !strings.Contains(string(resp.Pages[0].HTML), "Alpha 1") || !strings.Contains(string(resp.Pages[1].HTML), "Alpha 2") {
		t.Errorf("unexpected sticky snapshots")
	}
}

// TestBrowser_PaginateAJAX_WrapAroundLoop verifies that a Next button that
// wraps from page 3 back to page 1 stops cleanly via the seen-hash guard.
func TestBrowser_PaginateAJAX_WrapAroundLoop(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<html><head><title>Wrap</title></head><body>
<ul id="list"><li>Page 1</li></ul>
<button class="next">Next</button>
<script>
let page = 1;
document.querySelector('button.next').addEventListener('click', () => {
  page = (page % 3) + 1;
  document.getElementById('list').innerHTML = '<li>Page ' + page + '</li>';
});
</script></body></html>`)) //nolint:errcheck // test server
	}))
	t.Cleanup(srv.Close)

	resp := runPaginateAction(t, srv.URL, "paginate button.next 10")
	if len(resp.Pages) != 3 {
		t.Fatalf("Pages = %d, want 3 (wrap-around loop must stop without duplicating page 1)", len(resp.Pages))
	}
	if !strings.Contains(string(resp.Pages[0].HTML), "Page 1") ||
		!strings.Contains(string(resp.Pages[1].HTML), "Page 2") ||
		!strings.Contains(string(resp.Pages[2].HTML), "Page 3") {
		t.Errorf("unexpected wrap-around snapshots")
	}
}
