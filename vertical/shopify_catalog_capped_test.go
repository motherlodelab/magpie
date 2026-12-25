package vertical_test

import (
	"testing"

	"github.com/motherlodelab/magpie/vertical"
)

// TestCatalog_CappedIsTruthful pins what "capped" means: only the
// --max-pages cap ending the walk — never a short or empty page, even
// when that page happens to land exactly on the cap (the review repro:
// a complete catalog reported as truncated).
func TestCatalog_CappedIsTruthful(t *testing.T) {
	cases := []struct {
		name          string
		products      int
		limit, maxPag int
		wantPages     int
		wantCapped    bool
		why           string
	}{
		{"short last page lands on the cap", 3, 2, 2, 2, false, "page 2 is short (1 of 2): complete, nothing may be said about more"},
		{"empty page lands on the cap", 3, 3, 2, 2, false, "page 1 full, page 2 empty: complete"},
		{"exactly at the cap", 4, 2, 2, 2, true, "two full pages, no third requested: more may exist"},
		{"cap with pages remaining", 10, 2, 2, 2, true, "the cap cut a 5-page catalog"},
		{"short page before the cap", 3, 2, 10, 2, false, "ended on page 2 of 10 allowed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newCatalogStore(t, shopifyProducts(tc.products))
			_, pages, capped, err := runCatalog(t, s, vertical.CatalogOptions{Limit: tc.limit, MaxPages: tc.maxPag})
			if err != nil {
				t.Fatalf("Catalog: %v", err)
			}
			if pages != tc.wantPages || capped != tc.wantCapped {
				t.Errorf("pages/capped = %d/%v, want %d/%v (%s)", pages, capped, tc.wantPages, tc.wantCapped, tc.why)
			}
			if n := s.hit("/products.json"); n != tc.wantPages {
				t.Errorf("catalog requests = %d, want %d (one per page fetched)", n, tc.wantPages)
			}
		})
	}
}
