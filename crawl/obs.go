package crawl

import (
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"time"

	"github.com/motherlodelab/magpie/core"
)

func (c *crawlContext) logStart() {
	c.startedAt = time.Now()
	seed := c.opts.SeedURL
	if seed == "" && len(c.opts.Seeds) > 0 {
		seed = c.opts.Seeds[0]
	}
	core.LogEvent(slog.LevelInfo, core.EventRunStart, core.LogFields{
		RunID:   c.runID,
		Command: "crawl",
		URL:     seed,
		Domain:  domainOf(seed),
		Status:  "running",
	})
}

func (c *crawlContext) logFinish(status string, ok, errs int) {
	if !core.JSONLogging() {
		return
	}
	usd, _ := c.db.RunCost(c.runID) //nolint:errcheck // best-effort telemetry field
	lvl := slog.LevelInfo
	if status == "error" {
		lvl = slog.LevelError
	}
	core.LogEvent(lvl, core.EventRunFinish, core.LogFields{
		RunID:    c.runID,
		Command:  "crawl",
		Status:   status,
		PagesOK:  ok,
		PagesErr: errs,
		HasPages: true,
		MS:       time.Since(c.startedAt).Milliseconds(),
		HasMS:    true,
		USD:      usd,
		HasUSD:   true,
	})
}

func (c *crawlContext) logFetch(rawURL string, statusCode int, nBytes, ms int64) {
	core.LogEvent(slog.LevelInfo, core.EventFetch, core.LogFields{
		RunID:    c.runID,
		URL:      rawURL,
		Domain:   domainOf(rawURL),
		Status:   strconv.Itoa(statusCode),
		Bytes:    nBytes,
		HasBytes: true,
		MS:       ms,
		HasMS:    true,
	})
}

func (c *crawlContext) logExtract(provider, model string, ms int64, usd float64) {
	core.LogEvent(slog.LevelInfo, core.EventExtract, core.LogFields{
		RunID:    c.runID,
		Status:   "ok",
		Provider: provider,
		Model:    model,
		MS:       ms,
		HasMS:    true,
		USD:      usd,
		HasUSD:   true,
	})
}

func (c *crawlContext) recordCacheHit(finalURL, domain string) {
	if c.db != nil && c.runID != "" {
		if cerr := c.db.IncrementRunCounters(c.runID, 1, 0, 0); cerr != nil {
			fmt.Fprintf(os.Stderr, "warning: increment run counters: %v\n", cerr)
		}
	}
	core.LogEvent(slog.LevelInfo, core.EventCacheHit, core.LogFields{
		RunID:  c.runID,
		URL:    finalURL,
		Domain: domain,
		Status: "hit",
	})
}

func (c *crawlContext) recordCacheMiss() {
	if c.db != nil && c.runID != "" {
		if cerr := c.db.IncrementCacheMisses(c.runID, 1); cerr != nil {
			fmt.Fprintf(os.Stderr, "warning: increment cache misses: %v\n", cerr)
		}
	}
}

func (c *crawlContext) recordChallenge(rawURL, vendor, status string, ms int64) {
	if c.db != nil && c.runID != "" {
		if cerr := c.db.IncrementRunCounters(c.runID, 0, 0, 1); cerr != nil {
			fmt.Fprintf(os.Stderr, "warning: increment run counters: %v\n", cerr)
		}
	}
	core.LogEvent(slog.LevelWarn, core.EventChallenge, core.LogFields{
		RunID:  c.runID,
		URL:    rawURL,
		Domain: domainOf(rawURL),
		Status: status,
		Vendor: vendor,
		MS:     ms,
		HasMS:  true,
	})
}

func (c *crawlContext) recordHeal(domain, pageURL string) {
	if c.db != nil && c.runID != "" {
		if cerr := c.db.IncrementRunCounters(c.runID, 0, 1, 0); cerr != nil {
			fmt.Fprintf(os.Stderr, "warning: increment run counters: %v\n", cerr)
		}
	}
	core.LogEvent(slog.LevelInfo, core.EventCacheHeal, core.LogFields{
		RunID:  c.runID,
		URL:    pageURL,
		Domain: domain,
		Status: "healed",
	})
}
