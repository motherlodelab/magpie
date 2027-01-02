package cli

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/recipe"
	"github.com/motherlodelab/magpie/store"
	"github.com/parquet-go/parquet-go"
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

	t.Run("parquet_roundtrip_column_order", func(t *testing.T) {
		testEnv(t, "cache.db")
		resetGlobals()
		work := t.TempDir()
		t.Chdir(work)

		doc := fmt.Sprintf(`version: 1
kind: pipeline
steps:
  - id: seeds
    type: source
    config:
      mode: urls
      urls: ["%s/docs/intro", "%s/docs/guide"]
  - id: extract
    type: extract
    config:
      format: markdown
      render: static
  - id: sink
    type: sink
    config:
      format: parquet
      out: "./out/pages.parquet"
`, siteURL, siteURL)
		path := writeRecipe(t, t.TempDir(), "pq.yaml", doc)
		_, stderr, err := runRecipeRoot(t, path)
		if err != nil {
			t.Fatalf("parquet pipeline failed: %v\nstderr:\n%s", err, stderr)
		}

		type pqRow struct {
			URL      string `parquet:"url,optional"`
			Title    string `parquet:"title,optional"`
			Markdown string `parquet:"markdown,optional"`
		}
		rows, err := parquet.ReadFile[pqRow](filepath.Join(work, "out", "pages.parquet"))
		if err != nil {
			t.Fatalf("parquet.ReadFile: %v", err)
		}
		if len(rows) != 2 {
			t.Fatalf("parquet rows = %d, want 2", len(rows))
		}
		if rows[0].URL != siteURL+"/docs/intro" {
			t.Errorf("row[0].URL = %q, want %q (columns swapped?)", rows[0].URL, siteURL+"/docs/intro")
		}
		if rows[0].Title != "Intro Page" {
			t.Errorf("row[0].Title = %q, want %q (columns swapped?)", rows[0].Title, "Intro Page")
		}
		if !strings.Contains(rows[0].Markdown, "Welcome to Magpie pipelines introduction.") {
			t.Errorf("row[0].Markdown = %q, missing body", rows[0].Markdown)
		}
		if rows[1].URL != siteURL+"/docs/guide" || rows[1].Title != "Guide Page" {
			t.Errorf("row[1] = %+v, want /docs/guide + Guide Page", rows[1])
		}
	})

	t.Run("zero_record_xlsx_and_parquet_skip_file_creation", func(t *testing.T) {
		testEnv(t, "cache.db")
		resetGlobals()
		work := t.TempDir()
		t.Chdir(work)

		doc := fmt.Sprintf(`version: 1
kind: pipeline
steps:
  - id: seeds
    type: source
    config:
      mode: urls
      urls: ["%s/blog/news"]
  - id: filter
    type: filter
    config:
      include: ["/docs/**"]
  - id: extract
    type: extract
    config:
      format: markdown
      render: static
  - id: xlsx_sink
    type: sink
    config:
      format: xlsx
      out: "./out/empty.xlsx"
  - id: pq_sink
    type: sink
    config:
      format: parquet
      out: "./out/empty.parquet"
`, siteURL)
		path := writeRecipe(t, t.TempDir(), "empty.yaml", doc)
		_, stderr, err := runRecipeRoot(t, path)
		if err != nil {
			t.Fatalf("empty pipeline failed: %v\nstderr:\n%s", err, stderr)
		}
		for _, p := range []string{filepath.Join(work, "out", "empty.xlsx"), filepath.Join(work, "out", "empty.parquet")} {
			if _, err := os.Stat(p); !os.IsNotExist(err) {
				t.Errorf("0-record sink created stray file %s", p)
			}
		}
	})
}

