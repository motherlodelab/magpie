package fetch

import (
	"context"
	"fmt"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
)

// Pagination verbs (LIST.10, D9): one browser fetch yields several page
// snapshots that the selector engine turns into deduplicated items.
// paginate follows a "next" control; scroll-until-stable drains an
// infinite-scroll list. Both settle on network quiet after each step
// (wait-idle, F-12) and leave the FINAL page in FetchResponse.HTML so
// non-paginated output is byte-identical.
//
// ponytail: paginate reads the current URL after each click; a next
// control that opens a new tab is not followed.

// PageSnapshot is one captured page of a paginated fetch.
type PageSnapshot struct {
	URL  string
	HTML []byte
}

const defaultPaginateMax = 10

// paginate snapshots the page, then follows next-sel until it is absent
// or max snapshots were taken. Snapshots always include the page the loop
// started on.
func paginate(ctx context.Context, page *rod.Page, idle *netIdle, a Action, out *[]PageSnapshot) error {
	max := a.Ms
	if max <= 0 {
		max = defaultPaginateMax
	}
	for {
		if err := snapshot(page, out); err != nil {
			return err
		}
		if len(*out) >= max {
			return nil
		}
		next, err := page.Elements(a.Sel) // no auto-wait: an absent control means "last page"
		if err != nil {
			return err
		}
		if len(next) == 0 {
			return nil
		}
		if err := next.First().Click(proto.InputMouseButtonLeft, 1); err != nil {
			return err
		}
		if err := stepSettle(ctx, idle); err != nil {
			return err
		}
	}
}

// stepSettle is the pause after a pagination step: the fixed actionSettle
// first — timer-driven lazy loads fire in it and network-quiet would return
// at once on a wire that never woke — then wait-idle for whatever they
// started (a real navigation, an XHR page).
func stepSettle(ctx context.Context, idle *netIdle) error {
	if err := sleepCtx(ctx, actionSettle); err != nil {
		return err
	}
	return idle.wait(ctx, time.Duration(DefaultIdleWait)*time.Millisecond)
}

// scrollStable scrolls to the bottom until the page's HTML length AND
// element count stop changing, or max scrolls ran. Snapshots are
// cumulative — each holds everything loaded so far — so the caller's
// dedup is mandatory on this path.
func scrollStable(ctx context.Context, page *rod.Page, idle *netIdle, a Action, out *[]PageSnapshot) error {
	max := a.Ms
	if max <= 0 {
		max = defaultPaginateMax
	}
	prevHTML, prevCount, err := measure(page)
	if err != nil {
		return err
	}
	*out = append(*out, PageSnapshot{URL: mustURL(page), HTML: []byte(prevHTML)})
	for i := 0; i < max; i++ {
		if _, err := page.Eval("() => window.scrollTo(0, document.body.scrollHeight)"); err != nil {
			return err
		}
		if err := stepSettle(ctx, idle); err != nil {
			return err
		}
		html, count, err := measure(page)
		if err != nil {
			return err
		}
		if len(html) == len(prevHTML) && count == prevCount {
			return nil
		}
		*out = append(*out, PageSnapshot{URL: mustURL(page), HTML: []byte(html)})
		prevHTML, prevCount = html, count
	}
	return nil
}

// measure returns the page's HTML and its element count.
func measure(page *rod.Page) (string, int, error) {
	els, err := page.Elements("*")
	if err != nil {
		return "", 0, err
	}
	html, err := page.HTML()
	if err != nil {
		return "", 0, err
	}
	return html, len(els), nil
}

// snapshot captures the current page (URL + HTML).
func snapshot(page *rod.Page, out *[]PageSnapshot) error {
	html, err := page.HTML()
	if err != nil {
		return fmt.Errorf("fetch: snapshot html: %w", err)
	}
	*out = append(*out, PageSnapshot{URL: mustURL(page), HTML: []byte(html)})
	return nil
}

// mustURL is the page's current URL, or "" when it cannot be read.
func mustURL(page *rod.Page) string {
	info, err := page.Info()
	if err != nil {
		return ""
	}
	return info.URL
}
