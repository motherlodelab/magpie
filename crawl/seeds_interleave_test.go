package crawl

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Multi-seed sitemap expansions are interleaved round-robin across seeds
// (A1, B1, C1, A2, B2, C2, A3 …) after every seed, so a run cut short by
// --max-pages inside the expansions costs each store about the same number
// of pages instead of spending the expansion budget on the first store.
// The single-seed order is pinned unchanged by TestSeeds_SingleSeedOrderUnchanged.

// enqueueOrder runs seed() alone (no pump) and reads the frontier back in
// rowid order — exactly the order store.Claim hands rows to the pump.
func enqueueOrder(t *testing.T, origins []*sitemapOnlyOrigin, mutate func(*Options)) []string {
	t.Helper()
	db := openCrawlDB(t)
	opts := Options{
		Schema: mustTestSchema(t), MaxPages: 100, MaxDepth: 0, SameHost: true, IgnoreRobots: true,
		FetchWorkers: 1, Rate: 1000, Format: "jsonl", Out: filepath.Join(t.TempDir(), "r.jsonl"),
		DB: db, Extractor: &fakeExtractor{script: map[string]map[string]any{"default": crawlTruth}},
	}
	mutate(&opts)
	cc, err := newCrawlContext(opts)
	if err != nil {
		t.Fatalf("newCrawlContext: %v", err)
	}
	if err := cc.begin(); err != nil {
		t.Fatalf("begin: %v", err)
	}
	if err := cc.seed(context.Background()); err != nil {
		t.Fatalf("seed: %v", err)
	}
	var order []string
	for {
		got, cerr := db.Claim(cc.runID, 1)
		if cerr != nil {
			t.Fatalf("claim: %v", cerr)
		}
		if len(got) == 0 {
			return order
		}
		order = append(order, originLabel(origins, got[0].URL))
	}
}

// originLabel renders a claimed URL as "<letter><path>" (A/a0, B/b1 …) so
// order assertions read like the design.
func originLabel(origins []*sitemapOnlyOrigin, raw string) string {
	for i, o := range origins {
		if strings.HasPrefix(raw, o.baseURL) {
			return string(rune('A'+i)) + strings.TrimPrefix(raw, o.baseURL)
		}
	}
	return raw
}

// interleaveOrigins builds one origin per count whose sitemap lists that
// many pages (/<letter>0, /<letter>1 …) besides the served, unlisted seed
// page /<letter>; returns the origins and their seed URLs in order.
func interleaveOrigins(t *testing.T, counts []int) ([]*sitemapOnlyOrigin, []string) {
	t.Helper()
	var origins []*sitemapOnlyOrigin
	var seeds []string
	for i, count := range counts {
		p := "/" + string(rune('a'+i))
		pages := map[string]string{p: itemPage()}
		var listing []string
		for k := 0; k < count; k++ {
			path := p + string(rune('0'+k))
			pages[path] = itemPage()
			listing = append(listing, path)
		}
		origins = append(origins, newSitemapOnlyOrigin(t, allowAllRobots, pages, listing...))
		seeds = append(seeds, origins[i].srv.URL+p)
	}
	return origins, seeds
}

func TestSeeds_ExpansionsInterleaveRoundRobin(t *testing.T) {
	origins, seeds := interleaveOrigins(t, []int{3, 2, 1})
	got := enqueueOrder(t, origins, func(o *Options) { o.Seeds = seeds })
	want := []string{"A/a", "B/b", "C/c", "A/a0", "B/b0", "C/c0", "A/a1", "B/b1", "A/a2"}
	if !slices.Equal(got, want) {
		t.Errorf("enqueue order = %v, want %v (seeds first, then round-robin)", got, want)
	}
}

func TestSeeds_SitemapOnlyInterleaves(t *testing.T) {
	origins, seeds := interleaveOrigins(t, []int{3, 2, 1})
	got := enqueueOrder(t, origins, func(o *Options) { o.Seeds = seeds; o.SitemapOnly = true })
	want := []string{"A/a0", "B/b0", "C/c0", "A/a1", "B/b1", "A/a2"}
	if !slices.Equal(got, want) {
		t.Errorf("enqueue order = %v, want %v (no seeds; round-robin expansions)", got, want)
	}
}

func TestSeeds_SingleSeedOrderUnchanged(t *testing.T) {
	origins, seeds := interleaveOrigins(t, []int{3})
	got := enqueueOrder(t, origins, func(o *Options) { o.Seeds = seeds })
	want := []string{"A/a", "A/a0", "A/a1", "A/a2"}
	if !slices.Equal(got, want) {
		t.Errorf("single-seed enqueue order = %v, want %v (the pre-interleave order, unchanged)", got, want)
	}
}

// TestSeeds_InterleaveSpreadsBudget — a --max-pages cut inside the
// expansions costs each store within one page of the others (the former
// A-before-B concatenation spent it 5/1/1 here).
func TestSeeds_InterleaveSpreadsBudget(t *testing.T) {
	const listed = 6
	origins, seeds := interleaveOrigins(t, []int{listed, listed, listed})
	const budget = 7 // three seeds + four expansion pages
	res, db, err := seedsRun(t, func(o *Options) {
		o.Seeds = seeds
		o.MaxPages = budget
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if _, _, done, _, serr := db.CrawlStats(res.RunID); serr != nil || done != budget {
		t.Fatalf("done = %d (%v), want %d (the budget path must run)", done, serr, budget)
	}
	var served []int
	for i, o := range origins {
		p := "/" + string(rune('a'+i))
		n := o.count(p)
		for k := 0; k < listed; k++ {
			n += o.count(p + string(rune('0'+k)))
		}
		served = append(served, n)
	}
	if lo, hi := slices.Min(served), slices.Max(served); hi-lo > 1 {
		t.Errorf("pages served per store = %v, want each within one of the others (budget %d)", served, budget)
	}
	total := 0
	for _, n := range served {
		total += n
	}
	if total != budget {
		t.Errorf("total pages served = %d, want %d", total, budget)
	}
}
