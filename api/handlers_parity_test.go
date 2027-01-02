package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/motherlodelab/magpie/store"
)

func TestAPI_ParityEndpoints(t *testing.T) {
	s, f, ts := jobsServer(t, 1, false)

	// Seed a snapshot + archive doc so archive/search and stats have real data.
	if err := s.deps.DB.BeginRun("run-parity-1", "scrape"); err != nil {
		t.Fatal(err)
	}
	if err := s.deps.DB.LogFetch("run-parity-1", 1024, 42); err != nil {
		t.Fatal(err)
	}
	if err := s.deps.DB.FinishRun("run-parity-1", 1, 0, "ok"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.deps.DB.PutSnapshot(f.URL+"/", "hash-parity-1", "# Widget Store\n\nUniqueParityArchiveToken widget catalog", true); err != nil {
		t.Fatal(err)
	}

	t.Run("archive_search", func(t *testing.T) {
		code, body, _ := post(t, ts, "/api/v1/archive/search", `{"q":"UniqueParityArchiveToken","limit":5}`)
		if code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", code, body)
		}
		var out ArchiveSearchResponse
		if err := json.Unmarshal([]byte(body), &out); err != nil {
			t.Fatal(err)
		}
		if len(out.Hits) != 1 || out.Mode != "fts" {
			t.Fatalf("hits = %+v, mode = %q, want 1 hit in fts mode", out.Hits, out.Mode)
		}
		// Invalid mode -> 400.
		code, _, _ = post(t, ts, "/api/v1/archive/search", `{"q":"widget","mode":"bogus"}`)
		if code != http.StatusBadRequest {
			t.Errorf("invalid mode status = %d, want 400", code)
		}
	})

	t.Run("verticals_list_and_schema", func(t *testing.T) {
		code, body, _ := get(t, ts, "/api/v1/verticals")
		if code != http.StatusOK {
			t.Fatalf("GET /api/v1/verticals status = %d, body = %s", code, body)
		}
		var list VerticalsResponse
		if err := json.Unmarshal([]byte(body), &list); err != nil {
			t.Fatal(err)
		}
		if len(list.Verticals) == 0 {
			t.Fatalf("verticals list is empty")
		}
		first := list.Verticals[0].Name
		code, body, _ = get(t, ts, "/api/v1/verticals/"+first+"/schema")
		if code != http.StatusOK {
			t.Fatalf("GET /api/v1/verticals/%s/schema status = %d, body = %s", first, code, body)
		}
		var schOut VerticalSchemaResponse
		if err := json.Unmarshal([]byte(body), &schOut); err != nil {
			t.Fatal(err)
		}
		if schOut.Name != first || len(schOut.Schema) == 0 {
			t.Errorf("schema response = %+v", schOut)
		}
		// Unknown vertical -> 404.
		code, _, _ = get(t, ts, "/api/v1/verticals/does-not-exist/schema")
		if code != http.StatusNotFound {
			t.Errorf("unknown vertical status = %d, want 404", code)
		}
	})

	t.Run("brand", func(t *testing.T) {
		code, body, _ := post(t, ts, "/api/v1/brand", `{"url":"`+f.URL+`/"}`)
		if code != http.StatusOK {
			t.Fatalf("POST /api/v1/brand status = %d, body = %s", code, body)
		}
		var out BrandResponse
		if err := json.Unmarshal([]byte(body), &out); err != nil {
			t.Fatal(err)
		}
		if out.URL == "" || out.Title == "" {
			t.Errorf("brand response = %+v", out)
		}
		// Empty URL -> 400.
		code, _, _ = post(t, ts, "/api/v1/brand", `{}`)
		if code != http.StatusBadRequest {
			t.Errorf("empty brand url status = %d, want 400", code)
		}
	})

	t.Run("summarize", func(t *testing.T) {
		code, body, _ := post(t, ts, "/api/v1/summarize", `{"url":"`+f.URL+`/","max_sentences":2}`)
		if code != http.StatusOK {
			t.Fatalf("POST /api/v1/summarize status = %d, body = %s", code, body)
		}
		var out SummarizeResponse
		if err := json.Unmarshal([]byte(body), &out); err != nil {
			t.Fatal(err)
		}
		if out.Summary == "" {
			t.Errorf("summarize response missing summary: %+v", out)
		}
		// Empty URL -> 400.
		code, _, _ = post(t, ts, "/api/v1/summarize", `{}`)
		if code != http.StatusBadRequest {
			t.Errorf("empty summarize url status = %d, want 400", code)
		}
	})

	t.Run("stats", func(t *testing.T) {
		code, body, _ := get(t, ts, "/api/v1/stats")
		if code != http.StatusOK {
			t.Fatalf("GET /api/v1/stats status = %d, body = %s", code, body)
		}
		var out StatsResponse
		if err := json.Unmarshal([]byte(body), &out); err != nil {
			t.Fatal(err)
		}
		if out.Runs < 1 {
			t.Errorf("stats.Runs = %d, want >= 1", out.Runs)
		}
		// Invalid since -> 400.
		code, _, _ = get(t, ts, "/api/v1/stats?since=not-a-date")
		if code != http.StatusBadRequest {
			t.Errorf("invalid since status = %d, want 400", code)
		}
	})

	t.Run("recipes_run_scrape_dryrun_crawl_and_reject_watch", func(t *testing.T) {
		// 1. Dry-run scrape recipe -> 200 with {kind, vars, options}.
		scrapeYAML := "version: 1\nkind: scrape\nvars:\n  target: " + f.URL + "/\nurl: ${target}\n"
		reqBody, err := json.Marshal(RecipeRunRequest{Recipe: scrapeYAML, DryRun: true})
		if err != nil {
			t.Fatal(err)
		}
		code, body, _ := post(t, ts, "/api/v1/recipes/run", string(reqBody))
		if code != http.StatusOK {
			t.Fatalf("dry_run status = %d, body = %s", code, body)
		}
		var dry RecipeRunResponse
		if err := json.Unmarshal([]byte(body), &dry); err != nil {
			t.Fatal(err)
		}
		if dry.Kind != "scrape" || !dry.DryRun || dry.Options == nil {
			t.Errorf("dry_run = %+v", dry)
		}

		// 1b. Dry-run scrape recipe WITH schema -> 200 and valid JSON (regression for Major #1).
		schemaPath := filepath.Join(s.deps.SchemaDir, "item.json")
		if err := os.WriteFile(schemaPath, []byte(`{"type":"object","properties":{"title":{"type":"string"},"url":{"type":"string","format":"uri"}},"required":["title"]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		scrapeWithSchemaYAML := "version: 1\nkind: scrape\nurl: " + f.URL + "/\nschema: item\n"
		reqBody, err = json.Marshal(RecipeRunRequest{Recipe: scrapeWithSchemaYAML, DryRun: true})
		if err != nil {
			t.Fatal(err)
		}
		code, body, _ = post(t, ts, "/api/v1/recipes/run", string(reqBody))
		if code != http.StatusOK {
			t.Fatalf("dry_run with schema status = %d, body = %s", code, body)
		}
		var drySch RecipeRunResponse
		if err := json.Unmarshal([]byte(body), &drySch); err != nil {
			t.Fatalf("dry_run with schema invalid json: %v (body=%s)", err, body)
		}
		if drySch.Kind != "scrape" || !drySch.DryRun || drySch.Options == nil {
			t.Errorf("dry_run with schema = %+v", drySch)
		}

		// 2. Sync scrape recipe -> 200 with result.
		reqBody, err = json.Marshal(RecipeRunRequest{Recipe: scrapeYAML})
		if err != nil {
			t.Fatal(err)
		}
		code, body, _ = post(t, ts, "/api/v1/recipes/run", string(reqBody))
		if code != http.StatusOK {
			t.Fatalf("sync scrape recipe status = %d, body = %s", code, body)
		}
		var syncOut RecipeRunResponse
		if err := json.Unmarshal([]byte(body), &syncOut); err != nil {
			t.Fatal(err)
		}
		if syncOut.Kind != "scrape" || syncOut.Result == nil {
			t.Errorf("sync scrape = %+v", syncOut)
		}

		// 3. Async crawl recipe -> 202 + poll /api/v1/runs/{id}.
		crawlYAML := "version: 1\nkind: crawl\nurl: " + f.URL + "/crawl\ncorpus: true\nmax_pages: 2\nignore_robots: true\n"
		reqBody, err = json.Marshal(RecipeRunRequest{Recipe: crawlYAML})
		if err != nil {
			t.Fatal(err)
		}
		code, body, _ = post(t, ts, "/api/v1/recipes/run", string(reqBody))
		if code != http.StatusAccepted {
			t.Fatalf("crawl recipe status = %d, body = %s, want 202", code, body)
		}
		var acc JobAccepted
		if err := json.Unmarshal([]byte(body), &acc); err != nil {
			t.Fatal(err)
		}
		if acc.ID == "" || acc.StatusURL == "" {
			t.Fatalf("crawl accepted = %+v", acc)
		}
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			c, b, _ := get(t, ts, acc.StatusURL)
			if c != http.StatusOK {
				t.Fatalf("poll %s status = %d", acc.StatusURL, c)
			}
			var j Job
			if err := json.Unmarshal([]byte(b), &j); err != nil {
				t.Fatal(err)
			}
			if isTerminal(j.Status) {
				if j.Status != store.JobCompleted {
					t.Fatalf("crawl recipe job status = %q err = %q", j.Status, j.Error)
				}
				break
			}
			time.Sleep(20 * time.Millisecond)
		}

		// 4. Unsupported kind: watch -> 400.
		watchYAML := "version: 1\nkind: watch\nurl: " + f.URL + "/\nonce: true\n"
		reqBody, err = json.Marshal(RecipeRunRequest{Recipe: watchYAML})
		if err != nil {
			t.Fatal(err)
		}
		code, body, _ = post(t, ts, "/api/v1/recipes/run", string(reqBody))
		if code != http.StatusBadRequest || !strings.Contains(body, "watch") {
			t.Errorf("watch recipe = %d %s, want 400 mentioning watch", code, body)
		}
	})
}

func TestAPI_ScrapeAndCrawlNewFields(t *testing.T) {
	_, f, ts := jobsServer(t, 1, false)

	// POST /api/v1/scrape accepts include, exclude, block_assets, block_trackers.
	code, body, _ := post(t, ts, "/api/v1/scrape", `{"url":"`+f.URL+`/","include":["body"],"exclude":["nav"],"block_assets":true,"block_trackers":true}`)
	if code != http.StatusOK {
		t.Fatalf("scrape with new fields status = %d, body = %s", code, body)
	}

	// POST /api/v1/crawl accepts block_assets, block_trackers.
	code, body, _ = post(t, ts, "/api/v1/crawl", `{"url":"`+f.URL+`/crawl","max_pages":1,"ignore_robots":true,"block_assets":true,"block_trackers":true,"wait":true}`)
	if code != http.StatusOK {
		t.Fatalf("crawl with new fields status = %d, body = %s", code, body)
	}
}

func TestFirecrawlCompat_MetadataFields(t *testing.T) {
	_, _, _, _, ts := syncServer(t, CompatFirecrawl)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if _, err := w.Write([]byte(`<!doctype html><html><head><title>Linked Article</title></head><body><article><h1>Linked Article</h1><p>This article introduces our platform and explains how developers build fast web scrapers using structured pipelines and deterministic selectors.</p><p>Read more in <a href="https://example.com/docs">the documentation</a> and explore <a href="https://example.com/guide">the user guide</a> for additional details and worked examples.</p><p>A third paragraph ensures the main content extractor retains the entire article body cleanly without falling back to a bare text heuristic.</p></article></body></html>`)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	t.Cleanup(srv.Close)

	code, body, _ := post(t, ts, "/v2/scrape", `{"url":"`+srv.URL+`/","formats":["markdown","links"]}`)
	if code != http.StatusOK {
		t.Fatalf("POST /v2/scrape status = %d, body = %s", code, body)
	}
	var resp struct {
		Success bool `json:"success"`
		Data    struct {
			Links    []string       `json:"links"`
			Metadata map[string]any `json:"metadata"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Success {
		t.Fatalf("success = false: %s", body)
	}
	if sc, ok := resp.Data.Metadata["statusCode"].(float64); !ok || int(sc) != 200 {
		t.Errorf("metadata.statusCode = %v, want 200", resp.Data.Metadata["statusCode"])
	}
	if ct, ok := resp.Data.Metadata["contentType"].(string); !ok || !strings.Contains(ct, "text/html") {
		t.Errorf("metadata.contentType = %v, want text/html", resp.Data.Metadata["contentType"])
	}
	if len(resp.Data.Links) == 0 {
		t.Errorf("data.links is empty, want links extracted when formats includes links")
	}

	// Without "links" in formats, data.links must be omitted.
	code, body, _ = post(t, ts, "/v2/scrape", `{"url":"`+srv.URL+`/","formats":["markdown"]}`)
	if code != http.StatusOK {
		t.Fatalf("POST /v2/scrape (markdown only) status = %d, body = %s", code, body)
	}
	var mdOnly struct {
		Success bool `json:"success"`
		Data    struct {
			Links []string `json:"links"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &mdOnly); err != nil {
		t.Fatal(err)
	}
	if len(mdOnly.Data.Links) != 0 {
		t.Errorf("data.links = %v, want omitted when formats does not include links", mdOnly.Data.Links)
	}
}
