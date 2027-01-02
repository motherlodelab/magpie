package fetch

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
	"golang.org/x/net/html"
)

// Pagination verbs (LIST.10, D9, H10-D-D): one browser fetch yields several
// page snapshots that the selector engine turns into deduplicated items.
// paginate follows a "next" control (supporting both full-page navigations
// and in-place AJAX DOM mutations); scroll-until-stable drains an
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

const (
	defaultPaginateMax = 10
	paginatePollStep   = 100 * time.Millisecond
)

// domTextHash computes a SHA-256 hash of normalized visible body text
// (ignoring script, style, noscript, and head subtrees). Pure function
// used by paginate to detect in-place AJAX SPA mutations and wrap-around loops.
func domTextHash(rawHTML string) [32]byte {
	root, err := html.Parse(strings.NewReader(rawHTML))
	if err != nil {
		return sha256.Sum256([]byte(strings.Join(strings.Fields(rawHTML), " ")))
	}
	h := sha256.New()
	first := true
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			switch strings.ToLower(n.Data) {
			case "script", "style", "noscript", "head":
				return
			}
		}
		if n.Type == html.TextNode {
			for _, tok := range strings.Fields(n.Data) {
				if !first {
					_, _ = h.Write([]byte{' '})
				}
				_, _ = h.Write([]byte(tok))
				first = false
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
	var sum [32]byte
	h.Sum(sum[:0])
	return sum
}

// isDisabled reports whether el carries a disabled attribute or
// aria-disabled="true".
func isDisabled(el *rod.Element) bool {
	if v, err := el.Attribute("disabled"); err == nil && v != nil {
		return true
	}
	if v, err := el.Attribute("aria-disabled"); err == nil && v != nil && strings.EqualFold(strings.TrimSpace(*v), "true") {
		return true
	}
	return false
}

// paginate snapshots the page, then follows next-sel until max snapshots were
// taken, next-sel is absent or disabled/aria-disabled="true", neither URL nor
// domTextHash changes within DefaultIdleWait, or domTextHash was already seen
// (wrap-around loop guard). Snapshots always include the starting page.
func paginate(ctx context.Context, page *rod.Page, idle *netIdle, a Action, out *[]PageSnapshot) error {
	max := a.Ms
	if max <= 0 {
		max = defaultPaginateMax
	}
	seen := map[[32]byte]bool{}
	for {
		curHTML, err := page.HTML()
		if err != nil {
			return fmt.Errorf("fetch: snapshot html: %w", err)
		}
		curURL := mustURL(page)
		curHash := domTextHash(curHTML)
		if seen[curHash] {
			return nil
		}
		seen[curHash] = true
		*out = append(*out, PageSnapshot{URL: curURL, HTML: []byte(curHTML)})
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
		btn := next.First()
		if isDisabled(btn) {
			return nil
		}
		if err := btn.Click(proto.InputMouseButtonLeft, 1); err != nil {
			return err
		}
		if err := stepSettle(ctx, idle); err != nil {
			return err
		}
		// Poll every 100ms up to DefaultIdleWait until URL or domTextHash changes.
		changed := false
		deadline := time.Now().Add(time.Duration(DefaultIdleWait) * time.Millisecond)
		for {
			nextHTML, err := page.HTML()
			if err != nil {
				return fmt.Errorf("fetch: paginate html: %w", err)
			}
			if mustURL(page) != curURL || domTextHash(nextHTML) != curHash {
				changed = true
				break
			}
			if time.Now().After(deadline) {
				break
			}
			if err := sleepCtx(ctx, paginatePollStep); err != nil {
				return err
			}
		}
		if !changed {
			return nil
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
