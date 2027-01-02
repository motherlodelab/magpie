package scrape

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/selector"
	"github.com/motherlodelab/magpie/store"
)

func TestDomainHealth_ClassificationAndVacuityGuards(t *testing.T) {
	t.Parallel()
	db, err := store.Open(filepath.Join(t.TempDir(), "health.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }() //nolint:errcheck // test cleanup

	now := time.Date(2027, 1, 15, 12, 0, 0, 0, time.UTC)
	curTS := now.Add(-24 * time.Hour).Format(time.RFC3339)
	priorTS := now.Add(-9 * 24 * time.Hour).Format(time.RFC3339)

	putDoc := func(dom, hash string, fields map[string]selector.FieldSelector) {
		t.Helper()
		raw, err := json.Marshal(selector.SelectorDoc{
			SchemaHash:    hash,
			Domain:        dom,
			EngineVersion: 4,
			Fields:        fields,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := db.PutSelectors(dom, hash, string(raw), 3); err != nil {
			t.Fatal(err)
		}
	}
	seedRun := func(id, ts, status, dom, proj string, pOK, pErr, ch, cm, chal int) {
		t.Helper()
		stmt := `INSERT INTO run_history(run_id, command, started_at, status, domain, project_id, pages_ok, pages_err, cache_hits, cache_misses, challenges) VALUES (` +
			"'" + id + "','scrape','" + ts + "','" + status + "','" + dom + "','" + proj + "'," +
			strconv.Itoa(pOK) + "," + strconv.Itoa(pErr) + "," + strconv.Itoa(ch) + "," + strconv.Itoa(cm) + "," + strconv.Itoa(chal) + `)`
		if err := db.ExecRaw(stmt); err != nil {
			t.Fatal(err)
		}
	}

	// Domain A: rising null_rate 0.22 → drift-warn
	putDoc("a-warn.example", "h1", map[string]selector.FieldSelector{
		"price": {Type: "css", Expr: ".p", NullRate: 0.22},
	})
	seedRun("ra1", curTS, "finished", "a-warn.example", "proj-a", 1, 0, 1, 0, 0)

	// Domain B: null_rate 0.31 → degraded
	putDoc("b-crit.example", "h2", map[string]selector.FieldSelector{
		"price": {Type: "css", Expr: ".p", NullRate: 0.31},
	})
	seedRun("rb1", curTS, "finished", "b-crit.example", "proj-a", 1, 0, 1, 0, 0)

	// Domain C: cached selector with 0 null_rate, single-URL cache_miss_rate 3/5 = 0.60 → drift-warn
	putDoc("c-miss.example", "h3", map[string]selector.FieldSelector{
		"title": {Type: "css", Expr: "h1", NullRate: 0.0},
	})
	seedRun("rc1", curTS, "finished", "c-miss.example", "proj-a", 1, 0, 2, 3, 0)

	// Domain D: single challenge (1 vs 0 prior) → drift-warn, ChallengeSpike == false
	seedRun("rd1", curTS, "finished", "d-chal1.example", "proj-a", 1, 0, 0, 0, 1)

	// Domain E: challenge spike (4 vs 1 prior) → degraded, ChallengeSpike == true
	seedRun("re1", curTS, "finished", "e-spike.example", "proj-a", 1, 0, 0, 0, 4)
	seedRun("re0", priorTS, "finished", "e-spike.example", "proj-a", 1, 0, 0, 0, 1)

	// Domain F1: small sample (2 runs, 1 OK = 0.50) → healthy (vacuity guard Runs >= 3)
	seedRun("rf1a", curTS, "finished", "f1-small.example", "proj-a", 1, 0, 0, 0, 0)
	seedRun("rf1b", curTS, "error", "f1-small.example", "proj-a", 0, 1, 0, 0, 0)

	// Domain F2: 4 runs, 2 OK = 0.50 → degraded
	seedRun("rf2a", curTS, "finished", "f2-fail.example", "proj-a", 1, 0, 0, 0, 0)
	seedRun("rf2b", curTS, "finished", "f2-fail.example", "proj-a", 1, 0, 0, 0, 0)
	seedRun("rf2c", curTS, "error", "f2-fail.example", "proj-a", 0, 1, 0, 0, 0)
	seedRun("rf2d", curTS, "error", "f2-fail.example", "proj-a", 0, 1, 0, 0, 0)

	// Domain G in proj-b with cached selector: must NOT leak into proj-a
	putDoc("g-other.example", "h4", map[string]selector.FieldSelector{
		"price": {Type: "css", Expr: ".p", NullRate: 0.40},
	})
	seedRun("rg1", curTS, "finished", "g-other.example", "proj-b", 1, 0, 0, 0, 0)

	reports, err := DomainHealth(db, now, 7*24*time.Hour, "proj-a")
	if err != nil {
		t.Fatalf("DomainHealth proj-a: %v", err)
	}
	byDom := map[string]DomainHealthReport{}
	for _, r := range reports {
		byDom[r.Domain] = r
	}
	if _, leaked := byDom["g-other.example"]; leaked {
		t.Errorf("proj-a leaked cached domain g-other.example from proj-b")
	}
	if got := byDom["a-warn.example"]; got.Status != HealthStatusDriftWarn || len(got.WarningFields) != 1 {
		t.Errorf("a-warn = %+v, want drift-warn with 1 warning field", got)
	}
	if got := byDom["b-crit.example"]; got.Status != HealthStatusDegraded || len(got.DriftingFields) != 1 {
		t.Errorf("b-crit = %+v, want degraded with 1 drifting field", got)
	}
	if got := byDom["c-miss.example"]; got.Status != HealthStatusDriftWarn || got.CacheMissRate < 0.59 {
		t.Errorf("c-miss = %+v, want drift-warn via cache_miss_rate", got)
	}
	if got := byDom["d-chal1.example"]; got.Status != HealthStatusDriftWarn || got.ChallengeSpike {
		t.Errorf("d-chal1 = %+v, want drift-warn and ChallengeSpike=false", got)
	}
	if got := byDom["e-spike.example"]; got.Status != HealthStatusDegraded || !got.ChallengeSpike {
		t.Errorf("e-spike = %+v, want degraded and ChallengeSpike=true", got)
	}
	if got := byDom["f1-small.example"]; got.Status != HealthStatusHealthy {
		t.Errorf("f1-small = %+v, want healthy (small-sample vacuity guard)", got)
	}
	if got := byDom["f2-fail.example"]; got.Status != HealthStatusDegraded {
		t.Errorf("f2-fail = %+v, want degraded", got)
	}
	// Severity sort order: degraded comes before drift-warn comes before healthy.
	if reports[0].Status != HealthStatusDegraded {
		t.Errorf("reports[0].Status = %s, want degraded first", reports[0].Status)
	}
	if reports[len(reports)-1].Status != HealthStatusHealthy {
		t.Errorf("last report status = %s, want healthy last", reports[len(reports)-1].Status)
	}
}

type fakeRedirectFetcher struct {
	finalURL string
	html     string
}

func (f fakeRedirectFetcher) Fetch(_ context.Context, req fetch.FetchRequest) (*fetch.FetchResponse, error) {
	return &fetch.FetchResponse{
		URL:        req.URL,
		FinalURL:   f.finalURL,
		StatusCode: http.StatusOK,
		Headers:    http.Header{"Content-Type": []string{"text/html; charset=utf-8"}},
		HTML:       []byte(f.html),
	}, nil
}

func TestScrapeRun_SetsDomainUnlessJoined(t *testing.T) {
	t.Parallel()
	db, err := store.Open(filepath.Join(t.TempDir(), "scrape-domain.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }() //nolint:errcheck // test cleanup

	pageHTML := `<!doctype html><html><head><title>Article</title></head><body><article><h1>Hello World</h1><p>This is a full-length article paragraph with enough real words to clear the cleaner quality check cleanly without any issue.</p><p>Second paragraph providing additional meaningful content for trafilatura extraction so that the cleaned markdown is non-empty and valid.</p></article></body></html>`
	deps := Deps{
		DB:      db,
		Fetcher: fakeRedirectFetcher{finalURL: "https://canonical.example/post", html: pageHTML},
	}

	// Standalone scrape stamps domain and updates it to the redirected host.
	res, err := Run(t.Context(), deps, "https://short.example/p", Options{Render: "static"})
	if err != nil {
		t.Fatalf("Run standalone: %v", err)
	}
	row, err := db.GetRun(res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if row.Domain != "canonical.example" {
		t.Errorf("standalone run domain = %q, want canonical.example", row.Domain)
	}

	// Joined scrape (Options.RunID set) must NOT overwrite parent run's domain.
	parentID := store.NewRunID()
	if err := db.BeginRun(parentID, "research"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetRunDomain(parentID, "parent.example"); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(t.Context(), deps, "https://short.example/p", Options{Render: "static", RunID: parentID}); err != nil {
		t.Fatalf("Run joined: %v", err)
	}
	parent, err := db.GetRun(parentID)
	if err != nil {
		t.Fatal(err)
	}
	if parent.Domain != "parent.example" {
		t.Errorf("joined run overwrote parent domain to %q, want parent.example", parent.Domain)
	}
}
