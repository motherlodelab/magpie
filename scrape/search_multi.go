package scrape

// Multi-query, multi-engine search with provider-side pagination, canonical
// URL deduplication, and RRF / interleave merging (H2-T15a / F-33).

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/motherlodelab/magpie/crawl"
	"github.com/motherlodelab/magpie/fetch"

	"golang.org/x/sync/errgroup"
)

const (
	// MaxSearchLimit is the maximum per-cell hit limit for SearchMulti and CLI --limit.
	MaxSearchLimit         = 100
	defaultSearchLimit     = 10
	searchMultiConcurrency = 4
	searchPageSize         = 20
	searchMaxPages         = 10
	rrfK                   = 60
)

// searchCellTimeout caps one (query, provider) fan-out cell, including any
// pagination requests for that cell.
var searchCellTimeout = 30 * time.Second

// SearchMultiOptions configures a multi-query / multi-engine search.
type SearchMultiOptions struct {
	Limit     int    // max hits per (query, provider) cell (0 → 10; valid 1..100)
	Merge     string // "rrf" (default) or "interleave"
	ScrapeTop int    // scrape the first N merged hits through the normal pipeline (0 = off)
}

// SearchCap records one (query, engine) cell whose backend does not support
// pagination past its single page to reach the requested Limit.
type SearchCap struct {
	Query  string `json:"query"`
	Engine string `json:"engine"`
	Count  int    `json:"count"`
}

// SearchMultiResult is the output of SearchMulti: merged, deduplicated
// records in 1-based position order plus any cells capped by a non-paginated
// provider.
type SearchMultiResult struct {
	Records []SearchRecord `json:"records"`
	Capped  []SearchCap    `json:"capped,omitempty"`
}

