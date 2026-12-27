package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeChunkSite writes a file:// site whose pages carry two ATX sections
// each, so --chunk yields more chunks than pages.
func writeChunkSite(t *testing.T, n int) string {
	t.Helper()
	dir := t.TempDir()
	names := make([]string, n)
	for i := range names {
		names[i] = "p" + strings.Repeat("x", i+1) + ".html"
	}
	var nav strings.Builder
	for _, nm := range names {
		nav.WriteString(`<a href="` + nm + `">x</a>`)
	}
	prose := "Plenty of honest descriptive prose keeps the static renderer in charge without any browser escalation at all. "
	body := `<h1>Widget</h1><nav>` + nav.String() + `</nav><h2>Setup</h2><p>` + strings.Repeat(prose, 6) + `</p><h2>Usage</h2><p>` + strings.Repeat(prose, 6) + `</p>`
	for _, nm := range names {
		if err := os.WriteFile(filepath.Join(dir, nm), []byte(`<html><head><title>Widget - Buy</title></head><body>`+body+`</body></html>`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(`<html><head><title>Widget - Buy</title></head><body>`+body+`</body></html>`), 0o644); err != nil {
		t.Fatal(err)
	}
	abs, err := filepath.Abs(filepath.Join(dir, "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	return "file://" + abs
}

// TestCrawl_ChunkJSONL — US-4: --corpus --chunk emits one jsonl line per
// chunk with the full envelope, more lines than pages, sequential
// chunk_index per page, and a non-empty heading_path from the ATX heads.
func TestCrawl_ChunkJSONL(t *testing.T) {
	testEnv(t, "cache.db")
	seed := writeChunkSite(t, 2)
	out := filepath.Join(t.TempDir(), "c.jsonl")
	err := runCrawl(t.Context(), seed, crawlCLIOptions{
		Corpus: true, Format: "jsonl", Out: out,
		Chunk: true, ChunkTokens: 300, ChunkOverlap: 50,
		MaxPages: 10, MaxDepth: 3, Concurrency: 4, SameHost: true, Rate: 1000,
	})
	if err != nil {
		t.Fatalf("crawl --chunk: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(mustRead(t, out))), "\n")
	if len(lines) <= 3 { // index + 2 pages
		t.Fatalf("jsonl lines = %d, want more than the 3 pages (each page has two sections)", len(lines))
	}
	perURL := map[string][]int{}
	for i, ln := range lines {
		var rec map[string]any
		if err := json.Unmarshal([]byte(ln), &rec); err != nil {
			t.Fatalf("line %d not JSON: %v", i, err)
		}
		if len(rec) != 7 {
			t.Errorf("line %d has %d keys, want exactly url,title,heading_path,chunk_index,content,tokens,hash: %v", i, len(rec), rec)
		}
		for _, k := range []string{"url", "title", "heading_path", "chunk_index", "content", "tokens", "hash"} {
			if _, ok := rec[k]; !ok {
				t.Errorf("line %d missing key %q", i, k)
			}
		}
		if hp, _ := rec["heading_path"].([]any); len(hp) == 0 {
			t.Errorf("line %d heading_path is empty (every section sits under the H1)", i)
		}
		u, _ := rec["url"].(string)
		idx, _ := rec["chunk_index"].(float64)
		perURL[u] = append(perURL[u], int(idx))
		if tok, _ := rec["tokens"].(float64); int(tok) > 300 {
			t.Errorf("line %d tokens = %v, want ≤ --chunk-tokens 300", i, tok)
		}
		if h, _ := rec["hash"].(string); len(h) != 64 {
			t.Errorf("line %d hash = %q, want a sha256 hex", i, h)
		}
	}
	for u, idxs := range perURL {
		for i, want := range idxs {
			if i != want {
				t.Errorf("%s: chunk_index sequence = %v, want 0..%d", u, idxs, len(idxs)-1)
			}
		}
	}
}

// TestCrawl_ChunkViolations — the pre-I/O rejections: --chunk needs
// --corpus; --chunk-tokens must be > 0; --chunk-overlap ≥ 0. Zero server
// hits proves each is pre-I/O.
func TestCrawl_ChunkViolations(t *testing.T) {
	testEnv(t, "cache.db")
	seed := writeChunkSite(t, 1)
	rows := []struct {
		name string
		o    crawlCLIOptions
		want string
	}{
		{"chunk without corpus", crawlCLIOptions{Schema: priceSchema(t), Format: "jsonl", Chunk: true, ChunkTokens: 300}, "--chunk needs --corpus"},
		{"zero tokens", crawlCLIOptions{Corpus: true, Format: "jsonl", Chunk: true, ChunkTokens: 0}, "--chunk-tokens must be > 0"},
		{"negative tokens", crawlCLIOptions{Corpus: true, Format: "jsonl", Chunk: true, ChunkTokens: -5}, "--chunk-tokens must be > 0"},
		{"negative overlap", crawlCLIOptions{Corpus: true, Format: "jsonl", Chunk: true, ChunkTokens: 300, ChunkOverlap: -1}, "--chunk-overlap must be ≥ 0"},
	}
	for _, r := range rows {
		r := r
		t.Run(r.name, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "c.jsonl")
			o := r.o
			o.Out = out
			o.MaxPages, o.MaxDepth, o.Concurrency, o.Rate = 10, 3, 4, 1000
			err := runCrawl(t.Context(), seed, o)
			if codeOf(err) != 2 {
				t.Fatalf("exit = %d (err=%v), want 2", codeOf(err), err)
			}
			if !strings.Contains(err.Error(), r.want) {
				t.Errorf("err = %q, want it to name %q", err.Error(), r.want)
			}
			if _, serr := os.Stat(out); serr == nil {
				t.Errorf("rejected run created %s", out)
			}
		})
	}
}
