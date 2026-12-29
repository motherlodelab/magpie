package vertical_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"github.com/motherlodelab/magpie/vertical"
)

func TestCTLogVertical_DedupeSubdomains(t *testing.T) {
	t.Parallel()
	ex, ok := vertical.Lookup("ct_log")
	if !ok {
		t.Fatal("ct_log vertical not registered")
	}
	f := &fakeVerticalFetcher{bodies: map[string]fakeResp{
		"crt.sh/?q=%25.example.com&output=json": {body: verticalFixture(t, "ct_log_example.json")},
	}}

	rec, err := ex.Extract(t.Context(), f, mustURL(t, "https://example.com"))
	if err != nil {
		t.Fatalf("Extract(ct_log): %v", err)
	}
	if rec["domain"] != "example.com" {
		t.Errorf("domain = %v", rec["domain"])
	}
	if rec["cert_count"] != 3 {
		t.Errorf("cert_count = %v, want 3", rec["cert_count"])
	}
	wantSubs := []string{"api.example.com", "example.com", "www.example.com"}
	if !reflect.DeepEqual(rec["subdomains"], wantSubs) {
		t.Errorf("subdomains = %v, want %v (unrelated.other.org must be filtered out)", rec["subdomains"], wantSubs)
	}
	if rec["earliest_not_before"] != "2025-01-01T00:00:00" || rec["latest_not_after"] != "2026-06-01T00:00:00" {
		t.Errorf("date range = %v .. %v", rec["earliest_not_before"], rec["latest_not_after"])
	}
	issuers, _ := rec["issuers"].([]string)
	if len(issuers) != 2 {
		t.Errorf("issuers = %v, want 2 deduped issuers", issuers)
	}

	// Verify 100-cert cap while preserving full cert_count.
	big := make([]map[string]any, 125)
	for i := range big {
		big[i] = map[string]any{
			"id":          i + 1,
			"common_name": fmt.Sprintf("s%d.example.com", i),
			"name_value":  fmt.Sprintf("s%d.example.com", i),
			"issuer_name": "Test CA",
			"not_before":  "2026-01-01T00:00:00",
			"not_after":   "2026-04-01T00:00:00",
		}
	}
	bigJSON, err := json.Marshal(big)
	if err != nil {
		t.Fatal(err)
	}
	fBig := &fakeVerticalFetcher{bodies: map[string]fakeResp{
		"crt.sh/?q=%25.example.com&output=json": {body: bigJSON},
	}}
	recBig, err := ex.Extract(t.Context(), fBig, mustURL(t, "ct://example.com"))
	if err != nil {
		t.Fatalf("Extract(ct_log big): %v", err)
	}
	if recBig["cert_count"] != 125 {
		t.Errorf("cert_count = %v, want 125", recBig["cert_count"])
	}
	certs, _ := recBig["certs"].([]map[string]any)
	if len(certs) != 100 {
		t.Errorf("len(certs) = %d, want 100 cap", len(certs))
	}
}
