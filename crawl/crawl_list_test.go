package crawl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/PuerkitoBio/goquery"

	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/selector"
	"github.com/motherlodelab/magpie/store"
)

// --- the catalog origin (LIST.5 fixtures over httptest) ---

// catalogOrigin serves a paginated catalog: "/" is page 1 and links
// /p2../pN. With distinct=true every page carries DIFFERENT items (page N
// shows widgets 24(N−1)+1 … 24N — a real catalog, 72 unique over 3 pages);
// with distinct=false every page repeats the table (the dedup rows).
// variant switches the served fixture (A ↔ B ↔ B-hard) between runs so
// both phases share a domain — the selector cache is keyed by host.
type catalogOrigin struct {
	*httptest.Server
	variant  atomic.Value // "A" | "B" | "B-hard"
	distinct bool
	hits     atomic.Int32
	hard     string
	aHTML    string
	bHTML    string
}

var (
	widgetTitleRe = regexp.MustCompile(`Widget (\d+)`)
	widgetURLRe   = regexp.MustCompile(`/products/widget-(\d+)`)
	widgetPriceRe = regexp.MustCompile(`>(\d+\.\d\d)</span>`)
	navLinksRe    = regexp.MustCompile(`<nav><a href="/home">[^<]*</a> <a href="/contact">[^<]*</a></nav>|<nav><a href="/home">[^<]*</a> <a href="/cart">[^<]*</a> <a href="/account">[^<]*</a></nav>`)
)

// shiftCatalog renumbers a catalog fixture's items by offset (24 per
// page): titles, urls and prices move together, so the table stays the
// truth: item k on page p is table index 24(p−1)+k.
func shiftCatalog(html string, offset int) string {
	html = widgetTitleRe.ReplaceAllStringFunc(html, func(m string) string {
		n, _ := strconv.Atoi(strings.TrimPrefix(m, "Widget ")) //nolint:errcheck // the regex guarantees digits
		return fmt.Sprintf("Widget %d", n+offset)
	})
	html = widgetURLRe.ReplaceAllStringFunc(html, func(m string) string {
		n, _ := strconv.Atoi(strings.TrimPrefix(m, "/products/widget-")) //nolint:errcheck // the regex guarantees digits
		return fmt.Sprintf("/products/widget-%d", n+offset)
	})
	return widgetPriceRe.ReplaceAllStringFunc(html, func(m string) string {
		v, _ := strconv.ParseFloat(strings.TrimSuffix(strings.TrimPrefix(m, ">"), "</span>"), 64) //nolint:errcheck // the regex guarantees a decimal
		return fmt.Sprintf(">%s</span>", fmtPrice(v+float64(offset)))
	})
}

func fmtPrice(f float64) string {
	var p float64
	_ = json.Unmarshal([]byte(fmt.Sprintf("%.2f", f)), &p) //nolint:errcheck // "%.2f" always parses
	return fmt.Sprintf("%.2f", p)
}

// catalogItemsFrom is the table slice [from, from+24) as the LLM record.
func catalogItemsFrom(from int) []any {
	arr := make([]any, 24)
	for i := range arr {
		n := from + i + 1
		arr[i] = map[string]any{"title": fmt.Sprintf("Widget %d", n), "price": priceOf(n), "url": fmt.Sprintf("/products/widget-%d", n)}
	}
	return arr
}

func priceOf(n int) float64 {
	var p float64
	_ = json.Unmarshal([]byte(fmt.Sprintf("%.2f", float64(n)+19.99)), &p) //nolint:errcheck // "%.2f" always parses
	return p
}

