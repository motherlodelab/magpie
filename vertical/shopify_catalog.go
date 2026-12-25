package vertical

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/motherlodelab/magpie/fetch"
)

// ErrNoCatalog marks a store with no readable catalog: /products.json
// answers 404 (catalog disabled, or not a Shopify store) or page 1 is not
// a catalog at all. Mapped to exit 3 (nothing to emit) — a transport
// failure or a broken page AFTER page 1 stays a plain error, because the
// catalog exists and the read failed.
var ErrNoCatalog = errors.New("vertical: store catalog unavailable")

// CatalogLimitMax is Shopify's per-page product ceiling — the CLI's
// --limit default and help read it here, so the three cannot drift.
const CatalogLimitMax = 250

// CatalogOptions configures one catalog walk. The library takes the values
// literally; ValidateCatalogOptions is the rule both edges share (the CLI
// applies the flag defaults, then calls it).
type CatalogOptions struct {
	Limit    int // products per page, 1..250
	MaxPages int // pages to fetch for the store, >= 1
}

// ValidateCatalogOptions rejects a limit above Shopify's per-page
// ceiling and non-positive values. Called at both edges — the CLI (exit 2
// via fail, after applying flag defaults) and Catalog (before its first
// request) — so the rule can't drift between them.
func ValidateCatalogOptions(o CatalogOptions) error {
	switch {
	case o.Limit > CatalogLimitMax:
		return fmt.Errorf("vertical: shopify: limit above Shopify's %d per page", CatalogLimitMax)
	case o.Limit <= 0:
		return fmt.Errorf("vertical: shopify: limit must be 1..%d, got %d", CatalogLimitMax, o.Limit)
	case o.MaxPages <= 0:
		return fmt.Errorf("vertical: shopify: max-pages must be positive, got %d", o.MaxPages)
	}
	return nil
}

// Catalog walks a Shopify store's /products.json (limit N, max 250 ×
// page P), emitting one record per product through emit as each page
// arrives — the shopify_product record shape, from the shared mapper.
// The callback keeps memory flat for very large stores and lets the
// caller write incrementally. Stops at the first short or empty page or
// after MaxPages pages; returns the pages fetched and whether the CAP —
// not a short or empty page — ended the walk (the operator's cue that the
// catalog may have more pages). A paginator is not an Extractor (one URL
// → one record), so it is a plain function and is never registered.
//
// ponytail: no pacing between pages — a page-per-request hammer is
// possible today; add it only if a store ever complains.
func Catalog(ctx context.Context, f Fetcher, store *url.URL, opts CatalogOptions, emit func(map[string]any) error) (pages int, capped bool, err error) {
	if err := ValidateCatalogOptions(opts); err != nil {
		return 0, false, err
	}
	for page := 1; page <= opts.MaxPages; page++ {
		products, err := catalogPage(ctx, f, store, opts.Limit, page)
		if err != nil {
			return page - 1, false, err
		}
		for _, p := range products {
			rec := shopifyProductRecord(p, store.Scheme, store.Host, str(p, "handle"), catalogPrice(p))
			if err := emit(rec); err != nil {
				return page, false, err
			}
		}
		if len(products) < opts.Limit {
			return page, false, nil // a short or empty page: the walk is complete
		}
	}
	return opts.MaxPages, true, nil // the cap ended it: more pages may exist
}

// catalogPage fetches and decodes one /products.json page. The status is
// read before the body — a non-2xx page carrying a well-formed empty
// catalog is a failure, never a truncated success. Only page 1 can mean
// "no catalog" (404, or a 2xx body that is not a catalog); every other
// failure — transport, status, a malformed later page — surfaces as-is.
func catalogPage(ctx context.Context, f Fetcher, store *url.URL, limit, page int) ([]map[string]any, error) {
	pageURL := store.Scheme + "://" + store.Host + "/products.json?" + url.Values{
		"limit": {strconv.Itoa(limit)}, "page": {strconv.Itoa(page)},
	}.Encode()
	resp, err := f.Fetch(ctx, fetch.FetchRequest{URL: pageURL})
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		if page == 1 && resp.StatusCode == http.StatusNotFound {
			return nil, fmt.Errorf("vertical: shopify: %s: %w", store.Host, ErrNoCatalog)
		}
		return nil, fmt.Errorf("vertical: GET %s: HTTP %d", pageURL, resp.StatusCode)
	}
	products, perr := parseCatalog(resp.HTML)
	if perr == nil {
		return products, nil
	}
	if page == 1 {
		return nil, fmt.Errorf("vertical: shopify: %s: %w", store.Host, ErrNoCatalog)
	}
	return nil, perr
}

// parseCatalog decodes a /products.json body: an object whose "products"
// is an array (possibly empty — an empty store still has a catalog).
func parseCatalog(body []byte) ([]map[string]any, error) {
	var payload struct {
		Products json.RawMessage `json:"products"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("vertical: GET /products.json: decode: %w", err)
	}
	var products []map[string]any
	if len(payload.Products) == 0 || json.Unmarshal(payload.Products, &products) != nil {
		return nil, errors.New("vertical: GET /products.json: payload has no products array")
	}
	return products, nil
}

// shopifyProductRecord builds THE Shopify product record from a product
// payload — one home for both paths (the .js extractor and the
// /products.json catalog walk), so they cannot drift. price is already in
// major units: each caller converts from its own payload's unit (cents for
// .js, strings for the catalog) or passes nil when none is known, and the
// key is then omitted.
// NOTE: neither payload carries a currency — that key is omitted too,
// never guessed.
func shopifyProductRecord(m map[string]any, scheme, host, handle string, price any) map[string]any {
	var images []any
	if raw, _ := m["images"].([]any); raw != nil {
		for _, im := range raw {
			if imM, _ := im.(map[string]any); imM != nil {
				if src := str(imM, "src"); src != "" {
					images = append(images, src)
				}
			}
		}
	}
	if images == nil {
		images = []any{}
	}
	rec := map[string]any{
		"title":  str(m, "title"),
		"vendor": str(m, "vendor"),
		"type":   str(m, "type", "product_type"),
		"images": images,
		"url":    scheme + "://" + host + "/products/" + handle,
	}
	if p, ok := price.(float64); ok {
		rec["price"] = p
	}
	return rec
}

// catalogPrice reads a /products.json product's price in major units.
// Unlike the .js payload (integer cents), storefront variant prices are
// formatted STRINGS ("24.99"): variants[0].price, else price_min, else
// nil — the record then omits the key (omission over guessing).
// ponytail: numeric variant prices are not interpreted (their unit is
// ambiguous); the storefront endpoint ships strings.
func catalogPrice(m map[string]any) any {
	if variants, _ := m["variants"].([]any); len(variants) > 0 {
		if p := parseMajorUnits(anyMap(variants[0])["price"]); p != nil {
			return p
		}
	}
	return parseMajorUnits(m["price_min"])
}

// parseMajorUnits parses a formatted price string; nil unless it is one.
func parseMajorUnits(v any) any {
	s, _ := v.(string)
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if s == "" || err != nil {
		return nil
	}
	return f
}
