package scrape

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/fetch"
)

// agreementFetcher serves each fixture as the main page at its exact URL
// and as the vertical's own sub-fetch by longest URL-substring match
// (the vertical tests' fakeVerticalFetcher key shape); everything else —
// robots.txt, sitemap.xml — is a bare 404.
type agreementFetcher struct {
	page string
	resp fetch.FetchResponse
	subs map[string][]byte
}

func (f *agreementFetcher) Fetch(_ context.Context, req fetch.FetchRequest) (*fetch.FetchResponse, error) {
	if req.URL == f.page {
		r := f.resp
		r.URL = req.URL
		return &r, nil
	}
	best, bestLen := "", -1
	for sub := range f.subs {
		if strings.Contains(req.URL, sub) && len(sub) > bestLen {
			best, bestLen = sub, len(sub)
		}
	}
	if bestLen >= 0 {
		return &fetch.FetchResponse{URL: req.URL, FinalURL: req.URL, StatusCode: 200, HTML: f.subs[best], Headers: http.Header{}}, nil
	}
	return &fetch.FetchResponse{URL: req.URL, FinalURL: req.URL, StatusCode: 404, Headers: http.Header{}}, nil
}
func (f *agreementFetcher) CanHandle(fetch.FetchRequest) bool { return true }
func (f *agreementFetcher) Close() error                      { return nil }

// dispatchFixture is one page Probe and Run both see. subs map a URL
// substring to a testdata/vertical file the page's vertical fetches itself.
type dispatchFixture struct {
	name   string
	dir    string
	file   string
	url    string
	status int
	ct     string
	subs   map[string]string
}

const genericPage = "https://fixture.example/"

