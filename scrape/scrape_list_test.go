package scrape_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/scrape"
	"github.com/motherlodelab/magpie/selector"
	"github.com/motherlodelab/magpie/store"
)

// --- list-schema fixtures (catalog-A, 24 cards) ---

func catalogFixture(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile("../testdata/selector/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func catalogSchema(t *testing.T) *extract.Schema {
	t.Helper()
	sch, err := extract.ParseSchema([]byte(catalogFixture(t, "catalog-schema.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	return sch
}

// catalogTruth is the 24-item LLM record.
func catalogTruth() map[string]any {
	arr := make([]any, 24)
	for i := range arr {
		n := i + 1
		arr[i] = map[string]any{"title": "Widget " + itoa(n), "url": "/products/widget-" + itoa(n), "price": priceN(n)}
	}
	return map[string]any{"items": arr}
}

func itoa(n int) string { return strconv.Itoa(n) }

// priceN is the float the page text parses to (see catalogTable).
func priceN(n int) float64 {
	p, _ := strconv.ParseFloat(fmt.Sprintf("%.2f", float64(n)+19.99), 64) //nolint:errcheck // "%.2f" always parses
	return p
}

// pagesFetcher hands back ONE canned response (HTML + optional snapshots)
// for every URL — the pagination seam (Deps.Fetcher), since any action
// bypasses it through the unexported browser var.
type pagesFetcher struct {
	resp *fetch.FetchResponse
}

func (f *pagesFetcher) Fetch(context.Context, fetch.FetchRequest) (*fetch.FetchResponse, error) {
	return f.resp, nil
}
func (f *pagesFetcher) CanHandle(fetch.FetchRequest) bool { return true }
func (f *pagesFetcher) Close() error                      { return nil }

// seedCatalogDoc synthesizes the catalog-A item doc and caches it.
func seedCatalogDoc(t *testing.T, db *store.DB, sch *extract.Schema, host string) selector.SelectorDoc {
	t.Helper()
	html := catalogFixture(t, "catalog-A.html")
	samples := make([]selector.SynthSample, 3)
	for i := range samples {
		samples[i] = selector.SynthSample{URL: "https://" + host + "/", HTML: html, Truth: catalogTruth()}
	}
	doc, err := selector.Synthesize(context.Background(), samples, sch, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(doc) //nolint:errcheck // a struct of maps always marshals
	if err := db.PutSelectors(host, selector.SchemaHash(sch), string(raw), 3); err != nil {
		t.Fatal(err)
	}
	return doc
}

// TestRun_CacheHitListZeroCalls — US-7: a cache-hit list page yields its
// 24 records with zero LLM calls, Pages 1, and the page-level Record nil.
func TestRun_CacheHitListZeroCalls(t *testing.T) {
	db := openScrapeDB(t)
	sch := catalogSchema(t)
	seedCatalogDoc(t, db, sch, "catalog.example")
	html := catalogFixture(t, "catalog-A.html")
	fx := &fakeExtractor{script: catalogTruth()}
	deps := fakeDeps(db, fx, "")
	deps.Fetcher = &pagesFetcher{resp: &fetch.FetchResponse{URL: "https://catalog.example/", FinalURL: "https://catalog.example/", StatusCode: 200, HTML: []byte(html)}}
	res, err := scrape.Run(t.Context(), deps, "https://catalog.example/", scrape.Options{Schema: sch, Render: "static", UseCache: true})
	if err != nil {
		t.Fatal(err)
	}
	if !res.FromCache || fx.calls != 0 {
		t.Errorf("FromCache=%v LLM calls=%d, want true/0", res.FromCache, fx.calls)
	}
	if len(res.Records) != 24 || res.Pages != 1 || res.Record != nil {
		t.Errorf("Records=%d Pages=%d Record=%v, want 24/1/nil", len(res.Records), res.Pages, res.Record)
	}
	if res.Records[0]["title"] != "Widget 1" || res.Records[23]["url"] != "/products/widget-24" {
		t.Errorf("first/last items = %v / %v", res.Records[0], res.Records[23])
	}
}

// TestRun_ScrollSnapshotsDeduped — US-10: three cumulative snapshots
// (10/20/30 rows) → Pages 3, the 30 unique items after dedup.
func TestRun_ScrollSnapshotsDeduped(t *testing.T) {
	db := openScrapeDB(t)
	// A schema whose items are {title} with dedup_key title, over a page
	// that grows a row per snapshot.
	sch, err := extract.ParseSchema([]byte(`
type: object
required: [rows]
properties:
  rows:
    type: array
    x-magpie:
      dedup_key: title
    items:
      type: object
      required: [title]
      properties:
        title: {type: string}
`))
	if err != nil {
		t.Fatal(err)
	}
	page := func(n int) string {
		var b strings.Builder
		b.WriteString(`<html><body><ul id="rows">`)
		for i := 1; i <= n; i++ {
			b.WriteString(`<li class="row"><h2>row ` + itoa(i) + `</h2></li>`)
		}
		b.WriteString(`</ul></body></html>`)
		return b.String()
	}
	truth := func(n int) map[string]any {
		arr := make([]any, n)
		for i := range arr {
			arr[i] = map[string]any{"title": "row " + itoa(i+1)}
		}
		return map[string]any{"rows": arr}
	}
	samples := make([]selector.SynthSample, 3)
	for i := range samples {
		samples[i] = selector.SynthSample{URL: "https://scroll.example/", HTML: page(30), Truth: truth(30)}
	}
	doc, err := selector.Synthesize(context.Background(), samples, sch, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if doc.Item == nil {
		t.Fatal("no item block for the scroll schema")
	}
	raw, _ := json.Marshal(doc) //nolint:errcheck // a struct of maps always marshals
	if err := db.PutSelectors("scroll.example", selector.SchemaHash(sch), string(raw), 3); err != nil {
		t.Fatal(err)
	}
	resp := &fetch.FetchResponse{URL: "https://scroll.example/", FinalURL: "https://scroll.example/", StatusCode: 200, HTML: []byte(page(30)),
		Pages: []fetch.PageSnapshot{
			{URL: "https://scroll.example/", HTML: []byte(page(10))},
			{URL: "https://scroll.example/", HTML: []byte(page(20))},
			{URL: "https://scroll.example/", HTML: []byte(page(30))},
		}}
	fx := &fakeExtractor{script: truth(30)}
	deps := fakeDeps(db, fx, "")
	deps.Fetcher = &pagesFetcher{resp: resp}
	res, err := scrape.Run(t.Context(), deps, "https://scroll.example/", scrape.Options{Schema: sch, Render: "static", UseCache: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Pages != 3 {
		t.Errorf("Pages = %d, want 3", res.Pages)
	}
	if len(res.Records) != 30 {
		t.Fatalf("Records = %d, want the 30 unique rows (10+20+30 = 60 before dedup)", len(res.Records))
	}
	seen := map[string]bool{}
	for _, r := range res.Records {
		seen[r["title"].(string)] = true //nolint:forcetypeassert // fixture shape
	}
	if len(seen) != 30 {
		t.Errorf("%d distinct titles, want 30", len(seen))
	}
}

// TestRun_NonListEnvelopeUnchanged — US-7: a scalar schema leaves Records
// nil and Pages 0, and the envelope marshals without either key.
func TestRun_NonListEnvelopeUnchanged(t *testing.T) {
	sch, err := extract.ParseSchema([]byte(`{"type":"object","properties":{"title":{"type":"string"}},"required":["title"]}`))
	if err != nil {
		t.Fatal(err)
	}
	db := openScrapeDB(t)
	html := `<html><body><h1>Plain Page</h1><p>` + strings.Repeat("honest descriptive prose ", 20) + `</p></body></html>`
	fx := &fakeExtractor{script: map[string]any{"title": "Plain Page"}}
	deps := fakeDeps(db, fx, "k")
	deps.Fetcher = &pagesFetcher{resp: &fetch.FetchResponse{URL: "https://plain.example/", FinalURL: "https://plain.example/", StatusCode: 200, HTML: []byte(html)}}
	res, err := scrape.Run(t.Context(), deps, "https://plain.example/", scrape.Options{Schema: sch, Render: "static"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Records != nil || res.Pages != 0 {
		t.Errorf("scalar run: Records=%v Pages=%d, want nil/0", res.Records, res.Pages)
	}
	b, _ := json.Marshal(res) //nolint:errcheck // a Result always marshals
	if strings.Contains(string(b), `"records"`) || strings.Contains(string(b), `"pages"`) {
		t.Errorf("scalar envelope carries list keys: %s", b)
	}
	if res.Record["title"] != "Plain Page" {
		t.Errorf("Record = %v", res.Record)
	}
}

// TestValidate_PaginateStaticRejected — US-8: render=static with either
// pagination verb is refused by the EXISTING actions arm, with its exact
// message (no new arm) — and 0 fetches.
func TestValidate_PaginateStaticRejected(t *testing.T) {
	const want = "scrape: actions require browser rendering (render auto|browser, not static)"
	for _, act := range []string{"paginate .next", "scroll-until-stable"} {
		err := scrape.ValidateOptions(scrape.Options{Render: "static", Actions: []string{act}})
		var oe *scrape.OptionsError
		if !errors.As(err, &oe) || err.Error() != want {
			t.Errorf("%s: err = %v, want exactly %q", act, err, want)
		}
	}
	var hits int
	db := openScrapeDB(t)
	_, err := scrape.Run(t.Context(), scrape.Deps{DB: db, Fetcher: &countingFetcher{n: &hits}}, "https://x.example/", scrape.Options{Render: "static", Actions: []string{"paginate .next"}})
	if err == nil || err.Error() != want || hits != 0 {
		t.Errorf("Run: err=%v hits=%d, want the static rejection with 0 fetches", err, hits)
	}
}

type countingFetcher struct{ n *int }

func (f *countingFetcher) Fetch(context.Context, fetch.FetchRequest) (*fetch.FetchResponse, error) {
	*f.n++
	return nil, errors.New("unreachable")
}
func (f *countingFetcher) CanHandle(fetch.FetchRequest) bool { return true }
func (f *countingFetcher) Close() error                      { return nil }
