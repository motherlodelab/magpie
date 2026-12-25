package crawl

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/motherlodelab/magpie/store"
)

// Multi-seed runs (Phase AA): Options.Seeds puts N stores in ONE run —
// one run row, one frontier, one resume id, per-seed robots/sitemap
// handling. Single-seed behavior is pinned verbatim by
// TestSeeds_SingleSeedAbortUnchanged; the pre-existing suite stays the
// wider regression net.

const denyAllRobots = "User-agent: *\nDisallow: /\n"

// seedsRun runs Options over a fresh DB in extracted mode (fake LLM);
// mutate fills in the seeds. Returns the DB too — the tests assert on
// the run row, which is the "one run" half of the contract.
func seedsRun(t *testing.T, mutate func(*Options)) (Result, *store.DB, error) {
	t.Helper()
	db := openCrawlDB(t)
	fx := &fakeExtractor{script: map[string]map[string]any{"default": crawlTruth}}
	opts := Options{
		Schema: mustTestSchema(t), MaxPages: 10, MaxDepth: 0, SameHost: true,
		FetchWorkers: 2, Rate: 1000, Format: "jsonl", Out: filepath.Join(t.TempDir(), "r.jsonl"),
		DB: db, Extractor: fx,
	}
	mutate(&opts)
	res, err := Run(context.Background(), opts)
	return res, db, err
}

// seedHost is the host form production prints in seed messages.
func seedHost(t *testing.T, rawURL string) string {
	t.Helper()
	h, err := hostOf(rawURL)
	if err != nil {
		t.Fatalf("host of %s: %v", rawURL, err)
	}
	return h
}

// newSeedSiteOn is newSiteOrigin served on an already-bound listener,
// plus a /sitemap.xml built at request time from listing(self): own-origin
// paths AND verbatim foreign-origin locs, so one seed's sitemap can
// cross-list another seed's pages. Binding first means every URL the
// listing closure reads is known before the handler goroutine exists.
func newSeedSiteOn(t *testing.T, l net.Listener, robots string, pages map[string]string, listing func(self string) []string) *origin {
	t.Helper()
	o := &origin{hits: map[string]int{}}
	base := "http://" + l.Addr().String()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		o.mu.Lock()
		o.hits[r.URL.Path]++
		o.mu.Unlock()
		switch r.URL.Path {
		case "/robots.txt":
			_, _ = w.Write([]byte(robots)) //nolint:errcheck // httptest local
		case "/sitemap.xml":
			_, _ = w.Write([]byte(urlsetOf(listing(base)...))) //nolint:errcheck // httptest local
		default:
			if html, ok := pages[r.URL.Path]; ok {
				w.Header().Set("Content-Type", "text/html")
				_, _ = w.Write([]byte(html)) //nolint:errcheck // httptest local; short write unactionable
				return
			}
			http.NotFound(w, r)
		}
	})
	srv := &httptest.Server{Listener: l, Config: &http.Server{Handler: mux}}
	srv.Start()
	t.Cleanup(srv.Close)
	o.srv = srv
	return o
}

