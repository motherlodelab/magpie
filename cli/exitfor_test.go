package cli

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/config"
	"github.com/motherlodelab/magpie/crawl"
	"github.com/motherlodelab/magpie/embed"
	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/recdiff"
	"github.com/motherlodelab/magpie/registry"
	"github.com/motherlodelab/magpie/scrape"
	"github.com/motherlodelab/magpie/selector"
	"github.com/motherlodelab/magpie/session"
	"github.com/motherlodelab/magpie/store"
	msync "github.com/motherlodelab/magpie/sync"
	"github.com/motherlodelab/magpie/vertical"
)

// Table over the single exit-code map (exitCode — pure, no printing).
// Codes here are API surface for scripts; the httpd smokes
// (TestScrape_Exit8, TestMissingKeyExit7, TestScrape_BadRenderExit2,
// crawl exits 3-6 in cmd_test.go) prove the same codes end-to-end.
func TestExitCode(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want int
	}{
		{"unknown error", errors.New("boom"), 1},
		{"validation", scrape.ValidateOptions(scrape.Options{Render: "nope"}), 2},
		{"validation wrapped", fmt.Errorf("scrape: %w", scrape.ValidateOptions(scrape.Options{PageFormat: "xml"})), 2},
		{"missing key", fmt.Errorf("scrape: provider openai: %w", scrape.ErrMissingKey), 7},
		{"heal no extractor", fmt.Errorf("cache heal: %w", scrape.ErrHealNoExtractor), 7},
		{"vertical missing key", fmt.Errorf("vertical: fec: %w", vertical.ErrMissingKey), 7},
		{"missing key preflight", missingKeyErr("openai"), 7},
		{"oauth not configured", fmt.Errorf("cli: %w", extract.ErrOAuthNotConfigured), 7},
		{"oauth not signed in", fmt.Errorf("cli: %w", extract.ErrNotSignedIn), 7},
		{"oauth reauth", fmt.Errorf("cli: %w", extract.ErrOAuthReauth), 7},
		{"no saved session", fmt.Errorf("scrape: %w for \"example.com\" (see `magpie session ls`)", session.ErrNoSession), 7},
		{"quality", &clean.QualityError{Issue: clean.IssueEmpty, URL: "http://x"}, 8},
		{"quality wrapped", fmt.Errorf("scrape: %w", &clean.QualityError{Issue: clean.IssueEmpty, URL: "http://x"}), 8},
		{"not json", fmt.Errorf("watch: %w", scrape.ErrNotJSON), 8},
		{"cost ceiling", fmt.Errorf("scrape: running 1 > max 0.5: %w", crawl.ErrCostCeiling), 6},
		{"robots", fmt.Errorf("crawl: seed h: %w", crawl.ErrRobotsBlocked), 5},
		{"bad scope", fmt.Errorf("crawl: %w", crawl.ErrBadScope), 2},
		{"private address", fmt.Errorf("fetch: %w", fetch.ErrPrivateAddress), 2},
		{"vertical mismatch", fmt.Errorf("scrape: vertical reddit: %w", vertical.ErrURLMismatch), 2},
		{"sitemap-only empty", fmt.Errorf("crawl: %w", crawl.ErrSitemapOnlyEmpty), 3},
		// Phase AA: a store with no catalog is the same shape — nothing to
		// emit — and a plain error beside it proves the arm is sentinel-scoped.
		{"no catalog", fmt.Errorf("vertical: shopify: shop.example: %w", vertical.ErrNoCatalog), 3},
		{"plain error next to it", errors.New("x"), 1},
		{"invalid config", fmt.Errorf("config: %w", config.ErrInvalid), 2},
		// LIST.2: the list-shape rejection at the crawl edge (the scrape edge
		// rides *scrape.OptionsError above) — exit 2 before any I/O.
		{"list shape (crawl edge)", fmt.Errorf("crawl: %w", extract.ErrListShape), 2},
		{"invalid ollama host", fmt.Errorf("extract: %w", extract.ErrInvalidOllamaHost), 2},
		{"empty archive query", fmt.Errorf("archive search: %w", store.ErrEmptyArchiveQuery), 2},
		{"invalid selector pack", fmt.Errorf("cache import: %w", selector.ErrInvalidPack), 2},
		{"invalid alert rule", fmt.Errorf("recdiff: %w", recdiff.ErrInvalidAlertRule), 2},
		{"registry insecure url", fmt.Errorf("pack search: %w", registry.ErrInsecureURL), 2},
		{"registry invalid index", fmt.Errorf("pack search: %w", registry.ErrInvalidIndex), 2},
		{"registry digest mismatch", fmt.Errorf("pack install: %w", registry.ErrDigestMismatch), 2},
		{"registry size exceeded", fmt.Errorf("pack install: %w", registry.ErrSizeExceeded), 2},
		{"registry not found", fmt.Errorf("recipe install: %w", registry.ErrNotFound), 2},
		{"embed invalid provider", fmt.Errorf("archive: %w", embed.ErrInvalidProvider), 2},
		{"sync secret refused", fmt.Errorf("sync push: %w", msync.ErrSecretRefused), 2},
		{"sync embedded git creds", fmt.Errorf("sync push: %w", msync.ErrEmbeddedGitCreds), 2},
		{"sync invalid bundle", fmt.Errorf("sync pull: %w", msync.ErrInvalidBundle), 2},
		{"sync missing s3 creds", fmt.Errorf("sync push: %w", msync.ErrMissingS3Credentials), 7},
		{"usage cmdError", fail(3, "crawl: no records extracted"), 3},
		{"joined cmdError", errors.Join(fail(2, "bad"), errors.New("other")), 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := exitCode(tt.err); got != tt.want {
				t.Errorf("exitCode(%v) = %d, want %d", tt.err, got, tt.want)
			}
		})
	}
}

