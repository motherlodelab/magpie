package vertical_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/vertical"
)

// Shopify catalog fast path (Phase AA): vertical.Catalog walks
// /products.json?limit&page with the real StaticFetcher against a fixture
// store; records come from the same mapper the .js extractor uses.

// catalogStore is a fixture Shopify store: /products.json paginates by
// ?limit&page (Shopify semantics — an empty array past the last page),
// /products/{handle}.js serves a per-product payload. Every request is
// counted; fail, when set, may take over a /products.json response.
type catalogStore struct {
	srv      *httptest.Server
	products []map[string]any
	js       map[string]string // handle → .js payload
	fail     func(w http.ResponseWriter, r *http.Request, page int) bool

	mu   sync.Mutex
	hits []string
}

func (s *catalogStore) requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.hits...)
}

func (s *catalogStore) hit(path string) int {
	n := 0
	for _, u := range s.requests() {
		if strings.HasPrefix(u, path) {
			n++
		}
	}
	return n
}

func newCatalogStore(t *testing.T, products []map[string]any) *catalogStore {
	t.Helper()
	s := &catalogStore{products: products, js: map[string]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/products.json", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.hits = append(s.hits, r.URL.RequestURI())
		s.mu.Unlock()
		limit, lerr := strconv.Atoi(r.URL.Query().Get("limit"))
		page, perr := strconv.Atoi(r.URL.Query().Get("page"))
		if lerr != nil || perr != nil || limit < 1 || page < 1 {
			http.Error(w, "limit and page must be positive integers", http.StatusBadRequest)
			return
		}
		if s.fail != nil && s.fail(w, r, page) {
			return
		}
		start := (page - 1) * limit
		end := min(start+limit, len(s.products))
		if start > len(s.products) {
			start = len(s.products)
		}
		out := s.products[start:end]
		if out == nil {
			out = []map[string]any{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"products": out}) //nolint:errcheck // httptest local; client-side decode is what's under test
	})
	mux.HandleFunc("/products/", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.hits = append(s.hits, r.URL.RequestURI())
		s.mu.Unlock()
		handle := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/products/"), ".js")
		body, ok := s.js[handle]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body)) //nolint:errcheck // httptest local; short write unactionable
	})
	s.srv = httptest.NewServer(mux)
	t.Cleanup(s.srv.Close)
	return s
}

// shopifyProduct builds a /products.json-shaped product: variant prices are
// major-unit STRINGS ("19.99"), unlike the .js payload's integer cents.
func shopifyProduct(i int) map[string]any {
	return map[string]any{
		"id": i, "title": fmt.Sprintf("Product %d", i), "handle": fmt.Sprintf("product-%d", i),
		"vendor": "Demo Store", "product_type": "Apparel",
		"variants": []any{map[string]any{"id": i * 10, "price": fmt.Sprintf("%d.%02d", i, i%100)}},
		"images":   []any{map[string]any{"src": fmt.Sprintf("https://cdn.example/img%d.jpg", i)}},
	}
}

func shopifyProducts(n int) []map[string]any {
	out := make([]map[string]any, n)
	for i := range out {
		out[i] = shopifyProduct(i + 1)
	}
	return out
}

// runCatalog walks the fixture with the real StaticFetcher, collecting
// every emitted record; capped is Catalog's verdict on what ended the walk.
func runCatalog(t *testing.T, s *catalogStore, opts vertical.CatalogOptions) ([]map[string]any, int, bool, error) {
	t.Helper()
	f, err := fetch.NewStaticFetcher()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() }) //nolint:errcheck // end of test; close error unactionable
	var recs []map[string]any
	pages, capped, err := vertical.Catalog(context.Background(), f, mustURL(t, s.srv.URL), opts, func(r map[string]any) error {
		recs = append(recs, r)
		return nil
	})
	return recs, pages, capped, err
}

