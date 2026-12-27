package fetch

import (
	"context"
	"errors"
)

// EscalatingFetcher is the G.2 challenge escalation for extractors' own
// sub-fetches (verticals build their FetchRequest and can't see run
// options): the per-run proxy rides every request, and a typed
// ChallengeError gets exactly one browser attempt on the warm pool (CDP
// honored) — the typed error stays primary when the browser can't clear
// it, so launch noise never masks the vendor. One home for the rule both
// orchestrators (scrape, crawl) hand to vertical extractors.
type EscalatingFetcher struct {
	// Static is the non-browser fetcher (fetch.Fetcher or vertical.Fetcher
	// — anything with Fetch).
	Static interface {
		Fetch(context.Context, FetchRequest) (*FetchResponse, error)
	}
	CDP, Lang, Proxy string
	// Browser overrides the escalation (tests inject a fake); nil = a
	// pooled session honoring CDP/Lang/Proxy.
	Browser func(ctx context.Context, rawURL string) (*FetchResponse, error)
}

// Fetch serves req through Static, escalating a typed challenge once.
func (f *EscalatingFetcher) Fetch(ctx context.Context, req FetchRequest) (*FetchResponse, error) {
	req.Proxy = f.Proxy
	resp, err := f.Static.Fetch(ctx, req)
	if err == nil {
		return resp, nil
	}
	var ce *ChallengeError
	if !errors.As(err, &ce) {
		return nil, err
	}
	browser := f.Browser
	if browser == nil {
		browser = func(ctx context.Context, rawURL string) (*FetchResponse, error) {
			s := Session(f.CDP, f.Proxy)
			defer func() { _ = s.Close() }() //nolint:errcheck // teardown; failure unactionable
			return s.Fetch(ctx, FetchRequest{URL: rawURL, Lang: f.Lang})
		}
	}
	if bresp, berr := browser(ctx, req.URL); berr == nil {
		return bresp, nil
	}
	return nil, err
}
