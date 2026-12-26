package scrape

// --suggest-api plumbing through Run. Package-internal: the forced-browser
// fetch (fetchBrowserChecked) is the stub seam — the browser path has no
// hermetic stand-in, and the flag's whole point is that it forces it.

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/fetch"
)

const suggestPageURL = "https://spa.example/app"

// suggestCaptures is the browser path's full drain: two JSON arrays the
// pattern `/api/items` matches only one of, and a non-2xx that ranks nowhere.
func suggestCaptures() []fetch.XHRCapture {
	return []fetch.XHRCapture{
		{URL: "https://spa.example/api/items", Status: 200, Body: `[{"id":1},{"id":2}]`},
		{URL: "https://spa.example/api/stock", Status: 200, Body: `[{"id":1}]`},
		{URL: "https://spa.example/api/session", Status: 404, Body: `{"gone":true}`},
	}
}

// stubForcedBrowser replaces fetchBrowserChecked for one test: every call
// is recorded with the Options it carried, and caps ride the response the
// way the rod path's drain would deliver them. Returns the call log.
func stubForcedBrowser(t *testing.T, caps []fetch.XHRCapture) *[]Options {
	t.Helper()
	return stubForcedBrowserPage(t, localSearchPage, caps)
}

// stubForcedBrowserPage is stubForcedBrowser with the rendered page chosen
// by the test.
func stubForcedBrowserPage(t *testing.T, html string, caps []fetch.XHRCapture) *[]Options {
	t.Helper()
	old := fetchBrowserChecked
	t.Cleanup(func() { fetchBrowserChecked = old })
	var seen []Options
	fetchBrowserChecked = func(_ context.Context, rawURL string, o Options) (*fetch.FetchResponse, error) {
		if rawURL != suggestPageURL {
			t.Errorf("forced browser fetched %q, want the target URL", rawURL)
		}
		seen = append(seen, o)
		return &fetch.FetchResponse{
			URL: rawURL, FinalURL: rawURL, StatusCode: 200,
			HTML: []byte(html), Headers: http.Header{}, XHR: caps,
		}, nil
	}
	return &seen
}

// staticForbidden is the Deps.Fetcher for runs that must never touch the
// static path (the flag alone forces the browser).
func staticForbidden(t *testing.T) Deps {
	t.Helper()
	return Deps{
		DB: localSearchDB(t),
		Fetcher: capturingFetcher{fn: func(_ context.Context, req fetch.FetchRequest) (*fetch.FetchResponse, error) {
			t.Errorf("static fetcher used for %s; the flag must force the browser path", req.URL)
			return nil, errors.New("static path must not run")
		}},
	}
}

func suggestionURLs(res Result) []string {
	var urls []string
	for _, s := range res.SuggestedEndpoints {
		urls = append(urls, s.URL)
	}
	return urls
}

// TestRun_SuggestOnly — the flag alone forces the browser path and fills
// SuggestedEndpoints from the full drain; Result.XHR stays nil (50 raw
// bodies in every output is not what anyone asked for — BB D3).
func TestRun_SuggestOnly(t *testing.T) {
	seen := stubForcedBrowser(t, suggestCaptures())
	res, err := Run(context.Background(), staticForbidden(t), suggestPageURL, Options{SuggestAPI: true})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(*seen) != 1 {
		t.Fatalf("forced browser called %d times, want exactly once (flag alone, render auto)", len(*seen))
	}
	if !(*seen)[0].SuggestAPI || (*seen)[0].Render != "" {
		t.Errorf("browser options = %+v, want SuggestAPI set on the auto render", (*seen)[0])
	}
	if res.XHR != nil {
		t.Errorf("XHR = %+v, want nil on a suggest-only run", res.XHR)
	}
	want := []string{"https://spa.example/api/items", "https://spa.example/api/stock"}
	if got := suggestionURLs(res); !reflect.DeepEqual(got, want) {
		t.Errorf("suggestions = %v, want %v (items outranks stock: more objects on equal points)", got, want)
	}
	if len(res.SuggestedEndpoints) != 2 || res.SuggestedEndpoints[0].Items != 2 {
		t.Errorf("suggestions = %+v, want the item counts off the drain", res.SuggestedEndpoints)
	}
}

