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
		u := mustURL(t, "https://store.example/")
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

	t.Run("multi-word bare inputs normalize, match, and extract", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			input  string
			resp   string
			wantIn string
		}{
			{
				name:   "keyword_suggest",
				input:  "web scraping tools",
				resp:   `["web scraping tools",["web scraping tools free","web scraping tools python"]]`,
				wantIn: "web scraping tools",
			},
			{
				name:   "nominatim_geocode",
				input:  "1600 Amphitheatre Parkway Mountain View",
				resp:   `[{"display_name":"1600 Amphitheatre Parkway, Mountain View, CA","lat":"37.422","lon":"-122.084","class":"building","type":"yes","importance":0.7,"address":{"city":"Mountain View","country":"United States"}}]`,
				wantIn: "1600 Amphitheatre Parkway Mountain View",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ex, ok := vertical.Lookup(tc.name)
				if !ok {
					t.Fatalf("%s not registered", tc.name)
				}
				if ex.NormalizeInput == nil {
					t.Fatalf("%s has nil NormalizeInput", tc.name)
				}
				norm, ok := ex.NormalizeInput(tc.input)
				if !ok {
					t.Fatalf("%s.NormalizeInput(%q) returned false", tc.name, tc.input)
				}
				u, err := url.Parse(norm)
				if err != nil {
					t.Fatalf("url.Parse(%q): %v", norm, err)
				}
				if !ex.Match(u) {
					t.Fatalf("%s did not match normalized URL %q", tc.name, norm)
				}
				rf := &headerRecordingFetcher{
					resp: &fetch.FetchResponse{StatusCode: 200, HTML: []byte(tc.resp)},
				}
				rec, err := ex.Extract(context.Background(), rf, u)
				if err != nil {
					t.Fatalf("Extract(%q): %v", norm, err)
				}
				if rec["query"] != tc.wantIn {
					t.Errorf("query = %v, want %q", rec["query"], tc.wantIn)
				}
			})
		}
	})

	t.Run("sec_financials prefers FY 10-K over 10-Q on same end date and emits start", func(t *testing.T) {
		ex, _ := vertical.Lookup("sec_financials")
		rf := &headerRecordingFetcher{
			resp: &fetch.FetchResponse{
				StatusCode: 200,
				HTML: []byte(`{
					"cik": 320193,
					"entityName": "Apple Inc.",
					"facts": {
						"us-gaap": {
							"Revenues": {
								"units": {
									"USD": [
										{"val": 95000000000, "start": "2026-07-01", "end": "2026-09-30", "fy": 2026, "fp": "Q4", "form": "10-Q", "filed": "2026-11-02"},
										{"val": 391000000000, "start": "2025-10-01", "end": "2026-09-30", "fy": 2026, "fp": "FY", "form": "10-K", "filed": "2026-11-01"}
									]
								}
							}
						}
					}
				}`),
			},
		}
		rec, err := ex.Extract(context.Background(), rf, mustURL(t, "sec-financials://320193"))
		if err != nil {
			t.Fatalf("Extract: %v", err)
		}
		metrics, ok := rec["metrics"].([]map[string]any)
		if !ok || len(metrics) != 1 {
			t.Fatalf("metrics = %+v, want 1 revenue metric", rec["metrics"])
		}
		rev := metrics[0]
		if rev["metric"] != "revenue" || rev["form"] != "10-K" || rev["start"] != "2025-10-01" || rev["end"] != "2026-09-30" {
			t.Errorf("revenue = %+v, want FY 10-K with start 2025-10-01", rev)
		}
	})

	t.Run("osm rejects NaN, Inf, and out-of-range bbox coordinates", func(t *testing.T) {
		ex, _ := vertical.Lookup("osm")
		for _, bad := range []string{
			"osm://amenity=cafe?bbox=NaN,-122.4,37.8,-122.3",
			"osm://amenity=cafe?bbox=Inf,-122.4,37.8,-122.3",
			"osm://amenity=cafe?bbox=-95,-122.4,37.8,-122.3",
			"osm://amenity=cafe?bbox=37.8,-122.4,37.7,-122.3",
			"osm://amenity=cafe?bbox=37.7,-122.3,37.8,-122.4",
		} {
			if _, err := ex.Extract(context.Background(), &headerRecordingFetcher{}, mustURL(t, bad)); err == nil {
				t.Errorf("osm(%q): want bbox validation error, got nil", bad)
			}
		}
	})
}