func TestSeeds_TwoSeedsOneRun(t *testing.T) {
	a := newSiteOrigin(t, map[string]string{"/a": itemPage()}, "")
	b := newSiteOrigin(t, map[string]string{"/b": itemPage()}, "")
	var mu sync.Mutex
	var urls []string
	res, db, err := seedsRun(t, func(o *Options) {
		o.Seeds = []string{a.srv.URL + "/a", b.srv.URL + "/b"}
		o.OnRecord = func(r map[string]any) {
			mu.Lock()
			defer mu.Unlock()
			urls = append(urls, r["url"].(string))
		}
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.PagesOK != 2 || res.PagesErr != 0 {
		t.Errorf("pages ok/err = %d/%d, want 2/0 (one page per seed)", res.PagesOK, res.PagesErr)
	}
	// ONE run row, carrying the sum over both seeds.
	runs, rerr := db.ListRuns(10)
	if rerr != nil || len(runs) != 1 || runs[0].RunID != res.RunID {
		t.Fatalf("run rows = %+v (%v), want exactly one with id %s", runs, rerr, res.RunID)
	}
	if runs[0].Status != "finished" || runs[0].PagesOK != 2 {
		t.Errorf("run row = status %q pages_ok %d, want finished/2 (sum over seeds)", runs[0].Status, runs[0].PagesOK)
	}
	if p, i, d, e, serr := db.CrawlStats(res.RunID); serr != nil || p != 0 || i != 0 || d != 2 || e != 0 {
		t.Errorf("stats pending/inflight/done/err = %d/%d/%d/%d (%v), want 0/0/2/0", p, i, d, e, serr)
	}
	mu.Lock()
	defer mu.Unlock()
	// Compare as a set: the hosts carry random ports, so neither slice has
	// a stable order.
	slices.Sort(urls)
	want := []string{a.srv.URL + "/a", b.srv.URL + "/b"}
	slices.Sort(want)
	if !slices.Equal(urls, want) {
		t.Errorf("record urls = %v, want both seeds' pages %v", urls, want)
	}
}

func TestSeeds_RobotsSkipOneOfTwo(t *testing.T) {
	blocked := newSiteOrigin(t, map[string]string{"/a": itemPage()}, denyAllRobots)
	open := newSiteOrigin(t, map[string]string{"/b": itemPage()}, "")
	var res Result
	var err error
	var db *store.DB
	stderr := captureStderr(t, func() {
		res, db, err = seedsRun(t, func(o *Options) {
			o.Seeds = []string{blocked.srv.URL + "/a", open.srv.URL + "/b"}
		})
	})
	if err != nil {
		t.Fatalf("Run: %v (one blocked seed must not kill the run)", err)
	}
	if res.PagesOK != 1 || res.PagesErr != 0 {
		t.Errorf("pages ok/err = %d/%d, want 1/0", res.PagesOK, res.PagesErr)
	}
	if r, gerr := db.GetRun(res.RunID); gerr != nil || r.Status != "finished" {
		t.Errorf("run row = %+v (%v), want status finished", r, gerr)
	}
	if n := blocked.count("/a"); n != 0 {
		t.Errorf("blocked seed fetched %d times, want 0", n)
	}
	if n := open.count("/b"); n != 1 {
		t.Errorf("open seed fetched %d times, want 1", n)
	}
	want := "crawl: seed " + seedHost(t, blocked.srv.URL) + ": robots disallows; skipping"
	if !strings.Contains(stderr, want) {
		t.Errorf("stderr %q missing %q", stderr, want)
	}
}

func TestSeeds_RobotsAllBlocked(t *testing.T) {
	a := newSiteOrigin(t, map[string]string{"/a": itemPage()}, denyAllRobots)
	b := newSiteOrigin(t, map[string]string{"/b": itemPage()}, denyAllRobots)
	var err error
	var db *store.DB
	stderr := captureStderr(t, func() {
		_, db, err = seedsRun(t, func(o *Options) {
			o.Seeds = []string{a.srv.URL + "/a", b.srv.URL + "/b"}
			o.RunID = "all-blocked"
		})
	})
	if !errors.Is(err, ErrRobotsBlocked) {
		t.Fatalf("err = %v, want ErrRobotsBlocked (an all-blocked run is a blocked run)", err)
	}
	if r, gerr := db.GetRun("all-blocked"); gerr != nil || r.Status != "robots_blocked" {
		t.Errorf("run row = %+v (%v), want status robots_blocked", r, gerr)
	}
	if n := a.count("/a") + b.count("/b"); n != 0 {
		t.Errorf("page fetches = %d, want 0", n)
	}
	for _, o := range []*origin{a, b} {
		if want := "crawl: seed " + seedHost(t, o.srv.URL) + ": robots disallows; skipping"; !strings.Contains(stderr, want) {
			t.Errorf("stderr %q missing %q", stderr, want)
		}
	}
}

// TestSeeds_SingleSeedAbortUnchanged — the regression pin: ONE seed,
// expressed either way, keeps today's abort verbatim (message text, run
// status, no "skipping" warn, zero page fetches).
func TestSeeds_SingleSeedAbortUnchanged(t *testing.T) {
	o := newSiteOrigin(t, map[string]string{"/a": itemPage()}, denyAllRobots)
	seed := o.srv.URL + "/a"
	for name, set := range map[string]func(*Options){
		"SeedURL":  func(opts *Options) { opts.SeedURL = seed },
		"Seeds[1]": func(opts *Options) { opts.Seeds = []string{seed} },
	} {
		var err error
		var db *store.DB
		stderr := captureStderr(t, func() {
			_, db, err = seedsRun(t, func(opts *Options) {
				set(opts)
				opts.RunID = "single"
			})
		})
		if !errors.Is(err, ErrRobotsBlocked) {
			t.Errorf("%s: err = %v, want ErrRobotsBlocked", name, err)
			continue
		}
		if want := "crawl: seed " + seedHost(t, o.srv.URL) + ": robots.txt disallows crawl"; err.Error() != want {
			t.Errorf("%s: err = %q, want exact text %q", name, err, want)
		}
		if r, gerr := db.GetRun("single"); gerr != nil || r.Status != "robots_blocked" {
			t.Errorf("%s: run row = %+v (%v), want status robots_blocked", name, r, gerr)
		}
		if strings.Contains(stderr, "skipping") {
			t.Errorf("%s: stderr %q carries the multi-seed skip warning", name, stderr)
		}
	}
	if n := o.count("/a"); n != 0 {
		t.Errorf("page fetches = %d, want 0", n)
	}
}

func TestSeeds_DuplicateLine(t *testing.T) {
	o := newSiteOrigin(t, map[string]string{"/a": itemPage()}, "")
	seed := o.srv.URL + "/a"
	res, db, err := seedsRun(t, func(opts *Options) {
		opts.Seeds = []string{seed, seed}
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.PagesOK != 1 {
		t.Errorf("pages_ok = %d, want 1 (the duplicate line crawled once)", res.PagesOK)
	}
	if p, i, d, e, serr := db.CrawlStats(res.RunID); serr != nil || p+i+d+e != 1 {
		t.Errorf("frontier rows = %d+%d+%d+%d (%v), want 1", p, i, d, e, serr)
	}
	if n := o.count("/a"); n != 1 {
		t.Errorf("seed fetched %d times, want exactly 1", n)
	}
}

// TestSeeds_ResumeIgnoresSeeds — a resumed run starts from the persisted
// frontier: the seeds are never robots-checked or sitemap-expanded.
func TestSeeds_ResumeIgnoresSeeds(t *testing.T) {
	t.Run("seed() returns before any robots/sitemap call", func(t *testing.T) {
		// A deny-all robots body would block every seed were it consulted.
		f := &robotsFake{code: 200, body: denyAllRobots}
		cc := &crawlContext{opts: Options{Resume: true, ResumeID: "r1",
			Seeds: []string{"https://a.example/", "https://b.example/"}}}
		cc.checker = NewChecker()
		cc.checker.UseFetcher(f)
		if err := cc.seed(context.Background()); err != nil {
			t.Fatalf("seed() on resume = %v, want nil", err)
		}
		if f.calls != 0 {
			t.Errorf("robots fetches = %d, want 0 (resume must ignore the seeds)", f.calls)
		}
	})

	t.Run("resume with a blocked-origin seed completes the run", func(t *testing.T) {
		pages := map[string]string{"/0": itemPage("/1", "/2"), "/1": itemPage(), "/2": itemPage()}
		o := newSiteOrigin(t, pages, "")
		blocked := newSiteOrigin(t, map[string]string{"/x": itemPage()}, denyAllRobots)
		db := openCrawlDB(t)
		fx := &fakeExtractor{script: map[string]map[string]any{"default": crawlTruth}}
		opts := Options{
			Schema: mustTestSchema(t), MaxPages: 2, MaxDepth: 0, SameHost: true,
			FetchWorkers: 2, Rate: 1000, Format: "jsonl", Out: filepath.Join(t.TempDir(), "part.jsonl"),
			DB: db, Extractor: fx, SeedURL: o.srv.URL + "/0",
		}
		part, err := Run(context.Background(), opts)
		if err != nil {
			t.Fatalf("partial run: %v", err)
		}
		opts.Resume, opts.ResumeID, opts.MaxPages = true, part.RunID, 10
		opts.Seeds = []string{blocked.srv.URL + "/x"} // read-but-unused on resume
		res, err := Run(context.Background(), opts)
		if err != nil {
			t.Fatalf("resume: %v (a blocked seed must not affect a resumed run)", err)
		}
		if res.RunID != part.RunID {
			t.Errorf("resume run id = %s, want %s", res.RunID, part.RunID)
		}
		if _, _, d, e, serr := db.CrawlStats(part.RunID); serr != nil || d != 3 || e != 0 {
			t.Errorf("resumed done/err = %d/%d (%v), want 3/0", d, e, serr)
		}
		if n := blocked.count("/robots.txt"); n != 0 {
			t.Errorf("blocked-origin robots fetches = %d, want 0 (seed never consulted)", n)
		}
	})
}

// TestSeeds_SitemapPerSeedScopeBase — each seed's sitemap expansion is
// scoped against ITS OWN seed (SameHost): A's sitemap cross-listing a
// page on B enqueues nothing, while both seeds' own-host listings land.
func TestSeeds_SitemapPerSeedScopeBase(t *testing.T) {
	const robots = "User-agent: *\nDisallow:\nSitemap: /sitemap.xml\n"
	la, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	lb, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	baseA, baseB := "http://"+la.Addr().String(), "http://"+lb.Addr().String()
	a := newSeedSiteOn(t, la, robots, map[string]string{"/a": itemPage(), "/a/1": itemPage(), "/other": itemPage()},
		func(self string) []string { return []string{self + "/a/1", baseB + "/other"} })
	b := newSeedSiteOn(t, lb, robots, map[string]string{"/b": itemPage(), "/b/1": itemPage(), "/other": itemPage()},
		func(self string) []string { return []string{self + "/b/1", baseA + "/other"} })
	if _, _, err := seedsRun(t, func(o *Options) {
		o.Seeds = []string{baseA + "/a", baseB + "/b"}
	}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	// Per origin: its seed, its own-host sitemap page, and the foreign
	// cross-listing that must never be enqueued.
	for path, want := range map[string]int{"/a": 1, "/a/1": 1, "/other": 0} {
		if n := a.count(path); n != want {
			t.Errorf("A%s hits = %d, want %d", path, n, want)
		}
	}
	for path, want := range map[string]int{"/b": 1, "/b/1": 1, "/other": 0} {
		if n := b.count(path); n != want {
			t.Errorf("B%s hits = %d, want %d", path, n, want)
		}
	}
}

func TestSeeds_SitemapOnlyUnionEmpty(t *testing.T) {
	a := newSitemapOnlyOrigin(t, allowAllRobots, map[string]string{"/x": itemPage()}, "/x")
	b := newSitemapOnlyOrigin(t, allowAllRobots, map[string]string{"/y": itemPage()}, "/y")
	// Both sitemaps parse but every URL is out of scope: the union is
	// empty → the loud typed failure, naming the seeds that were expanded.
	_, _, err := seedsRun(t, func(o *Options) {
		o.Seeds = []string{a.srv.URL + "/", b.srv.URL + "/"}
		o.SitemapOnly, o.PathPrefix = true, "/docs"
	})
	if !errors.Is(err, ErrSitemapOnlyEmpty) {
		t.Fatalf("err = %v, want ErrSitemapOnlyEmpty", err)
	}
	want := "crawl: seeds " + a.srv.URL + "/, " + b.srv.URL + "/: sitemap-only: no URLs found"
	if err.Error() != want {
		t.Errorf("err = %q, want %q (names both seeds)", err, want)
	}
	// Single seed: today's message, verbatim.
	_, _, err = seedsRun(t, func(o *Options) {
		o.Seeds = []string{a.srv.URL + "/"}
		o.SitemapOnly, o.PathPrefix = true, "/docs"
	})
	if !errors.Is(err, ErrSitemapOnlyEmpty) || err.Error() != "crawl: sitemap-only: no URLs found" {
		t.Errorf("single-seed err = %q, want the verbatim %q", err, "crawl: sitemap-only: no URLs found")
	}
}

// TestSeeds_MaxPagesGlobal — the sitemap cap is per seed (both seeds
// enqueue up to MaxPages expansion rows each) while the pump's budget is
// global (it claims MaxPages rows across the whole run).
func TestSeeds_MaxPagesGlobal(t *testing.T) {
	// Six sitemap-listed pages per seed plus the served seed page itself
	// (not listed, so the seed never dedupes against the expansion).
	pagesOf := func(p string) (map[string]string, []string) {
		m := map[string]string{p: itemPage()}
		var listing []string
		for i := 0; i < 6; i++ {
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
	res, db, err := seedsRun(t, func(o *Options) {
		o.Seeds = []string{a.srv.URL + "/a", b.srv.URL + "/b"}
		o.MaxPages = 4
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	// Per seed: the seed itself + its expansion capped at MaxPages (4 of
	// 6) → 5 rows; two seeds → 10 (uncapped it would be 14).
	if p, i, d, e, serr := db.CrawlStats(res.RunID); serr != nil || p+i+d+e != 10 {
		t.Errorf("frontier rows = %d+%d+%d+%d (%v), want 10 (per-seed cap)", p, i, d, e, serr)
	}
	// Global: the pump stops at MaxPages claims across both seeds.
	if res.PagesOK+res.PagesErr != 4 {
		t.Errorf("pages ok+err = %d+%d, want 4 total (global --max-pages)", res.PagesOK, res.PagesErr)
	}
	if _, _, d, _, serr := db.CrawlStats(res.RunID); serr != nil || d != 4 {
		t.Errorf("done = %d (%v), want 4 with rows left pending", d, serr)
	}
	// Seeds before expansions: both stores' front pages are among the
	// claimed rows even though A's expansion alone would fill the budget.
	for name, o := range map[string]*sitemapOnlyOrigin{"a": a, "b": b} {
		if n := o.count("/" + name); n != 1 {
			t.Errorf("seed %s page fetched %d times, want 1 (every seed precedes every expansion)", name, n)
		}
	}
}

// TestSeeds_SeedsBeforeExpansions — with a budget smaller than one seed's
// sitemap, the frontier's first claims are the seeds themselves: each
// store's front page is fetched before any store's expansion.
func TestSeeds_SeedsBeforeExpansions(t *testing.T) {
	a := newSitemapOnlyOrigin(t, allowAllRobots, map[string]string{"/a": itemPage(), "/a0": itemPage()}, "/a0")
	b := newSitemapOnlyOrigin(t, allowAllRobots, map[string]string{"/b": itemPage(), "/b0": itemPage()}, "/b0")
	res, db, err := seedsRun(t, func(o *Options) {
		o.Seeds = []string{a.srv.URL + "/a", b.srv.URL + "/b"}
		o.MaxPages = 2
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.PagesOK+res.PagesErr != 2 {
		t.Fatalf("pages ok/err = %d/%d, want 2 (the two seeds)", res.PagesOK, res.PagesErr)
	}
	for name, o := range map[string]*sitemapOnlyOrigin{"a": a, "b": b} {
		if n := o.count("/" + name); n != 1 {
			t.Errorf("seed %s fetched %d times, want 1", name, n)
		}
		if n := o.count("/" + name + "0"); n != 0 {
			t.Errorf("expansion page /%s0 fetched %d times, want 0 (the budget went to the seeds first)", name, n)
		}
	}
	if p, _, d, _, serr := db.CrawlStats(res.RunID); serr != nil || d != 2 || p != 2 {
		t.Errorf("pending/done = %d/%d (%v), want 2/2 (both expansions left pending)", p, d, serr)
	}
}

// TestSeeds_BudgetWarning — when --max-pages ends a multi-seed run with
// rows never claimed, the run says so and names --resume as the way on.
func TestSeeds_BudgetWarning(t *testing.T) {
	a := newSitemapOnlyOrigin(t, allowAllRobots, map[string]string{"/a": itemPage(), "/a0": itemPage()}, "/a0")
	b := newSitemapOnlyOrigin(t, allowAllRobots, map[string]string{"/b": itemPage(), "/b0": itemPage()}, "/b0")
	var res Result
	var db *store.DB
	var err error
	stderr := captureStderr(t, func() {
		res, db, err = seedsRun(t, func(o *Options) {
			o.Seeds = []string{a.srv.URL + "/a", b.srv.URL + "/b"}
			o.MaxPages = 1
		})
	})
	if err != nil {
		t.Fatalf("Run: %v (a budget stop is a finished run, not an error)", err)
	}
	// Guard: the budget really cut the run short — one seed done, the
	// other seed and both expansions never claimed.
	if p, _, d, _, serr := db.CrawlStats(res.RunID); serr != nil || d != 1 || p != 3 {
		t.Fatalf("pending/done = %d/%d (%v), want 3/1 (budget reached with rows pending)", p, d, serr)
	}
	want := fmt.Sprintf("crawl: --max-pages 1 reached with 3 page(s) still pending; --resume %s continues them", res.RunID)
	if !strings.Contains(stderr, want) {
		t.Errorf("stderr %q missing %q", stderr, want)
	}
}

// TestSeeds_SingleSeedNoBudgetWarning — the budget warning is multi-seed
// only: ONE seed, either spelling, cut short by --max-pages prints
// nothing new.
func TestSeeds_SingleSeedNoBudgetWarning(t *testing.T) {
	o := newSitemapOnlyOrigin(t, allowAllRobots, map[string]string{"/a": itemPage(), "/a0": itemPage()}, "/a0")
	for name, set := range map[string]func(*Options){
		"SeedURL":  func(opts *Options) { opts.SeedURL = o.srv.URL + "/a" },
		"Seeds[1]": func(opts *Options) { opts.Seeds = []string{o.srv.URL + "/a"} },
	} {
		var res Result
		var db *store.DB
		var err error
		stderr := captureStderr(t, func() {
			res, db, err = seedsRun(t, func(opts *Options) {
				set(opts)
				opts.MaxPages = 1
			})
		})
		if err != nil {
			t.Fatalf("%s: Run: %v", name, err)
		}
		// Guard: the budget path was taken with the expansion row left
		// behind — the silence below is the single-seed gate, not an
		// unexercised path.
		if p, _, d, _, serr := db.CrawlStats(res.RunID); serr != nil || d != 1 || p != 1 {
			t.Fatalf("%s: pending/done = %d/%d (%v), want 1/1 (budget reached, one row pending)", name, p, d, serr)
		}
		if strings.Contains(stderr, "--max-pages") {
			t.Errorf("%s: single-seed stderr %q carries the multi-seed budget warning", name, stderr)
		}
	}
}
