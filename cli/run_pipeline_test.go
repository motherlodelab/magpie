package cli

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/motherlodelab/magpie/recipe"
	"github.com/motherlodelab/magpie/store"
)

func newPipelineFixtureSite(t *testing.T) (url string, hits *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	var srv *httptest.Server
	mux := http.NewServeMux()
	mux.HandleFunc("GET /robots.txt", func(w http.ResponseWriter, _ *http.Request) {
		n.Add(1)
		_, _ = fmt.Fprintf(w, "User-agent: *\nAllow: /\nSitemap: %s/sitemap.xml\n", srv.URL) //nolint:errcheck // test server
	})
	mux.HandleFunc("GET /sitemap.xml", func(w http.ResponseWriter, _ *http.Request) {
		n.Add(1)
		w.Header().Set("Content-Type", "application/xml")
		body := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">
  <url><loc>%s/docs/intro</loc></url>
  <url><loc>%s/docs/guide</loc></url>
  <url><loc>%s/docs/intro</loc></url>
  <url><loc>%s/blog/news</loc></url>
  <url><loc>%s/docs/private/secret</loc></url>
</urlset>`, srv.URL, srv.URL, srv.URL, srv.URL, srv.URL)
		_, _ = io.WriteString(w, body) //nolint:errcheck // test server
	})
	page := func(title, heading, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			n.Add(1)
			w.Header().Set("Content-Type", "text/html")
			pad := strings.Repeat("Detailed technical documentation prose for deterministic cleaning. ", 8)
			_, _ = fmt.Fprintf(w, `<!doctype html><html><head><title>%s</title></head><body><main><h1>%s</h1><p>%s</p><h2>Details</h2><p>%s</p></main></body></html>`, title, heading, body, pad) //nolint:errcheck // test server
		}
	}
	mux.HandleFunc("GET /docs/intro", page("Intro Page", "Getting Started", "Welcome to Magpie pipelines introduction."))
	mux.HandleFunc("GET /docs/guide", page("Guide Page", "Pipeline Guide", "Compose multi-stage extraction workflows cleanly."))
	mux.HandleFunc("GET /blog/news", page("Blog News", "News", "Should be excluded by /docs/** filter."))
	mux.HandleFunc("GET /docs/private/secret", page("Private Secret", "Secret", "Should be excluded by /docs/private/** filter."))
	srv = httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL, &n
}

func TestRunCmd_PipelineDryRun(t *testing.T) {
	siteURL, hits := newPipelineFixtureSite(t)
	dbPath := testEnv(t, "cache.db")
	dir := t.TempDir()
	outPath := filepath.Join(dir, "should-not-exist", "rag.jsonl")

	doc := `version: 1
kind: pipeline
name: "Docs to RAG Corpus"
vars:
  site: "https://placeholder.example.com"
steps:
  - id: discover
    type: source
    config:
      mode: map
      url: "${site}"
      limit: 50
  - id: filter
    type: filter
    config:
      include: ["/docs/**"]
      exclude: ["/docs/private/**"]
      dedupe: true
  - id: extract
    type: extract
    config:
      format: markdown
      render: static
  - id: sink
    type: sink
    config:
      format: jsonl
      out: "` + outPath + `"
`
	path := writeRecipe(t, dir, "pipeline.yaml", doc)
	resetGlobals()
	stdout, stderr, err := runRecipeRoot(t, path, "--dry-run", "--var", "site="+siteURL)
	if err != nil {
		t.Fatalf("dry-run failed: %v\nstderr:\n%s", err, stderr)
	}
	d := parseDryRun(t, stdout)
	if d.Kind != string(recipe.KindPipeline) {
		t.Errorf("kind = %q, want pipeline", d.Kind)
	}
	if d.Vars["site"] != siteURL {
		t.Errorf("vars.site = %q, want %q", d.Vars["site"], siteURL)
	}
	var opts struct {
		Steps []recipe.PipelineStep `json:"steps"`
	}
	if err := json.Unmarshal(d.Options, &opts); err != nil {
		t.Fatalf("unmarshal options: %v\n%s", err, d.Options)
	}
	if len(opts.Steps) != 4 {
		t.Fatalf("steps len = %d, want 4", len(opts.Steps))
	}
	if opts.Steps[0].Config["url"] != siteURL {
		t.Errorf("resolved step[0].config.url = %#v, want %q", opts.Steps[0].Config["url"], siteURL)
	}
	if got := hits.Load(); got != 0 {
		t.Errorf("--dry-run made %d HTTP requests, want 0", got)
	}
	if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
		t.Errorf("--dry-run created cache DB %s", dbPath)
	}
	if _, err := os.Stat(outPath); !os.IsNotExist(err) {
		t.Errorf("--dry-run created output file %s", outPath)
	}

	// Invalid pipeline fails pre-I/O with exit 2 (0 HTTP hits, no cache DB).
	t.Run("invalid pipeline exits 2 pre-IO", func(t *testing.T) {
		badCases := []struct {
			name, badDoc, want string
		}{
			{"missing source first", "version: 1\nkind: pipeline\nsteps:\n  - id: f\n    type: filter\n    config: { dedupe: true }\n", `first step must be type "source"`},
			{"duplicate step id", "version: 1\nkind: pipeline\nsteps:\n  - id: s1\n    type: source\n    config: { mode: urls, urls: [\"" + siteURL + "/docs/intro\"] }\n  - id: s1\n    type: sink\n    config: { format: jsonl }\n", `duplicate step id "s1"`},
			{"unknown step key", "version: 1\nkind: pipeline\nsteps:\n  - id: s1\n    type: source\n    weird: true\n    config: { mode: urls, urls: [\"" + siteURL + "/docs/intro\"] }\n", `unknown field "weird"`},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				badDB := testEnv(t, "cache.db")
				resetGlobals()
				p := writeRecipe(t, t.TempDir(), "bad.yaml", tc.badDoc)
				_, stderr, err := runRecipeRoot(t, p)
				if codeOf(err) != 2 || !strings.Contains(stderr, tc.want) {
					t.Errorf("exit %d stderr=%q, want exit 2 containing %q", codeOf(err), stderr, tc.want)
				}
				if got := hits.Load(); got != 0 {
					t.Errorf("invalid pipeline made %d HTTP requests", got)
				}
				if _, err := os.Stat(badDB); !os.IsNotExist(err) {
					t.Errorf("invalid pipeline created cache DB %s", badDB)
				}
			})
		}
	})
}

func TestRunCmd_PipelineEndToEnd(t *testing.T) {
	siteURL, _ := newPipelineFixtureSite(t)

	t.Run("map_filter_extract_transform_jsonl_sink", func(t *testing.T) {
		testEnv(t, "cache.db")
		resetGlobals()
		work := t.TempDir()
		t.Chdir(work)

		doc := `version: 1
kind: pipeline
name: "Docs to RAG Corpus"
vars:
  site: "https://placeholder.example.com"
steps:
  - id: discover
    type: source
    config:
      mode: map
      url: "${site}"
      limit: 20
  - id: filter
    type: filter
    config:
      include: ["/docs/**"]
      exclude: ["/docs/private/**"]
      dedupe: true
  - id: extract
    type: extract
    config:
      format: markdown
      render: static
  - id: transform
    type: transform
    config:
      wasm: []
  - id: sink
    type: sink
    config:
      format: jsonl
      out: "./out/nested/rag.jsonl"
`
		path := writeRecipe(t, t.TempDir(), "docs.yaml", doc)
		_, stderr, err := runRecipeRoot(t, path, "--var", "site="+siteURL)
		if err != nil {
			t.Fatalf("pipeline run failed: %v\nstderr:\n%s", err, stderr)
		}

		raw, err := os.ReadFile(filepath.Join(work, "out", "nested", "rag.jsonl"))
		if err != nil {
			t.Fatalf("read jsonl sink: %v", err)
		}
		lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
		if len(lines) != 2 {
			t.Fatalf("jsonl lines = %d, want 2:\n%s", len(lines), string(raw))
		}
		var recs []map[string]any
		for _, line := range lines {
			var m map[string]any
			if err := json.Unmarshal([]byte(line), &m); err != nil {
				t.Fatalf("invalid jsonl line %q: %v", line, err)
			}
			recs = append(recs, m)
		}
		if recs[0]["url"] != siteURL+"/docs/intro" || recs[0]["title"] != "Intro Page" {
			t.Errorf("rec[0] = %#v, want /docs/intro Intro Page", recs[0])
		}
		if md, _ := recs[0]["markdown"].(string); !strings.Contains(md, "Welcome to Magpie pipelines introduction.") {
			t.Errorf("rec[0].markdown missing expected body: %q", md)
		}
		if recs[1]["url"] != siteURL+"/docs/guide" || recs[1]["title"] != "Guide Page" {
			t.Errorf("rec[1] = %#v, want /docs/guide Guide Page", recs[1])
		}
		if md, _ := recs[1]["markdown"].(string); !strings.Contains(md, "Compose multi-stage extraction workflows cleanly.") {
			t.Errorf("rec[1].markdown missing expected body: %q", md)
		}
	})

	t.Run("urls_filter_extract_csv_sink", func(t *testing.T) {
		testEnv(t, "cache.db")
		resetGlobals()
		work := t.TempDir()
		t.Chdir(work)

		doc := fmt.Sprintf(`version: 1
kind: pipeline
name: "CSV Export"
steps:
  - id: seeds
    type: source
    config:
      mode: urls
      urls:
        - "%s/docs/intro"
        - "%s/docs/intro"
        - "%s/docs/guide"
        - "%s/blog/news"
  - id: filter
    type: filter
    config:
      dedupe: true
      max_items: 2
  - id: extract
    type: extract
    config:
      format: text
      render: static
  - id: sink
    type: sink
    config:
      format: csv
      out: "./out/pages.csv"
`, siteURL, siteURL, siteURL, siteURL)

		path := writeRecipe(t, t.TempDir(), "csv.yaml", doc)
		_, stderr, err := runRecipeRoot(t, path)
		if err != nil {
			t.Fatalf("pipeline csv run failed: %v\nstderr:\n%s", err, stderr)
		}

		f, err := os.Open(filepath.Join(work, "out", "pages.csv"))
		if err != nil {
			t.Fatalf("open csv sink: %v", err)
		}
		defer func() { _ = f.Close() }() //nolint:errcheck // test cleanup
		rows, err := csv.NewReader(f).ReadAll()
		if err != nil {
			t.Fatalf("read csv: %v", err)
		}
		if len(rows) != 3 {
			t.Fatalf("csv rows = %d (header + 2 records expected): %#v", len(rows), rows)
		}
		header := rows[0]
		colIdx := map[string]int{}
		for i, col := range header {
			colIdx[col] = i
		}
		for _, wantCol := range []string{"url", "title", "text"} {
			if _, ok := colIdx[wantCol]; !ok {
				t.Fatalf("csv header %v missing column %q", header, wantCol)
			}
		}
		if rows[1][colIdx["url"]] != siteURL+"/docs/intro" || rows[1][colIdx["title"]] != "Intro Page" {
			t.Errorf("csv row 1 = %v", rows[1])
		}
		if !strings.Contains(rows[1][colIdx["text"]], "Welcome to Magpie pipelines introduction.") {
			t.Errorf("csv row 1 text = %q", rows[1][colIdx["text"]])
		}
		if rows[2][colIdx["url"]] != siteURL+"/docs/guide" || rows[2][colIdx["title"]] != "Guide Page" {
			t.Errorf("csv row 2 = %v", rows[2])
		}
	})

	t.Run("chunked_stdout_jsonl", func(t *testing.T) {
		testEnv(t, "cache.db")
		resetGlobals()

		doc := fmt.Sprintf(`version: 1
kind: pipeline
steps:
  - id: seeds
    type: source
    config:
      mode: urls
      urls: ["%s/docs/intro"]
  - id: extract
    type: extract
    config:
      format: markdown
      chunk_tokens: 32
      render: static
  - id: sink
    type: sink
    config:
      format: jsonl
`, siteURL)
		path := writeRecipe(t, t.TempDir(), "chunks.yaml", doc)
		stdout, stderr, err := runRecipeRoot(t, path)
		if err != nil {
			t.Fatalf("chunked pipeline failed: %v\nstderr:\n%s", err, stderr)
		}
		lines := strings.Split(strings.TrimSpace(stdout), "\n")
		if len(lines) < 2 {
			t.Fatalf("expected >= 2 chunks for 32-token budget, got %d:\n%s", len(lines), stdout)
		}
		var first map[string]any
		if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
			t.Fatalf("chunk jsonl parse: %v", err)
		}
		for _, k := range []string{"url", "title", "heading_path", "chunk_index", "content", "tokens", "hash"} {
			if _, ok := first[k]; !ok {
				t.Errorf("chunk record missing %q: %#v", k, first)
			}
		}
	})

	t.Run("sqlite_and_webhook_sinks", func(t *testing.T) {
		testEnv(t, "cache.db")
		resetGlobals()
		work := t.TempDir()
		t.Chdir(work)

		var webhookBody []byte
		wh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body) //nolint:errcheck // test server
			webhookBody = b
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(wh.Close)

		doc := fmt.Sprintf(`version: 1
kind: pipeline
steps:
  - id: seeds
    type: source
    config:
      mode: urls
      urls: ["%s/docs/intro"]
  - id: extract
    type: extract
    config:
      format: markdown
      render: static
  - id: db_sink
    type: sink
    config:
      format: sqlite
      out: "./out/records.db"
  - id: hook_sink
    type: sink
    config:
      format: webhook
      url: "%s"
`, siteURL, wh.URL)
		path := writeRecipe(t, t.TempDir(), "multi-sink.yaml", doc)
		_, stderr, err := runRecipeRoot(t, path)
		if err != nil {
			t.Fatalf("multi-sink pipeline failed: %v\nstderr:\n%s", err, stderr)
		}

		db, err := store.Open(filepath.Join(work, "out", "records.db"))
		if err != nil {
			t.Fatalf("open sqlite sink db: %v", err)
		}
		defer func() { _ = db.Close() }() //nolint:errcheck // test cleanup
		runs, err := db.ListRuns(10)
		if err != nil || len(runs) == 0 {
			t.Fatalf("sqlite sink runs = %v, err = %v", runs, err)
		}
		recs, err := db.ListRecords(runs[0].RunID, 0, 10)
		if err != nil || len(recs) != 1 {
			t.Fatalf("sqlite sink records = %v, err = %v", recs, err)
		}

		var payload map[string]any
		if err := json.Unmarshal(webhookBody, &payload); err != nil {
			t.Fatalf("webhook payload invalid JSON: %v (%q)", err, string(webhookBody))
		}
		if payload["count"] != float64(1) {
			t.Errorf("webhook payload count = %#v, want 1", payload["count"])
		}
	})
}