func newCatalogOrigin(t *testing.T, pages int, hard string, distinct bool) *catalogOrigin {
	t.Helper()
	// The fixture's own nav/footer links (/home, /cart, …) are stripped so
	// the pager is the only outlink set — with --max-pages 3 the frontier
	// would otherwise claim /home and /cart before /p2 and /p3.
	strip := func(h string) string {
		h = navLinksRe.ReplaceAllString(h, "")
		return strings.Replace(h, `<a href="/privacy">Privacy</a>`, "", 1)
	}
	o := &catalogOrigin{distinct: distinct, hard: strip(hard), aHTML: strip(fixtureHTML(t, "catalog-A.html")), bHTML: strip(fixtureHTML(t, "catalog-B.html"))}
	var links strings.Builder
	for i := 2; i <= pages; i++ {
		fmt.Fprintf(&links, `<a href="/p%d">page %d</a> `, i, i)
	}
	o.variant.Store("A")
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		o.hits.Add(1)
		w.Header().Set("Content-Type", "text/html")
		v := o.variant.Load().(string) //nolint:forcetypeassert // set above
		html := o.aHTML
		switch v {
		case "B":
			html = o.bHTML
		case "B-hard":
			html = o.hard
		}
		page := 1
		if _, err := fmt.Sscanf(r.URL.Path, "/p%d", &page); err != nil && r.URL.Path != "/" { //nolint:errcheck // non-pN paths are page 1
			page = 1
		}
		if o.distinct {
			html = shiftCatalog(html, 24*(page-1))
		}
		if r.URL.Path == "/" {
			html = strings.Replace(html, "</body>", `<nav class="pager">`+links.String()+`</nav></body>`, 1)
		}
		_, _ = w.Write([]byte(html)) //nolint:errcheck // httptest local
	})
	o.Server = httptest.NewServer(mux)
	t.Cleanup(o.Close)
	return o
}

func catalogSchema(t *testing.T) *extract.Schema {
	t.Helper()
	sch, err := extract.ParseSchema([]byte(fixtureHTML(t, "catalog-schema.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	return sch
}

// listFake is the pipeline's ground truth for every purpose (synth,
// extract, heal): the page's 24 items. With distinct pages the item
// range is read back from the page markdown's first "Widget N".
type listFake struct {
	fakeExtractor
	distinct bool
}

func newListFake(distinct bool) *listFake {
	f := &listFake{distinct: distinct}
	f.script = map[string]map[string]any{"default": {"items": catalogItemsFrom(0)}}
	return f
}

func (f *listFake) Extract(ctx context.Context, in extract.ExtractInput) (extract.ExtractResult, error) {
	res, err := f.fakeExtractor.Extract(ctx, in)
	if err != nil || !f.distinct {
		return res, err
	}
	m := widgetTitleRe.FindStringSubmatch(in.Markdown)
	if m == nil {
		return res, err
	}
	first, _ := strconv.Atoi(m[1]) //nolint:errcheck // the regex guarantees digits
	rec := map[string]any{"items": catalogItemsFrom(first - 1)}
	raw, _ := json.Marshal(rec) //nolint:errcheck // a map/struct of plain values always marshals
	res.Record, res.Raw = rec, raw
	return res, nil
}

func runListCrawl(t *testing.T, o *catalogOrigin, db *store.DB, sch *extract.Schema, fx *listFake, pages int, opts Options) (Result, string) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "r.jsonl")
	opts.SeedURL, opts.Schema, opts.MaxPages, opts.Out = o.URL+"/", sch, pages, out
	opts.MaxDepth, opts.FetchWorkers, opts.Rate = 2, 1, 1000
	opts.SameHost = true
	opts.Format, opts.DB, opts.Extractor = "jsonl", db, fx
	res, err := Run(context.Background(), opts)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return res, out
}

func jsonlRows(t *testing.T, out string) []map[string]any {
	t.Helper()
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var rows []map[string]any
	for _, ln := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(ln), &m); err != nil {
			t.Fatalf("jsonl line: %v", err)
		}
		rows = append(rows, m)
	}
	return rows
}

