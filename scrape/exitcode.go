package scrape

import (
	"errors"

	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/crawl"
	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/recdiff"
	"github.com/motherlodelab/magpie/selector"
	"github.com/motherlodelab/magpie/session"
	"github.com/motherlodelab/magpie/store"
	"github.com/motherlodelab/magpie/vertical"
)

// ExitCode maps a pipeline error to the process exit code — pure, no
// printing. It is the ONE table every surface shares (CLI, REST envelope,
// MCP): validation → 2, missing key → 7, quality/challenge → 8, cost
// ceiling → 6, robots → 5, no pages → 3, scope/SSRF/vertical mismatch →
// 2, anything else → 1. Handlers return the error (context attached) and
// never re-map; cli.exitCode keeps only the CLI-local arms (*cmdError,
// config.ErrInvalid — config never crosses HTTP) and delegates here.
func ExitCode(err error) int {
	code := 1
	var oe *OptionsError
	var che *fetch.ChallengeError
	switch {
	case errors.As(err, &oe):
		code = 2
	case errors.Is(err, ErrMissingKey),
		errors.Is(err, ErrHealNoExtractor),
		errors.Is(err, vertical.ErrMissingKey),
		errors.Is(err, extract.ErrOAuthNotConfigured),
		errors.Is(err, extract.ErrNotSignedIn),
		errors.Is(err, extract.ErrOAuthReauth),
		errors.Is(err, session.ErrNoSession):
		code = 7
	case errors.As(err, &che):
		// A surviving bot challenge is a page-usability failure, grouped
		// with quality blocks (fetch couldn't produce scrapable content).
		code = 8
	case errors.Is(err, crawl.ErrCostCeiling):
		code = 6
	case errors.Is(err, clean.ErrQuality),
		errors.Is(err, ErrNotJSON):
		code = 8
	case errors.Is(err, crawl.ErrRobotsBlocked):
		code = 5
	case errors.Is(err, crawl.ErrSitemapOnlyEmpty):
		// All "pages" failed to even enqueue — the no-pages code, not the
		// default 1 (exit codes are documented contract).
		code = 3
	case errors.Is(err, vertical.ErrNoCatalog):
		// No store catalog to read — nothing was fetched, nothing failed:
		// the same no-pages code as ErrSitemapOnlyEmpty.
		code = 3
	case errors.Is(err, ErrHealTooFew):
		// Selector heal collected fewer than 2 usable samples — no-pages code.
		code = 3
	case errors.Is(err, vertical.ErrURLMismatch),
		errors.Is(err, fetch.ErrPrivateAddress),
		errors.Is(err, fetch.ErrProxyConfig),
		errors.Is(err, crawl.ErrBadScope),
		errors.Is(err, extract.ErrListShape),
		errors.Is(err, extract.ErrInvalidOllamaHost),
		errors.Is(err, extract.ErrVisionUnsupported),
		errors.Is(err, store.ErrEmptyArchiveQuery),
		errors.Is(err, selector.ErrInvalidPack),
		errors.Is(err, recdiff.ErrInvalidAlertRule):
		code = 2
	}
	return code
}
