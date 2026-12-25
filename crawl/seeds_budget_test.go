package crawl

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// TestSeeds_CancelMidRunNoBudgetWarning — the budget warning is gated on
// status == "finished", so a multi-seed run that is interrupted with rows
// unfinished must never print it, even when --max-pages was reached: with
// MaxPages 1 the pump's budget branch normally fires on the iteration right
// after it pushed the row whose fetch triggers the cancel (the assertion
// holds through either gate — budgetHit false, or budgetHit true under a
// non-finished status). Vacuity guards: the cancel came from a page request
// (the frontier was populated), rows are unfinished, the run is interrupted.
func TestSeeds_CancelMidRunNoBudgetWarning(t *testing.T) {
	pagesOf := func(p string) (map[string]string, []string) {
		m := map[string]string{p: itemPage()}
		var listing []string
		for i := 0; i < 4; i++ {
			path := p + string(rune('0'+i))
			m[path] = itemPage()
			listing = append(listing, path)
		}
		return m, listing
	}
	pagesA, listingA := pagesOf("/a")
	pagesB, listingB := pagesOf("/b")
	a := newSitemapOnlyOrigin(t, allowAllRobots, pagesA, listingA...)
	b := newSitemapOnlyOrigin(t, allowAllRobots, pagesB, listingB...)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var once sync.Once
	var pageHits atomic.Int32 // page requests are not forwarded, so count them here
	for _, o := range []*sitemapOnlyOrigin{a, b} {
		inner := o.srv.Config.Handler
		o.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/robots.txt" || r.URL.Path == "/sitemap.xml" {
				inner.ServeHTTP(w, r)
				return
			}
			// First page fetch: interrupt the run and never answer, so the
			// claimed row stays inflight and no row is ever done.
			pageHits.Add(1)
			once.Do(cancel)
			<-r.Context().Done()
		})
	}

	db := openCrawlDB(t)
	opts := Options{
		Seeds: []string{a.srv.URL + "/a", b.srv.URL + "/b"}, MaxPages: 1, MaxDepth: 0, SameHost: true,
		Schema: mustTestSchema(t), FetchWorkers: 2, Rate: 1000, Format: "jsonl", Out: filepath.Join(t.TempDir(), "r.jsonl"),
		DB: db, Extractor: &fakeExtractor{script: map[string]map[string]any{"default": crawlTruth}},
	}
	var res Result
	var err error
	stderr := captureStderr(t, func() { res, err = Run(ctx, opts) })
	// A mid-run interruption is reported through the run row, not the error
	// (finish marks the run interrupted and returns nil; only a cancel that
	// lands before the seed surfaces context.Canceled).
	if err != nil {
		t.Fatalf("Run err = %v, want nil for an interrupted run", err)
	}
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatalf("ctx err = %v, want Canceled (the handler must have cancelled)", ctx.Err())
	}
	if strings.Contains(stderr, "--max-pages") {
		t.Errorf("interrupted run printed the budget warning:\n%s", stderr)
	}
	// Guards: the cancel landed mid-run (a page was requested after the
	// frontier was built), rows are unfinished, and the run is interrupted.
	if pageHits.Load() == 0 {
		t.Fatal("no seed page requested — the cancel did not land mid-run")
	}
	p, i, d, e, serr := db.CrawlStats(res.RunID)
	if serr != nil || p+i == 0 || d+e >= p+i+d+e {
		t.Fatalf("stats = pending %d, inflight %d, done %d, error %d (%v); want rows left unfinished", p, i, d, e, serr)
	}
	if r, gerr := db.GetRun(res.RunID); gerr != nil || r.Status != "interrupted" {
		t.Errorf("run row = %q (%v), want interrupted", r.Status, gerr)
	}
}
