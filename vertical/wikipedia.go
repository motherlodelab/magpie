package vertical

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/PuerkitoBio/goquery"
)

func init() {
	register(Extractor{
		Info: Info{
			Name:  "wikipedia",
			Label: "Wikipedia",
			Desc:  "Article summary, infobox key/value pairs, and categories from Wikipedia DOM (zero LLM). Auto-fires on {lang}.wikipedia.org/wiki/{title}.",
			Patterns: []string{
				"https://en.wikipedia.org/wiki/{title}",
				"https://{lang}.wikipedia.org/wiki/{title}",
			},
		},
		Match:   matchWikipedia,
		Extract: extractWikipedia,
	})
}

var wikiExcludedSubdomains = map[string]bool{
	"www": true, "m": true, "meta": true, "upload": true,
	"commons": true, "species": true, "incubator": true,
}

var wikiExcludedNamespaces = []string{
	"special:", "file:", "category:", "talk:", "user:",
	"wikipedia:", "help:", "template:", "portal:", "module:",
}

// wikipediaLang extracts the language subdomain from {lang}(.m)?.wikipedia.org.
func wikipediaLang(u *url.URL) (string, bool) {
	h := strings.ToLower(u.Hostname())
	sub, ok := strings.CutSuffix(h, ".wikipedia.org")
	if !ok || sub == "" {
		return "", false
	}
	sub = strings.TrimSuffix(sub, ".m")
	if sub == "" || strings.Contains(sub, ".") || wikiExcludedSubdomains[sub] {
		return "", false
	}
	return sub, true
}

func matchWikipedia(u *url.URL) bool {
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	if _, ok := wikipediaLang(u); !ok {
		return false
	}
	segs := pathSegs(u.Path)
	if len(segs) < 2 || segs[0] != "wiki" || segs[1] == "" {
		return false
	}
	lowerTitle := strings.ToLower(segs[1])
	for _, ns := range wikiExcludedNamespaces {
		if strings.HasPrefix(lowerTitle, ns) {
			return false
		}
	}
	return true
}

func extractWikipedia(ctx context.Context, f Fetcher, u *url.URL) (map[string]any, error) {
	body, err := fetchBytes(ctx, f, u.String())
	if err != nil {
		return nil, err
	}
	doc, err := parseHTML(body, "wikipedia")
	if err != nil {
		return nil, err
	}
	// Strip inline reference superscripts and embedded styles before reading text.
	doc.Find("sup.reference, style").Remove()

	rec := map[string]any{
		"url": u.String(),
	}
	if lang, ok := wikipediaLang(u); ok {
		rec["lang"] = lang
	} else if lang, ok := doc.Find("html").First().Attr("lang"); ok && strings.TrimSpace(lang) != "" {
		rec["lang"] = strings.TrimSpace(lang)
	}
	if title := foldSpaces(doc.Find("#firstHeading").First().Text()); title != "" {
		rec["title"] = title
	}
	// Lead summary: first non-empty paragraph in the article output.
	pSel := doc.Find("#mw-content-text .mw-parser-output > p")
	if pSel.Length() == 0 {
		pSel = doc.Find("#mw-content-text p")
	}
	pSel.EachWithBreak(func(_ int, s *goquery.Selection) bool {
		if s.HasClass("mw-empty-elt") {
			return true
		}
		if t := foldSpaces(s.Text()); t != "" {
			rec["summary"] = t
			return false
		}
		return true
	})
	// Infobox key/value rows from the first table.infobox.
	infobox := map[string]string{}
	doc.Find("table.infobox").First().Find("tr").Each(func(_ int, tr *goquery.Selection) {
		th := tr.Find("th").First()
		td := tr.Find("td").First()
		if th.Length() == 0 || td.Length() == 0 {
			return
		}
		k := foldSpaces(th.Text())
		v := foldSpaces(td.Text())
		if k != "" && v != "" {
			infobox[k] = v
		}
	})
	if len(infobox) > 0 {
		rec["infobox"] = infobox
	}
	var cats []string
	doc.Find("#mw-normal-catlinks ul li a").Each(func(_ int, a *goquery.Selection) {
		if c := foldSpaces(a.Text()); c != "" {
			cats = append(cats, c)
		}
	})
	if len(cats) > 0 {
		rec["categories"] = cats
	}

	_, hasTitle := rec["title"]
	_, hasSummary := rec["summary"]
	_, hasInfobox := rec["infobox"]
	if !hasTitle && !hasSummary && !hasInfobox {
		return nil, fmt.Errorf("vertical: wikipedia: no article data at %s", u.String())
	}
	return rec, nil
}