// verticalPages mirrors how each testdata/vertical fixture is used by its
// own test: the page URL it is extracted from and the sub-fetch keys its
// extractor is served under.
var verticalPages = map[string]struct {
	url     string
	subs    map[string]string
	noMatch bool // OptIn-only vertical: no strict extractor matches
}{
	"amazon-product-de.html":     {url: "https://www.amazon.de/dp/B0CAPTURE"},
	"amazon-product-jp.html":     {url: "https://www.amazon.co.jp/dp/B0CAPTURE"},
	"amazon-product-live.html":   {url: "https://www.amazon.com/dp/B0CAPTURE"},
	"amazon-product-uk.html":     {url: "https://www.amazon.co.uk/dp/B0CAPTURE"},
	"amazon-product.html":        {url: "https://www.amazon.com/dp/B0CAPTURE"},
	"article-live.html":          {url: "https://news.example/x", noMatch: true},
	"article.html":               {url: "https://news.example/post", noMatch: true},
	"arxiv.xml":                  {url: "https://arxiv.org/abs/2401.12345v2", subs: map[string]string{"export.arxiv.org": "arxiv.xml"}},
	"crates.json":                {url: "https://crates.io/crates/demo-crate", subs: map[string]string{"crates.io/api": "crates.json"}},
	"dev-to-article-live.html":   {url: "https://dev.to/user/capture"},
	"ct_log_example.json":        {url: "https://example.com/", noMatch: true},
	"dev-to-article.html":        {url: "https://dev.to/alexdev/x"},
	"dockerhub.json":             {url: "https://hub.docker.com/r/demo/app", subs: map[string]string{"hub.docker.com/v2/repositories/demo/app": "dockerhub.json"}},
	"ebay-item-dom.html":         {url: "https://www.ebay.com/itm/1234567890"},
	"ebay-item-live.html":        {url: "https://www.ebay.com/itm/1234567890"},
	"ebay-item.html":             {url: "https://www.ebay.com/itm/1234567890"},
	"etsy-listing-dom.html":      {url: "https://www.etsy.com/listing/123"},
	"etsy-listing.html":          {url: "https://www.etsy.com/listing/123"},
	"event-live.html":            {url: "https://events.example/x", noMatch: true},
	"event.html":                 {url: "https://events.example/e/meetup", noMatch: true},
	"fec_candidate.json":         {url: "https://api.open.fec.gov/v1/candidate/P80001571/", noMatch: true},
	"feed-atom.xml":              {url: "https://blog.example/feed.xml", noMatch: true},
	"feed-rss.xml":               {url: "https://blog.example/feed.xml", noMatch: true},
	"github-issue.json":          {url: "https://github.com/o/r/issues/7", subs: map[string]string{"api.github.com": "github-issue.json"}},
	"github-repo.json":           {url: "https://github.com/o/r", subs: map[string]string{"api.github.com": "github-repo.json"}},
	"hn-comment.json":            {url: "https://news.ycombinator.com/item?id=999", subs: map[string]string{"hn.algolia.com": "hn-comment.json"}},
	"hn-story.json":              {url: "https://news.ycombinator.com/item?id=12345", subs: map[string]string{"hn.algolia.com": "hn-story.json"}},
	"huggingface-dataset.json":   {url: "https://huggingface.co/datasets/org/demo-dataset", subs: map[string]string{"api/datasets/org/demo-dataset": "huggingface-dataset.json"}},
	"huggingface.json":           {url: "https://huggingface.co/org/demo-model", subs: map[string]string{"api/models/org/demo-model": "huggingface.json"}},
	"job-posting-live.html":      {url: "https://jobs.example/x", noMatch: true},
	"job-posting.html":           {url: "https://jobs.acme.example/boards/greenhouse/123", noMatch: true},
	"local-business-live.html":   {url: "https://biz.example/", noMatch: true},
	"local-business.html":        {url: "https://bistro.example/", noMatch: true},
	"npm.json":                   {url: "https://www.npmjs.com/package/demo-npm", subs: map[string]string{"registry.npmjs.org": "npm.json"}},
	"og.html":                    {url: "https://example.com/og-fixture", noMatch: true},
	"product-jsonld.html":        {url: "https://shop.example/widget", noMatch: true},
	"pubmed.xml":                 {url: "https://pubmed.ncbi.nlm.nih.gov/33301246/", subs: map[string]string{"eutils.ncbi.nlm.nih.gov": "pubmed.xml"}},
	"pypi.json":                  {url: "https://pypi.org/project/demo-pkg/", subs: map[string]string{"pypi.org/pypi": "pypi.json"}},
	"rdap_bootstrap.json":        {url: "https://data.iana.org/rdap/dns.json", noMatch: true},
	"rdap_example.json":          {url: "https://example.com/", noMatch: true},
	"reddit-post.html":           {url: "https://www.reddit.com/r/demo/comments/abc123/demo_post/", subs: map[string]string{"old.reddit.com": "reddit-post.html"}},
	"reddit-post.json":           {url: "https://www.reddit.com/r/demo/", subs: map[string]string{"old.reddit.com": "reddit-post.json"}},
	"reddit-subreddit.html":      {url: "https://www.reddit.com/r/demo/", subs: map[string]string{"old.reddit.com": "reddit-subreddit.html"}},
	"reddit-thread.json":         {url: "https://www.reddit.com/r/demo/comments/abc123/x/", subs: map[string]string{"old.reddit.com": "reddit-thread.json"}},
	"rss-live.xml":               {url: "https://blog.example/feed.xml", noMatch: true},
	"shopify-product.json":       {url: "https://shop.example/products/demo-t-shirt", noMatch: true},
	"stackoverflow-answers.json": {url: "https://stackoverflow.com/questions/123456/x", subs: map[string]string{"api.stackexchange.com": "stackoverflow-answers.json"}},
	"stackoverflow.json":         {url: "https://stackoverflow.com/questions/123456/x", subs: map[string]string{"api.stackexchange.com": "stackoverflow.json"}},
	"substack-post-live.json":    {url: "https://demo.substack.com/p/capture", subs: map[string]string{"demo.substack.com/api/v1/posts/": "substack-post-live.json"}},
	"substack-post.json":         {url: "https://demo.substack.com/p/x", subs: map[string]string{"demo.substack.com/api/v1/posts/": "substack-post.json"}},
	"trustpilot.html":            {url: "https://www.trustpilot.com/review/acme.com"},
	"upwork_job.html":            {url: "https://www.upwork.com/jobs/senior-go-scraper~01a2b3c4"},
	"wikipedia.html":             {url: "https://en.wikipedia.org/wiki/Go_(programming_language)"},
	"woo-product-dom.html":       {url: "https://northwind.example/product/x", noMatch: true},
	"woo-product-live.html":      {url: "https://shop.example/product/capture", noMatch: true},
	"woo-product.html":           {url: "https://anyhost.example/product/merino-beanie", noMatch: true},
	"youtube-oembed.json":        {url: "https://www.youtube.com/watch?v=dQw4w9WgXcQ", subs: map[string]string{"youtube.com/oembed": "youtube-oembed.json"}},
	"youtube-watch.html":         {url: "https://www.youtube.com/watch?v=dQw4w9WgXcQ", subs: map[string]string{"youtube.com/oembed": "youtube-oembed.json"}},
}

