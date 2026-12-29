package vertical_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/vertical"
)

type recordingFetcher struct {
	urls []string
	body []byte
}

func (r *recordingFetcher) Fetch(_ context.Context, req fetch.FetchRequest) (*fetch.FetchResponse, error) {
	r.urls = append(r.urls, req.URL)
	return &fetch.FetchResponse{URL: req.URL, FinalURL: req.URL, StatusCode: 200, HTML: r.body}, nil
}

func TestFECVertical_BYOKAndParse(t *testing.T) {
	ex, ok := vertical.Lookup("fec")
	if !ok {
		t.Fatal("fec vertical not registered")
	}

	// Unset MAGPIE_FEC_API_KEY -> hard error wrapping vertical.ErrMissingKey with 0 HTTP fetches.
	t.Setenv("MAGPIE_FEC_API_KEY", "")
	rf := &recordingFetcher{body: verticalFixture(t, "fec_candidate.json")}
	_, err := ex.Extract(t.Context(), rf, mustURL(t, "fec://P80001571"))
	if !errors.Is(err, vertical.ErrMissingKey) {
		t.Fatalf("unset key err = %v, want vertical.ErrMissingKey", err)
	}
	if !strings.Contains(err.Error(), "MAGPIE_FEC_API_KEY") {
		t.Errorf("err = %q, want MAGPIE_FEC_API_KEY named", err.Error())
	}
	if len(rf.urls) != 0 {
		t.Errorf("made %d HTTP fetches when key missing, want 0", len(rf.urls))
	}

	// Set MAGPIE_FEC_API_KEY -> passes api_key query param and parses candidate.
	t.Setenv("MAGPIE_FEC_API_KEY", "test-key")
	rec, err := ex.Extract(t.Context(), rf, mustURL(t, "fec://P80001571"))
	if err != nil {
		t.Fatalf("Extract(fec): %v", err)
	}
	if len(rf.urls) != 1 || !strings.Contains(rf.urls[0], "api_key=test-key") {
		t.Errorf("fetched URLs = %v, want api_key=test-key", rf.urls)
	}
	if strings.Contains(rec["source_url"].(string), "test-key") { //nolint:forcetypeassert // test assertion
		t.Errorf("source_url leaked api_key: %v", rec["source_url"])
	}
	if rec["id"] != "P80001571" || rec["entity_type"] != "candidate" || rec["party"] != "REP" || rec["office"] != "P" {
		t.Errorf("rec = %v", rec)
	}
	if rec["total_receipts"] != 385000000.5 {
		t.Errorf("total_receipts = %v, want 385000000.5", rec["total_receipts"])
	}
}