// SearchMulti fans out every (query, provider) pair concurrently (bounded by
// 4 in-flight cells), paginates providers that support pagination when Limit
// exceeds one page, deduplicates by canonical URL, and merges via RRF or
// round-robin interleaving. Each returned record is tagged with Engine and
// Query and numbered 1-based.
func SearchMulti(ctx context.Context, d Deps, queries, providers []string, o SearchMultiOptions) (SearchMultiResult, error) {
	cleanQueries, err := validateSearchQueries(queries)
	if err != nil {
		return SearchMultiResult{}, err
	}
	cleanProviders, err := validateSearchProviders(providers)
	if err != nil {
		return SearchMultiResult{}, err
	}
	limit, merge, err := validateSearchMultiOptions(o)
	if err != nil {
		return SearchMultiResult{}, err
	}
	keys := make(map[string]string, len(cleanProviders))
	for _, p := range cleanProviders {
		var key string
		if d.APIKeyFor != nil {
			key = d.APIKeyFor(p)
		}
		if searchProvidersNeedingKeys[p] && key == "" {
			return SearchMultiResult{}, fmt.Errorf("scrape: search provider %s: %w", p, ErrMissingKey)
		}
		keys[p] = key
	}

	type cellSpec struct {
		query  string
		engine string
	}
	cells := make([]cellSpec, 0, len(cleanQueries)*len(cleanProviders))
	for _, q := range cleanQueries {
		for _, p := range cleanProviders {
			cells = append(cells, cellSpec{query: q, engine: p})
		}
	}

	type cellOutcome struct {
		query  string
		engine string
		hits   []SearchHit
		capped bool
	}
	outcomes := make([]cellOutcome, len(cells))

	// ponytail: AllowPrivate matches Search (fixed vendor endpoints or local
	// MAGPIE_SEARXNG_URL); hit URLs never dial through this client.
	client := &http.Client{
		Transport: fetch.GuardedTransportWithOptions(fetch.SSRFOptions{AllowPrivate: true}),
		Timeout:   15 * time.Second,
	}
	defer client.CloseIdleConnections()
	keyCtx := context.WithValue(ctx, searchKeysKey{}, keys)

	g, gctx := errgroup.WithContext(keyCtx)
	g.SetLimit(searchMultiConcurrency)
	for i, c := range cells {
		i, c := i, c
		g.Go(func() error {
			cellCtx, cancel := context.WithTimeout(gctx, searchCellTimeout)
			defer cancel()
			hits, capped, err := fetchProviderHits(cellCtx, client, c.engine, c.query, limit)
			if err != nil {
				return fmt.Errorf("scrape: search %s (%q): %w", c.engine, c.query, err)
			}
			if len(hits) > limit {
				hits = hits[:limit]
			}
			outcomes[i] = cellOutcome{
				query:  c.query,
				engine: c.engine,
				hits:   hits,
				capped: capped,
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return SearchMultiResult{}, err
	}

	var capped []SearchCap
	lists := make([]searchCell, len(outcomes))
	for i, oc := range outcomes {
		lists[i] = searchCell{query: oc.query, engine: oc.engine, hits: oc.hits}
		if oc.capped {
			capped = append(capped, SearchCap{
				Query:  oc.query,
				Engine: oc.engine,
				Count:  len(oc.hits),
			})
		}
	}

	var records []SearchRecord
	switch merge {
	case "interleave":
		records = mergeInterleave(lists)
	default:
		records = mergeRRF(lists)
	}
	if err := scrapeTopHits(ctx, d, records, o.ScrapeTop); err != nil {
		return SearchMultiResult{}, err
	}
	return SearchMultiResult{Records: records, Capped: capped}, nil
}

func validateSearchQueries(queries []string) ([]string, error) {
	if len(queries) == 0 {
		return nil, &OptionsError{"scrape: search requires at least one query"}
	}
	out := make([]string, 0, len(queries))
	for _, q := range queries {
		trimmed := strings.TrimSpace(q)
		if trimmed == "" {
			return nil, &OptionsError{"scrape: search query must not be empty"}
		}
		out = append(out, trimmed)
	}
	return out, nil
}

func validateSearchProviders(providers []string) ([]string, error) {
	if len(providers) == 0 {
		return []string{DefaultSearchProvider}, nil
	}
	seen := make(map[string]bool, len(providers))
	out := make([]string, 0, len(providers))
	for _, p := range providers {
		if p == "" {
			p = DefaultSearchProvider
		}
		if _, ok := searchProviders[p]; !ok {
			return nil, &OptionsError{fmt.Sprintf("scrape: search provider %q unknown (want %s)", p, strings.Join(SearchProviderNames(), "|"))}
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out, nil
}

func validateSearchMultiOptions(o SearchMultiOptions) (limit int, merge string, err error) {
	if o.ScrapeTop < 0 {
		return 0, "", &OptionsError{fmt.Sprintf("scrape: scrape-top %d must not be negative", o.ScrapeTop)}
	}
	limit = o.Limit
	if limit == 0 {
		limit = defaultSearchLimit
	}
	if limit < 1 || limit > MaxSearchLimit {
		return 0, "", &OptionsError{fmt.Sprintf("scrape: search limit %d must be between 1 and %d", o.Limit, MaxSearchLimit)}
	}
	merge = o.Merge
	if merge == "" {
		merge = "rrf"
	}
	if merge != "rrf" && merge != "interleave" {
		return 0, "", &OptionsError{fmt.Sprintf("scrape: search merge %q unknown (want rrf|interleave)", merge)}
	}
	return limit, merge, nil
}

// fetchProviderHits runs one (provider, query) search up to limit, paginating
// when the provider supports pagination and limit exceeds a single page.
// capped is true when a non-paginating provider returned fewer hits than
// requested on a multi-page limit (> defaultSearchLimit).
func fetchProviderHits(ctx context.Context, c *http.Client, provider, query string, limit int) (hits []SearchHit, capped bool, err error) {
	switch provider {
	case "brave":
		if limit <= searchPageSize {
			h, err := searchBrave(ctx, c, query, limit)
			return h, false, err
		}
		// Brave computes skipped results as count*offset; keep count fixed at
		// searchPageSize across paginated requests so the last page does not
		// rewind into previously returned hits (paginateHits caps at limit).
		h, err := paginateHits(limit, searchMaxPages, func(page, _, _ int) ([]SearchHit, error) {
			return searchBravePage(ctx, c, query, searchPageSize, page)
		})
		return h, false, err

	case "serper":
		if limit <= searchPageSize {
			h, err := searchSerper(ctx, c, query, limit)
			return h, false, err
		}
		// Serper computes offset from (page-1)*num; keep num fixed at
		// searchPageSize across paginated requests so the last page does not
		// rewind into previously returned hits (paginateHits caps at limit).
		h, err := paginateHits(limit, searchMaxPages, func(page, _, _ int) ([]SearchHit, error) {
			return searchSerperPage(ctx, c, query, searchPageSize, page+1)
		})
		return h, false, err

	case "serpapi":
		if limit <= searchPageSize {
			h, err := searchSerpAPI(ctx, c, query, limit)
			return h, false, err
		}
		h, err := paginateHits(limit, searchMaxPages, func(_, want, fetched int) ([]SearchHit, error) {
			return searchSerpAPIPage(ctx, c, query, min(want, searchPageSize), fetched)
		})
		return h, false, err

	case "searxng":
		if limit <= defaultSearchLimit {
			h, err := searchSearXNG(ctx, c, query, limit)
			return h, false, err
		}
		h, err := paginateHits(limit, searchMaxPages, func(page, want, _ int) ([]SearchHit, error) {
			return searchSearXNGPage(ctx, c, query, want, page+1)
		})
		return h, false, err

	case "exa":
		h, err := searchExa(ctx, c, query, min(max(limit, 1), MaxSearchLimit))
		return h, false, err

	case "duckduckgo":
		h, err := searchDuckDuckGo(ctx, c, query, limit)
		if err != nil {
			return nil, false, err
		}
		isCapped := limit > defaultSearchLimit && len(h) > 0 && len(h) < limit
		return h, isCapped, nil

	default:
		fn, ok := searchProviders[provider]
		if !ok {
			return nil, false, &OptionsError{fmt.Sprintf("scrape: search provider %q unknown (want %s)", provider, strings.Join(SearchProviderNames(), "|"))}
		}
		h, err := fn(ctx, c, query, limit)
		return h, false, err
	}
}

// paginateHits drives page fetches up to limit or maxPages, deduplicating
// canonical URLs across pages and stopping as soon as a page returns no new
// hits.
func paginateHits(limit, maxPages int, fetchPage func(page, want, fetched int) ([]SearchHit, error)) ([]SearchHit, error) {
	all := make([]SearchHit, 0, limit)
	seen := make(map[string]bool, limit)
	fetched := 0
	for page := 0; page < maxPages && len(all) < limit; page++ {
		want := limit - len(all)
		pageHits, err := fetchPage(page, want, fetched)
		if err != nil {
			return nil, err
		}
		if len(pageHits) == 0 {
			break
		}
		fetched += len(pageHits)
		added := 0
		for _, h := range pageHits {
			k := canonicalSearchURL(h.URL)
			if seen[k] {
				continue
			}
			seen[k] = true
			all = append(all, h)
			added++
			if len(all) >= limit {
				break
			}
		}
		if added == 0 {
			break
		}
	}
	return all, nil
}

// canonicalSearchURL normalizes a search hit URL for deduplication:
// crawl.Canonicalize (lowercase host, strip default port, sort query params,
// drop utm_*/gclid/fbclid/msclkid and #fragment) plus trailing-slash
// normalization on non-root paths.
func canonicalSearchURL(raw string) string {
	canon, err := crawl.Canonicalize(raw)
	if err != nil {
		return strings.TrimSpace(raw)
	}
	u, err := url.Parse(canon)
	if err != nil {
		return canon
	}
	if len(u.Path) > 1 {
		u.Path = strings.TrimRight(u.Path, "/")
		if u.Path == "" {
			u.Path = "/"
		}
	}
	return u.String()
}

type searchCell struct {
	query  string
	engine string
	hits   []SearchHit
}

// mergeRRF fuses cell hit lists using Reciprocal Rank Fusion:
// score = Σ 1/(60 + rank_i) per canonical URL across cells (a URL repeated
// inside one cell contributes once at its best rank there). Ties break
// deterministically by best individual rank, then first-seen cell order, then
// canonical URL.
func mergeRRF(cells []searchCell) []SearchRecord {
	type entry struct {
		canon      string
		hit        SearchHit
		engine     string
		query      string
		score      float64
		bestRank   int
		firstOrder int
	}
	byURL := make(map[string]*entry)
	order := 0
	for _, cell := range cells {
		inCell := make(map[string]bool, len(cell.hits))
		for i, h := range cell.hits {
			canon := canonicalSearchURL(h.URL)
			if inCell[canon] {
				continue
			}
			inCell[canon] = true
			rank := i + 1
			delta := 1.0 / float64(rrfK+rank)
			e, ok := byURL[canon]
			if !ok {
				byURL[canon] = &entry{
					canon:      canon,
					hit:        h,
					engine:     cell.engine,
					query:      cell.query,
					score:      delta,
					bestRank:   rank,
					firstOrder: order,
				}
				order++
				continue
			}
			e.score += delta
			if rank < e.bestRank {
				e.bestRank = rank
				e.hit = h
				e.engine = cell.engine
				e.query = cell.query
			}
		}
	}
	ranked := make([]*entry, 0, len(byURL))
	for _, e := range byURL {
		ranked = append(ranked, e)
	}
	slices.SortFunc(ranked, func(a, b *entry) int {
		if c := cmp.Compare(b.score, a.score); c != 0 {
			return c
		}
		if c := cmp.Compare(a.bestRank, b.bestRank); c != 0 {
			return c
		}
		if c := cmp.Compare(a.firstOrder, b.firstOrder); c != 0 {
			return c
		}
		return cmp.Compare(a.canon, b.canon)
	})
	records := make([]SearchRecord, len(ranked))
	for i, e := range ranked {
		h := e.hit
		h.Position = i + 1
		records[i] = SearchRecord{SearchHit: h, Engine: e.engine, Query: e.query}
	}
	return records
}

// mergeInterleave round-robins across cells in order, deduplicating by
// canonical URL so each cell emits its next unseen hit on its turn.
func mergeInterleave(cells []searchCell) []SearchRecord {
	cursors := make([]int, len(cells))
	seen := make(map[string]bool)
	var records []SearchRecord
	for {
		progressed := false
		for i, cell := range cells {
			for cursors[i] < len(cell.hits) {
				h := cell.hits[cursors[i]]
				cursors[i]++
				canon := canonicalSearchURL(h.URL)
				if seen[canon] {
					continue
				}
				seen[canon] = true
				h.Position = len(records) + 1
				records = append(records, SearchRecord{
					SearchHit: h,
					Engine:    cell.engine,
					Query:     cell.query,
				})
				progressed = true
				break
			}
		}
		if !progressed {
			break
		}
	}
	return records
}

func scrapeTopHits(ctx context.Context, d Deps, records []SearchRecord, scrapeTop int) error {
	if scrapeTop <= 0 || len(records) == 0 {
		return nil
	}
	n := min(scrapeTop, len(records))
	urls := make([]string, n)
	for i := 0; i < n; i++ {
		urls[i] = records[i].URL
	}
	items, err := Batch(ctx, d, urls, BatchOptions{Concurrency: DefaultBatchConcurrency})
	if err != nil {
		return fmt.Errorf("scrape: search scrape-top: %w", err)
	}
	for i := range items {
		records[i].Page = &items[i]
	}
	return nil
}