func TestCatalog_PaginationShortPage(t *testing.T) {
	s := newCatalogStore(t, shopifyProducts(3))
	recs, pages, capped, err := runCatalog(t, s, vertical.CatalogOptions{Limit: 2, MaxPages: 10})
	if err != nil {
		t.Fatalf("Catalog: %v", err)
	}
	if pages != 2 || len(recs) != 3 || capped {
		t.Errorf("pages/records/capped = %d/%d/%v, want 2/3/false (stop on the short page)", pages, len(recs), capped)
	}
	if n := s.hit("/products.json"); n != 2 {
		t.Errorf("catalog requests = %d, want exactly 2", n)
	}
	for i, want := range []string{"product-1", "product-2", "product-3"} {
		if got := recs[i]["url"]; got != s.srv.URL+"/products/"+want {
			t.Errorf("record %d url = %v, want handle %s", i, got, want)
		}
	}
}

func TestCatalog_MaxPagesCap(t *testing.T) {
	s := newCatalogStore(t, shopifyProducts(1000))
	recs, pages, capped, err := runCatalog(t, s, vertical.CatalogOptions{Limit: 250, MaxPages: 1})
	if err != nil {
		t.Fatalf("Catalog: %v", err)
	}
	if pages != 1 || len(recs) != 250 || !capped {
		t.Errorf("pages/records/capped = %d/%d/%v, want 1/250/true (the cap stops a full page)", pages, len(recs), capped)
	}
	if n := s.hit("/products.json"); n != 1 {
		t.Errorf("catalog requests = %d, want exactly 1", n)
	}
}

func TestCatalog_EmptyPageStops(t *testing.T) {
	s := newCatalogStore(t, shopifyProducts(3))
	recs, pages, capped, err := runCatalog(t, s, vertical.CatalogOptions{Limit: 3, MaxPages: 10})
	if err != nil {
		t.Fatalf("Catalog: %v", err)
	}
	// Page 1 is full (3 = limit), so page 2 is requested and comes back
	// empty: that — not the cap — is what ends the walk.
	if pages != 2 || len(recs) != 3 || capped {
		t.Errorf("pages/records/capped = %d/%d/%v, want 2/3/false (stop on the empty page)", pages, len(recs), capped)
	}
	if n := s.hit("/products.json"); n != 2 {
		t.Errorf("catalog requests = %d, want exactly 2", n)
	}
}

func TestCatalog_NoCatalog404(t *testing.T) {
	s := newCatalogStore(t, nil)
	s.fail = func(w http.ResponseWriter, r *http.Request, page int) bool {
		http.NotFound(w, r)
		return page == 1
	}
	_, pages, _, err := runCatalog(t, s, vertical.CatalogOptions{Limit: 250, MaxPages: 5})
	if !errors.Is(err, vertical.ErrNoCatalog) {
		t.Fatalf("err = %v, want ErrNoCatalog (errors.Is)", err)
	}
	if want := "vertical: shopify: " + mustURL(t, s.srv.URL).Host + ": vertical: store catalog unavailable"; err.Error() != want {
		t.Errorf("err = %q, want %q", err, want)
	}
	if pages != 0 {
		t.Errorf("pages = %d, want 0", pages)
	}
	if n := s.hit("/products.json"); n != 1 {
		t.Errorf("catalog requests = %d, want exactly 1 (no retry past a 404)", n)
	}
}

func TestCatalog_NoCatalogNonJSON(t *testing.T) {
	// A non-Shopify site (or a storefront that disabled the endpoint)
	// answers with an HTML page under 200: not a catalog.
	s := newCatalogStore(t, nil)
	s.fail = func(w http.ResponseWriter, r *http.Request, page int) bool {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html><body><h1>Welcome</h1></body></html>")) //nolint:errcheck // httptest local
		return page == 1
	}
	_, _, _, err := runCatalog(t, s, vertical.CatalogOptions{Limit: 250, MaxPages: 5})
	if !errors.Is(err, vertical.ErrNoCatalog) {
		t.Fatalf("err = %v, want ErrNoCatalog for a 200 HTML body on page 1", err)
	}
}

