package scrape_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/scrape"
	"github.com/motherlodelab/magpie/selector"
)

func TestRun_PersistsCacheHitAndChallengeCounters(t *testing.T) {
	db := openScrapeDB(t)
	sch := testSchema(t)
	srvURL := scrapeOrigin(t, scrapeHTML)
	u, err := url.Parse(srvURL)
	if err != nil {
		t.Fatal(err)
	}

	// Pre-populate selector cache so scrape.Run hits cache without calling LLM.
	doc := selector.SelectorDoc{
		Domain: u.Host,
		Fields: map[string]selector.FieldSelector{
			"title": {Type: "css", Expr: "h1"},
		},
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.PutSelectors(u.Host, selector.SchemaHash(sch), string(raw), 3); err != nil {
		t.Fatal(err)
	}

	fx := &fakeExtractor{script: map[string]any{"title": "Widget"}}
	res, err := scrape.Run(context.Background(), fakeDeps(db, fx, "k"), srvURL, scrape.Options{
		Schema:   sch,
		Render:   "static",
		Provider: "openai",
		Model:    "gpt-4o-mini",
		UseCache: true,
	})
	if err != nil {
		t.Fatalf("cache-hit Run: %v", err)
	}
	if !res.FromCache {
		t.Fatal("expected FromCache=true")
	}
	info, err := db.GetRun(res.RunID)
	if err != nil {
		t.Fatalf("GetRun cache-hit: %v", err)
	}
	if info.CacheHits != 1 {
		t.Errorf("CacheHits = %d, want 1", info.CacheHits)
	}

	// Challenge error persists challenges=1 on the run row.
	chalDeps := fakeDeps(db, fx, "k")
	chalDeps.Fetcher = &fakeGatedFetcher{errs: map[string]error{
		srvURL + "/blocked": &fetch.ChallengeError{Vendor: "cloudflare", StatusCode: 403, URL: srvURL + "/blocked"},
	}}
	cres, cerr := scrape.Run(context.Background(), chalDeps, srvURL+"/blocked", scrape.Options{Render: "static"})
	var ce *fetch.ChallengeError
	if !errors.As(cerr, &ce) {
		t.Fatalf("err = %v, want *fetch.ChallengeError", cerr)
	}
	cinfo, err := db.GetRun(cres.RunID)
	if err != nil {
		t.Fatalf("GetRun challenge: %v", err)
	}
	if cinfo.Challenges != 1 {
		t.Errorf("Challenges = %d, want 1", cinfo.Challenges)
	}
}

func TestHeal_PersistsCacheHealCounter(t *testing.T) {
	db := openScrapeDB(t)
	sch := testSchema(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		link := ""
		if r.URL.Path == "/a" {
			link = `<a href="/b">next</a>`
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><body><h1>Widget</h1><p>Content</p>` + link + `</body></html>`)) //nolint:errcheck // httptest local
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}

	const runID = "heal-counter-run"
	if err := db.BeginRun(runID, "cache-heal"); err != nil {
		t.Fatal(err)
	}
	fx := &fakeExtractor{script: map[string]any{"title": "Widget"}}
	if _, err := scrape.Heal(context.Background(), db, runID, scrape.HealOptions{
		Domain:    u.Host,
		SeedURL:   srv.URL + "/a",
		Provider:  "openai",
		Model:     "gpt-4o-mini",
		Schema:    sch,
		Extractor: fx,
	}); err != nil {
		t.Fatalf("Heal: %v", err)
	}
	info, err := db.GetRun(runID)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if info.CacheHeals != 1 {
		t.Errorf("CacheHeals = %d, want 1", info.CacheHeals)
	}
}
