package store_test

import (
	"database/sql"
	"math"
	"path/filepath"
	"testing"
	"time"

	"github.com/motherlodelab/magpie/store"
)

func TestRunCounters_AndStatsSummary(t *testing.T) {
	t.Parallel()
	db := openTempDB(t)

	// PRAGMA user_version stays 1 (additive columns only).
	if v := rawUserVersion(t, db.Path(), -1); v != 1 {
		t.Fatalf("PRAGMA user_version = %d, want 1", v)
	}

	since := mustTime(t, "2026-10-01T00:00:00Z")

	// Empty DB summary: zeroes, no NaN/Inf, empty ByProvider slice.
	empty, err := db.StatsSummary(since)
	if err != nil {
		t.Fatalf("StatsSummary on empty db: %v", err)
	}
	if empty.Runs != 0 || empty.PagesOK != 0 || empty.CacheHitRatio != 0 || math.IsNaN(empty.CacheHitRatio) || math.IsInf(empty.CacheHitRatio, 0) {
		t.Fatalf("empty StatsSummary = %+v, want zeroes", empty)
	}
	if empty.ByProvider == nil || len(empty.ByProvider) != 0 {
		t.Fatalf("empty ByProvider = %#v, want empty non-nil slice", empty.ByProvider)
	}

	// Seed runs: two in window, one older, one watch (excluded).
	seedRun(t, db, "r1", "crawl", "finished", 8, 2, "2026-10-02T10:00:00Z")
	seedRun(t, db, "r2", "scrape", "finished", 2, 0, "2026-10-03T12:00:00Z")
	seedRun(t, db, "old", "scrape", "finished", 100, 5, "2026-09-20T00:00:00Z")
	seedRun(t, db, "w1", "watch", "finished", 1, 0, "2026-10-02T11:00:00Z")

	if err := db.IncrementRunCounters("r1", 5, 1, 1); err != nil {
		t.Fatalf("IncrementRunCounters r1 first: %v", err)
	}
	if err := db.IncrementRunCounters("r1", 2, 1, 0); err != nil {
		t.Fatalf("IncrementRunCounters r1 second: %v", err)
	}
	if err := db.IncrementRunCounters("r2", 1, 0, 2); err != nil {
		t.Fatalf("IncrementRunCounters r2: %v", err)
	}
	if err := db.IncrementRunCounters("old", 99, 9, 9); err != nil {
		t.Fatalf("IncrementRunCounters old: %v", err)
	}
	if err := db.IncrementRunCounters("w1", 1, 1, 1); err != nil {
		t.Fatalf("IncrementRunCounters w1: %v", err)
	}

	// Negative deltas are rejected loudly.
	if err := db.IncrementRunCounters("r1", -1, 0, 0); err == nil {
		t.Error("IncrementRunCounters accepted negative delta, want error")
	}

	// GetRun surfaces accumulated counters.
	info, err := db.GetRun("r1")
	if err != nil {
		t.Fatalf("GetRun r1: %v", err)
	}
	if info.CacheHits != 7 || info.CacheHeals != 2 || info.Challenges != 1 {
		t.Errorf("GetRun r1 counters = (hits=%d, heals=%d, challenges=%d), want (7, 2, 1)",
			info.CacheHits, info.CacheHeals, info.Challenges)
	}

	// Log LLM calls (including an older one outside since).
	if err := db.LogLLMCall("r1", store.LLMCall{Provider: "openai", Model: "gpt-4o-mini", PromptTokens: 100, CompletionTokens: 20, USDEstimate: 0.10, Purpose: "extract"}); err != nil {
		t.Fatal(err)
	}
	if err := db.LogLLMCall("r2", store.LLMCall{Provider: "anthropic", Model: "claude-sonnet-5", PromptTokens: 200, CompletionTokens: 40, USDEstimate: 0.25, Purpose: "extract"}); err != nil {
		t.Fatal(err)
	}
	if err := db.LogLLMCall("old", store.LLMCall{Provider: "openai", Model: "gpt-4o-mini", PromptTokens: 999, CompletionTokens: 99, USDEstimate: 9.99, Purpose: "extract"}); err != nil {
		t.Fatal(err)
	}
	if err := db.ExecRaw("UPDATE llm_calls SET ts='2026-10-02T10:00:00Z' WHERE run_id='r1'"); err != nil {
		t.Fatal(err)
	}
	if err := db.ExecRaw("UPDATE llm_calls SET ts='2026-10-03T12:00:00Z' WHERE run_id='r2'"); err != nil {
		t.Fatal(err)
	}
	if err := db.ExecRaw("UPDATE llm_calls SET ts='2026-09-20T00:00:00Z' WHERE run_id='old'"); err != nil {
		t.Fatal(err)
	}

	got, err := db.StatsSummary(since)
	if err != nil {
		t.Fatalf("StatsSummary: %v", err)
	}
	if got.Since != "2026-10-01T00:00:00Z" {
		t.Errorf("Since = %q, want 2026-10-01T00:00:00Z", got.Since)
	}
	if got.Runs != 2 || got.PagesOK != 10 || got.PagesErr != 2 {
		t.Errorf("runs/pages = (%d, %d, %d), want (2, 10, 2)", got.Runs, got.PagesOK, got.PagesErr)
	}
	if got.CacheHits != 8 || got.CacheHeals != 2 || got.Challenges != 3 {
		t.Errorf("counters = (hits=%d, heals=%d, challenges=%d), want (8, 2, 3)",
			got.CacheHits, got.CacheHeals, got.Challenges)
	}
	if !near(got.CacheHitRatio, 0.8) {
		t.Errorf("CacheHitRatio = %v, want 0.8", got.CacheHitRatio)
	}
	if !near(got.USDTotal, 0.35) {
		t.Errorf("USDTotal = %v, want 0.35", got.USDTotal)
	}
	if len(got.ByProvider) != 2 || got.ByProvider[0].Provider != "anthropic" || got.ByProvider[1].Provider != "openai" {
		t.Fatalf("ByProvider = %+v, want [anthropic, openai]", got.ByProvider)
	}
	if !near(got.ByProvider[0].USDEstimate, 0.25) || !near(got.ByProvider[1].USDEstimate, 0.10) {
		t.Errorf("ByProvider USD = (%v, %v), want (0.25, 0.10)", got.ByProvider[0].USDEstimate, got.ByProvider[1].USDEstimate)
	}
}

