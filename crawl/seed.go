package crawl

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
)

// seed enqueues every seed (robots-checked first) plus per-seed sitemap
// expansion on fresh runs; resume runs start from the persisted frontier
// instead. A single seed behaves exactly as before the loop; with
// several, one store's robots.txt skips that seed (warned) instead of
// aborting the run — unless every seed is blocked, which is still a
// blocked run, never a silent empty one.
func (c *crawlContext) seed(ctx context.Context) error {
	if c.opts.Resume {
		return nil
	}
	all := c.seedList()
	var queue, blocked, kept []string
	// Sitemap expansions enqueue after every seed (still one Add, depth 0):
	// store.Claim takes the earliest-inserted pending rows (ORDER BY rowid),
	// so seeds first means each store's front page is claimed before any
	// store's sitemap is walked — the first seed's expansion cannot spend the
	// whole --max-pages budget.
	// A single seed is [seed, expansion…] exactly as before.
	var expansions []string
	for _, seed := range all {
		seedHost, herr := hostOf(seed)
		if herr != nil {
			seedHost = seed
		}
		if isHTTP(seed) && !c.opts.IgnoreRobots {
			allowed, err := c.checker.Allowed(ctx, seed)
			if ctx.Err() != nil { // QA B3: a Stop before or during the robots fetch is an interruption, not a block
				return ctx.Err()
			}
			if err != nil || !allowed {
				if len(all) > 1 {
					fmt.Fprintf(os.Stderr, "crawl: seed %s: robots disallows; skipping\n", seedHost)
				}
				blocked = append(blocked, seedHost)
				continue
			}
		}
		kept = append(kept, seed)
		if !isHTTP(seed) || c.opts.NoSitemap {
			queue = append(queue, seed)
			continue
		}
		// Expand the seed through the sitemap (page URLs, capped at
		// maxPages — per seed; the pump enforces the global budget)
		// instead of enqueuing raw sitemap-XML URLs, scoped against THIS
		// seed. In normal mode expansion NEVER fails the crawl: warn and
		// proceed seed-only. In sitemap-only mode the expansion IS the
		// frontier, so an expansion error is fatal for a single seed (there
		// is no seed-only fallback — the seed URL is explicitly excluded
		// from the contract); with several seeds it skips that seed,
		// warned, exactly as robots does — unless every seed comes up empty,
		// which is still ErrSitemapOnlyEmpty below, never a silent empty run.
		// A Stop that lands during the fetch is an interruption (the robots
		// arm's QA B3 rule), never a skip.
		expanded, _, serr := ListSitemapURLs(ctx, c.static, seed)
		if serr != nil {
			if c.opts.SitemapOnly {
				if len(all) == 1 {
					return fmt.Errorf("crawl: sitemap-only: %w", serr)
				}
				if ctx.Err() != nil {
					return ctx.Err()
				}
				fmt.Fprintf(os.Stderr, "crawl: seed %s: sitemap: %v; skipping\n", seedHost, serr)
				continue
			}
			fmt.Fprintf(os.Stderr, "crawl: sitemap expansion: %v; continuing seed-only\n", serr)
			queue = append(queue, seed)
			continue
		}
		if len(expanded) > c.maxPages {
			expanded = expanded[:c.maxPages]
		}
		filtered := scopeFilterExpansion(c.scope, seed, expanded)
		if !c.opts.SitemapOnly { // the seed itself: excluded in sitemap-only mode unless the sitemap lists it
			queue = append(queue, seed)
		}
		expansions = append(expansions, filtered...)
	}
	// ponytail: in --sitemap-only the seed is never enqueued, so multi-seed
	// expansions still enqueue store by store (A's before B's); seeds-first
	// does not apply there — revisit if that mode needs budget fairness.
	queue = append(queue, expansions...)
	if len(blocked) > 0 && len(blocked) == len(all) {
		if ferr := c.db.FinishRun(c.runID, 0, 0, "robots_blocked"); ferr != nil {
			fmt.Fprintf(os.Stderr, "warning: finish run: %v\n", ferr)
		}
		if len(blocked) == 1 {
			return fmt.Errorf("crawl: seed %s: %w", blocked[0], ErrRobotsBlocked)
		}
		return fmt.Errorf("crawl: all %d seeds: %w", len(all), ErrRobotsBlocked)
	}
	if c.opts.SitemapOnly && len(queue) == 0 {
		if len(kept) == 1 {
			return fmt.Errorf("crawl: %w", ErrSitemapOnlyEmpty)
		}
		return fmt.Errorf("crawl: seeds %s: %w", strings.Join(kept, ", "), ErrSitemapOnlyEmpty)
	}
	// One Add for every seed: repeated store lines and overlapping sitemaps
	// dedupe for free (bloom + DB frontier).
	n, err := c.frontier.Add(queue, 0)
	if err != nil {
		return err
	}
	c.outstanding.Add(int64(n))
	return nil
}

// warnBudgetLeftPending says when --max-pages ended a multi-seed run with
// frontier rows never claimed — the operator's cue to raise the budget or
// --resume the run (the pending rows are the frontier). Single-seed runs
// print nothing: their output is unchanged.
func (c *crawlContext) warnBudgetLeftPending(pending int) {
	if !c.budgetHit.Load() || pending == 0 || len(c.seedList()) < 2 {
		return
	}
	fmt.Fprintf(os.Stderr, "crawl: --max-pages %d reached with %d page(s) still pending; --resume %s continues them\n", c.maxPages, pending, c.runID)
}

// scopeFilterExpansion keeps only in-scope sitemap-expanded URLs (the
// seed itself is always kept by the caller — the operator chose it).
// Sitemaps list the whole site, so without this filter --path-prefix
// would burn the --max-pages budget on out-of-scope URLs.
func scopeFilterExpansion(scope Scope, seedURL string, expanded []string) []string {
	seedU, err := url.Parse(seedURL)
	if err != nil {
		return nil
	}
	var out []string
	for _, raw := range expanded {
		c, cerr := Canonicalize(raw)
		if cerr != nil {
			continue
		}
		cu, perr := url.Parse(c)
		if perr != nil {
			continue
		}
		if scope.Allows(seedU, cu) {
			out = append(out, c)
		}
	}
	return out
}
