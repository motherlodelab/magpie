package scrape

import (
	"context"
	"errors"
	"fmt"
	"net"
	"testing"

	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/crawl"
	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/recdiff"
	"github.com/motherlodelab/magpie/vertical"
)

// The one pipeline exit-code table. Every sentinel rides bare and
// %w-wrapped so errors.As/Is reach through the chain the CLI, the REST
// envelope and MCP all hand over. Codes are documented contract (README).
func TestExitCode_Table(t *testing.T) {
	t.Parallel()
	quality := &clean.QualityError{Issue: clean.IssueEmpty, URL: "http://x"}
	challenge := &fetch.ChallengeError{Vendor: "cloudflare", StatusCode: 403, URL: "https://x"}
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"nil", nil, 1},
		{"unknown", errors.New("boom"), 1},
		{"options bare", ValidateOptions(Options{Render: "nope"}), 2},
		{"options wrapped", fmt.Errorf("cli: %w", ValidateOptions(Options{PageFormat: "xml"})), 2},
		{"missing key bare", ErrMissingKey, 7},
		{"missing key wrapped", fmt.Errorf("scrape: provider openai: %w", ErrMissingKey), 7},
		{"heal no extractor bare", ErrHealNoExtractor, 7},
		{"heal no extractor wrapped", fmt.Errorf("cache heal: %w", ErrHealNoExtractor), 7},
		{"vertical missing key bare", vertical.ErrMissingKey, 7},
		{"vertical missing key wrapped", fmt.Errorf("vertical: fec: %w", vertical.ErrMissingKey), 7},
		{"oauth not configured", fmt.Errorf("cli: %w", extract.ErrOAuthNotConfigured), 7},
		{"oauth not signed in", fmt.Errorf("cli: %w", extract.ErrNotSignedIn), 7},
		{"oauth reauth", fmt.Errorf("cli: %w", extract.ErrOAuthReauth), 7},
		{"challenge bare", challenge, 8},
		{"challenge wrapped", fmt.Errorf("scrape: %w", challenge), 8},
		{"cost ceiling", fmt.Errorf("scrape: running 1 > max 0.5: %w", crawl.ErrCostCeiling), 6},
		{"quality bare", quality, 8},
		{"quality wrapped", fmt.Errorf("scrape: %w", quality), 8},
		{"not json bare", ErrNotJSON, 8},
		{"not json wrapped", fmt.Errorf("watch: %w", ErrNotJSON), 8},
		{"robots", fmt.Errorf("crawl: seed h: %w", crawl.ErrRobotsBlocked), 5},
		{"sitemap-only empty", fmt.Errorf("crawl: %w", crawl.ErrSitemapOnlyEmpty), 3},
		{"no catalog", fmt.Errorf("vertical: shopify: shop.example: %w", vertical.ErrNoCatalog), 3},
		{"heal too few bare", ErrHealTooFew, 3},
		{"heal too few wrapped", fmt.Errorf("cache heal: %w", ErrHealTooFew), 3},
		{"vertical mismatch", fmt.Errorf("scrape: vertical reddit: %w", vertical.ErrURLMismatch), 2},
		{"private address", fmt.Errorf("fetch: %w", fetch.ErrPrivateAddress), 2},
		{"dns lookup via ValidateURL", fetch.ValidateURL(t.Context(), "https://missing.invalid/", func(context.Context, string) ([]net.IP, error) {
			return nil, &net.DNSError{Err: "no such host", Name: "missing.invalid"}
		}, fetch.SSRFOptions{}), 2},
		{"proxy config", fmt.Errorf("fetch: proxy pool line 3: %w", fetch.ErrProxyConfig), 2},
		{"bad scope", fmt.Errorf("crawl: %w", crawl.ErrBadScope), 2},
		{"list shape", fmt.Errorf("crawl: %w", extract.ErrListShape), 2},
		{"invalid alert rule bare", recdiff.ErrInvalidAlertRule, 2},
		{"invalid alert rule wrapped", fmt.Errorf("diff: %w", recdiff.ErrInvalidAlertRule), 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := ExitCode(tc.err); got != tc.want {
				t.Errorf("ExitCode(%v) = %d, want %d", tc.err, got, tc.want)
			}
		})
	}
}

func TestExitCode_VisionUnsupported(t *testing.T) {
	t.Parallel()
	if got := ExitCode(extract.ErrVisionUnsupported); got != 2 {
		t.Errorf("ExitCode(ErrVisionUnsupported) = %d, want 2", got)
	}
	if got := ExitCode(fmt.Errorf("scrape: %w", extract.ErrVisionUnsupported)); got != 2 {
		t.Errorf("ExitCode(wrapped ErrVisionUnsupported) = %d, want 2", got)
	}
}
