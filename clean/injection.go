package clean

import (
	"regexp"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"golang.org/x/net/html"
)

// Inline-style vectors that hide text from sighted readers — the cheap,
// high-precision carriers of prompt-injection text. aria-hidden and
// computed styles are out of scope: icon fonts and legit decorative
// markup make them low-precision, and selector-level matching cannot see
// computed styles anyway.
// ponytail: this is a selector-level strip, not a CSS engine — white-on-
// white / off-screen positioning are the known ceiling; the upgrade path
// is a browser-computed-style pass, only if a real case appears.
var hiddenStyleRes = []*regexp.Regexp{
	regexp.MustCompile(`display\s*:\s*none`),
	regexp.MustCompile(`visibility\s*:\s*hidden`),
	regexp.MustCompile(`font-size\s*:\s*0`),
	regexp.MustCompile(`opacity\s*:\s*0(?:\.0+)?\s*(;|$)`),
}

// StripHidden removes elements whose inline style hides them (display:
// none, visibility:hidden, font-size:0, opacity:0), elements carrying
// the [hidden] attribute, and HTML comment nodes. Styles are matched on
// their lowercased text with precompiled regexps — no CSS parsing, no
// new dependency. Reports whether anything was removed (callers keep the
// original document untouched when it wasn't, so serialization never
// perturbs clean pages).
func StripHidden(doc *goquery.Document) bool {
	return StripHiddenCount(doc) > 0
}

// StripHiddenCount removes hidden elements and HTML comments like
// StripHidden and returns the number of removed carriers. Nested hidden
// elements inside an already-removed subtree are not double-counted.
func StripHiddenCount(doc *goquery.Document) int {
	if doc == nil {
		return 0
	}
	total := 0
	for _, root := range doc.Nodes {
		total += stripHiddenNodes(root)
	}
	return total
}

// StripHiddenHTML parses, strips, and re-serializes. When nothing was
// hidden the original string is returned untouched — byte-identical
// output for clean pages. Parse/serialize hiccups also return the
// original: a strip must never fail a page. Empty output (every node was
// hidden) is kept: an empty page is the honest result — the quality gate
// flags it, whereas the original would re-keep exactly the hidden text
// the strip exists to remove.
func StripHiddenHTML(htmlStr string) string {
	out, _ := StripHiddenHTMLCount(htmlStr)
	return out
}

// StripHiddenHTMLCount behaves like StripHiddenHTML and also returns
// how many hidden carriers were removed. Clean pages return (htmlStr, 0)
// without re-serialization.
func StripHiddenHTMLCount(htmlStr string) (string, int) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(htmlStr))
	if err != nil {
		return htmlStr, 0
	}
	n := StripHiddenCount(doc)
	if n == 0 {
		return htmlStr, 0
	}
	out, err := goquery.OuterHtml(doc.Children())
	if err != nil {
		return htmlStr, 0
	}
	return out, n
}

func stripHiddenNodes(n *html.Node) int {
	removed := 0
	for c := n.FirstChild; c != nil; {
		next := c.NextSibling
		if isHiddenNode(c) {
			n.RemoveChild(c)
			removed++
			c = next
			continue
		}
		removed += stripHiddenNodes(c)
		c = next
	}
	return removed
}

func isHiddenNode(n *html.Node) bool {
	if n.Type == html.CommentNode {
		return true
	}
	if n.Type != html.ElementNode {
		return false
	}
	for _, a := range n.Attr {
		if a.Namespace != "" {
			continue
		}
		switch a.Key {
		case "hidden":
			return true
		case "style":
			style := strings.ToLower(a.Val)
			for _, re := range hiddenStyleRes {
				if re.MatchString(style) {
					return true
				}
			}
		}
	}
	return false
}