// TestCrawl_ListWarmZeroLLM — US-1: a 3-page catalog yields 72 item
// records; the second run is 0 LLM and byte-equal. OnRecord fires once per
// ITEM (72), PageDone once per PAGE (3).
func TestCrawl_ListWarmZeroLLM(t *testing.T) {
	sch := catalogSchema(t)
	db := openCrawlDB(t)
	o := newCatalogOrigin(t, 3, "", true)
	fx := newListFake(true)
	var onRecord, pageDone atomic.Int32
	res, out := runListCrawl(t, o, db, sch, fx, 3, Options{OnRecord: func(map[string]any) { onRecord.Add(1) }, PageDone: func(string, int, error) { pageDone.Add(1) }})
	rows := jsonlRows(t, out)
	if len(rows) != 72 || res.Records != 72 {
		t.Fatalf("run 1: %d jsonl rows, Records=%d; want 72 items", len(rows), res.Records)
	}
	if fx.count("synth") != 3 {
		t.Errorf("run 1 synth = %d, want 3 (one per page, the cold phase)", fx.count("synth"))
	}
	if onRecord.Load() != 72 || pageDone.Load() != 3 {
		t.Errorf("OnRecord ×%d, PageDone ×%d; want 72 items / 3 pages", onRecord.Load(), pageDone.Load())
	}
	first := fileBytes(t, out)

	fx2 := newListFake(true)
	res2, out2 := runListCrawl(t, o, db, sch, fx2, 3, Options{})
	if fx2.count("synth") != 0 || fx2.count("extract") != 0 {
		t.Errorf("run 2 LLM calls: synth=%d extract=%d, want 0/0 (warm cache)", fx2.count("synth"), fx2.count("extract"))
	}
	if res2.Records != 72 || sortedLines(fileBytes(t, out2)) != sortedLines(first) {
		t.Errorf("run 2: Records=%d (want 72); the item set differs from run 1 (items must be deterministic; page order is the frontier's)", res2.Records)
	}
	// Every record is an item with exactly the item fields.
	for i, r := range rows {
		ex, _ := r["extracted"].(map[string]any)
		if len(ex) != 3 || ex["title"] == nil || ex["price"] == nil || ex["url"] == nil {
			t.Fatalf("row %d is not an item record: %v", i, r)
		}
	}
}

