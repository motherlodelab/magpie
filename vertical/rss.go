package vertical

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/motherlodelab/magpie/clean"
)

func init() {
	register(Extractor{
		Info: Info{
			Name:     "rss",
			Label:    "RSS/Atom feed",
			Desc:     "Feed items from RSS 2.0 or Atom XML, capped at 50 (fuel for watch/diff). Explicit-only: matches feed-shaped URL hints.",
			Patterns: []string{"https://{site}/feed", "https://{site}/rss", "https://{site}/feed.xml"},
		},
		Match:   matchFeed,
		Extract: extractRSS,
		OptIn:   true,
	})
}

// matchFeed is a hint, not proof (any /rss path might be a page) — OptIn.
func matchFeed(u *url.URL) bool {
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	p := strings.ToLower(u.Path)
	return strings.Contains(p, "/feed") || strings.Contains(p, "/rss") ||
		strings.HasSuffix(p, ".xml") || strings.HasSuffix(p, ".atom")
}

// rssItemCap keeps records bounded on fat feeds.
// ponytail: first 50 in document order, no date-windowing — upgrade path
// = since/limit parameters if a consumer ever needs deeper history.
const rssItemCap = 50

func extractRSS(ctx context.Context, f Fetcher, u *url.URL) (map[string]any, error) {
	body, err := fetchBytes(ctx, f, u.String())
	if err != nil {
		return nil, err
	}
	feed, err := clean.ParseFeed(body)
	if err != nil {
		return nil, fmt.Errorf("vertical: rss: not a feed at %s: %w", u.String(), err)
	}
	rec := map[string]any{}
	if feed.Title != "" {
		rec["title"] = feed.Title
	}
	if feed.Link != "" {
		rec["link"] = feed.Link
	}
	if feed.Description != "" {
		rec["description"] = feed.Description
	}
	items := make([]any, 0, min(len(feed.Items), rssItemCap))
	for _, it := range feed.Items {
		if len(items) == rssItemCap {
			break
		}
		if m := feedItem(it.Title, it.Link, it.Published, it.Summary); m != nil {
			items = append(items, m)
		}
	}
	rec["items"] = items
	return rec, nil
}

// feedItem maps one feed entry, omitting empty fields; nil when the entry
// carries nothing at all.
func feedItem(title, link, published, summary string) map[string]any {
	m := map[string]any{}
	if v := strings.TrimSpace(title); v != "" {
		m["title"] = v
	}
	if v := strings.TrimSpace(link); v != "" {
		m["link"] = v
	}
	if v := strings.TrimSpace(published); v != "" {
		m["published"] = v
	}
	if v := strings.TrimSpace(summary); v != "" {
		m["summary"] = v
	}
	if len(m) == 0 {
		return nil
	}
	return m
}
