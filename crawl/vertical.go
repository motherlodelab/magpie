package crawl

import (
	"context"
	"fmt"
	"net/url"

	"github.com/motherlodelab/magpie/core"
	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/vertical"
)

// Vertical dispatch for crawl (F-11 parity with scrape): a zero-LLM typed
// extractor replaces the selector path for the whole run. The extractor's
// sub-fetches ride the challenge-escalating fetcher (fetch's one home for
// the rule); no selector-cache interaction — vertical output isn't
// selector-derived.

// validateVerticalSeed is the pre-I/O check for an explicit vertical: a
// vertical that does not match the seed can extract nothing from this
// crawl, so it fails before any fetch with the typed mismatch (exit 2) —
// as scrape does for its one URL. "auto" never fails here.
func validateVerticalSeed(opts Options) error {
	if opts.Vertical == "" || opts.Vertical == "auto" {
		return nil
	}
	ex, ok := vertical.Lookup(opts.Vertical)
	if !ok {
		return fmt.Errorf("crawl: vertical %q unknown (see `magpie vertical --list`)", opts.Vertical)
	}
	seeds := opts.Seeds
	if len(seeds) == 0 {
		seeds = []string{opts.SeedURL}
	}
	for _, seed := range seeds {
		if u, err := url.Parse(seed); err != nil || !ex.Match(u) {
			return fmt.Errorf("crawl: vertical %q: %w for %s", opts.Vertical, vertical.ErrURLMismatch, seed)
		}
	}
	return nil
}

// verticalFor resolves the run's extractor for one URL: explicit
// selection must match (ErrURLMismatch otherwise); "auto" dispatches
// strictly on the URL.
func (c *crawlContext) verticalFor(rawURL string) (vertical.Extractor, bool, error) {
	if c.opts.Vertical == "auto" {
		ex, ok := vertical.MatchURL(rawURL)
		return ex, ok, nil
	}
	ex, ok := vertical.Lookup(c.opts.Vertical)
	if !ok {
		return vertical.Extractor{}, false, fmt.Errorf("crawl: vertical %q unknown (see `magpie vertical --list`)", c.opts.Vertical)
	}
	u, err := url.Parse(rawURL)
	if err != nil || !ex.Match(u) {
		return vertical.Extractor{}, false, fmt.Errorf("crawl: vertical %q: %w for %s", c.opts.Vertical, vertical.ErrURLMismatch, rawURL)
	}
	return ex, true, nil
}

// extractPage's vertical branch: the typed record is the page's Record.
func (c *crawlContext) extractVertical(ctx context.Context, cl core.Cleaned, ex vertical.Extractor) (core.PageResult, error) {
	if cl.Err != nil {
		return core.PageResult{Task: cl.Task, Err: cl.Err}, nil
	}
	u, err := url.Parse(cl.Task.URL)
	if err != nil {
		return core.PageResult{Task: cl.Task, Err: fmt.Errorf("crawl: vertical %s: %w", ex.Info.Name, err)}, nil
	}
	vf := &fetch.EscalatingFetcher{Static: c.static, CDP: c.opts.CDP, Lang: c.opts.Lang, Proxy: c.opts.Proxy}
	rec, err := ex.Extract(ctx, vf, u)
	if err != nil {
		return core.PageResult{Task: cl.Task, Err: err}, nil
	}
	return core.PageResult{Task: cl.Task, Record: rec}, nil
}