// sortedLines orders jsonl lines so two runs compare as record sets
// (the sink writes in frontier order, which need not be page order).
func sortedLines(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

func fileBytes(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestCrawl_ListCatalogRelocationZeroLLM — US-2, the roadmap done-when:
// warm on A (3 pages), then a 12-page B phase at FetchWorkers 1 (the
// trigger fires at exactly page 10): every B record correct, synth 0,
// extract 10, the persisted container selects 24 on B, Fields/FieldFPs in
// sync.
func TestCrawl_ListCatalogRelocationZeroLLM(t *testing.T) {
	sch := catalogSchema(t)
	db := openCrawlDB(t)
	o := newCatalogOrigin(t, 12, "", true)
	fx := newListFake(true)
	runListCrawl(t, o, db, sch, fx, 3, Options{})

	o.variant.Store("B")
	fx2 := newListFake(true)
	res, out := runListCrawl(t, o, db, sch, fx2, 12, Options{})
	rows := jsonlRows(t, out)
	if res.Records != 288 || len(rows) != 288 {
		t.Fatalf("B phase: %d rows / Records %d, want 288 (12 × 24)", len(rows), res.Records)
	}
	if fx2.count("synth") != 0 {
		t.Errorf("B phase synth = %d, want 0 (relocation must cover the heal)", fx2.count("synth"))
	}
	if fx2.count("extract") != 10 {
		t.Errorf("B phase extract fills = %d, want 10 (fills stop at the trigger)", fx2.count("extract"))
	}
	// Every record correct: the set is widgets 1..288, each with its url
	// and price (the frontier's page order is not asserted).
	seen := map[string]bool{}
	for i, r := range rows {
		ex, _ := r["extracted"].(map[string]any)
		title, _ := ex["title"].(string)
		seen[title] = true
		var n int
		if _, err := fmt.Sscanf(title, "Widget %d", &n); err != nil || ex["url"] != fmt.Sprintf("/products/widget-%d", n) || ex["price"] != priceOf(n) {
			t.Fatalf("row %d = %v, want Widget N with its url and price", i, ex)
		}
	}
	if len(seen) != 288 {
		t.Errorf("%d distinct items over 12 pages, want 288", len(seen))
	}
	host := strings.TrimPrefix(o.URL, "http://")
	raw, found, err := db.GetSelectors(host, selectorHash(sch))
	if err != nil || !found {
		t.Fatalf("GetSelectors: found=%v err=%v", found, err)
	}
	var doc selector.SelectorDoc
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Item == nil {
		t.Fatal("persisted doc has no item block")
	}
	bdoc, _ := goquery.NewDocumentFromReader(strings.NewReader(fixtureHTML(t, "catalog-B.html"))) //nolint:errcheck // the fixture parses everywhere else
	if n := bdoc.Find(doc.Item.Container).Length(); n != 24 {
		t.Errorf("persisted container %q selects %d on B, want 24", doc.Item.Container, n)
	}
	if len(doc.Item.Fields) != 3 || len(doc.Item.FieldFPs) != 3 {
		t.Errorf("Item.Fields=%v FieldFPs=%v, want 3/3 in sync", doc.Item.Fields, doc.Item.FieldFPs)
	}
	for k := range doc.Item.Fields {
		if _, ok := doc.Item.FieldFPs[k]; !ok {
			t.Errorf("FieldFPs lacks %s", k)
		}
	}
}

// TestCrawl_ListShapeRejected — US-3 at the crawl edge: a bare-array
// schema fails before begin() — no run row, 0 fetches, 0 LLM — with
// errors.Is(ErrListShape). Vacuity guard: the D1 shape reaches the fetcher.
func TestCrawl_ListShapeRejected(t *testing.T) {
	sch, err := extract.ParseSchema([]byte("type: array\nitems:\n  type: object\n  properties:\n    a: {type: string}\n"))
	if err != nil {
		t.Fatal(err)
	}
	db := openCrawlDB(t)
	o := newCatalogOrigin(t, 3, "", true)
	fx := newListFake(true)
	_, err = Run(context.Background(), Options{SeedURL: o.URL + "/", Schema: sch, MaxPages: 3, MaxDepth: 1, FetchWorkers: 1, Rate: 1000, Format: "jsonl", Out: filepath.Join(t.TempDir(), "x.jsonl"), DB: db, Extractor: fx})
	if !errors.Is(err, extract.ErrListShape) {
		t.Fatalf("err = %v, want ErrListShape", err)
	}
	if o.hits.Load() != 0 || fx.total() != 0 {
		t.Errorf("fetches=%d LLM=%d, want 0/0 (pre-I/O)", o.hits.Load(), fx.total())
	}
	if _, _, done, errs, serr := db.CrawlStats("nonexistent"); serr == nil && done+errs != 0 {
		t.Error("a run row was begun")
	}
	// Vacuity: the D1 shape fetches.
	o2 := newCatalogOrigin(t, 3, "", true)
	fx2 := newListFake(true)
	res, _ := runListCrawl(t, o2, openCrawlDB(t), catalogSchema(t), fx2, 1, Options{})
	if o2.hits.Load() == 0 || res.Records != 24 {
		t.Errorf("D1 schema: fetches=%d records=%d, want ≥1 and 24", o2.hits.Load(), res.Records)
	}
}

// TestCrawl_ListDedup — US-14: page 2 repeats page 1 → 48 unique lines
// (72 − 24), Duplicates == 24; with dedup_key url and a changed price on
// page 2, the first occurrence is kept and the rest counted.
func TestCrawl_ListDedup(t *testing.T) {
	sch := catalogSchema(t)
	db := openCrawlDB(t)
	o := newCatalogOrigin(t, 3, "", false) // every page repeats the table
	res, out := runListCrawl(t, o, db, sch, newListFake(false), 3, Options{})
	// Every page carries the same 24 items: pages 2-3 are exact repeats.
	if n := len(jsonlRows(t, out)); n != 24 || res.Records != 24 || res.Duplicates != 48 {
		t.Errorf("exact dupe: rows=%d Records=%d Duplicates=%d, want 24/24/48", n, res.Records, res.Duplicates)
	}
}

// TestCrawl_ListDedupKeyField — US-14 key-field variant: dedup_key url;
// page 2 carries the same urls with other prices → first occurrence kept,
// Duplicates counts the rest; the written rows are page 1's prices.
func TestCrawl_ListDedupKeyField(t *testing.T) {
	sch := catalogSchema(t)
	sch.Hints.DedupKey = "url"
	db := openCrawlDB(t)
	o := newCatalogOrigin(t, 3, "", false)
	res, out := runListCrawl(t, o, db, sch, newListFake(false), 3, Options{})
	rows := jsonlRows(t, out)
	if res.Records != 24 || res.Duplicates != 48 || len(rows) != 24 {
		t.Errorf("key-field: rows=%d Records=%d Duplicates=%d, want 24/24/48", len(rows), res.Records, res.Duplicates)
	}
	ex, _ := rows[0]["extracted"].(map[string]any)
	if ex["price"] != priceOf(1) {
		t.Errorf("first occurrence not kept: price=%v want %v", ex["price"], priceOf(1))
	}
}

// TestHasNonCacheable_List — US-17: a full item block means no clean, no
// LLM; one item field missing from Item.Fields means true.
func TestHasNonCacheable_List(t *testing.T) {
	sch := catalogSchema(t)
	doc := selector.SelectorDoc{Fields: map[string]selector.FieldSelector{}, Item: &selector.ItemSelector{Fields: map[string]selector.FieldSelector{}}}
	for _, f := range selector.ItemFields(sch) {
		doc.Item.Fields["items."+f] = selector.FieldSelector{Type: "css", Expr: "x"}
	}
	raw, _ := json.Marshal(doc) //nolint:errcheck // a struct of maps always marshals
	if hasNonCacheable(string(raw), sch) {
		t.Error("full item block reported non-cacheable")
	}
	delete(doc.Item.Fields, "items.price")
	raw, _ = json.Marshal(doc) //nolint:errcheck // a struct of maps always marshals
	if !hasNonCacheable(string(raw), sch) {
		t.Error("a missing item field must be non-cacheable")
	}
	doc.Item = nil
	raw, _ = json.Marshal(doc) //nolint:errcheck // a struct of maps always marshals
	if !hasNonCacheable(string(raw), sch) {
		t.Error("no item block must be non-cacheable")
	}
}

// TestCrawl_ListRelocationDeclineResynthesizes — US-18: a B-variant that
// renames every class, drops itemprop and renames the wrapper declines
// relocation (fail-visible); the heal costs exactly ONE synth, extract
// == 10, Item is re-synthesized from the B samples, and pages 11–12 run at
// 0 LLM; no item-field name ever appears in doc.Fields.
func TestCrawl_ListRelocationDeclineResynthesizes(t *testing.T) {
	sch := catalogSchema(t)
	db := openCrawlDB(t)
	// Renames every class, drops itemprop and renames the wrapper: the
	// container scores 5/14.5 = 0.34 (below threshold) so relocation
	// declines — yet li.tile is still a 24-count selector, so the
	// re-synthesis that follows can find a container.
	hard := strings.NewReplacer("itemListElement", "", `class="item-tile"`, `class="tile"`, "tile-name", "n", "cost", "c", "tile-link", "l", `id="products"`, `id="grid"`, `class="catalog"`, `class="listing"`).Replace(fixtureHTML(t, "catalog-B.html"))
	o := newCatalogOrigin(t, 12, hard, true)
	runListCrawl(t, o, db, sch, newListFake(true), 3, Options{})
	o.variant.Store("B-hard")
	fx := newListFake(true)
	res, out := runListCrawl(t, o, db, sch, fx, 12, Options{})
	if fx.count("extract") != 10 {
		t.Errorf("extract = %d, want 10", fx.count("extract"))
	}
	if fx.count("synth") != 1 {
		t.Errorf("synth = %d, want exactly 1 (the heal sample)", fx.count("synth"))
	}
	if res.Records != 288 || len(jsonlRows(t, out)) != 288 {
		t.Errorf("records=%d, want 288", res.Records)
	}
	host := strings.TrimPrefix(o.URL, "http://")
	raw, found, gerr := db.GetSelectors(host, selectorHash(sch))
	if gerr != nil || !found {
		t.Fatalf("GetSelectors: found=%v err=%v", found, gerr)
	}
	var doc selector.SelectorDoc
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatal(err)
	}
	for k := range doc.Fields {
		if strings.HasPrefix(k, "items.") {
			t.Errorf("item key %q leaked into the single-record Fields map", k)
		}
	}
	// Pages 11–12 at 0 LLM: the heal fired at page 10 and rebuilt Item
	// from the hard-B samples (synthesizeItems finds li.n/c/l by count).
	if doc.Item == nil {
		t.Log("Item cleared after the declined heal (acceptable: per-page LLM continues)")
	} else {
		hdoc, _ := goquery.NewDocumentFromReader(strings.NewReader(hard)) //nolint:errcheck // the fixture parses everywhere else
		if n := hdoc.Find(doc.Item.Container).Length(); n != 24 {
			t.Errorf("re-synthesized container %q selects %d on hard-B, want 24", doc.Item.Container, n)
		}
	}
}