func fixtureStatus(dir, file string) int {
	switch file {
	case "challenge-akamai.html":
		return 403
	case "login-wall.html":
		return 401
	case "unavailable.html":
		return 503
	}
	if dir == "challenge" {
		return 403
	}
	return 200
}

// dispatchFixtures lists every http(s)-servable fixture: testdata/quality,
// challenge and clean at a generic URL, testdata/vertical at the page URL
// its own vertical test extracts it from.
func dispatchFixtures(t *testing.T) []dispatchFixture {
	t.Helper()
	var out []dispatchFixture
	for _, dir := range []string{"quality", "challenge", "clean"} {
		des, err := os.ReadDir(filepath.Join("..", "testdata", dir))
		if err != nil {
			t.Fatal(err)
		}
		for _, de := range des {
			if !strings.HasSuffix(de.Name(), ".html") {
				continue
			}
			out = append(out, dispatchFixture{name: dir + "/" + de.Name(), dir: dir, file: de.Name(),
				url: genericPage + de.Name(), status: fixtureStatus(dir, de.Name()), ct: "text/html"})
		}
	}
	des, err := os.ReadDir(filepath.Join("..", "testdata", "vertical"))
	if err != nil {
		t.Fatal(err)
	}
	for _, de := range des {
		if de.IsDir() {
			// Not a page fixture: verticalPages is keyed by file name. The one
			// directory today is schema/ (F-06's vertical.Schema goldens).
			continue
		}
		page, ok := verticalPages[de.Name()]
		if !ok {
			t.Fatalf("testdata/vertical/%s has no page URL in verticalPages — add it or the suite silently skips it", de.Name())
		}
		ct := "text/html"
		switch {
		case strings.HasSuffix(de.Name(), ".json"):
			ct = "application/json"
		case strings.HasSuffix(de.Name(), ".xml"):
			ct = "application/xml"
		}
		out = append(out, dispatchFixture{name: "vertical/" + de.Name(), dir: "vertical", file: de.Name(),
			url: page.url, status: 200, ct: ct, subs: page.subs})
	}
	return out
}

