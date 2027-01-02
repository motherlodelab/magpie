package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/jobs"
	"github.com/motherlodelab/magpie/scrape"
	"github.com/motherlodelab/magpie/store"
)

type stubExtractRec struct {
	rec       map[string]any
	promptErr error
}

func (e stubExtractRec) Name() string { return "stub" }

func (e stubExtractRec) Extract(_ context.Context, _ extract.ExtractInput) (extract.ExtractResult, error) {
	return extract.ExtractResult{
		Record:   e.rec,
		Provider: "stub",
		Model:    "stub-model",
		Usage:    extract.TokenUsage{PromptTokens: 10, CompletionTokens: 5, USDEstimate: 0.001},
	}, nil
}

func (e stubExtractRec) PromptText(_ context.Context, _, _ string) (string, extract.TokenUsage, error) {
	if e.promptErr != nil {
		return "", extract.TokenUsage{}, e.promptErr
	}
	return "First sentence. Second sentence.", extract.TokenUsage{PromptTokens: 12, CompletionTokens: 6, USDEstimate: 0.001}, nil
}

func TestAPI_TagsRunSourceAsAPI(t *testing.T) {
	f := newFixture(t)
	db, err := store.Open(filepath.Join(t.TempDir(), "api.db"))
	if err != nil {
		t.Fatal(err)
	}
	reg, err := jobs.Open(jobs.Options{DB: db, MaxConcurrent: 1, Base: t.Context()})
	if err != nil {
		t.Fatal(err)
	}
	var failPrompt atomic.Bool
	s := New(Deps{
		DB: db,
		ScrapeDeps: scrape.Deps{
			DB:        db,
			APIKeyFor: func(string) string { return "test-key" },
			ExtractorFor: func(provider, key, model string, _ *extract.Schema, _ string) (extract.Extractor, error) {
				var perr error
				if failPrompt.Load() {
					perr = errors.New("stub prompt failure")
				}
				return stubExtractRec{rec: map[string]any{"title": "ok"}, promptErr: perr}, nil
			},
		},
		Jobs:            reg,
		DefaultProvider: "stub",
		DefaultModel:    "m1",
		Compat:          CompatFirecrawl,
		Version:         "test",
		SchemaDir:       t.TempDir(),
	})
	mux := http.NewServeMux()
	s.Mount(mux, passGuard)
	ts := httptest.NewServer(mux)
	t.Cleanup(func() {
		ts.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := reg.Close(ctx); err != nil {
			t.Errorf("reg.Close: %v", err)
		}
		if err := db.Close(); err != nil {
			t.Errorf("db.Close: %v", err)
		}
	})

	// 1. POST /api/v1/scrape
	if code, body, _ := post(t, ts, "/api/v1/scrape", `{"url":"`+f.URL+`/"}`); code != http.StatusOK {
		t.Fatalf("POST /api/v1/scrape = %d %s", code, body)
	}

	// 2. POST /api/v1/batch (2 URLs)
	if code, body, _ := post(t, ts, "/api/v1/batch", `{"urls":["`+f.URL+`/page1","`+f.URL+`/page2"]}`); code != http.StatusOK {
		t.Fatalf("POST /api/v1/batch = %d %s", code, body)
	}

	// 3. POST /api/v1/extract
	if code, body, _ := post(t, ts, "/api/v1/extract", `{"content":"# Hi","content_type":"markdown","schema":{"type":"object","properties":{"title":{"type":"string"}}}}`); code != http.StatusOK {
		t.Fatalf("POST /api/v1/extract = %d %s", code, body)
	}

	// 4. POST /api/v1/recipes/run (scrape recipe)
	recipeYAML := "version: 1\\nkind: scrape\\nurl: " + f.URL + "/page3\\n"
	if code, body, _ := post(t, ts, "/api/v1/recipes/run", `{"recipe":"`+recipeYAML+`"}`); code != http.StatusOK {
		t.Fatalf("POST /api/v1/recipes/run = %d %s", code, body)
	}

	// 5. POST /v2/scrape (Firecrawl compat)
	if code, body, _ := post(t, ts, "/v2/scrape", `{"url":"`+f.URL+`/page1","formats":["markdown"]}`); code != http.StatusOK {
		t.Fatalf("POST /v2/scrape = %d %s", code, body)
	}

	// 6. POST /api/v1/crawl (async job, poll until terminal)
	code, body, _ := post(t, ts, "/api/v1/crawl", `{"url":"`+f.URL+`/crawl","max_pages":2,"no_sitemap":true}`)
	if code != http.StatusAccepted {
		t.Fatalf("POST /api/v1/crawl = %d %s", code, body)
	}
	var acc JobAccepted
	if err := json.Unmarshal([]byte(body), &acc); err != nil {
		t.Fatalf("unmarshal JobAccepted: %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		c, b, _ := get(t, ts, acc.StatusURL)
		if c != http.StatusOK {
			t.Fatalf("GET %s = %d %s", acc.StatusURL, c, b)
		}
		var j Job
		if err := json.Unmarshal([]byte(b), &j); err != nil {
			t.Fatalf("unmarshal Job: %v", err)
		}
		if isTerminal(j.Status) {
			if j.Status != store.JobCompleted {
				t.Fatalf("crawl job status = %q (err=%q), want completed", j.Status, j.Error)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("crawl job %s timed out", acc.ID)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// 7. POST /api/v1/search with scrape_top > 0 (single-query and multi-query) + POST /v2/search
	searx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"results":[{"title":"Widget","url":"` + f.URL + `/page1","content":"snip"}]}`)) //nolint:errcheck // test fixture
	}))
	t.Cleanup(searx.Close)
	t.Setenv("MAGPIE_SEARXNG_URL", searx.URL)

	if code, body, _ := post(t, ts, "/api/v1/search", `{"query":"widget","provider":"searxng","scrape_top":1}`); code != http.StatusOK {
		t.Fatalf("POST /api/v1/search (single) = %d %s", code, body)
	}
	if code, body, _ := post(t, ts, "/api/v1/search", `{"queries":["widget"],"engines":["searxng"],"scrape_top":1}`); code != http.StatusOK {
		t.Fatalf("POST /api/v1/search (multi) = %d %s", code, body)
	}
	if code, body, _ := post(t, ts, "/v2/search", `{"query":"widget","provider":"searxng","limit":1,"scrapeOptions":{"formats":["markdown"]}}`); code != http.StatusOK {
		t.Fatalf("POST /v2/search = %d %s", code, body)
	}

	// 8. POST /api/v1/summarize (success + post-BeginRun error path)
	if code, body, _ := post(t, ts, "/api/v1/summarize", `{"url":"`+f.URL+`/","max_sentences":2}`); code != http.StatusOK {
		t.Fatalf("POST /api/v1/summarize (ok) = %d %s", code, body)
	}
	failPrompt.Store(true)
	if code, body, _ := post(t, ts, "/api/v1/summarize", `{"url":"`+f.URL+`/page2","max_sentences":2}`); code == http.StatusOK {
		t.Fatalf("POST /api/v1/summarize (err) unexpectedly returned 200: %s", body)
	}
	failPrompt.Store(false)

	runs, err := db.ListRuns(50)
	if err != nil {
		t.Fatalf("ListRuns: %v", err)
	}
	// Expect at least: 1 scrape + 2 batch + 1 extract + 1 recipe-scrape + 1 compat-scrape + 1 crawl
	// + 3 search scrape_top + 4 summarize (2 scrape + 2 summarize) = 14 runs.
	if len(runs) < 14 {
		t.Fatalf("len(runs) = %d, want >= 14", len(runs))
	}
	for _, r := range runs {
		if r.Source != "api" {
			t.Errorf("run %s (cmd=%s, status=%s) source = %q, want %q", r.RunID, r.Command, r.Status, r.Source, "api")
		}
	}
}

func TestAPI_OpenAPIBaseURLAndLiveDefaults(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "api.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("db.Close: %v", err)
		}
	})

	// 1. Custom BaseURL (trimmed) overrides servers[0].url; empty BaseURL preserves default.
	sCustom := New(Deps{DB: db, ScrapeDeps: scrape.Deps{DB: db}, Version: "test", BaseURL: "  http://127.0.0.1:18442  "})
	docCustom := openAPIDoc(t, sCustom)
	if srv := docCustom["servers"].([]any); len(srv) != 1 || srv[0].(map[string]any)["url"] != "http://127.0.0.1:18442" { //nolint:forcetypeassert // shape under test
		t.Errorf("custom BaseURL servers = %v, want http://127.0.0.1:18442", srv)
	}
	sDefault := New(Deps{DB: db, ScrapeDeps: scrape.Deps{DB: db}, Version: "test"})
	docDefault := openAPIDoc(t, sDefault)
	if srv := docDefault["servers"].([]any); len(srv) != 1 || srv[0].(map[string]any)["url"] != "http://127.0.0.1:8080" { //nolint:forcetypeassert // shape under test
		t.Errorf("default BaseURL servers = %v, want http://127.0.0.1:8080", srv)
	}

	// 2. ResolveDefaults updates provider/model/maxCost per request without rebuilding Server.
	var mu sync.Mutex
	live := RuntimeDefaults{
		DefaultProvider: "openai",
		DefaultModel:    "model-v1",
		MaxCost:         0.25,
	}
	var seen []struct{ provider, model string }
	sLive := New(Deps{
		DB: db,
		ScrapeDeps: scrape.Deps{
			DB:        db,
			APIKeyFor: func(string) string { return "test-key" },
			ExtractorFor: func(provider, key, model string, _ *extract.Schema, _ string) (extract.Extractor, error) {
				mu.Lock()
				seen = append(seen, struct{ provider, model string }{provider, model})
				mu.Unlock()
				return stubExtractRec{rec: map[string]any{"title": model}}, nil
			},
		},
		ResolveDefaults: func() RuntimeDefaults {
			mu.Lock()
			defer mu.Unlock()
			return live
		},
		Version: "test",
	})
	mux := http.NewServeMux()
	sLive.Mount(mux, passGuard)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	reqBody := `{"content":"# Hello","content_type":"markdown","schema":{"type":"object","properties":{"title":{"type":"string"}}}}`
	if code, body, _ := post(t, ts, "/api/v1/extract", reqBody); code != http.StatusOK {
		t.Fatalf("req 1 = %d %s", code, body)
	}

	mu.Lock()
	live.DefaultProvider = "anthropic"
	live.DefaultModel = "model-v2"
	live.MaxCost = 1.50
	mu.Unlock()

	if code, body, _ := post(t, ts, "/api/v1/extract", reqBody); code != http.StatusOK {
		t.Fatalf("req 2 = %d %s", code, body)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 2 {
		t.Fatalf("seen %d extractor calls, want 2", len(seen))
	}
	if seen[0].provider != "openai" || seen[0].model != "model-v1" {
		t.Errorf("req 1 saw (%q, %q), want (openai, model-v1)", seen[0].provider, seen[0].model)
	}
	if seen[1].provider != "anthropic" || seen[1].model != "model-v2" {
		t.Errorf("req 2 saw (%q, %q), want (anthropic, model-v2)", seen[1].provider, seen[1].model)
	}
}