func TestOpen_MigratesRunCountersAdditive(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "legacy.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	// Pre-F32 run_history without cache_hits/cache_heals/challenges.
	_, err = raw.Exec(`
CREATE TABLE run_history (
	run_id            TEXT PRIMARY KEY,
	command           TEXT NOT NULL,
	started_at        TEXT NOT NULL,
	finished_at       TEXT,
	pages_ok          INTEGER NOT NULL DEFAULT 0,
	pages_err         INTEGER NOT NULL DEFAULT 0,
	prompt_tokens     INTEGER NOT NULL DEFAULT 0,
	completion_tokens INTEGER NOT NULL DEFAULT 0,
	usd_estimate      REAL NOT NULL DEFAULT 0,
	fetch_pages       INTEGER NOT NULL DEFAULT 0,
	fetch_bytes       INTEGER NOT NULL DEFAULT 0,
	fetch_ms          INTEGER NOT NULL DEFAULT 0,
	proxy             TEXT NOT NULL DEFAULT '',
	error_kind        TEXT NOT NULL DEFAULT '',
	error_msg         TEXT NOT NULL DEFAULT '',
	status            TEXT NOT NULL DEFAULT 'running'
);
PRAGMA user_version = 1;
INSERT INTO run_history(run_id, command, started_at, pages_ok, status) VALUES('legacy-1', 'crawl', '2026-10-01T00:00:00Z', 4, 'finished');
`)
	if err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	db, err := store.Open(path)
	if err != nil {
		t.Fatalf("store.Open on legacy db: %v", err)
	}
	defer func() { _ = db.Close() }() //nolint:errcheck // test teardown

	if v := rawUserVersion(t, path, -1); v != 1 {
		t.Fatalf("PRAGMA user_version after migration = %d, want 1", v)
	}
	if err := db.IncrementRunCounters("legacy-1", 2, 1, 0); err != nil {
		t.Fatalf("IncrementRunCounters on migrated row: %v", err)
	}
	info, err := db.GetRun("legacy-1")
	if err != nil {
		t.Fatalf("GetRun legacy-1: %v", err)
	}
	if info.CacheHits != 2 || info.CacheHeals != 1 || info.Challenges != 0 {
		t.Errorf("migrated row counters = (%d, %d, %d), want (2, 1, 0)", info.CacheHits, info.CacheHeals, info.Challenges)
	}
	sum, err := db.StatsSummary(time.Time{})
	if err != nil {
		t.Fatalf("StatsSummary(zero): %v", err)
	}
	if sum.Runs != 1 || sum.CacheHits != 2 || !near(sum.CacheHitRatio, 0.5) {
		t.Errorf("StatsSummary(zero) = %+v, want Runs=1 CacheHits=2 Ratio=0.5", sum)
	}
}

