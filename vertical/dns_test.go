package vertical_test

import (
	"context"
	"errors"
	"net"
	"reflect"
	"testing"

	"github.com/motherlodelab/magpie/vertical"
)

type fakeDNS struct {
	ips   map[string][]net.IPAddr
	cname map[string]string
	mx    map[string][]*net.MX
	ns    map[string][]*net.NS
	txt   map[string][]string
}

func (f fakeDNS) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	if v, ok := f.ips[host]; ok {
		return v, nil
	}
	return nil, errors.New("no such host")
}

func (f fakeDNS) LookupCNAME(_ context.Context, host string) (string, error) {
	if v, ok := f.cname[host]; ok {
		return v, nil
	}
	return host + ".", nil
}

func (f fakeDNS) LookupMX(_ context.Context, name string) ([]*net.MX, error) {
	if v, ok := f.mx[name]; ok {
		return v, nil
	}
	return nil, errors.New("no mx")
}

func (f fakeDNS) LookupNS(_ context.Context, name string) ([]*net.NS, error) {
	if v, ok := f.ns[name]; ok {
		return v, nil
	}
	return nil, errors.New("no ns")
}

func (f fakeDNS) LookupTXT(_ context.Context, name string) ([]string, error) {
	if v, ok := f.txt[name]; ok {
		return v, nil
	}
	return nil, errors.New("no txt")
}

func TestDNSVertical_RecordsAndFlags(t *testing.T) {
	ex, ok := vertical.Lookup("dns")
	if !ok {
		t.Fatal("dns vertical not registered")
	}

	t.Run("with SPF and DMARC", func(t *testing.T) {
		vertical.SetDNSLookupForTest(t, fakeDNS{
			ips: map[string][]net.IPAddr{
				"example.com": {
					{IP: net.ParseIP("93.184.216.34")},
					{IP: net.ParseIP("2606:2800:220:1:248:1893:25c8:1946")},
				},
			},
			cname: map[string]string{"example.com": "alias.example.net."},
			mx: map[string][]*net.MX{
				"example.com": {{Host: "mail2.example.com.", Pref: 20}, {Host: "mail1.example.com.", Pref: 10}},
			},
			ns: map[string][]*net.NS{
				"example.com": {{Host: "b.iana-servers.net."}, {Host: "a.iana-servers.net."}},
			},
			txt: map[string][]string{
				"example.com":        {"v=spf1 include:_spf.example.com ~all", "google-site-verification=abc"},
				"_dmarc.example.com": {"v=DMARC1; p=reject; rua=mailto:dmarc@example.com"},
			},
		})
		rec, err := ex.Extract(t.Context(), nil, mustURL(t, "https://example.com"))
		if err != nil {
			t.Fatalf("Extract(dns): %v", err)
		}
		if rec["domain"] != "example.com" {
			t.Errorf("domain = %v, want example.com", rec["domain"])
		}
		if !reflect.DeepEqual(rec["a"], []string{"93.184.216.34"}) {
			t.Errorf("a = %v", rec["a"])
		}
		if !reflect.DeepEqual(rec["aaaa"], []string{"2606:2800:220:1:248:1893:25c8:1946"}) {
			t.Errorf("aaaa = %v", rec["aaaa"])
		}
		if rec["cname"] != "alias.example.net" {
			t.Errorf("cname = %v, want alias.example.net", rec["cname"])
		}
		if !reflect.DeepEqual(rec["ns"], []string{"a.iana-servers.net", "b.iana-servers.net"}) {
			t.Errorf("ns = %v", rec["ns"])
		}
		if rec["has_spf"] != true || rec["has_dmarc"] != true {
			t.Errorf("has_spf=%v has_dmarc=%v, want both true", rec["has_spf"], rec["has_dmarc"])
		}
		mx, _ := rec["mx"].([]map[string]any)
		if len(mx) != 2 || mx[0]["host"] != "mail1.example.com" || mx[0]["pref"] != 10 {
			t.Errorf("mx = %v, want sorted by pref", mx)
		}
	})

	t.Run("without SPF and DMARC", func(t *testing.T) {
		vertical.SetDNSLookupForTest(t, fakeDNS{
			ips: map[string][]net.IPAddr{"plain.example": {{IP: net.ParseIP("192.0.2.1")}}},
			txt: map[string][]string{"plain.example": {"just-a-note"}},
		})
		rec, err := ex.Extract(t.Context(), nil, mustURL(t, "dns://plain.example"))
		if err != nil {
			t.Fatalf("Extract(dns): %v", err)
		}
		if rec["has_spf"] != false || rec["has_dmarc"] != false {
			t.Errorf("has_spf=%v has_dmarc=%v, want both false", rec["has_spf"], rec["has_dmarc"])
		}
		if _, hasCname := rec["cname"]; hasCname {
			t.Errorf("cname should be omitted when equal to domain, got %v", rec["cname"])
		}
	})
}
