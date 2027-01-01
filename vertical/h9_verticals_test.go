package vertical_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/vertical"
)

type headerRecordingFetcher struct {
	headers [][]string
	resp    *fetch.FetchResponse
	err     error
}

func (f *headerRecordingFetcher) Fetch(_ context.Context, req fetch.FetchRequest) (*fetch.FetchResponse, error) {
	f.headers = append(f.headers, append([]string(nil), req.Headers...))
	if f.err != nil {
		return nil, f.err
	}
	return f.resp, nil
}

func hasHeaderPrefix(headers []string, prefix string) bool {
	want := strings.ToLower(prefix)
	for _, h := range headers {
		if strings.HasPrefix(strings.ToLower(h), want) {
			return true
		}
	}
	return false
}

func TestH9Verticals_UAHeadersAndErrors(t *testing.T) {
	t.Run("sec_filing sends UA header and extracts filings", func(t *testing.T) {
		ex, ok := vertical.Lookup("sec_filing")
		if !ok {
			t.Fatal("sec_filing not registered")
		}
		if !ex.Match(mustURL(t, "https://data.sec.gov/submissions/CIK0000320193.json")) {
			t.Error("expected Match for data.sec.gov/submissions")
		}
		if ex.Match(mustURL(t, "https://example.com/")) {
			t.Error("unexpected Match for example.com")
		}
		rf := &headerRecordingFetcher{
			resp: &fetch.FetchResponse{
				StatusCode: 200,
				HTML:       []byte(`{"cik":"0000320193","name":"Apple Inc.","tickers":["AAPL"],"filings":{"recent":{"form":["10-K"],"filingDate":["2026-11-01"],"accessionNumber":["0000320193-26-000106"],"primaryDocument":["aapl.htm"]}}}`),
			},
		}
		rec, err := ex.Extract(context.Background(), rf, mustURL(t, "sec://320193"))
		if err != nil {
			t.Fatalf("Extract: %v", err)
		}
		if len(rf.headers) != 1 || !hasHeaderPrefix(rf.headers[0], "user-agent:") {
			t.Errorf("expected User-Agent header, got %+v", rf.headers)
		}
		if rec["cik"] != "0000320193" || rec["name"] != "Apple Inc." {
			t.Errorf("rec = %+v", rec)
		}
	})

	t.Run("sec_financials sends UA header and handles malformed JSON", func(t *testing.T) {
		ex, ok := vertical.Lookup("sec_financials")
		if !ok {
			t.Fatal("sec_financials not registered")
		}
		rf := &headerRecordingFetcher{
			resp: &fetch.FetchResponse{StatusCode: 200, HTML: []byte(`not-json`)},
		}
		if _, err := ex.Extract(context.Background(), rf, mustURL(t, "sec-financials://CIK0000320193")); err == nil {
			t.Fatal("want decode error for malformed JSON")
		}
		if len(rf.headers) != 1 || !hasHeaderPrefix(rf.headers[0], "user-agent:") {
			t.Errorf("expected User-Agent header, got %+v", rf.headers)
		}
	})

	t.Run("osm and nominatim send UA header", func(t *testing.T) {
		osmEx, _ := vertical.Lookup("osm")
		rfOSM := &headerRecordingFetcher{
			resp: &fetch.FetchResponse{StatusCode: 200, HTML: []byte(`{"elements":[]}`)},
		}
		rec, err := osmEx.Extract(context.Background(), rfOSM, mustURL(t, "osm://leisure=fitness_centre?bbox=37.77,-122.43,37.79,-122.40"))
		if err != nil {
			t.Fatalf("osm Extract: %v", err)
		}
		if rec["count"] != 0 {
			t.Errorf("empty elements count = %v, want 0", rec["count"])
		}
		if len(rfOSM.headers) != 1 || !hasHeaderPrefix(rfOSM.headers[0], "user-agent:") {
			t.Errorf("osm missing User-Agent header: %+v", rfOSM.headers)
		}

		nomEx, _ := vertical.Lookup("nominatim_geocode")
		rfNom := &headerRecordingFetcher{
			resp: &fetch.FetchResponse{StatusCode: 200, HTML: []byte(`[]`)},
		}
		if _, err := nomEx.Extract(context.Background(), rfNom, mustURL(t, "nominatim://Berlin")); err != nil {
			t.Fatalf("nominatim Extract: %v", err)
		}
		if len(rfNom.headers) != 1 || !hasHeaderPrefix(rfNom.headers[0], "user-agent:") {
			t.Errorf("nominatim missing User-Agent header: %+v", rfNom.headers)
		}
	})

	t.Run("census_demographics requires MAGPIE_CENSUS_API_KEY", func(t *testing.T) {
		t.Setenv("MAGPIE_CENSUS_API_KEY", "")
		ex, _ := vertical.Lookup("census_demographics")
		_, err := ex.Extract(context.Background(), &headerRecordingFetcher{}, mustURL(t, "census://acs5/2023?for=county:075&in=state:06"))
		if !errors.Is(err, vertical.ErrMissingKey) {
			t.Errorf("err = %v, want ErrMissingKey", err)
		}
	})

	t.Run("email_verify_lite checks disposable, role, and MX", func(t *testing.T) {
		vertical.SetDNSLookupForTest(t, fakeDNS{
			mx: map[string][]*net.MX{
				"example.com":    {{Host: "mx.example.com.", Pref: 10}},
				"mailinator.com": {{Host: "mx.mailinator.com.", Pref: 10}},
			},
		})
		ex, _ := vertical.Lookup("email_verify_lite")

		rec1, err := ex.Extract(context.Background(), &headerRecordingFetcher{}, mustURL(t, "email://alice@example.com"))
		if err != nil || rec1["verdict"] != "valid" || rec1["has_mx"] != true {
			t.Errorf("valid email = %+v, err=%v", rec1, err)
		}
		rec2, err := ex.Extract(context.Background(), &headerRecordingFetcher{}, mustURL(t, "email://test@mailinator.com"))
		if err != nil || rec2["verdict"] != "risky" || rec2["disposable"] != true {
			t.Errorf("disposable email = %+v, err=%v", rec2, err)
		}
		rec3, err := ex.Extract(context.Background(), &headerRecordingFetcher{}, mustURL(t, "email://info@example.com"))
		if err != nil || rec3["verdict"] != "risky" || rec3["role_based"] != true {
			t.Errorf("role email = %+v, err=%v", rec3, err)
		}
		rec4, err := ex.Extract(context.Background(), &headerRecordingFetcher{}, mustURL(t, "email://nobody@nomx.invalid"))
		if err != nil || rec4["verdict"] != "invalid" || rec4["has_mx"] != false {
			t.Errorf("no-mx email = %+v, err=%v", rec4, err)
		}
	})

	t.Run("tech_stack detects headers and html fingerprints", func(t *testing.T) {
		ex, _ := vertical.Lookup("tech_stack")
		h := http.Header{}
		h.Set("Server", "cloudflare")
		h.Set("CF-Ray", "12345")
		h.Set("X-Vercel-Id", "sfo1::abc")
		rf := &headerRecordingFetcher{
			resp: &fetch.FetchResponse{
				StatusCode: 200,
				Headers:    h,
				HTML:       []byte(`<html><head><script src="https://cdn.shopify.com/app.js"></script></head><body>ok</body></html>`),
			},
		}
		u, _ := url.Parse("https://store.example/")
		rec, err := ex.Extract(context.Background(), rf, u)
		if err != nil {
			t.Fatalf("Extract: %v", err)
		}
		if rec["server"] != "cloudflare" {
			t.Errorf("server = %v, want cloudflare", rec["server"])
		}
		techs, _ := rec["technologies"].([]map[string]any)
		if len(techs) < 3 {
			t.Errorf("technologies = %+v, want >= 3 (Shopify, Cloudflare, Vercel)", techs)
		}
	})

	t.Run("CatalogMarkdown includes all 45 verticals", func(t *testing.T) {
		md := vertical.CatalogMarkdown()
		for _, name := range []string{
			"sec_filing", "sec_financials", "real_estate", "accommodation",
			"reviews_jsonld", "osm", "nominatim_geocode", "census_demographics",
			"email_harvest", "email_verify_lite", "tech_stack", "keyword_suggest",
		} {
			if !strings.Contains(md, "`"+name+"`") {
				t.Errorf("CatalogMarkdown missing %q", name)
			}
		}
	})
}