// Delegation proof: on every pipeline error the CLI table IS
// scrape.ExitCode (the REST envelope and MCP read the same numbers);
// only *cmdError and config.ErrInvalid are CLI-local.
func TestExitCode_DelegatesToScrape(t *testing.T) {
	t.Parallel()
	pipeline := []error{
		scrape.ValidateOptions(scrape.Options{Render: "nope"}),
		fmt.Errorf("scrape: %w", scrape.ErrMissingKey),
		fmt.Errorf("scrape: %w", session.ErrNoSession),
		&clean.QualityError{Issue: clean.IssueEmpty, URL: "http://x"},
		&fetch.ChallengeError{Vendor: "cloudflare", StatusCode: 403, URL: "https://x"},
		fmt.Errorf("crawl: %w", crawl.ErrCostCeiling),
		fmt.Errorf("crawl: %w", crawl.ErrRobotsBlocked),
		fmt.Errorf("crawl: %w", crawl.ErrSitemapOnlyEmpty),
		fmt.Errorf("vertical: %w", vertical.ErrNoCatalog),
		fmt.Errorf("cache heal: %w", scrape.ErrHealTooFew),
		fmt.Errorf("crawl: %w", extract.ErrListShape),
		fmt.Errorf("archive: %w", store.ErrEmptyArchiveQuery),
		fmt.Errorf("cache import: %w", selector.ErrInvalidPack),
		errors.New("plain"),
	}
	for _, err := range pipeline {
		if got, want := exitCode(err), scrape.ExitCode(err); got != want {
			t.Errorf("exitCode(%v) = %d, scrape.ExitCode = %d", err, got, want)
		}
	}
	// The two CLI-local arms are the only divergence.
	if got := exitCode(fail(4, "crawl: partial")); got != 4 {
		t.Errorf("cmdError code = %d, want its own 4", got)
	}
	if got := exitCode(fmt.Errorf("config: %w", config.ErrInvalid)); got != 2 || scrape.ExitCode(config.ErrInvalid) == 2 {
		t.Errorf("config.ErrInvalid: cli %d, scrape %d — must be CLI-local 2 / shared 1", got, scrape.ExitCode(config.ErrInvalid))
	}
}

func TestScrape_BadRenderExit2(t *testing.T) {
	testEnv(t, "cache.db")
	// Nonexistent file: any I/O would exit 1, so exit 2 proves validation
	// runs before any fetch.
	err := runScrape(t.Context(), "file:///nonexistent-render-probe.html", scrapeOptions{Format: "json", Render: "bogus"})
	if codeOf(err) != 2 {
		t.Fatalf("exit = %d, want 2 (err=%v)", codeOf(err), err)
	}
	if !strings.Contains(err.Error(), `scrape: render "bogus" must be auto|static|browser`) {
		t.Errorf("error = %v, want scrape's exact validation string", err)
	}
}

// Phase G: search missing keys ride the same ErrMissingKey → 7 mapping.
func TestExitCode_SearchMissingKey(t *testing.T) {
	err := fmt.Errorf("scrape: search provider brave: %w", scrape.ErrMissingKey)
	if got := exitCode(err); got != 7 {
		t.Errorf("exitCode(search missing key) = %d, want 7", got)
	}
	err = fmt.Errorf("mcp: search: scrape: search provider serper: %w", scrape.ErrMissingKey)
	if got := exitCode(err); got != 7 {
		t.Errorf("exitCode(mcp search missing key) = %d, want 7", got)
	}
}

// Phase G: a surviving typed challenge is a page-usability failure (8).
func TestExitCode_Challenge(t *testing.T) {
	err := &fetch.ChallengeError{Vendor: "cloudflare", StatusCode: 403, URL: "https://x"}
	if got := exitCode(fmt.Errorf("scrape: %w", err)); got != 8 {
		t.Errorf("exitCode(challenge) = %d, want 8", got)
	}
}

// Phase G: proxy pool misconfiguration is a usage error (2).
func TestExitCode_ProxyConfig(t *testing.T) {
	err := fmt.Errorf("fetch: proxy pool line 3: %w", fetch.ErrProxyConfig)
	if got := exitCode(err); got != 2 {
		t.Errorf("exitCode(proxy config) = %d, want 2", got)
	}
}

// Phase J: the --sitemap-only + --no-sitemap contradiction exits 2 at
// the crawl edge, before any I/O (the nonexistent seed file is never
// touched — an I/O failure would exit differently).
func TestExitCode_SitemapOnlyConflict(t *testing.T) {
	testEnv(t, "cache.db")
	err := runCrawl(t.Context(), "file:///nonexistent-conflict-probe.html", crawlCLIOptions{
		Schema: priceSchema(t), Format: "jsonl", SitemapOnly: true, NoSitemap: true,
	})
	if got := codeOf(err); got != 2 {
		t.Fatalf("exit = %d, want 2 (err=%v)", got, err)
	}
	if !strings.Contains(err.Error(), "contradictory") {
		t.Errorf("err = %v, want the contradiction named", err)
	}
}
