package scrape

import (
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"time"

	"github.com/motherlodelab/magpie/core"
	"github.com/motherlodelab/magpie/store"
)

func logScrapeStart(runID, rawURL, domain string) {
	core.LogEvent(slog.LevelInfo, core.EventRunStart, core.LogFields{
		RunID:   runID,
		Command: "scrape",
		URL:     rawURL,
		Domain:  domain,
		Status:  "running",
	})
}

func logScrapeFinish(db *store.DB, runID, rawURL, domain, status string, ok, er int, start time.Time) {
	if !core.JSONLogging() {
		return
	}
	usd, _ := db.RunCost(runID) //nolint:errcheck // best-effort telemetry field
	lvl := slog.LevelInfo
	if status == "error" {
		lvl = slog.LevelError
	}
	core.LogEvent(lvl, core.EventRunFinish, core.LogFields{
		RunID:    runID,
		Command:  "scrape",
		URL:      rawURL,
		Domain:   domain,
		Status:   status,
		PagesOK:  ok,
		PagesErr: er,
		HasPages: true,
		MS:       time.Since(start).Milliseconds(),
		HasMS:    true,
		USD:      usd,
		HasUSD:   true,
	})
}

func logScrapeFetch(runID, finalURL string, statusCode int, nBytes, ms int64) {
	core.LogEvent(slog.LevelInfo, core.EventFetch, core.LogFields{
		RunID:    runID,
		URL:      finalURL,
		Domain:   domainOfURL(finalURL),
		Status:   strconv.Itoa(statusCode),
		Bytes:    nBytes,
		HasBytes: true,
		MS:       ms,
		HasMS:    true,
	})
}

func logScrapeFetchErr(runID, rawURL, domain string, ms int64, err error) {
	core.LogEvent(slog.LevelError, core.EventFetch, core.LogFields{
		RunID:  runID,
		URL:    rawURL,
		Domain: domain,
		Status: "error",
		MS:     ms,
		HasMS:  true,
		Error:  err.Error(),
	})
}

func logScrapeExtract(runID, finalURL, provider, model string, ms int64, usd float64) {
	core.LogEvent(slog.LevelInfo, core.EventExtract, core.LogFields{
		RunID:    runID,
		URL:      finalURL,
		Domain:   domainOfURL(finalURL),
		Status:   "ok",
		Provider: provider,
		Model:    model,
		MS:       ms,
		HasMS:    true,
		USD:      usd,
		HasUSD:   true,
	})
}

func recordScrapeCacheHit(db *store.DB, runID, finalURL, domain string) {
	if db != nil && runID != "" {
		if cerr := db.IncrementRunCounters(runID, 1, 0, 0); cerr != nil {
			fmt.Fprintf(os.Stderr, "warning: increment run counters: %v\n", cerr)
		}
	}
	core.LogEvent(slog.LevelInfo, core.EventCacheHit, core.LogFields{
		RunID:  runID,
		URL:    finalURL,
		Domain: domain,
		Status: "hit",
	})
}

func recordScrapeCacheMiss(db *store.DB, runID string) {
	if db != nil && runID != "" {
		if cerr := db.IncrementCacheMisses(runID, 1); cerr != nil {
			fmt.Fprintf(os.Stderr, "warning: increment cache misses: %v\n", cerr)
		}
	}
}

func recordScrapeChallenge(db *store.DB, runID, rawURL, domain, status, vendor string, ms int64, hasMS bool) {
	if db != nil && runID != "" {
		if cerr := db.IncrementRunCounters(runID, 0, 0, 1); cerr != nil {
			fmt.Fprintf(os.Stderr, "warning: increment run counters: %v\n", cerr)
		}
	}
	core.LogEvent(slog.LevelWarn, core.EventChallenge, core.LogFields{
		RunID:  runID,
		URL:    rawURL,
		Domain: domain,
		Status: status,
		Vendor: vendor,
		MS:     ms,
		HasMS:  hasMS,
	})
}