// TestCatalog_Page2TransportError — the guard for the NoCatalog pair: a
// failure AFTER page 1 is not "no catalog" (the catalog was read); the
// error surfaces as-is, and page 1's records were already emitted.
func TestCatalog_Page2TransportError(t *testing.T) {
	for name, fail := range map[string]func(w http.ResponseWriter, r *http.Request, page int) bool{
		"connection reset": func(w http.ResponseWriter, _ *http.Request, page int) bool {
			if page != 2 {
				return false
			}
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return false
			}
			_ = conn.Close() //nolint:errcheck // fixture teardown; close error unactionable
			return true
		},
		"HTTP 500": func(w http.ResponseWriter, _ *http.Request, page int) bool {
			if page != 2 {
				return false
			}
			http.Error(w, "boom", 500)
			return true
		},
	} {
		s := newCatalogStore(t, shopifyProducts(5))
		s.fail = fail
		recs, pages, _, err := runCatalog(t, s, vertical.CatalogOptions{Limit: 2, MaxPages: 10})
		if err == nil {
			t.Fatalf("%s: nil error, want the transport/status failure", name)
		}
		if errors.Is(err, vertical.ErrNoCatalog) {
			t.Errorf("%s: err = %v, want a plain error (page 2 is not ErrNoCatalog)", name, err)
		}
		if len(recs) != 2 || pages != 1 {
			t.Errorf("%s: records/pages before the failure = %d/%d, want 2/1 (streaming keeps them)", name, len(recs), pages)
		}
	}
}

