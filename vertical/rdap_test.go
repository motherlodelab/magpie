package vertical_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/vertical"
)

func TestRDAPVertical_BootstrapAndParse(t *testing.T) {
	vertical.ResetRDAPCacheForTest(t)
	ex, ok := vertical.Lookup("rdap")
	if !ok {
		t.Fatal("rdap vertical not registered")
	}
	f := &fakeVerticalFetcher{bodies: map[string]fakeResp{
		"data.iana.org/rdap/dns.json":                 {body: verticalFixture(t, "rdap_bootstrap.json")},
		"rdap.verisign.com/com/v1/domain/example.com": {body: verticalFixture(t, "rdap_example.json")},
	}}

	rec, err := ex.Extract(t.Context(), f, mustURL(t, "https://example.com"))
	if err != nil {
		t.Fatalf("Extract(rdap): %v", err)
	}
	if rec["domain"] != "example.com" {
		t.Errorf("domain = %v, want example.com", rec["domain"])
	}
	if rec["handle"] != "2336799_DOMAIN_COM-VRSN" {
		t.Errorf("handle = %v", rec["handle"])
	}
	if rec["registrar"] != "RESERVED-Internet Assigned Numbers Authority" {
		t.Errorf("registrar = %v", rec["registrar"])
	}
	if rec["registered_at"] != "1995-08-14T04:00:00Z" || rec["expires_at"] != "2027-08-13T04:00:00Z" || rec["updated_at"] != "2026-08-14T07:01:34Z" {
		t.Errorf("dates = reg:%v exp:%v upd:%v", rec["registered_at"], rec["expires_at"], rec["updated_at"])
	}
	if rec["dnssec_signed"] != true {
		t.Errorf("dnssec_signed = %v, want true", rec["dnssec_signed"])
	}
	if !reflect.DeepEqual(rec["nameservers"], []string{"a.iana-servers.net", "b.iana-servers.net"}) {
		t.Errorf("nameservers = %v", rec["nameservers"])
	}
	if !reflect.DeepEqual(rec["status"], []string{"client delete prohibited", "client transfer prohibited"}) {
		t.Errorf("status = %v", rec["status"])
	}

	// Unknown TLD returns clear error (bootstrap is already cached).
	_, err = ex.Extract(t.Context(), f, mustURL(t, "rdap://example.unknowntld"))
	if err == nil || !strings.Contains(err.Error(), "no RDAP server for TLD") {
		t.Errorf("unknown TLD err = %v, want 'no RDAP server for TLD'", err)
	}
}
