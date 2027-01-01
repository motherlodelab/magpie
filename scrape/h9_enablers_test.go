package scrape_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/scrape"
	"github.com/motherlodelab/magpie/store"
)

type stubHighlightExtractor struct {
	text  string
	usage extract.TokenUsage
	err   error
	calls int
}

func (s *stubHighlightExtractor) Name() string { return "stub" }

func (s *stubHighlightExtractor) Extract(_ context.Context, _ extract.ExtractInput) (extract.ExtractResult, error) {
	return extract.ExtractResult{}, nil
}

func (s *stubHighlightExtractor) PromptText(_ context.Context, _, _ string) (string, extract.TokenUsage, error) {
	s.calls++
	if s.err != nil {
		return "", extract.TokenUsage{}, s.err
	}
	return s.text, s.usage, nil
}

func TestValidateOptions_PageFormats(t *testing.T) {
	t.Parallel()
	for _, f := range []string{"links", "highlights"} {
		if err := scrape.ValidateOptions(scrape.Options{PageFormat: f}); err != nil {
			t.Errorf("ValidateOptions(%q): %v", f, err)
		}
	}
	err := scrape.ValidateOptions(scrape.Options{PageFormat: "bogus"})
	if err == nil {
		t.Fatal("want error for bogus page_format")
	}
	for _, want := range []string{"links", "highlights"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q missing %q", err.Error(), want)
		}
	}
}

func TestScrape_LinksZeroLLM(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if _, err := w.Write([]byte(`<html><head><title>Links Page</title></head><body><article><h1>Magpie Documentation Overview</h1><p>Magpie is a local-first web scraping toolkit designed to extract structured information cleanly and predictably without requiring cloud credits or hosted proxies. To get started with local extraction workflows, read the <a href="https://example.com/guide">Guide</a> which explains installation, configuration, and selector caching in detail.</p><p>Developers building agent integrations over Model Context Protocol can check the <a href="https://example.com/api">API Docs</a> for full endpoint schemas, error contracts, and typed vertical extractors, or jump back to <a href="#top">Top</a> at any time.</p></article></body></html>`)); err != nil {
			t.Errorf("write links fixture: %v", err)
		}
	}))
	defer srv.Close()

	db, err := store.Open(filepath.Join(t.TempDir(), "cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close db: %v", err)
		}
	})

	sf, err := fetch.NewStaticFetcher()
	if err != nil {
		t.Fatal(err)
	}
	res, err := scrape.Run(context.Background(), scrape.Deps{
		DB:      db,
		Fetcher: sf,
	}, srv.URL, scrape.Options{
		Render:     "static",
		PageFormat: "links",
	})
	if err != nil {
		t.Fatalf("scrape.Run(links): %v", err)
	}
	if !strings.Contains(res.Rendered, "- [Guide](https://example.com/guide)") {
		t.Errorf("Rendered = %q, want Guide link", res.Rendered)
	}
	if !strings.Contains(res.Rendered, "- [API Docs](https://example.com/api)") {
		t.Errorf("Rendered = %q, want API Docs link", res.Rendered)
	}
	if strings.Contains(res.Rendered, "#top") {
		t.Errorf("Rendered = %q, should exclude #fragment links", res.Rendered)
	}
	if res.Usage.PromptTokens != 0 || res.Usage.CompletionTokens != 0 {
		t.Errorf("links format must use zero LLM calls, got usage %+v", res.Usage)
	}
}

func TestScrape_HighlightsLLM(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if _, err := w.Write([]byte(`<html><head><title>Release Notes</title></head><body><main><h1>Magpie v0.8</h1><p>Magpie v0.8 ships zero-LLM verticals, links extraction, and bullet highlights. All local data stays in SQLite with full cost transparency.</p></main></body></html>`)); err != nil {
			t.Errorf("write highlights fixture: %v", err)
		}
	}))
	defer srv.Close()

	db, err := store.Open(filepath.Join(t.TempDir(), "cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close db: %v", err)
		}
	})

	sf, err := fetch.NewStaticFetcher()
	if err != nil {
		t.Fatal(err)
	}

	stub := &stubHighlightExtractor{
		text:  "- Ships zero-LLM verticals\n- Adds links and highlights formats\n- Keeps all data in local SQLite",
		usage: extract.TokenUsage{PromptTokens: 120, CompletionTokens: 35},
	}
	res, err := scrape.Run(context.Background(), scrape.Deps{
		DB:      db,
		Fetcher: sf,
		APIKeyFor: func(string) string {
			return "test-key"
		},
		ExtractorFor: func(_, _, _ string, _ *extract.Schema, _ string) (extract.Extractor, error) {
			return stub, nil
		},
	}, srv.URL, scrape.Options{
		Render:     "static",
		PageFormat: "highlights",
		Provider:   "openai",
		Model:      "gpt-4o-mini",
	})
	if err != nil {
		t.Fatalf("scrape.Run(highlights): %v", err)
	}
	if stub.calls != 1 {
		t.Fatalf("LLM calls = %d, want 1", stub.calls)
	}
	if !strings.Contains(res.Rendered, "- Ships zero-LLM verticals") {
		t.Errorf("Rendered = %q, want bullet takeaways", res.Rendered)
	}
	if res.Usage.PromptTokens != 120 || res.Usage.CompletionTokens != 35 {
		t.Errorf("Usage = %+v, want 120/35", res.Usage)
	}
	info, err := db.GetRun(res.RunID)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if info.PromptTokens != 120 || info.CompletionTokens != 35 {
		t.Errorf("logged run tokens = %d/%d, want 120/35", info.PromptTokens, info.CompletionTokens)
	}

	// Missing API key must fail loudly (never silently return markdown).
	resNoKey, err := scrape.Run(context.Background(), scrape.Deps{
		DB:        db,
		Fetcher:   sf,
		APIKeyFor: func(string) string { return "" },
	}, srv.URL, scrape.Options{
		Render:     "static",
		PageFormat: "highlights",
		Provider:   "openai",
		Model:      "gpt-4o-mini",
	})
	if err == nil {
		t.Fatal("want error when LLM key is missing for highlights")
	}
	if !errors.Is(err, scrape.ErrMissingKey) {
		t.Errorf("err = %v, want ErrMissingKey", err)
	}
	if resNoKey.Markdown == "" {
		t.Error("expected cleaned Markdown preserved on highlights LLM failure (QA S9)")
	}
}
