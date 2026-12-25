//go:build browser

package fetch_test

// Browser-tier e2e for --suggest-api's capture half: an httptest SPA shell
// fires fetch('/api/items') and fetch('/config') on load. A SuggestAPI
// request — no patterns — must drain BOTH, and the ranker must put the
// array endpoint on top with the fixture's item count. The causality half:
// the same page without the flag captures nothing.
//
// External test package on purpose: the ranker is scrape's (product logic
// stays out of fetch/), and only a fetch_test file can import scrape
// without a cycle. Harness copied from xhr_browser_test.go, both skip
// styles included.

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-rod/rod/lib/launcher"

	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/scrape"
)

// suggestItems is the data API's body: 12 objects, comfortably past the
// ranker's 512-byte size point.
var suggestItems = func() string {
	var b strings.Builder
	b.WriteString("[")
	for i := 1; i <= 12; i++ {
		if i > 1 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"id":%d,"name":"Widget %d","price":%d.5,"inStock":true,"description":"A sufficiently descriptive product line for the fixture."}`, i, i, i*10)
	}
	b.WriteString("]")
	return b.String()
}()

func suggestOrigin(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/items", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(suggestItems)) //nolint:errcheck // test server
	})
	mux.HandleFunc("/config", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"env":"test","debug":true}`)) //nolint:errcheck // test server
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><body><div id="app"></div><script>
			fetch('/api/items').then(r => r.json());
			fetch('/config').then(r => r.json());
		</script></body></html>`)) //nolint:errcheck // test server
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestCaptureXHRSuggestLive(t *testing.T) {
	if _, ok := launcher.LookPath(); !ok {
		// LookPath only sees system Chrome; rod's managed download is the
		// common path — the launch failure skip below covers it.
		t.Log("no system Chrome; relying on rod's managed browser")
	}
	srv := suggestOrigin(t)

	r := fetch.NewRodFetcher()
	defer func() { _ = r.Close() }() //nolint:errcheck // browser teardown; failure unactionable
	resp, err := r.Fetch(t.Context(), fetch.FetchRequest{URL: srv.URL + "/", SuggestAPI: true})
	if err != nil {
		if strings.Contains(err.Error(), "launch browser") || strings.Contains(err.Error(), "connect browser") {
			t.Skipf("no browser available: %v", err)
		}
		t.Fatalf("fetch: %v", err)
	}
	// all mode: both responses drained without a single pattern.
	var gotItems, gotConfig bool
	for _, c := range resp.XHR {
		switch {
		case strings.HasSuffix(c.URL, "/api/items"):
			gotItems = c.Status == 200 && !c.Truncated && strings.HasPrefix(c.Body, `[{"id":1,`)
		case strings.HasSuffix(c.URL, "/config"):
			gotConfig = c.Status == 200 && c.Body == `{"env":"test","debug":true}`
		}
	}
	if !gotItems || !gotConfig {
		t.Fatalf("captures = %+v, want /api/items and /config both drained in all mode", resp.XHR)
	}
	got := scrape.SuggestEndpoints(resp.URL, resp.XHR, 5)
	if len(got) == 0 || !strings.HasSuffix(got[0].URL, "/api/items") || got[0].Items != 12 {
		t.Fatalf("suggestions = %+v, want /api/items on top with 12 items", got)
	}
	if len(got) != 2 || !strings.HasSuffix(got[1].URL, "/config") {
		t.Errorf("suggestions = %+v, want the flat /config object ranked second", got)
	}

	// Causality: the same page, no flag and no patterns → no collector,
	// no captures.
	plain, err := r.Fetch(t.Context(), fetch.FetchRequest{URL: srv.URL + "/"})
	if err != nil {
		t.Fatalf("plain fetch: %v", err)
	}
	if len(plain.XHR) != 0 {
		t.Errorf("plain fetch captured %+v; nothing asks for captures", plain.XHR)
	}
}
