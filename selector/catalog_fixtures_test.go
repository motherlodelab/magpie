package selector_test

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/PuerkitoBio/goquery"

	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/selector"
)

// The catalog fixtures (LIST.5): ONE item table renders catalog-A.html and
// catalog-B.html, so the committed HTML and the generated truth cannot
// drift — this test regenerates both under -update and asserts byte-
// equality otherwise. Multi-page origins in the crawl tests serve the
// committed files as page 1 and derive later pages from the same table.
//
// catalog-B is the redesign: ul#products (and its own parent) kept, the
// li's class renamed, itemprop kept, inner classes renamed, SAME values.
// The scoring arithmetic in D7 depends on that shared itemprop and the
// identical grandparent — do not "tidy" them.

var updateCatalog = flag.Bool("update", false, "regenerate catalog fixtures")

type catalogItem struct {
	Title string
	Price float64
	URL   string
}

// catalogTable is the 24-card truth: Widget N, 19.99+N, /products/widget-N.
// Price is the float the page TEXT parses to (ParseFloat of "%.2f"), not
// the raw float64 sum — 13+19.99 is 32.989999999999995 in binary, and a
// selector that reads "32.99" off the page would rightly disagree with it.
func catalogTable() []catalogItem {
	items := make([]catalogItem, 24)
	for i := range items {
		n := i + 1
		price, _ := strconv.ParseFloat(fmt.Sprintf("%.2f", float64(n)+19.99), 64) //nolint:errcheck // "%.2f" always parses
		items[i] = catalogItem{Title: fmt.Sprintf("Widget %d", n), Price: price, URL: fmt.Sprintf("/products/widget-%d", n)}
	}
	return items
}

// catalogTruth is the LLM record for one catalog page: {"items": […]}.
func catalogTruth() map[string]any {
	arr := make([]any, 0, 24)
	for _, it := range catalogTable() {
		arr = append(arr, map[string]any{"title": it.Title, "price": it.Price, "url": it.URL})
	}
	return map[string]any{"items": arr}
}

// renderCatalog lays the item table into variant A (product-card) or B
// (item-tile). Everything outside the <ul> is identical in both.
func renderCatalog(variant string) string {
	li, h3, price, link := "product-card", "product-title", "price", "product-link"
	if variant == "B" {
		li, h3, price, link = "item-tile", "tile-name", "cost", "tile-link"
	}
	var b strings.Builder
	b.WriteString("<!DOCTYPE html>\n<html>\n<head><title>Widgets - Catalog</title></head>\n<body>\n")
	b.WriteString("<nav><a href=\"/home\">Home</a> <a href=\"/cart\">Cart</a> <a href=\"/account\">Account</a></nav>\n")
	b.WriteString("<header><h1>Widget catalog</h1><p>Free shipping on every widget this week.</p></header>\n")
	b.WriteString("<section class=\"catalog\">\n<ul id=\"products\">\n")
	for _, it := range catalogTable() {
		fmt.Fprintf(&b, `<li class="%s" itemprop="itemListElement"><h3 class="%s">%s</h3> <span class="%s">%.2f</span> <a class="%s" href="%s">%s</a></li>`+"\n",
			li, h3, it.Title, price, it.Price, link, it.URL, it.URL)
	}
	b.WriteString("</ul>\n</section>\n")
	b.WriteString("<footer><p>© Widget Co. All widgets reserved.</p><a href=\"/privacy\">Privacy</a></footer>\n")
	b.WriteString("</body>\n</html>\n")
	return b.String()
}

func TestCatalogFixtures(t *testing.T) {
	for variant, name := range map[string]string{"A": "catalog-A.html", "B": "catalog-B.html"} {
		want := renderCatalog(variant)
		path := "../testdata/selector/" + name
		if *updateCatalog {
			if err := os.WriteFile(path, []byte(want), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v (run with -update to generate)", name, err)
		}
		if string(got) != want {
			t.Errorf("%s drifted from the item table (regenerate with go test ./selector/ -run CatalogFixtures -update)", name)
		}
	}
	if *updateCatalog {
		return
	}
	a, err := goquery.NewDocumentFromReader(strings.NewReader(loadSelectorFixture(t, "catalog-A.html")))
	if err != nil {
		t.Fatal(err)
	}
	b, err := goquery.NewDocumentFromReader(strings.NewReader(loadSelectorFixture(t, "catalog-B.html")))
	if err != nil {
		t.Fatal(err)
	}
	if n := a.Find("li.product-card").Length(); n != 24 {
		t.Errorf("catalog-A has %d product-cards, want 24", n)
	}
	if n := b.Find("li.item-tile").Length(); n != 24 {
		t.Errorf("catalog-B has %d item-tiles, want 24", n)
	}
	// Same values, card by card.
	a.Find("li.product-card").Each(func(i int, li *goquery.Selection) {
		bt := b.Find("li.item-tile").Eq(i)
		if li.Find("h3").Text() != bt.Find("h3").Text() || li.Find("span").Text() != bt.Find("span").Text() || li.Find("a").Text() != bt.Find("a").Text() {
			t.Errorf("card %d differs between A and B", i+1)
		}
	})
	// ul#products' own parent is identical in A and B (the +1 grandparent term in D7).
	pa, _ := goquery.OuterHtml(a.Find("ul#products").Parent()) //nolint:errcheck // a parsed document always serializes
	if pa != "" {
		pb, _ := goquery.OuterHtml(b.Find("ul#products").Parent()) //nolint:errcheck // same
		if !strings.Contains(pa, `<section class="catalog">`) || !strings.Contains(pb, `<section class="catalog">`) {
			t.Error("ul#products' parent differs between A and B")
		}
	}
}

// catalogSamples returns n samples of catalog-A with the table's truth.
func catalogSamples(t *testing.T, n int, name string) []selector.SynthSample {
	t.Helper()
	html := loadSelectorFixture(t, name)
	out := make([]selector.SynthSample, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, selector.SynthSample{URL: fmt.Sprintf("http://ex.com/catalog?page=%d", i+1), HTML: html, Truth: catalogTruth()})
	}
	return out
}

func mustParseCatalog(t *testing.T, name string) *extract.Schema {
	t.Helper()
	sch, err := extract.ParseSchema([]byte(loadSelectorFixture(t, name)))
	if err != nil {
		t.Fatalf("ParseSchema %s: %v", name, err)
	}
	return sch
}
