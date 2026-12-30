package vertical_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/vertical"
)

type recordingFetcher struct {
	reqs   []fetch.FetchRequest
	bodies map[string][]byte
	status int
}

func (r *recordingFetcher) Fetch(_ context.Context, req fetch.FetchRequest) (*fetch.FetchResponse, error) {
	r.reqs = append(r.reqs, req)
	if r.status != 0 && r.status != 200 {
		return &fetch.FetchResponse{URL: req.URL, FinalURL: req.URL, StatusCode: r.status}, nil
	}
	var bestSubstr string
	var bestBody []byte
	for substr, body := range r.bodies {
		if strings.Contains(req.URL, substr) && len(substr) > len(bestSubstr) {
			bestSubstr = substr
			bestBody = body
		}
	}
	if bestSubstr != "" {
		return &fetch.FetchResponse{URL: req.URL, FinalURL: req.URL, StatusCode: 200, HTML: bestBody}, nil
	}
	return &fetch.FetchResponse{URL: req.URL, FinalURL: req.URL, StatusCode: 404}, nil
}

func TestFECVertical_BYOKAndParse(t *testing.T) {
	ex, ok := vertical.Lookup("fec")
	if !ok {
		t.Fatal("fec vertical not registered")
	}

	// Unset MAGPIE_FEC_API_KEY -> hard error wrapping vertical.ErrMissingKey with 0 HTTP fetches.
	t.Setenv("MAGPIE_FEC_API_KEY", "")
	rf := &recordingFetcher{bodies: map[string][]byte{
		"/candidate/P80001571/": verticalFixture(t, "fec_candidate.json"),
	}}
	_, err := ex.Extract(t.Context(), rf, mustURL(t, "fec://P80001571"))
	if !errors.Is(err, vertical.ErrMissingKey) {
		t.Fatalf("unset key err = %v, want vertical.ErrMissingKey", err)
	}
	if !strings.Contains(err.Error(), "MAGPIE_FEC_API_KEY") {
		t.Errorf("err = %q, want MAGPIE_FEC_API_KEY named", err.Error())
	}
	if len(rf.reqs) != 0 {
		t.Errorf("made %d HTTP fetches when key missing, want 0", len(rf.reqs))
	}

	// Set MAGPIE_FEC_API_KEY -> sends X-Api-Key header (never in URL), fetches /totals/ when profile omits totals.
	t.Setenv("MAGPIE_FEC_API_KEY", "secret-fec-key")
	rf2 := &recordingFetcher{bodies: map[string][]byte{
		"/candidate/P80001571/totals/": []byte(`{"results":[{"receipts":385000000.5,"disbursements":350000000.25,"cash_on_hand_end_period":35000000.25}]}`),
		"/candidate/P80001571/":        []byte(`{"results":[{"candidate_id":"P80001571","name":"TRUMP, DONALD J.","party":"REP","office":"P","state":"US","cycles":[2016,2020,2024]}]}`),
	}}
	rec, err := ex.Extract(t.Context(), rf2, mustURL(t, "fec://P80001571"))
	if err != nil {
		t.Fatalf("Extract(fec): %v", err)
	}
	if len(rf2.reqs) != 2 {
		t.Fatalf("requests = %d, want 2 (profile + totals)", len(rf2.reqs))
	}
	for _, req := range rf2.reqs {
		if strings.Contains(req.URL, "secret-fec-key") || strings.Contains(req.URL, "api_key=") {
			t.Errorf("request URL leaked api_key: %s", req.URL)
		}
		if !slices.Contains(req.Headers, "X-Api-Key: secret-fec-key") {
			t.Errorf("request %s missing X-Api-Key header: %v", req.URL, req.Headers)
		}
	}
	if strings.Contains(rec["source_url"].(string), "secret-fec-key") { //nolint:forcetypeassert // test assertion
		t.Errorf("source_url leaked api_key: %v", rec["source_url"])
	}
	if rec["id"] != "P80001571" || rec["entity_type"] != "candidate" || rec["party"] != "REP" || rec["office"] != "P" {
		t.Errorf("rec = %v", rec)
	}
	if rec["total_receipts"] != 385000000.5 || rec["total_disbursements"] != 350000000.25 || rec["cash_on_hand"] != 35000000.25 {
		t.Errorf("financial totals = %v", rec)
	}

	// Non-2xx error must never leak the API key.
	rfErr := &recordingFetcher{status: 500}
	_, err = ex.Extract(t.Context(), rfErr, mustURL(t, "fec://P80001571"))
	if err == nil {
		t.Fatal("expected error on HTTP 500")
	}
	if strings.Contains(err.Error(), "secret-fec-key") {
		t.Errorf("HTTP 500 error leaked API key: %v", err)
	}
}
