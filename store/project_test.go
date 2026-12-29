package store_test

import (
	"testing"

	"github.com/motherlodelab/magpie/store"
)

// TestProject_RunTaggingAndScopedRollups (US-T10-1) verifies run_history.project_id
// tagging and project-scoped isolation across ListRunsByProject, ActivityByProject,
// and SpendByProviderByProject, including the UnassignedProjectID sentinel and
// All Projects ("") union.
func TestProject_RunTaggingAndScopedRollups(t *testing.T) {
	t.Parallel()
	db := openTempDB(t)

	const (
		day   = "2026-10-05T12:00:00Z"
		since = "2026-10-01T00:00:00Z"
	)

	seedRun(t, db, "acme-1", "scrape", "finished", 2, 0, day)
	seedRun(t, db, "acme-2", "crawl", "finished", 5, 1, day)
	seedRun(t, db, "acme-watch", "watch", "finished", 1, 0, day)
	seedRun(t, db, "beta-1", "scrape", "finished", 3, 0, day)
	seedRun(t, db, "beta-2", "research", "error", 0, 1, day)
	seedRun(t, db, "un-1", "scrape", "finished", 1, 0, day)

	for _, tag := range []struct{ runID, projectID string }{
		{"acme-1", "acme"},
		{"acme-2", "acme"},
		{"acme-watch", "acme"},
		{"beta-1", "beta"},
		{"beta-2", "beta"},
	} {
		if err := db.SetRunProject(tag.runID, tag.projectID); err != nil {
			t.Fatalf("SetRunProject(%q, %q): %v", tag.runID, tag.projectID, err)
		}
	}

	// Unknown run_id must fail loudly.
	if err := db.SetRunProject("no-such-run", "acme"); err == nil {
		t.Fatal("SetRunProject(unknown) = nil, want error")
	}

	// GetRun exposes ProjectID for tagged and untagged rows.
	if got, err := db.GetRun("acme-1"); err != nil || got.ProjectID != "acme" {
		t.Fatalf("GetRun(acme-1) = %+v, %v; want ProjectID=acme", got, err)
	}
	if got, err := db.GetRun("un-1"); err != nil || got.ProjectID != "" {
		t.Fatalf("GetRun(un-1) = %+v, %v; want ProjectID=''", got, err)
	}

	// Seed LLM calls across all three scopes and backdate ts into the window.
	logCall := func(runID, provider string, pt, ct int, usd float64) {
		t.Helper()
		if err := db.LogLLMCall(runID, store.LLMCall{
			Provider: provider, Model: "m", PromptTokens: pt, CompletionTokens: ct, USDEstimate: usd, Purpose: "extract",
		}); err != nil {
			t.Fatalf("LogLLMCall(%s): %v", runID, err)
		}
	}
	logCall("acme-1", "openai", 100, 10, 0.10)
	logCall("acme-2", "anthropic", 200, 20, 0.40)
	logCall("beta-1", "openai", 150, 15, 0.25)
	logCall("beta-2", "openai", 50, 5, 0.05)
	logCall("un-1", "anthropic", 80, 8, 0.15)
	if err := db.ExecRaw("UPDATE llm_calls SET ts='" + day + "'"); err != nil {
		t.Fatal(err)
	}

	// 1. ListRunsByProject isolates each scope (and excludes watch checks).
	acmeRuns, err := db.ListRunsByProject(0, "acme")
	if err != nil {
		t.Fatalf("ListRunsByProject(acme): %v", err)
	}
	if len(acmeRuns) != 2 || acmeRuns[0].RunID != "acme-2" || acmeRuns[1].RunID != "acme-1" {
		t.Errorf("acme runs = %+v, want [acme-2 acme-1]", acmeRuns)
	}
	for _, r := range acmeRuns {
		if r.ProjectID != "acme" {
			t.Errorf("acme run %s ProjectID = %q, want acme", r.RunID, r.ProjectID)
		}
	}

	acmeLimited, err := db.ListRunsByProject(1, "acme")
	if err != nil {
		t.Fatalf("ListRunsByProject(1, acme): %v", err)
	}
	if len(acmeLimited) != 1 || acmeLimited[0].RunID != "acme-2" {
		t.Errorf("acme limited = %+v, want [acme-2]", acmeLimited)
	}

	betaRuns, err := db.ListRunsByProject(0, "beta")
	if err != nil {
		t.Fatalf("ListRunsByProject(beta): %v", err)
	}
	if len(betaRuns) != 2 || betaRuns[0].RunID != "beta-2" || betaRuns[1].RunID != "beta-1" {
		t.Errorf("beta runs = %+v, want [beta-2 beta-1]", betaRuns)
	}

	unassignedRuns, err := db.ListRunsByProject(0, store.UnassignedProjectID)
	if err != nil {
		t.Fatalf("ListRunsByProject(unassigned): %v", err)
	}
	if len(unassignedRuns) != 1 || unassignedRuns[0].RunID != "un-1" || unassignedRuns[0].ProjectID != "" {
		t.Errorf("unassigned runs = %+v, want [un-1]", unassignedRuns)
	}

	allRuns, err := db.ListRunsByProject(0, "")
	if err != nil {
		t.Fatalf("ListRunsByProject(all): %v", err)
	}
	if len(allRuns) != 5 {
		t.Errorf("all runs count = %d, want 5 (%+v)", len(allRuns), allRuns)
	}

	// 2. ActivityByProject isolates each scope and sums cleanly under All Projects.
	sinceT := mustTime(t, since)
	sumAct := func(rows []store.ActivityRow) (runs, ok, errs, pt, ct int, usd float64) {
		for _, r := range rows {
			runs += r.Runs
			ok += r.PagesOK
			errs += r.PagesErr
			pt += r.PromptTokens
			ct += r.CompletionTokens
			usd += r.USDEstimate
		}
		return
	}

	acmeAct, err := db.ActivityByProject(sinceT, 0, "acme")
	if err != nil {
		t.Fatalf("ActivityByProject(acme): %v", err)
	}
	betaAct, err := db.ActivityByProject(sinceT, 0, "beta")
	if err != nil {
		t.Fatalf("ActivityByProject(beta): %v", err)
	}
	unAct, err := db.ActivityByProject(sinceT, 0, store.UnassignedProjectID)
	if err != nil {
		t.Fatalf("ActivityByProject(unassigned): %v", err)
	}
	allAct, err := db.ActivityByProject(sinceT, 0, "")
	if err != nil {
		t.Fatalf("ActivityByProject(all): %v", err)
	}

	aRuns, aOK, aErr, aPT, aCT, aUSD := sumAct(acmeAct)
	bRuns, bOK, bErr, bPT, bCT, bUSD := sumAct(betaAct)
	uRuns, uOK, uErr, uPT, uCT, uUSD := sumAct(unAct)
	tRuns, tOK, tErr, tPT, tCT, tUSD := sumAct(allAct)

	if aRuns != 2 || aOK != 7 || aErr != 1 || aPT != 300 || aCT != 30 || !near(aUSD, 0.50) {
		t.Errorf("acme activity = runs=%d ok=%d err=%d pt=%d ct=%d usd=%v, want 2/7/1/300/30/0.50", aRuns, aOK, aErr, aPT, aCT, aUSD)
	}
	if bRuns != 2 || bOK != 3 || bErr != 1 || bPT != 200 || bCT != 20 || !near(bUSD, 0.30) {
		t.Errorf("beta activity = runs=%d ok=%d err=%d pt=%d ct=%d usd=%v, want 2/3/1/200/20/0.30", bRuns, bOK, bErr, bPT, bCT, bUSD)
	}
	if uRuns != 1 || uOK != 1 || uErr != 0 || uPT != 80 || uCT != 8 || !near(uUSD, 0.15) {
		t.Errorf("unassigned activity = runs=%d ok=%d err=%d pt=%d ct=%d usd=%v, want 1/1/0/80/8/0.15", uRuns, uOK, uErr, uPT, uCT, uUSD)
	}
	if tRuns != aRuns+bRuns+uRuns || tOK != aOK+bOK+uOK || tErr != aErr+bErr+uErr ||
		tPT != aPT+bPT+uPT || tCT != aCT+bCT+uCT || !near(tUSD, aUSD+bUSD+uUSD) {
		t.Errorf("all activity (%d/%d/%d/%d/%d/%v) != sum of scopes (%d/%d/%d/%d/%d/%v)",
			tRuns, tOK, tErr, tPT, tCT, tUSD,
			aRuns+bRuns+uRuns, aOK+bOK+uOK, aErr+bErr+uErr, aPT+bPT+uPT, aCT+bCT+uCT, aUSD+bUSD+uUSD)
	}

	// 3. SpendByProviderByProject isolates spend per project and sums under All Projects.
	spendTotal := func(ps []store.ProviderSpend) (calls int, usd float64, byProv map[string]float64) {
		byProv = map[string]float64{}
		for _, p := range ps {
			calls += p.Calls
			usd += p.USDEstimate
			byProv[p.Provider] = p.USDEstimate
		}
		return
	}

	acmeSpend, err := db.SpendByProviderByProject(sinceT, "acme")
	if err != nil {
		t.Fatalf("SpendByProviderByProject(acme): %v", err)
	}
	betaSpend, err := db.SpendByProviderByProject(sinceT, "beta")
	if err != nil {
		t.Fatalf("SpendByProviderByProject(beta): %v", err)
	}
	unSpend, err := db.SpendByProviderByProject(sinceT, store.UnassignedProjectID)
	if err != nil {
		t.Fatalf("SpendByProviderByProject(unassigned): %v", err)
	}
	allSpend, err := db.SpendByProviderByProject(sinceT, "")
	if err != nil {
		t.Fatalf("SpendByProviderByProject(all): %v", err)
	}

	acCalls, acUSD, acBy := spendTotal(acmeSpend)
	beCalls, beUSD, beBy := spendTotal(betaSpend)
	unCalls, unUSD, unBy := spendTotal(unSpend)
	alCalls, alUSD, alBy := spendTotal(allSpend)

	// Vacuity guard: beta has non-zero spend that appears under beta and All Projects,
	// and never leaks into acme or unassigned.
	if beUSD <= 0 {
		t.Fatalf("vacuity guard failed: beta spend = %v, want > 0", beUSD)
	}
	if acCalls != 2 || !near(acUSD, 0.50) || !near(acBy["anthropic"], 0.40) || !near(acBy["openai"], 0.10) {
		t.Errorf("acme spend = %+v, want anthropic=0.40 openai=0.10", acmeSpend)
	}
	if beCalls != 2 || !near(beUSD, 0.30) || !near(beBy["openai"], 0.30) || len(beBy) != 1 {
		t.Errorf("beta spend = %+v, want openai=0.30 only", betaSpend)
	}
	if unCalls != 1 || !near(unUSD, 0.15) || !near(unBy["anthropic"], 0.15) || len(unBy) != 1 {
		t.Errorf("unassigned spend = %+v, want anthropic=0.15 only", unSpend)
	}
	if alCalls != acCalls+beCalls+unCalls || !near(alUSD, acUSD+beUSD+unUSD) ||
		!near(alBy["anthropic"], 0.55) || !near(alBy["openai"], 0.40) {
		t.Errorf("all spend = %+v, want anthropic=0.55 openai=0.40 (total 0.95)", allSpend)
	}
	if alUSD <= acUSD {
		t.Errorf("vacuity guard: all spend (%v) must exceed acme spend (%v) because beta spend > 0", alUSD, acUSD)
	}
}

// TestMigration_AddsProjectColumn verifies pre-H3 stores gain project_id = ”
// and keep PRAGMA user_version == 1 on open.
func TestMigration_AddsProjectColumn(t *testing.T) {
	t.Parallel()
	path := openPreDDB(t)
	db, err := store.Open(path)
	if err != nil {
		t.Fatalf("Open(pre-D db): %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	info, err := db.GetRun("pre-d-run")
	if err != nil {
		t.Fatalf("GetRun(pre-d-run): %v", err)
	}
	if info.ProjectID != "" {
		t.Errorf("migrated row ProjectID = %q, want ''", info.ProjectID)
	}
	if err := db.SetRunProject("pre-d-run", "legacy"); err != nil {
		t.Fatalf("SetRunProject: %v", err)
	}
	runs, err := db.ListRunsByProject(0, "legacy")
	if err != nil || len(runs) != 1 || runs[0].RunID != "pre-d-run" || runs[0].ProjectID != "legacy" {
		t.Errorf("ListRunsByProject(legacy) = %+v, %v; want [pre-d-run]", runs, err)
	}
	if v := rawUserVersion(t, path, -1); v != 1 {
		t.Errorf("PRAGMA user_version = %d, want 1", v)
	}
}