// TestCatalog_StatusBeforeBody — the status is read before the body: a
// non-2xx page carrying a well-formed {"products":[]} is a failure, never
// a successfully truncated (or empty) catalog.
func TestCatalog_StatusBeforeBody(t *testing.T) {
	emptyCatalog := func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"products":[]}`)) //nolint:errcheck // httptest local
	}
	for name, tc := range map[string]struct {
		status int
		page   int
		noCat  bool
	}{
		"404 page 1": {status: http.StatusNotFound, page: 1, noCat: true},
		"429 page 1": {status: http.StatusTooManyRequests, page: 1},
		"503 page 1": {status: http.StatusServiceUnavailable, page: 1},
		"500 page 2": {status: http.StatusInternalServerError, page: 2},
	} {
		s := newCatalogStore(t, shopifyProducts(5))
		s.fail = func(w http.ResponseWriter, _ *http.Request, page int) bool {
			if page != tc.page {
				return false
			}
			w.WriteHeader(tc.status)
			emptyCatalog(w)
			return true
		}
		recs, pages, _, err := runCatalog(t, s, vertical.CatalogOptions{Limit: 2, MaxPages: 10})
		if err == nil {
			t.Fatalf("%s: nil error with HTTP %d and an empty-array body", name, tc.status)
		}
		if errors.Is(err, vertical.ErrNoCatalog) != tc.noCat {
			t.Errorf("%s: err = %v; errors.Is ErrNoCatalog = %v, want %v", name, err, errors.Is(err, vertical.ErrNoCatalog), tc.noCat)
		}
		if !tc.noCat && !strings.Contains(err.Error(), fmt.Sprintf("HTTP %d", tc.status)) {
			t.Errorf("%s: err = %q, want it to name HTTP %d", name, err, tc.status)
		}
		wantRecs, wantPages := 0, 0
		if tc.page == 2 {
			wantRecs, wantPages = 2, 1 // page 1's records were already emitted
		}
		if len(recs) != wantRecs || pages != wantPages {
			t.Errorf("%s: records/pages = %d/%d, want %d/%d", name, len(recs), pages, wantRecs, wantPages)
		}
	}
	// Guard: the same empty-array body under 200 is a legitimate last page —
	// the status, not the body, is what fails above.
	s := newCatalogStore(t, shopifyProducts(5))
	s.fail = func(w http.ResponseWriter, _ *http.Request, page int) bool {
		if page != 2 {
			return false
		}
		emptyCatalog(w)
		return true
	}
	if recs, pages, _, err := runCatalog(t, s, vertical.CatalogOptions{Limit: 2, MaxPages: 10}); err != nil || len(recs) != 2 || pages != 2 {
		t.Errorf("200 + empty array on page 2 = %d records/%d pages/%v, want 2/2/nil", len(recs), pages, err)
	}
}

func TestCatalog_LimitAbove250(t *testing.T) {
	s := newCatalogStore(t, shopifyProducts(3))
	_, _, _, err := runCatalog(t, s, vertical.CatalogOptions{Limit: 251, MaxPages: 5})
	if err == nil || err.Error() != "vertical: shopify: limit above Shopify's 250 per page" {
		t.Fatalf("err = %v, want the per-page ceiling error", err)
	}
	if n := len(s.requests()); n != 0 {
		t.Errorf("requests = %d, want 0 (the ceiling is checked before any fetch)", n)
	}
}

// TestCatalog_PriceCentsVsStringParity — the drift guard between the two
// record paths. The .js payload carries integer CENTS; /products.json
// carries major-unit STRINGS. One product served both ways must map to
// the same record, price included.
func TestCatalog_PriceCentsVsStringParity(t *testing.T) {
	s := newCatalogStore(t, []map[string]any{{
		"id": 632910392, "title": "Demo T-Shirt", "handle": "demo-t-shirt",
		"vendor": "Demo Store", "product_type": "Apparel",
		"variants": []any{map[string]any{"id": 1, "price": "19.99"}},
		"images": []any{
			map[string]any{"src": "https://cdn.example/img1.jpg"},
			map[string]any{"src": "https://cdn.example/img2.jpg"},
		},
	}})
	s.js["demo-t-shirt"] = `{"id":632910392,"title":"Demo T-Shirt","handle":"demo-t-shirt","vendor":"Demo Store",` +
		`"product_type":"Apparel","price":1999,"price_min":1999,"price_max":1999,` +
		`"images":[{"src":"https://cdn.example/img1.jpg"},{"src":"https://cdn.example/img2.jpg"}],"variants":[{"id":1,"price":1999}]}`

	catalogRecs, _, _, err := runCatalog(t, s, vertical.CatalogOptions{Limit: 250, MaxPages: 5})
	if err != nil {
		t.Fatalf("Catalog: %v", err)
	}
	if len(catalogRecs) != 1 {
		t.Fatalf("catalog records = %d, want 1", len(catalogRecs))
	}
	f, err := fetch.NewStaticFetcher()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() }) //nolint:errcheck // end of test; close error unactionable
	ex, _ := vertical.Lookup("shopify_product")
	jsRec, err := ex.Extract(context.Background(), f, mustURL(t, s.srv.URL+"/products/demo-t-shirt"))
	if err != nil {
		t.Fatalf(".js Extract: %v", err)
	}

	catalogPrice, okC := catalogRecs[0]["price"].(float64)
	jsPrice, okJ := jsRec["price"].(float64)
	if !okC || !okJ || math.Abs(catalogPrice-jsPrice) > 1e-9 || math.Abs(jsPrice-19.99) > 1e-9 {
		t.Fatalf("price .js = %v (%v), catalog = %v (%v); want both 19.99", jsRec["price"], okJ, catalogRecs[0]["price"], okC)
	}
	// Field-for-field: normalise the float (1999/100 is not exact in binary).
	jsRec["price"], catalogRecs[0]["price"] = 19.99, 19.99
	if !reflect.DeepEqual(catalogRecs[0], jsRec) {
		t.Errorf("catalog record %#v != .js record %#v", catalogRecs[0], jsRec)
	}
	if s.hit("/products/demo-t-shirt.js") != 1 || s.hit("/products.json") != 1 {
		t.Errorf("requests = %v, want exactly one .js and one catalog request", s.requests())
	}
}

func TestCatalog_PriceFallbacks(t *testing.T) {
	s := newCatalogStore(t, []map[string]any{
		// No variants: price_min is the fallback.
		{"handle": "min-only", "title": "Min Only", "price_min": "5.50"},
		// Neither: the key is omitted, never guessed.
		{"handle": "no-price", "title": "No Price"},
		// Variants present but with an unusable price: price_min still wins.
		{"handle": "bad-variant", "title": "Bad Variant", "variants": []any{map[string]any{"price": ""}}, "price_min": "7.00"},
	})
	recs, _, _, err := runCatalog(t, s, vertical.CatalogOptions{Limit: 250, MaxPages: 5})
	if err != nil {
		t.Fatalf("Catalog: %v", err)
	}
	for i, want := range []struct {
		handle string
		price  any // nil = key absent
	}{
		{"min-only", 5.5},
		{"no-price", nil},
		{"bad-variant", 7.0},
	} {
		got, has := recs[i]["price"]
		if want.price == nil {
			if has {
				t.Errorf("%s: price key present (%v), want absent", want.handle, got)
			}
		} else if !has || got.(float64) != want.price.(float64) {
			t.Errorf("%s: price = %v (%v), want %v", want.handle, got, has, want.price)
		}
		if _, has := recs[i]["currency"]; has {
			t.Errorf("%s: currency key present — never guessed", want.handle)
		}
	}
}

// TestCatalog_BulkRequestsPer250 — whole pages, zero per-product fetches.
//
// plan alias TestCatalog_500Products2Requests (horizon-1A-tests.md §3 Lane 1.1-B case 10): 500 is an exact multiple of limit 250, so the walk costs 3 requests.
// /products.json carries no total count and no next-link: a FULL page
// never proves the catalog ended, so the exact-multiple case pays one
// extra, empty request. 499 is the guard: its second page is short and
// the walk stops there with no third request.
//
// 0 LLM on both rows: Catalog's only collaborators are a Fetcher and the
// emit callback — there is no ExtractorFor seam to call — and the
// request log proves nothing but catalog pages was ever fetched.
func TestCatalog_BulkRequestsPer250(t *testing.T) {
	for _, tc := range []struct {
		products, wantRequests int
	}{
		{500, 3}, // 250 + 250 + the terminating empty page
		{499, 2}, // 250 + a short 249: stop, no third request
	} {
		s := newCatalogStore(t, shopifyProducts(tc.products))
		recs, pages, _, err := runCatalog(t, s, vertical.CatalogOptions{Limit: 250, MaxPages: 50})
		if err != nil {
			t.Fatalf("%d products: Catalog: %v", tc.products, err)
		}
		if len(recs) != tc.products || pages != tc.wantRequests {
			t.Errorf("%d products: records/pages = %d/%d, want %d/%d", tc.products, len(recs), pages, tc.products, tc.wantRequests)
		}
		if n := len(s.requests()); n != tc.wantRequests || s.hit("/products.json") != n {
			t.Errorf("%d products: requests = %v, want exactly %d catalog pages and nothing else", tc.products, s.requests(), tc.wantRequests)
		}
		for i, r := range recs {
			if r["url"] != s.srv.URL+"/products/"+fmt.Sprintf("product-%d", i+1) {
				t.Fatalf("%d products: record %d out of order or mis-shaped: %v", tc.products, i, r["url"])
			}
		}
	}
}

// TestCatalog_RejectsNonPositiveOptions — the shared validator both edges
// call: a zero/negative limit or page cap is refused before any fetch.
func TestCatalog_RejectsNonPositiveOptions(t *testing.T) {
	s := newCatalogStore(t, shopifyProducts(3))
	for name, opts := range map[string]vertical.CatalogOptions{
		"limit 0":      {Limit: 0, MaxPages: 5},
		"limit -1":     {Limit: -1, MaxPages: 5},
		"max-pages 0":  {Limit: 250, MaxPages: 0},
		"max-pages -3": {Limit: 250, MaxPages: -3},
	} {
		if _, _, _, err := runCatalog(t, s, opts); err == nil {
			t.Errorf("%s: nil error, want a validation failure", name)
		}
	}
	if n := len(s.requests()); n != 0 {
		t.Errorf("requests = %d, want 0", n)
	}
}