func TestRunCmd_PipelineWASMAndProjectTag(t *testing.T) {
	dbPath := testEnv(t, "cache.db")
	resetGlobals()
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatalf("abs repo root: %v", err)
	}
	work := t.TempDir()
	t.Chdir(work)

	// Compile real examples/wasm/redact-pii plugin.
	redactWasm := filepath.Join(work, "redact.wasm")
	buildWasm := func(srcDir, outPath string) {
		t.Helper()
		cmd := exec.Command("go", "build", "-buildmode=c-shared", "-o", outPath, ".")
		cmd.Dir = srcDir
		cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("compile wasm %s: %v\n%s", srcDir, err, out)
		}
	}
	buildWasm(filepath.Join(repoRoot, "examples", "wasm", "redact-pii"), redactWasm)

	// Compile a drop-null plugin that drops records whose title is "Drop Me".
	dropSrcDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dropSrcDir, "go.mod"), []byte("module dropguest\n\ngo 1.24\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dropMain := `package main

import (
	"encoding/json"
	"unsafe"
)

//go:wasmimport magpie magpie_get_input
func magpieGetInput() uint64

//go:wasmimport magpie magpie_set_output
func magpieSetOutput(ptr, length uint32)

var allocs [][]byte

//go:wasmexport magpie_api_version
func magpieAPIVersion() uint32 { return 10000 }

//go:wasmexport magpie_alloc
func magpieAlloc(size uint32) uint32 {
	if size == 0 {
		return 0
	}
	b := make([]byte, size)
	allocs = append(allocs, b)
	return uint32(uintptr(unsafe.Pointer(&b[0])))
}

func unpack(v uint64) []byte {
	ptr, length := uint32(v>>32), uint32(v)
	if ptr == 0 || length == 0 {
		return nil
	}
	return unsafe.Slice((*byte)(unsafe.Pointer(uintptr(ptr))), length)
}

//go:wasmexport run
func run() uint32 {
	var rec map[string]any
	if err := json.Unmarshal(unpack(magpieGetInput()), &rec); err != nil {
		return 1
	}
	if rec["title"] == "Drop Me" {
		out := []byte("null")
		magpieSetOutput(uint32(uintptr(unsafe.Pointer(&out[0]))), uint32(len(out)))
		return 0
	}
	out, err := json.Marshal(rec)
	if err != nil {
		return 2
	}
	magpieSetOutput(uint32(uintptr(unsafe.Pointer(&out[0]))), uint32(len(out)))
	return 0
}

func main() {}
`
	if err := os.WriteFile(filepath.Join(dropSrcDir, "main.go"), []byte(dropMain), 0o600); err != nil {
		t.Fatal(err)
	}
	dropWasm := filepath.Join(work, "drop.wasm")
	buildWasm(dropSrcDir, dropWasm)

	mux := http.NewServeMux()
	pad := strings.Repeat("Structured pipeline test content for extraction. ", 8)
	mux.HandleFunc("GET /keep", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprintf(w, `<!doctype html><html><head><title>Keep Page</title></head><body><main><h1>Keep</h1><p>Contact alice@example.com for details.</p><p>%s</p></main></body></html>`, pad) //nolint:errcheck // test server
	})
	mux.HandleFunc("GET /drop", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprintf(w, `<!doctype html><html><head><title>Drop Me</title></head><body><main><h1>Drop</h1><p>This record should be dropped by WASM.</p><p>%s</p></main></body></html>`, pad) //nolint:errcheck // test server
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	doc := fmt.Sprintf(`version: 1
kind: pipeline
steps:
  - id: seeds
    type: source
    config:
      mode: urls
      urls: ["%s/keep", "%s/drop"]
  - id: extract
    type: extract
    config:
      format: markdown
      render: static
  - id: transform
    type: transform
    config:
      wasm:
        - %q
        - %q
  - id: jsonl_sink
    type: sink
    config:
      format: jsonl
      out: "./out/final.jsonl"
  - id: sqlite_sink
    type: sink
    config:
      format: sqlite
      out: "./out/sink.db"
`, srv.URL, srv.URL, redactWasm, dropWasm)

	pipelinePath := writeRecipe(t, t.TempDir(), "wasm-project.yaml", doc)
	_, stderr, err := runRoot(t, "--project", "acme", "run", pipelinePath)
	if err != nil {
		t.Fatalf("pipeline with wasm + --project failed: %v\nstderr:\n%s", err, stderr)
	}

	raw, err := os.ReadFile(filepath.Join(work, "out", "final.jsonl"))
	if err != nil {
		t.Fatalf("read final.jsonl: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 1 {
		t.Fatalf("expected 1 surviving record after drop-null WASM, got %d:\n%s", len(lines), string(raw))
	}
	var rec map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &rec); err != nil {
		t.Fatalf("unmarshal jsonl record: %v", err)
	}
	md, _ := rec["markdown"].(string)
	if strings.Contains(md, "alice@example.com") {
		t.Errorf("PII email was not redacted: %q", md)
	}
	if !strings.Contains(md, "[REDACTED]") {
		t.Errorf("expected [REDACTED] in markdown: %q", md)
	}

	// Verify cache.db runs are tagged with project_id == "acme".
	cacheDB, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open cache.db: %v", err)
	}
	defer func() { _ = cacheDB.Close() }() //nolint:errcheck // test cleanup
	runs, err := cacheDB.ListRuns(20)
	if err != nil || len(runs) == 0 {
		t.Fatalf("cache.db ListRuns = %v, err = %v", runs, err)
	}
	for _, r := range runs {
		if r.ProjectID != "acme" {
			t.Errorf("cache.db run %s (%s) project_id = %q, want acme", r.RunID, r.Command, r.ProjectID)
		}
	}

	// Verify sqlite sink run is also tagged with project_id == "acme".
	sinkDB, err := store.Open(filepath.Join(work, "out", "sink.db"))
	if err != nil {
		t.Fatalf("open sink.db: %v", err)
	}
	defer func() { _ = sinkDB.Close() }() //nolint:errcheck // test cleanup
	sinkRuns, err := sinkDB.ListRuns(10)
	if err != nil || len(sinkRuns) != 1 {
		t.Fatalf("sink.db ListRuns = %v, err = %v", sinkRuns, err)
	}
	if sinkRuns[0].ProjectID != "acme" {
		t.Errorf("sink.db run %s project_id = %q, want acme", sinkRuns[0].RunID, sinkRuns[0].ProjectID)
	}
}

type fakeDossierFetcher struct {
	bodies map[string][]byte
	failOn string
}

func (f *fakeDossierFetcher) Fetch(_ context.Context, req fetch.FetchRequest) (*fetch.FetchResponse, error) {
	if f.failOn != "" && strings.Contains(req.URL, f.failOn) {
		return &fetch.FetchResponse{URL: req.URL, FinalURL: req.URL, StatusCode: 500}, nil
	}
	for substr, body := range f.bodies {
		if strings.Contains(req.URL, substr) {
			return &fetch.FetchResponse{URL: req.URL, FinalURL: req.URL, StatusCode: 200, HTML: body}, nil
		}
	}
	return &fetch.FetchResponse{URL: req.URL, FinalURL: req.URL, StatusCode: 404}, nil
}

func (f *fakeDossierFetcher) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	return []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}}, nil
}

func (f *fakeDossierFetcher) LookupCNAME(_ context.Context, host string) (string, error) {
	return host + ".", nil
}

func (f *fakeDossierFetcher) LookupMX(_ context.Context, _ string) ([]*net.MX, error) {
	return []*net.MX{{Host: "mail.example.com.", Pref: 10}}, nil
}

func (f *fakeDossierFetcher) LookupNS(_ context.Context, _ string) ([]*net.NS, error) {
	return []*net.NS{{Host: "a.iana-servers.net."}}, nil
}

func (f *fakeDossierFetcher) LookupTXT(_ context.Context, name string) ([]string, error) {
	if strings.HasPrefix(name, "_dmarc.") {
		return []string{"v=DMARC1; p=reject"}, nil
	}
	if name == "example.com" {
		return []string{"v=spf1 ~all"}, nil
	}
	return nil, errors.New("no txt")
}

func installFakeDossierFetcher(t *testing.T, failOn string) {
	t.Helper()
	boot, err := os.ReadFile(filepath.Join("..", "testdata", "vertical", "rdap_bootstrap.json"))
	if err != nil {
		t.Fatal(err)
	}
	rdapBody, err := os.ReadFile(filepath.Join("..", "testdata", "vertical", "rdap_example.json"))
	if err != nil {
		t.Fatal(err)
	}
	ctBody, err := os.ReadFile(filepath.Join("..", "testdata", "vertical", "ct_log_example.json"))
	if err != nil {
		t.Fatal(err)
	}
	old := cliFetcherOverride
	cliFetcherOverride = &fakeDossierFetcher{
		failOn: failOn,
		bodies: map[string][]byte{
			"data.iana.org/rdap/dns.json":                 boot,
			"rdap.verisign.com/com/v1/domain/example.com": rdapBody,
			"crt.sh/": ctBody,
		},
	}
	t.Cleanup(func() { cliFetcherOverride = old })
}

func TestPipeline_MergeAsSingleDossier(t *testing.T) {
	testEnv(t, "cache.db")
	installFakeDossierFetcher(t, "")
	resetGlobals()
	work := t.TempDir()
	outPath := filepath.Join(work, "dossier.jsonl")

	doc := `version: 1
kind: pipeline
steps:
  - id: target
    type: source
    config:
      mode: urls
      urls: ["https://example.com"]
  - id: dns
    type: extract
    config: { vertical: dns, merge_as: dns }
  - id: rdap
    type: extract
    config: { vertical: rdap, merge_as: rdap }
  - id: ct_log
    type: extract
    config: { vertical: ct_log, merge_as: ct_log }
  - id: sink
    type: sink
    config: { format: jsonl, out: "` + outPath + `" }
`
	p := writeRecipe(t, work, "merge.yaml", doc)
	_, stderr, err := runRecipeRoot(t, p)
	if err != nil {
		t.Fatalf("pipeline merge_as: %v\nstderr:\n%s", err, stderr)
	}
	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 1 {
		t.Fatalf("jsonl lines = %d, want 1 merged dossier record:\n%s", len(lines), string(raw))
	}
	var rec map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &rec); err != nil {
		t.Fatalf("unmarshal dossier: %v", err)
	}
	for _, k := range []string{"dns", "rdap", "ct_log"} {
		sec, _ := rec[k].(map[string]any)
		if sec == nil || sec["domain"] != "example.com" {
			t.Errorf("dossier[%q] = %v, want non-nil map for example.com", k, rec[k])
		}
	}
}

func TestPipeline_ContinueOnErrorRecordsError(t *testing.T) {
	testEnv(t, "cache.db")
	installFakeDossierFetcher(t, "crt.sh")
	resetGlobals()
	work := t.TempDir()
	outPath := filepath.Join(work, "dossier-err.jsonl")

	doc := `version: 1
kind: pipeline
steps:
  - id: target
    type: source
    config:
      mode: urls
      urls: ["https://example.com"]
  - id: dns
    type: extract
    config: { vertical: dns, merge_as: dns, continue_on_error: true }
  - id: ct_log
    type: extract
    config: { vertical: ct_log, merge_as: ct_log, continue_on_error: true }
  - id: sink
    type: sink
    config: { format: jsonl, out: "` + outPath + `" }
`
	p := writeRecipe(t, work, "err.yaml", doc)
	_, stderr, err := runRecipeRoot(t, p)
	if err != nil {
		t.Fatalf("pipeline continue_on_error: %v\nstderr:\n%s", err, stderr)
	}
	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	var rec map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(raw))), &rec); err != nil {
		t.Fatal(err)
	}
	if dnsSec, _ := rec["dns"].(map[string]any); dnsSec == nil || dnsSec["domain"] != "example.com" {
		t.Errorf("dns section lost: %v", rec["dns"])
	}
	ctSec, _ := rec["ct_log"].(map[string]any)
	if ctSec == nil || ctSec["error"] == nil || ctSec["error"] == "" {
		t.Errorf("ct_log section = %v, want non-empty error map", rec["ct_log"])
	}
}

func TestEntityDossierRecipe_ValidatesAndRuns(t *testing.T) {
	testEnv(t, "cache.db")
	installFakeDossierFetcher(t, "")
	resetGlobals()
	recipePath, err := filepath.Abs(filepath.Join("..", "examples", "recipes", "entity-dossier.magpie.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := runRecipeRoot(t, recipePath, "--var", "domain=example.com")
	if err != nil {
		t.Fatalf("run entity-dossier.magpie.yaml: %v\nstderr:\n%s", err, stderr)
	}
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	if len(lines) != 1 {
		t.Fatalf("stdout lines = %d, want 1:\n%s", len(lines), stdout)
	}
	var rec map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &rec); err != nil {
		t.Fatalf("unmarshal stdout: %v\n%s", err, stdout)
	}
	if rec["url"] != "https://example.com" {
		t.Errorf("url = %v, want https://example.com", rec["url"])
	}
	for _, k := range []string{"dns", "rdap", "ct_log"} {
		if sec, _ := rec[k].(map[string]any); sec == nil || sec["domain"] != "example.com" {
			t.Errorf("dossier[%q] = %v, want example.com section", k, rec[k])
		}
	}
}

func TestRunPipeline_MultiSinkFaultIsolation(t *testing.T) {
	testEnv(t, "cache.db")
	installFakeDossierFetcher(t, "")
	resetGlobals()
	work := t.TempDir()

	// Using a directory path as file output deterministically fails sink 1.
	badSinkPath := filepath.Join(work, "dir-not-a-file")
	if err := os.MkdirAll(badSinkPath, 0o755); err != nil {
		t.Fatal(err)
	}
	jsonOut := filepath.Join(work, "dossier.json")
	mdOut := filepath.Join(work, "dossier.md")

	doc := `version: 1
kind: pipeline
vars:
  CIK: ""
steps:
  - id: target
    type: source
    config:
      mode: urls
      urls: ["https://example.com"]
  - id: dns
    type: extract
    config: { vertical: dns, merge_as: dns, continue_on_error: true }
  - id: skip-sec
    type: extract
    config: { vertical: sec_financials, target: "${CIK}", merge_as: sec_financials, continue_on_error: true }
  - id: sink-fail
    type: sink
    config: { format: jsonl, out: "` + badSinkPath + `", continue_on_error: true }
  - id: sink-json
    type: sink
    config: { format: json, out: "` + jsonOut + `", continue_on_error: true }
  - id: sink-md
    type: sink
    config: { format: markdown, out: "` + mdOut + `", continue_on_error: true }
`
	p := writeRecipe(t, work, "multi-sink.yaml", doc)
	_, stderr, err := runRecipeRoot(t, p)
	if err == nil {
		t.Fatalf("expected joined error from failing sink-fail, got nil (stderr=%s)", stderr)
	}
	if !strings.Contains(stderr, "sink-fail") {
		t.Errorf("stderr = %q, want sink-fail error reported", stderr)
	}

	// Sink 2 (json) and Sink 3 (markdown) MUST still have succeeded!
	rawJSON, rerr := os.ReadFile(jsonOut)
	if rerr != nil {
		t.Fatalf("sink-json did not write %s: %v", jsonOut, rerr)
	}
	var recs []map[string]any
	if err := json.Unmarshal(rawJSON, &recs); err != nil {
		t.Fatalf("sink-json invalid JSON array: %v\n%s", err, string(rawJSON))
	}
	if len(recs) != 1 || recs[0]["dns"] == nil {
		t.Errorf("sink-json records = %#v, want 1 record with dns", recs)
	}
	if _, hasSec := recs[0]["sec_financials"]; hasSec {
		t.Errorf("blank target step should have been skipped, got sec_financials=%#v", recs[0]["sec_financials"])
	}

	rawMD, merr := os.ReadFile(mdOut)
	if merr != nil {
		t.Fatalf("sink-md did not write %s: %v", mdOut, merr)
	}
	if !strings.Contains(string(rawMD), "# https://example.com") || !strings.Contains(string(rawMD), "## dns") {
		t.Errorf("sink-md content unexpected:\n%s", string(rawMD))
	}
}

func TestRunPipeline_DryRunPreservesStringCIKTarget(t *testing.T) {
	doc := `version: 1
kind: pipeline
vars:
  CIK: ""
steps:
  - id: target
    type: source
    config:
      mode: urls
      urls: ["https://example.com"]
  - id: sec
    type: extract
    config:
      vertical: sec_financials
      target: "${CIK}"
      merge_as: sec_financials
`
	for _, cik := range []string{"320193", "0000051143", ""} {
		t.Run("cik="+cik, func(t *testing.T) {
			testEnv(t, "cache.db")
			resetGlobals()
			p := writeRecipe(t, t.TempDir(), "cik.yaml", doc)
			stdout, stderr, err := runRecipeRoot(t, p, "--dry-run", "--var", "CIK="+cik)
			if err != nil {
				t.Fatalf("dry-run CIK=%q failed: %v\nstderr:\n%s", cik, err, stderr)
			}
			d := parseDryRun(t, stdout)
			var opts struct {
				Steps []recipe.PipelineStep `json:"steps"`
			}
			if err := json.Unmarshal(d.Options, &opts); err != nil {
				t.Fatalf("unmarshal options: %v", err)
			}
			got, ok := opts.Steps[1].Config["target"].(string)
			if !ok || got != cik {
				t.Errorf("dry-run step[1].config.target = %#v (%T), want string %q", opts.Steps[1].Config["target"], opts.Steps[1].Config["target"], cik)
			}
		})
	}
}
