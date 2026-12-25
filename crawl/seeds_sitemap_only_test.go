package crawl

// Multi-seed --sitemap-only runs follow the robots rule (D2) for sitemaps
// too: one store's sitemap error skips that store (warned) instead of
// aborting the run; only an empty union across every seed fails. A single
// seed keeps today's fatal error byte for byte.

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// newBrokenSitemapOrigin is newSitemapOnlyOrigin whose /sitemap.xml
// answers status instead of a urlset — a store whose sitemap errors.
func newBrokenSitemapOrigin(t *testing.T, robots string, status int) *sitemapOnlyOrigin {
	t.Helper()
	o := &sitemapOnlyOrigin{pages: map[string]string{}, hits: map[string]int{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		o.mu.Lock()
		o.hits[r.URL.Path]++
		o.mu.Unlock()
		switch r.URL.Path {
		case "/robots.txt":
			_, _ = w.Write([]byte(robots)) //nolint:errcheck // httptest local
		case "/sitemap.xml":
			http.Error(w, "boom", status)
		default:
			http.NotFound(w, r)
		}
	})
	o.srv = httptest.NewServer(mux)
	o.baseURL = o.srv.URL
	t.Cleanup(o.srv.Close)
	return o
}

func TestSeeds_SitemapOnlySkipsErroringSeed(t *testing.T) {
	a := newBrokenSitemapOrigin(t, allowAllRobots, http.StatusInternalServerError)
	b := newSitemapOnlyOrigin(t, allowAllRobots, map[string]string{"/y": itemPage()}, "/y")
	var err error
	stderr := captureStderr(t, func() {
		_, _, err = seedsRun(t, func(o *Options) {
			o.Seeds = []string{a.srv.URL + "/", b.srv.URL + "/"}
			o.SitemapOnly = true
		})
	})
	if err != nil {
		t.Fatalf("Run: %v (one store's sitemap error must not kill a multi-seed run)", err)
	}
	// Vacuity guards: A's sitemap was tried and failed; B's was walked.
	if a.count("/sitemap.xml") == 0 {
		t.Fatal("seed A's sitemap was never requested")
	}
	if n := b.count("/y"); n == 0 {
		t.Fatal("seed B's expansion was never crawled")
	}
	want := "crawl: seed " + seedHost(t, a.srv.URL) + ": sitemap: "
	if !strings.Contains(stderr, want) || !strings.Contains(stderr, "; skipping") {
		t.Errorf("stderr = %q, want the skip line %q…; skipping", stderr, want)
	}
}

func TestSeeds_SitemapOnlyAllErrorsIsUnionEmpty(t *testing.T) {
	a := newBrokenSitemapOrigin(t, allowAllRobots, http.StatusInternalServerError)
	b := newBrokenSitemapOrigin(t, allowAllRobots, http.StatusServiceUnavailable)
	var err error
	stderr := captureStderr(t, func() {
		_, _, err = seedsRun(t, func(o *Options) {
			o.Seeds = []string{a.srv.URL + "/", b.srv.URL + "/"}
			o.SitemapOnly = true
		})
	})
	if !errors.Is(err, ErrSitemapOnlyEmpty) {
		t.Fatalf("err = %v, want ErrSitemapOnlyEmpty (nothing to crawl is a loud failure, never a silent empty run)", err)
	}
	for _, want := range []string{a.srv.URL + "/", b.srv.URL + "/"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %q, want it to name seed %s", err, want)
		}
	}
	if a.count("/sitemap.xml") == 0 || b.count("/sitemap.xml") == 0 {
		t.Fatal("both sitemaps must have been requested")
	}
	if n := strings.Count(stderr, "; skipping"); n != 2 {
		t.Errorf("stderr = %q, want two skip lines, got %d", stderr, n)
	}
}

func TestSeeds_SitemapOnlySingleSeedErrorStillFatal(t *testing.T) {
	a := newBrokenSitemapOrigin(t, allowAllRobots, http.StatusInternalServerError)
	var err error
	stderr := captureStderr(t, func() {
		_, _, err = seedsRun(t, func(o *Options) {
			o.SeedURL = a.srv.URL + "/"
			o.SitemapOnly = true
		})
	})
	if err == nil || !strings.HasPrefix(err.Error(), "crawl: sitemap-only:") {
		t.Fatalf("err = %v, want the fatal crawl: sitemap-only: error (single-seed behaviour unchanged)", err)
	}
	if errors.Is(err, ErrSitemapOnlyEmpty) {
		t.Errorf("err = %v, want the wrapped expansion error, not the union-empty sentinel", err)
	}
	if strings.Contains(stderr, "; skipping") {
		t.Errorf("stderr = %q, a single-seed run must not warn-and-skip", stderr)
	}
	if a.count("/sitemap.xml") == 0 {
		t.Fatal("seed A's sitemap was never requested")
	}
}