func TestProbe_DispatchAgreement(t *testing.T) {
	old := autoBrowser
	t.Cleanup(func() { autoBrowser = old })

	var strictB, jsonldOnlyB, browserEscalated, verticalAdvised, verticalProduced, apiAdvised int
	for _, fx := range dispatchFixtures(t) {
		t.Run(fx.name, func(t *testing.T) {
			body := fixture(t, fx.dir, fx.file)
			hdr := http.Header{"Content-Type": []string{fx.ct}}
			subs := map[string][]byte{}
			for key, file := range fx.subs {
				subs[key] = fixture(t, "vertical", file)
			}
			f := &agreementFetcher{page: fx.url, resp: fetch.FetchResponse{FinalURL: fx.url, StatusCode: fx.status, HTML: body, Headers: hdr}, subs: subs}
			db := probeDB(t)

			// Probe: recommendation.
			report, err := Probe(t.Context(), Deps{DB: db, Fetcher: f}, fx.url)
			if err != nil {
				t.Fatalf("Probe: %v", err)
			}
			rec := report.Recommendation
			rule5JSONLDOnly := rec.Strategy == "static" && !report.JS.Embedded && report.Islands.JSONLDBlocks > 0

			// Run: real dispatch (render auto, strict vertical auto), browser stubbed.
			calls := 0
			autoBrowser = func(context.Context, string, Options) (*fetch.FetchResponse, error) {
				calls++
				return nil, fetch.ErrNoBrowser
			}
			res, runErr := Run(t.Context(), Deps{DB: db, Fetcher: f}, fx.url, Options{Vertical: "auto"})
			ran := fmt.Sprintf("stub calls=%d err=%v result.Vertical=%q renderedEmpty=%v", calls, runErr, res.Vertical, res.Rendered == "")
			t.Logf("strategy=%s reason=%q rule5-jsonld-only=%v | Run: %s", rec.Strategy, rec.Reason, rule5JSONLDOnly, ran)
			if calls > 0 && rec.Strategy == "browser" {
				browserEscalated++
			}
			if res.Vertical != "" {
				verticalProduced++
			}
			if rec.Strategy == "vertical" {
				verticalAdvised++
			}
			if rec.Strategy == "api" {
				apiAdvised++
			}

			// strategy browser ⇒ (stub called ‖ challenge/quality error ‖ Rendered empty)
			if rec.Strategy == "browser" {
				var ce *fetch.ChallengeError
				var qe *clean.QualityError
				blocked := errors.As(runErr, &ce) || errors.As(runErr, &qe)
				if calls == 0 && !blocked && res.Rendered != "" {
					t.Fatalf("browser advised but Run needed no browser and produced a page: %s", ran)
				}
			}
			// strategy static/api/schema ⇒ stub not called ‖ (rule 5 fired via JSON-LD only AND Run produced a page without the browser).
			// fetchURL escalates on JSON-LD-only shells (ScoreJSRequired's embedded covers only NEXT_DATA/NUXT) where static provably suffices;
			// follow-up recorded by the integrator.
			if rec.Strategy == "static" || rec.Strategy == "api" || rec.Strategy == "schema" {
				if calls == 0 {
					strictB++
				} else if rule5JSONLDOnly && runErr == nil && res.Rendered != "" {
					jsonldOnlyB++
				} else {
					t.Fatalf("%s advised but Run escalated to the browser: %s", rec.Strategy, ran)
				}
			}
			// Result.Vertical != "" ⇔ strategy vertical (D4's iff, both directions).
			// (schema is unreachable here by construction: the temp DB is empty.)
			if res.Vertical != "" && rec.Strategy != "vertical" {
				t.Fatalf("Run dispatched vertical %q but probe advised %s (%s)", res.Vertical, rec.Strategy, rec.Reason)
			}
			if rec.Strategy == "vertical" && res.Vertical == "" {
				t.Fatalf("probe advised vertical (%s) but Run produced no vertical record: %s", rec.Reason, ran)
			}
			// strategy api ⇒ body classified JSON ‖ Rendered is json.Valid
			if rec.Strategy == "api" {
				if !strings.Contains(strings.ToLower(fx.ct), "json") && !json.Valid(body) && !json.Valid([]byte(res.Rendered)) {
					t.Fatalf("api advised but neither the body nor Rendered is JSON (ct %q): %s", fx.ct, ran)
				}
			}
		})
	}
	// Neither side of the ‖ may be dead, and the suite must have exercised the dispatches it exists for.
	t.Logf("guards: strictB=%d jsonldOnlyB=%d browserEscalated=%d verticalAdvised=%d verticalProduced=%d apiAdvised=%d", strictB, jsonldOnlyB, browserEscalated, verticalAdvised, verticalProduced, apiAdvised)
	if strictB == 0 || jsonldOnlyB == 0 {
		t.Errorf("assertion B is one-sided: strict branch hit %d, JSON-LD-only branch hit %d — both must be > 0", strictB, jsonldOnlyB)
	}
	if browserEscalated == 0 {
		t.Errorf("no browser-strategy fixture made Run call the browser stub — that arm of the browser agreement is vacuous")
	}
	if verticalProduced == 0 {
		t.Errorf("no fixture produced a vertical record through Run — the vertical agreement is vacuous")
	}
	if verticalAdvised != verticalProduced {
		t.Errorf("vertical agreement is one-sided: advised %d, produced %d — the per-fixture Fatalfs above should have named the fixture", verticalAdvised, verticalProduced)
	}
	if apiAdvised == 0 {
		t.Errorf("no fixture was advised api — the api assertion is vacuous")
	}
}