func TestStatsSummaryByProject_IsolationAndExcludesForgotten(t *testing.T) {
	t.Parallel()
	db := openTempDB(t)
	since := mustTime(t, "2026-10-01T00:00:00Z")

	seedRun(t, db, "pa-1", "crawl", "finished", 10, 1, "2026-10-02T10:00:00Z")
	seedRun(t, db, "pa-forgotten", "research", "forgotten", 7, 0, "2026-10-02T11:00:00Z")
	seedRun(t, db, "pb-1", "scrape", "finished", 4, 2, "2026-10-03T10:00:00Z")
	seedRun(t, db, "unassigned-1", "scrape", "finished", 3, 0, "2026-10-04T10:00:00Z")

	if err := db.SetRunProject("pa-1", "alpha"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetRunProject("pa-forgotten", "alpha"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetRunProject("pb-1", "beta"); err != nil {
		t.Fatal(err)
	}
	if err := db.IncrementRunCounters("pa-1", 6, 1, 2); err != nil {
		t.Fatal(err)
	}
	if err := db.IncrementRunCounters("pa-forgotten", 5, 0, 1); err != nil {
		t.Fatal(err)
	}
	if err := db.IncrementCacheMisses("pa-1", 4); err != nil {
		t.Fatal(err)
	}
	if err := db.IncrementRunCounters("pb-1", 2, 0, 1); err != nil {
		t.Fatal(err)
	}
	if err := db.LogLLMCall("pa-1", store.LLMCall{Provider: "openai", Model: "gpt-4o-mini", PromptTokens: 100, CompletionTokens: 10, USDEstimate: 0.20, Purpose: "extract"}); err != nil {
		t.Fatal(err)
	}
	if err := db.LogLLMCall("pb-1", store.LLMCall{Provider: "anthropic", Model: "claude-sonnet-5", PromptTokens: 200, CompletionTokens: 20, USDEstimate: 0.50, Purpose: "extract"}); err != nil {
		t.Fatal(err)
	}
	if err := db.ExecRaw("UPDATE llm_calls SET ts='2026-10-02T10:00:00Z' WHERE run_id='pa-1'"); err != nil {
		t.Fatal(err)
	}
	if err := db.ExecRaw("UPDATE llm_calls SET ts='2026-10-03T10:00:00Z' WHERE run_id='pb-1'"); err != nil {
		t.Fatal(err)
	}

	// Project alpha: must include pa-1 and EXCLUDE pa-forgotten tombstone.
	alpha, err := db.StatsSummaryByProject(since, "alpha")
	if err != nil {
		t.Fatalf("StatsSummaryByProject(alpha): %v", err)
	}
	if alpha.Runs != 1 || alpha.PagesOK != 10 || alpha.PagesErr != 1 || alpha.CacheHits != 6 || alpha.CacheMisses != 4 || alpha.CacheHeals != 1 || alpha.Challenges != 2 {
		t.Errorf("alpha = %+v, want Runs=1 PagesOK=10 PagesErr=1 Hits=6 Misses=4 Heals=1 Challenges=2", alpha)
	}
	if !near(alpha.USDTotal, 0.20) || len(alpha.ByProvider) != 1 || alpha.ByProvider[0].Provider != "openai" {
		t.Errorf("alpha spend = (%v, %+v), want (0.20, [openai])", alpha.USDTotal, alpha.ByProvider)
	}

	// Project beta: isolated from alpha and unassigned.
	beta, err := db.StatsSummaryByProject(since, "beta")
	if err != nil {
		t.Fatalf("StatsSummaryByProject(beta): %v", err)
	}
	if beta.Runs != 1 || beta.PagesOK != 4 || beta.PagesErr != 2 || beta.CacheHits != 2 || beta.Challenges != 1 {
		t.Errorf("beta = %+v, want Runs=1 PagesOK=4 PagesErr=2 Hits=2 Challenges=1", beta)
	}
	if !near(beta.USDTotal, 0.50) || len(beta.ByProvider) != 1 || beta.ByProvider[0].Provider != "anthropic" {
		t.Errorf("beta spend = (%v, %+v), want (0.50, [anthropic])", beta.USDTotal, beta.ByProvider)
	}

	// Unassigned project: only unassigned-1.
	unassigned, err := db.StatsSummaryByProject(since, store.UnassignedProjectID)
	if err != nil {
		t.Fatalf("StatsSummaryByProject(unassigned): %v", err)
	}
	if unassigned.Runs != 1 || unassigned.PagesOK != 3 || unassigned.PagesErr != 0 {
		t.Errorf("unassigned = %+v, want Runs=1 PagesOK=3 PagesErr=0", unassigned)
	}

	// All projects (vacuity guard): alpha + beta + unassigned, STILL excluding pa-forgotten.
	all, err := db.StatsSummaryByProject(since, "")
	if err != nil {
		t.Fatalf("StatsSummaryByProject(all): %v", err)
	}
	if all.Runs != 3 || all.PagesOK != 17 || all.PagesErr != 3 || all.CacheHits != 8 || all.CacheMisses != 4 {
		t.Errorf("all = %+v, want Runs=3 PagesOK=17 PagesErr=3 Hits=8 Misses=4", all)
	}
}