// suggestThinShell is a rendered SPA that fails the quality gate: its
// catalog sits in a <template> and the visible text is one word, so Clean
// finds no main content and classifies the page empty (exit 8) — the
// blocked/thin page discovery exists for.
var suggestThinShell = `<html><head><title>Acme</title></head><body><div id="root"></div><noscript>Loading</noscript><template>` +
	strings.Repeat(`<option>lorem ipsum dolor sit amet consectetur adipiscing elit sed do eiusmod tempor</option>`, 6) +
	`</template></body></html>`

// TestRun_SuggestSurvivesQualityGate — a page that fails the quality gate
// (exit 8) must not discard the drain: discovery is for exactly those
// pages. The suggestions ride the Result returned alongside the
// QualityError; XHR stays nil (bodies are never dumped on an error path).
func TestRun_SuggestSurvivesQualityGate(t *testing.T) {
	stubForcedBrowserPage(t, suggestThinShell, suggestCaptures())
	res, err := Run(context.Background(), staticForbidden(t), suggestPageURL, Options{SuggestAPI: true})
	var qe *clean.QualityError
	if !errors.As(err, &qe) || qe.Issue != clean.IssueEmpty {
		t.Fatalf("Run err = %v, want the empty-page QualityError (exit 8)", err)
	}
	want := []string{"https://spa.example/api/items", "https://spa.example/api/stock"}
	if got := suggestionURLs(res); !reflect.DeepEqual(got, want) {
		t.Errorf("suggestions alongside the QualityError = %v, want %v", got, want)
	}
	if res.XHR != nil {
		t.Errorf("XHR = %+v, want nil on the error path", res.XHR)
	}
}

// TestRun_QualityGateWithoutSuggestFlag — the guard: the same thin page
// without the flag is the same QualityError with nothing attached.
func TestRun_QualityGateWithoutSuggestFlag(t *testing.T) {
	stubForcedBrowser(t, nil) // must not be called
	d := Deps{DB: localSearchDB(t), Fetcher: capturingFetcher{fn: func(_ context.Context, req fetch.FetchRequest) (*fetch.FetchResponse, error) {
		return &fetch.FetchResponse{URL: req.URL, FinalURL: req.URL, StatusCode: 200, HTML: []byte(suggestThinShell), Headers: http.Header{}}, nil
	}}}
	res, err := Run(context.Background(), d, suggestPageURL, Options{Render: "static"})
	var qe *clean.QualityError
	if !errors.As(err, &qe) || qe.Issue != clean.IssueEmpty {
		t.Fatalf("Run err = %v, want the empty-page QualityError", err)
	}
	if res.SuggestedEndpoints != nil {
		t.Errorf("SuggestedEndpoints = %+v, want nil without the flag", res.SuggestedEndpoints)
	}
}

// TestRun_SuggestWithCaptureXHR — combined run: xhr keeps meaning
// "pattern matches" (the collector drained everything), while the
// suggestions were computed over ALL captures.
func TestRun_SuggestWithCaptureXHR(t *testing.T) {
	seen := stubForcedBrowser(t, suggestCaptures())
	res, err := Run(context.Background(), staticForbidden(t), suggestPageURL,
		Options{SuggestAPI: true, CaptureXHR: []string{"/api/items"}})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(*seen) != 1 || len((*seen)[0].CaptureXHR) != 1 {
		t.Fatalf("browser calls = %+v, want one carrying the capture pattern", *seen)
	}
	if len(res.XHR) != 1 || res.XHR[0].URL != "https://spa.example/api/items" {
		t.Errorf("XHR = %+v, want exactly the pattern match", res.XHR)
	}
	want := []string{"https://spa.example/api/items", "https://spa.example/api/stock"}
	if got := suggestionURLs(res); !reflect.DeepEqual(got, want) {
		t.Errorf("suggestions = %v, want %v (computed over all captures, pattern or not)", got, want)
	}
}

