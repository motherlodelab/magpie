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
			Name:  "amazon_product",
			Label: "Amazon product",
			Desc:  "Product record from Amazon's buy-box DOM (title, sale+list price, rating, reviews, bullets, availability). Auto-fires on fixture-verified Amazon sites (.com, .co.uk, .de, .co.jp) at /dp/{asin} and /gp/product/{asin}.",
			Patterns: []string{
				"https://www.amazon.com/dp/{asin}",
				"https://www.amazon.co.uk/dp/{asin}",
				"https://www.amazon.de/dp/{asin}",
				"https://www.amazon.co.jp/dp/{asin}",
			},
		},
		Match:   matchAmazon,
		Extract: extractAmazon,
	})
}

// amazonAllowedSites maps each enabled regional Amazon TLD to its recorded
// buy-box fixture under testdata/vertical/. A TLD is admitted only when backed
// by a fixture (enforced by TestAmazon_SiteAllowlistFixtureBacked).
var amazonAllowedSites = map[string]string{
	"com":   "amazon-product.html",
	"co.uk": "amazon-product-uk.html",
	"de":    "amazon-product-de.html",
	"co.jp": "amazon-product-jp.html",
}

// amazonSite extracts the regional TLD from an allowlisted Amazon host.
func amazonSite(u *url.URL) (tld string, ok bool) {
	h := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	suffix, found := strings.CutPrefix(h, "amazon.")
	if !found {
		return "", false
	}
	if _, allowed := amazonAllowedSites[suffix]; !allowed {
		return "", false
	}
	return suffix, true
}

func matchAmazon(u *url.URL) bool {
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	if _, ok := amazonSite(u); !ok {
		return false
	}
	segs := pathSegs(u.Path)
	if len(segs) >= 2 && segs[0] == "dp" && segs[1] != "" {
		return true
	}
	return len(segs) >= 3 && segs[0] == "gp" && segs[1] == "product" && segs[2] != ""
}

func extractAmazon(ctx context.Context, f Fetcher, u *url.URL) (map[string]any, error) {
	body, err := fetchBytes(ctx, f, u.String())
	if err != nil {
		return nil, err
	}
	// Amazon's JSON-LD is thin/inconsistent — DOM-first by design.
	doc, err := parseHTML(body, "amazon_product")
	if err != nil {
		return nil, err
	}
	host := u.Hostname()
	rec := map[string]any{
		"asin": amazonASIN(u), // from the URL, never the DOM
		"url":  u.String(),
	}
	if v := foldSpaces(doc.Find("#productTitle").First().Text()); v != "" {
		rec["title"] = v
	}
	// Sale price: the first .a-price NOT nested in the strikethrough
	// .basisPrice block; list price: the .a-offscreen inside .basisPrice.
	priceText, listText := "", ""
	doc.Find(".a-price").EachWithBreak(func(_ int, s *goquery.Selection) bool {
		if s.Closest(".basisPrice").Length() > 0 {
			return true // strikethrough list price, not the sale price
		}
		if t := strings.TrimSpace(s.Find(".a-offscreen").First().Text()); t != "" {
			priceText = t
			return false
		}
		return true
	})
	if t := strings.TrimSpace(doc.Find(".basisPrice .a-offscreen").First().Text()); t != "" {
		listText = t
	}
	if p := parsePriceString(priceText, host); p != nil {
		rec["price"] = p
	}
	if p := parsePriceString(listText, host); p != nil {
		rec["list_price"] = p
	}
	rating := amazonRating(doc.Find(`span[data-hook="rating-out-of-text"]`).First().Text(), host)
	if rating == 0 {
		if aria, ok := doc.Find("#acrPopover").First().Attr("title"); ok {
			rating = amazonRating(aria, host)
		}
	}
	if rating != 0 {
		rec["rating"] = rating
	}
	if n, ok := parseNumberForHost(doc.Find("#acrCustomerReviewText").First().Text(), normalizeHost(host)); ok && n != 0 {
		rec["reviews"] = n
	}
	if v := foldSpaces(doc.Find("#availability span").First().Text()); v != "" {
		rec["availability"] = v
	}
	var features []string
	doc.Find("#feature-bullets li span.a-list-item").Each(func(_ int, s *goquery.Selection) {
		if v := foldSpaces(s.Text()); v != "" {
			features = append(features, v)
		}
	})
	if len(features) > 0 {
		rec["features"] = features
	}
	if len(rec) == 2 { // asin+url only — challenge stub or stripped page
		return nil, fmt.Errorf("vertical: amazon_product: no product data at %s", u.String())
	}
	return rec, nil
}

// amazonRating extracts the numeric rating from localized strings such as
// "4.5 out of 5 stars", "4,7 von 5 Sternen", and Japanese "5つ星のうち4.5".
func amazonRating(text, host string) float64 {
	if _, after, ok := strings.Cut(text, "5つ星のうち"); ok {
		text = after
	}
	if n, ok := parseNumberForHost(text, normalizeHost(host)); ok {
		return n
	}
	return 0
}

// amazonASIN pulls the id from /dp/{asin} or /gp/product/{asin}/… shapes.
// Guard mirrors matchAmazon — --name can call Extract on any URL and a
// garbage asin must trace to the URL, not to a trusting slice.
func amazonASIN(u *url.URL) string {
	segs := pathSegs(u.Path)
	if len(segs) >= 2 && segs[0] == "dp" {
		return segs[1]
	}
	if len(segs) >= 3 && segs[0] == "gp" && segs[1] == "product" {
		return segs[2]
	}
	return ""
}
