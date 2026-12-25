package crawl

// Multi-seed --sitemap-only runs follow the robots rule (D2) for sitemaps
// too: one store's sitemap error skips that store (warned) instead of
// aborting the run; only an empty union across every seed fails. A single
// seed keeps today's fatal error byte for byte.

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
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

// newCancelingSitemapOrigin is newSitemapOnlyOrigin whose /sitemap.xml
// cancels the run and then holds the response until the client aborts —
// a Stop that lands during the seed's sitemap fetch, after its robots
// check has passed.
func newCancelingSitemapOrigin(t *testing.T, robots string, cancel context.CancelFunc) *sitemapOnlyOrigin {
	t.Helper()
	o := &sitemapOnlyOrigin{pages: map[string]string{"/y": itemPage()}, listing: []string{"/y"}, hits: map[string]int{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		o.mu.Lock()
		o.hits[r.URL.Path]++
		o.mu.Unlock()
		switch r.URL.Path {
		case "/robots.txt":
			_, _ = w.Write([]byte(robots)) //nolint:errcheck // httptest local
		case "/sitemap.xml":
			cancel()
			<-r.Context().Done() // no bytes leave before the canceled client gives up
		default:
			http.NotFound(w, r)
		}
	})
	o.srv = httptest.NewServer(mux)
	o.baseURL = o.srv.URL
	t.Cleanup(o.srv.Close)
	return o
}

// TestSeeds_SitemapOnlyInterruptIsNotASkip — a Stop that lands during a
// seed's sitemap fetch is an interruption (the robots arm's QA B3 rule),
// never "skipping" followed by the exit-3 union-empty error. Seed A's
// broken sitemap is skipped for real; seed B's sitemap fetch is where the
// Stop lands.
func TestSeeds_SitemapOnlyInterruptIsNotASkip(t *testing.T) {
	a := newBrokenSitemapOrigin(t, allowAllRobots, http.StatusInternalServerError)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b := newCancelingSitemapOrigin(t, allowAllRobots, cancel)
	db := openCrawlDB(t)
	opts := Options{
		Seeds: []string{a.srv.URL + "/", b.srv.URL + "/"}, SitemapOnly: true, MaxPages: 10, MaxDepth: 0, SameHost: true,
		Schema: mustTestSchema(t), FetchWorkers: 2, Rate: 1000, Format: "jsonl", Out: filepath.Join(t.TempDir(), "r.jsonl"),
		DB: db, Extractor: &fakeExtractor{script: map[string]map[string]any{"default": crawlTruth}}, RunID: "stopped-seeds",
	}
	var err error
	stderr := captureStderr(t, func() { _, err = Run(ctx, opts) })
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled (an interruption, not a skip + exit 3)", err)
	}
	if errors.Is(err, ErrSitemapOnlyEmpty) {
		t.Errorf("err = %v, an interrupted run must not be reported as an empty union", err)
	}
	// Guards: seeding was reached, A was skipped for real, and B's sitemap
	// is where the Stop landed.
	if a.count("/sitemap.xml") == 0 || b.count("/sitemap.xml") == 0 {
		t.Fatal("both sitemaps must have been requested (the cancel lands during B's)")
	}
	if n := strings.Count(stderr, "; skipping"); n != 1 {
		t.Errorf("stderr = %q, want exactly one skip line (seed A's) — an interruption is not a skip; got %d", stderr, n)
	}
	if r, gerr := db.GetRun("stopped-seeds"); gerr != nil || r.Status != "interrupted" {
		t.Errorf("run row = %q (%v), want status interrupted", r.Status, gerr)
	}
}