// TestRun_SuggestPatternWithoutMatchLeavesXHRNil — a pattern that matches
// nothing: suggestions still rank, xhr stays nil (never an empty array).
func TestRun_SuggestPatternWithoutMatchLeavesXHRNil(t *testing.T) {
	stubForcedBrowser(t, suggestCaptures())
	res, err := Run(context.Background(), staticForbidden(t), suggestPageURL,
		Options{SuggestAPI: true, CaptureXHR: []string{"/nothing-matches/"}})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.XHR != nil {
		t.Errorf("XHR = %+v, want nil when the pattern matches nothing", res.XHR)
	}
	if len(res.SuggestedEndpoints) != 2 {
		t.Errorf("suggestions = %+v, want both arrays ranked", res.SuggestedEndpoints)
	}
}

// TestRun_NoSuggestFlag — neither flag: both fields stay nil and Result.XHR
// is the fetcher's slice, untouched (no copy, no filter) — today's
// behavior, pinned.
func TestRun_NoSuggestFlag(t *testing.T) {
	stubForcedBrowser(t, nil) // must not be called
	canned := []fetch.XHRCapture{{URL: "https://spa.example/api/items", Status: 200, Body: `[{"id":1}]`}}
	d := Deps{
		DB: localSearchDB(t),
		Fetcher: capturingFetcher{fn: func(_ context.Context, req fetch.FetchRequest) (*fetch.FetchResponse, error) {
			if req.SuggestAPI || len(req.CaptureXHR) != 0 {
				t.Errorf("static request = %+v, want neither capture flag set", req)
			}
			return &fetch.FetchResponse{
				URL: req.URL, FinalURL: req.URL, StatusCode: 200,
				HTML: []byte(localSearchPage), Headers: http.Header{}, XHR: canned,
			}, nil
		}},
	}
	res, err := Run(context.Background(), d, suggestPageURL, Options{Render: "static"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.SuggestedEndpoints != nil {
		t.Errorf("SuggestedEndpoints = %+v, want nil without the flag", res.SuggestedEndpoints)
	}
	if len(res.XHR) != len(canned) || &res.XHR[0] != &canned[0] {
		t.Errorf("XHR = %+v, want the fetcher's captures passed through untouched", res.XHR)
	}
}

// TestBrowserRequest_CarriesSuggestAPI — the rod path's FetchRequest carries
// both capture flags beside the static-path fields (fetchBrowser builds
// it; a dropped field here would silently capture nothing).
func TestBrowserRequest_CarriesSuggestAPI(t *testing.T) {
	req := browserRequest(suggestPageURL, Options{
		SuggestAPI: true, CaptureXHR: []string{"/api/items"}, Lang: "fr-CA",
		Headers: []string{"X-A: 1"}, Cookies: "a=b",
	})
	if !req.SuggestAPI || len(req.CaptureXHR) != 1 || req.URL != suggestPageURL ||
		req.Lang != "fr-CA" || len(req.Headers) != 1 || req.Cookies != "a=b" {
		t.Errorf("request = %+v, want SuggestAPI beside the existing browser-path fields", req)
	}
	if req := browserRequest(suggestPageURL, Options{}); req.SuggestAPI || req.CaptureXHR != nil {
		t.Errorf("request = %+v, want the flags off when unset", req)
	}
}

// TestFormatSuggestHints — the one renderer both error surfaces print
// (CLI stderr on exit 8, MCP scrape_url's error content): one line per
// suggestion, no trailing newline (the CLI adds it), the truncated tag as
// a lower bound, and "" when there is nothing to print.
func TestFormatSuggestHints(t *testing.T) {
	t.Parallel()
	got := FormatSuggestHints([]EndpointSuggestion{
		{URL: "https://x/api/items", Score: 6, Items: 12, Keys: []string{"id", "name"}},
		{URL: "https://x/api/big", Score: 7, Items: 40, Keys: []string{"id"}, Truncated: true},
	})
	want := "suggested_api: https://x/api/items  (score 6, items 12, keys: id,name)\n" +
		"suggested_api: https://x/api/big  (score 7, items ≥40 truncated, keys: id)"
	if got != want {
		t.Errorf("FormatSuggestHints = %q, want %q", got, want)
	}
	if FormatSuggestHints(nil) != "" || FormatSuggestHints([]EndpointSuggestion{}) != "" {
		t.Error("FormatSuggestHints(empty) is not \"\"")
	}
}
