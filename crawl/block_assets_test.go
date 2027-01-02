package crawl

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/store"
)

func TestCrawl_BlockAssetsAndTrackers(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "cache.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("db.Close: %v", err)
		}
	})

	var seen fetch.FetchRequest
	old := browserFetch
	browserFetch = func(ctx context.Context, cdp, proxy string, req fetch.FetchRequest, acts []fetch.Action) (*fetch.FetchResponse, error) {
		seen = req
		return &fetch.FetchResponse{
			URL:        req.URL,
			FinalURL:   req.URL,
			StatusCode: 200,
			HTML:       []byte(`<html><head><title>Page</title></head><body><main><p>Some meaningful article text here so trafilatura accepts it cleanly.</p></main></body></html>`),
		}, nil
	}
	t.Cleanup(func() { browserFetch = old })

	_, err = Run(t.Context(), Options{
		SeedURL:       "http://example.test/page",
		Corpus:        true,
		Render:        "browser",
		MaxPages:      1,
		MaxDepth:      0,
		IgnoreRobots:  true,
		NoSitemap:     true,
		BlockAssets:   true,
		BlockTrackers: true,
		Format:        "jsonl",
		Out:           filepath.Join(t.TempDir(), "out.jsonl"),
		DB:            db,
	})
	if err != nil {
		t.Fatalf("crawl.Run: %v", err)
	}
	if !seen.BlockAssets {
		t.Errorf("FetchRequest.BlockAssets = false, want true")
	}
	if !seen.BlockTrackers {
		t.Errorf("FetchRequest.BlockTrackers = false, want true")
	}
}
