package registry_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/motherlodelab/magpie/registry"
	"github.com/motherlodelab/magpie/selector"
)

func shaHex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func validPackBytes(t *testing.T, domain string) []byte {
	t.Helper()
	raw, err := selector.MarshalPack([]selector.SelectorDoc{
		{
			Domain:        domain,
			SchemaHash:    "abcd1234",
			EngineVersion: 3,
			SamplesUsed:   3,
			SynthesizedAt: "2026-12-29T00:00:00Z",
			Fields: map[string]selector.FieldSelector{
				"title": {Type: "css", Expr: "h1.title"},
				"price": {Type: "css", Expr: "span.price"},
			},
		},
	}, "0.7.0")
	if err != nil {
		t.Fatalf("MarshalPack: %v", err)
	}
	return raw
}

const validRecipeYAML = `version: 1
kind: pipeline
name: Docs to RAG Corpus
description: Map documentation and extract markdown chunks.
vars:
  seed_url: https://docs.example.com
steps:
  - id: discover
    type: source
    config:
      mode: map
      url: ${seed_url}
  - id: extract_docs
    type: extract
    config:
      format: markdown
      render: static
  - id: write_out
    type: sink
    config:
      format: jsonl
      out: docs.jsonl
`

func TestRegistry_FetchIndexAndSearch(t *testing.T) {
	t.Parallel()

	packRaw := validPackBytes(t, "shop.example.com")
	recipeRaw := []byte(validRecipeYAML)

	var hits atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/index.json" {
			http.NotFound(w, r)
			return
		}
		hits.Add(1)
		const etag = `"v1-abc"`
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		idx := registry.Index{
			SchemaVersion: 1,
			GeneratedAt:   "2026-12-29T00:00:00Z",
			BaseURL:       srv.URL,
			Packs: []registry.PackEntry{
				{
					ID:               "shop.example.com",
					Domain:           "shop.example.com",
					Title:            "Example Store Product Pack",
					Description:      "Product title and price selectors.",
					License:          "MIT",
					Author:           "motherlodelab",
					Tags:             []string{"ecommerce", "products"},
					Path:             "packs/shop.example.com.json",
					SHA256:           shaHex(packRaw),
					SizeBytes:        int64(len(packRaw)),
					EngineVersion:    3,
					MagpieMinVersion: "0.6.0",
					UpdatedAt:        "2026-12-29T00:00:00Z",
				},
				{
					ID:               "news.example.org",
					Domain:           "news.example.org",
					Title:            "News Article Pack",
					Description:      "Headline and byline selectors.",
					License:          "Apache-2.0",
					Author:           "community",
					Tags:             []string{"news", "articles"},
					Path:             "packs/news.example.org.json",
					SHA256:           shaHex(packRaw),
					SizeBytes:        int64(len(packRaw)),
					EngineVersion:    3,
					MagpieMinVersion: "0.6.0",
					UpdatedAt:        "2026-12-29T00:00:00Z",
				},
			},
			Recipes: []registry.RecipeEntry{
				{
					ID:               "docs-to-rag",
					Slug:             "docs-to-rag",
					Kind:             "pipeline",
					Title:            "Docs to RAG Corpus",
					Description:      "Map documentation and chunk Markdown to JSONL.",
					License:          "MIT",
					Author:           "motherlodelab",
					Tags:             []string{"rag", "docs"},
					Path:             "recipes/docs-to-rag.magpie.yaml",
					SHA256:           shaHex(recipeRaw),
					SizeBytes:        int64(len(recipeRaw)),
					MagpieMinVersion: "0.6.0",
					UpdatedAt:        "2026-12-29T00:00:00Z",
				},
			},
		}
		w.Header().Set("ETag", etag)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(idx) //nolint:errcheck // httptest local
	}))
	t.Cleanup(srv.Close)

	client := &registry.Client{
		IndexURL:          srv.URL + "/index.json",
		AllowInsecureHTTP: true,
		CacheTTL:          time.Hour,
	}

	// Concurrent FetchIndex calls must be race-free and share cache.
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := client.FetchIndex(t.Context())
			if err != nil {
				t.Errorf("FetchIndex: %v", err)
				return
			}
			if got.SchemaVersion != 1 || len(got.Packs) != 2 || len(got.Recipes) != 1 {
				t.Errorf("unexpected index: %+v", got)
			}
		}()
	}
	wg.Wait()

	idx, err := client.FetchIndex(t.Context())
	if err != nil {
		t.Fatalf("FetchIndex: %v", err)
	}
	// Cache hit avoids redundant fetches.
	hitsAfterCache := hits.Load()
	if _, err := client.FetchIndex(t.Context()); err != nil {
		t.Fatalf("cached FetchIndex: %v", err)
	}
	if hits.Load() != hitsAfterCache {
		t.Errorf("cache miss: hits grew from %d to %d", hitsAfterCache, hits.Load())
	}

	// Zero TTL forces revalidation using ETag (304 Not Modified).
	client.CacheTTL = 0
	idx304, err := client.FetchIndex(t.Context())
	if err != nil {
		t.Fatalf("ETag 304 FetchIndex: %v", err)
	}
	if len(idx304.Packs) != 2 || hits.Load() <= hitsAfterCache {
		t.Errorf("expected ETag revalidation hit: packs=%d hits=%d", len(idx304.Packs), hits.Load())
	}

	// SearchPacks: empty returns all; case-insensitive substring on domain/title/description/tags.
	if all := registry.SearchPacks(idx, ""); len(all) != 2 {
		t.Errorf("SearchPacks empty = %d, want 2", len(all))
	}
	if got := registry.SearchPacks(idx, "ECOMMERCE"); len(got) != 1 || got[0].ID != "shop.example.com" {
		t.Errorf("SearchPacks tag match = %+v", got)
	}
	if got := registry.SearchPacks(idx, "byline"); len(got) != 1 || got[0].Domain != "news.example.org" {
		t.Errorf("SearchPacks desc match = %+v", got)
	}
	if got := registry.SearchPacks(idx, "nonexistent-xyz"); len(got) != 0 {
		t.Errorf("SearchPacks miss = %+v", got)
	}

	// SearchRecipes
	if all := registry.SearchRecipes(idx, ""); len(all) != 1 {
		t.Errorf("SearchRecipes empty = %d, want 1", len(all))
	}
	if got := registry.SearchRecipes(idx, "RAG"); len(got) != 1 || got[0].Slug != "docs-to-rag" {
		t.Errorf("SearchRecipes match = %+v", got)
	}
	if got := registry.SearchRecipes(idx, "unrelated"); len(got) != 0 {
		t.Errorf("SearchRecipes miss = %+v", got)
	}

	// FindPack & FindRecipe
	if p, err := registry.FindPack(idx, "shop.example.com"); err != nil || p.ID != "shop.example.com" {
		t.Errorf("FindPack hit = %+v, err=%v", p, err)
	}
	if _, err := registry.FindPack(idx, "missing.example.com"); !errors.Is(err, registry.ErrNotFound) {
		t.Errorf("FindPack miss err = %v, want ErrNotFound", err)
	}
	if r, err := registry.FindRecipe(idx, "docs-to-rag"); err != nil || r.Slug != "docs-to-rag" {
		t.Errorf("FindRecipe hit = %+v, err=%v", r, err)
	}
	if _, err := registry.FindRecipe(idx, "missing-slug"); !errors.Is(err, registry.ErrNotFound) {
		t.Errorf("FindRecipe miss err = %v, want ErrNotFound", err)
	}
}

func TestRegistry_TamperedPackRefusedZeroWrites(t *testing.T) {
	t.Parallel()

	goodRaw := validPackBytes(t, "shop.example.com")
	tamperedRaw := append([]byte(nil), goodRaw...)
	tamperedRaw[len(tamperedRaw)-2] ^= 0x01 // 1-bit flip

	var serveTampered atomic.Bool
	serveTampered.Store(true)

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index.json":
			idx := registry.Index{
				SchemaVersion: 1,
				GeneratedAt:   "2026-12-29T00:00:00Z",
				BaseURL:       srv.URL,
				Packs: []registry.PackEntry{
					{
						ID:        "shop.example.com",
						Domain:    "shop.example.com",
						Title:     "Shop",
						License:   "MIT",
						Path:      "packs/shop.example.com.json",
						SHA256:    shaHex(goodRaw),
						SizeBytes: int64(len(goodRaw)),
					},
				},
			}
			_ = json.NewEncoder(w).Encode(idx) //nolint:errcheck // httptest local
		case "/packs/shop.example.com.json":
			if serveTampered.Load() {
				_, _ = w.Write(tamperedRaw) //nolint:errcheck // httptest local
				return
			}
			_, _ = w.Write(goodRaw) //nolint:errcheck // httptest local
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	client := &registry.Client{
		IndexURL:          srv.URL + "/index.json",
		AllowInsecureHTTP: true,
	}
	idx, err := client.FetchIndex(t.Context())
	if err != nil {
		t.Fatalf("FetchIndex: %v", err)
	}

	// Tampered body must fail closed with ErrDigestMismatch.
	if _, _, err := client.FetchAndVerifyPack(t.Context(), idx, idx.Packs[0]); !errors.Is(err, registry.ErrDigestMismatch) {
		t.Fatalf("tampered FetchAndVerifyPack err = %v, want ErrDigestMismatch", err)
	}

	// Vacuity guard: untampered body succeeds.
	serveTampered.Store(false)
	pack, raw, err := client.FetchAndVerifyPack(t.Context(), idx, idx.Packs[0])
	if err != nil {
		t.Fatalf("untampered FetchAndVerifyPack: %v", err)
	}
	if len(pack.Entries) != 1 || pack.Entries[0].Domain != "shop.example.com" || !bytes.Equal(raw, goodRaw) {
		t.Errorf("unexpected pack result: entries=%d len=%d", len(pack.Entries), len(raw))
	}
}

func TestRegistry_InvalidPackSchemaRefused(t *testing.T) {
	t.Parallel()

	badCSSPack := []byte(`{
		"pack_version": 1,
		"exported_at": "2026-12-29T00:00:00Z",
		"entries": [{
			"domain": "bad.example.com",
			"schema_hash": "1234",
			"engine_version": 3,
			"fields": {"title": {"type": "css", "expr": "a["}}
		}]
	}`)
	badEnginePack := []byte(`{
		"pack_version": 1,
		"exported_at": "2026-12-29T00:00:00Z",
		"entries": [{
			"domain": "badver.example.com",
			"schema_hash": "1234",
			"engine_version": 99,
			"fields": {"title": {"type": "css", "expr": "h1"}}
		}]
	}`)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/packs/badcss.json":
			_, _ = w.Write(badCSSPack) //nolint:errcheck // httptest local
		case "/packs/badver.json":
			_, _ = w.Write(badEnginePack) //nolint:errcheck // httptest local
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	client := &registry.Client{IndexURL: srv.URL + "/index.json", AllowInsecureHTTP: true}
	idx := registry.Index{SchemaVersion: 1, BaseURL: srv.URL}

	for _, tc := range []struct {
		name string
		path string
		body []byte
	}{
		{"invalid CSS", "packs/badcss.json", badCSSPack},
		{"unsupported engine_version", "packs/badver.json", badEnginePack},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entry := registry.PackEntry{
				ID:     tc.name,
				Domain: "bad.example.com",
				Path:   tc.path,
				SHA256: shaHex(tc.body),
			}
			_, _, err := client.FetchAndVerifyPack(t.Context(), idx, entry)
			if !errors.Is(err, selector.ErrInvalidPack) {
				t.Errorf("FetchAndVerifyPack(%s) err = %v, want selector.ErrInvalidPack", tc.name, err)
			}
		})
	}
}

func TestRegistry_TamperedRecipeRefused(t *testing.T) {
	t.Parallel()

	goodRaw := []byte(validRecipeYAML)
	tamperedRaw := append([]byte(nil), goodRaw...)
	tamperedRaw[len(tamperedRaw)-3] ^= 0x01
	invalidRecipeRaw := []byte("version: 1\nkind: scrape\n") // missing required url

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/recipes/tampered.magpie.yaml":
			_, _ = w.Write(tamperedRaw) //nolint:errcheck // httptest local
		case "/recipes/invalid.magpie.yaml":
			_, _ = w.Write(invalidRecipeRaw) //nolint:errcheck // httptest local
		case "/recipes/good.magpie.yaml":
			_, _ = w.Write(goodRaw) //nolint:errcheck // httptest local
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	client := &registry.Client{IndexURL: srv.URL + "/index.json", AllowInsecureHTTP: true}
	idx := registry.Index{SchemaVersion: 1, BaseURL: srv.URL}

	// Tampered recipe fails with ErrDigestMismatch.
	_, _, err := client.FetchAndVerifyRecipe(t.Context(), idx, registry.RecipeEntry{
		ID:     "tampered",
		Slug:   "tampered",
		Path:   "recipes/tampered.magpie.yaml",
		SHA256: shaHex(goodRaw),
	})
	if !errors.Is(err, registry.ErrDigestMismatch) {
		t.Fatalf("tampered recipe err = %v, want ErrDigestMismatch", err)
	}

	// Valid SHA256 over invalid recipe fails recipe validation.
	_, _, err = client.FetchAndVerifyRecipe(t.Context(), idx, registry.RecipeEntry{
		ID:     "invalid",
		Slug:   "invalid",
		Path:   "recipes/invalid.magpie.yaml",
		SHA256: shaHex(invalidRecipeRaw),
	})
	if err == nil || !strings.Contains(err.Error(), "url is required") {
		t.Fatalf("invalid recipe err = %v, want validation failure", err)
	}

	// Vacuity guard: valid recipe succeeds.
	rec, raw, err := client.FetchAndVerifyRecipe(t.Context(), idx, registry.RecipeEntry{
		ID:     "good",
		Slug:   "good",
		Path:   "recipes/good.magpie.yaml",
		SHA256: shaHex(goodRaw),
	})
	if err != nil {
		t.Fatalf("valid recipe err = %v", err)
	}
	if rec.Name != "Docs to RAG Corpus" || !bytes.Equal(raw, goodRaw) {
		t.Errorf("unexpected recipe result: name=%q len=%d", rec.Name, len(raw))
	}
}

func TestRegistry_HTTPSAndSizeCapEnforced(t *testing.T) {
	t.Parallel()

	// Production default client rejects http:// and file://.
	for _, badURL := range []string{"http://example.com/index.json", "file:///etc/passwd", "ftp://example.com/index.json"} {
		c := registry.NewClient(badURL)
		if _, err := c.FetchIndex(t.Context()); !errors.Is(err, registry.ErrInsecureURL) {
			t.Errorf("FetchIndex(%q) err = %v, want ErrInsecureURL", badURL, err)
		}
	}

	// Cross-origin redirect must be rejected.
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"schema_version":1}`)) //nolint:errcheck // httptest local
	}))
	t.Cleanup(other.Close)

	oversizedRecipe := bytes.Repeat([]byte("a"), registry.MaxRecipeBytes+10)
	oversizedIndex := bytes.Repeat([]byte(" "), registry.MaxIndexBytes+10)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, other.URL+"/index.json", http.StatusFound)
		case "/big-index.json":
			_, _ = w.Write(oversizedIndex) //nolint:errcheck // httptest local
		case "/recipes/big.magpie.yaml":
			_, _ = w.Write(oversizedRecipe) //nolint:errcheck // httptest local
		case "/packs/big.json":
			chunk := bytes.Repeat([]byte(" "), 64<<10)
			for remaining := registry.MaxPackBytes + 1; remaining > 0; {
				n := len(chunk)
				if remaining < n {
					n = remaining
				}
				if _, err := w.Write(chunk[:n]); err != nil {
					return
				}
				remaining -= n
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	// Cross-origin redirect refused.
	cRedir := &registry.Client{IndexURL: srv.URL + "/redirect", AllowInsecureHTTP: true}
	if _, err := cRedir.FetchIndex(t.Context()); !errors.Is(err, registry.ErrInsecureURL) {
		t.Errorf("cross-origin redirect err = %v, want ErrInsecureURL", err)
	}

	// Cross-origin base_url in index.json refused at FetchIndex and FetchAndVerifyPack.
	srvCross := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		idx := registry.Index{
			SchemaVersion: 1,
			BaseURL:       other.URL,
			Packs: []registry.PackEntry{
				{ID: "x", Domain: "x.com", Path: "packs/x.json", SHA256: strings.Repeat("a", 64)},
			},
		}
		_ = json.NewEncoder(w).Encode(idx) //nolint:errcheck // httptest local
	}))
	t.Cleanup(srvCross.Close)

	cCross := &registry.Client{IndexURL: srvCross.URL + "/index.json", AllowInsecureHTTP: true}
	if _, err := cCross.FetchIndex(t.Context()); !errors.Is(err, registry.ErrInvalidIndex) || !errors.Is(err, registry.ErrInsecureURL) {
		t.Errorf("cross-origin base_url FetchIndex err = %v, want ErrInvalidIndex + ErrInsecureURL", err)
	}
	if _, _, err := cCross.FetchAndVerifyPack(t.Context(), registry.Index{
		SchemaVersion: 1,
		BaseURL:       other.URL,
	}, registry.PackEntry{
		ID:     "x",
		Domain: "x.com",
		Path:   "packs/x.json",
		SHA256: strings.Repeat("a", 64),
	}); !errors.Is(err, registry.ErrInsecureURL) {
		t.Errorf("cross-origin base_url FetchAndVerifyPack err = %v, want ErrInsecureURL", err)
	}

	// Default production client rejects loopback/private IPs even over HTTPS.
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"schema_version":1}`)) //nolint:errcheck // httptest local
	}))
	t.Cleanup(tlsSrv.Close)
	cSSRF := registry.NewClient(tlsSrv.URL + "/index.json")
	if _, err := cSSRF.FetchIndex(t.Context()); !errors.Is(err, registry.ErrInsecureURL) {
		t.Errorf("SSRF loopback HTTPS FetchIndex err = %v, want ErrInsecureURL", err)
	}

	// Oversized index refused with ErrSizeExceeded.
	cBigIdx := &registry.Client{IndexURL: srv.URL + "/big-index.json", AllowInsecureHTTP: true}
	if _, err := cBigIdx.FetchIndex(t.Context()); !errors.Is(err, registry.ErrSizeExceeded) {
		t.Errorf("oversized index err = %v, want ErrSizeExceeded", err)
	}

	// Oversized recipe refused with ErrSizeExceeded.
	cBigRec := &registry.Client{IndexURL: srv.URL + "/index.json", AllowInsecureHTTP: true}
	idx := registry.Index{SchemaVersion: 1, BaseURL: srv.URL}
	if _, _, err := cBigRec.FetchAndVerifyRecipe(t.Context(), idx, registry.RecipeEntry{
		ID:     "big",
		Slug:   "big",
		Path:   "recipes/big.magpie.yaml",
		SHA256: shaHex(oversizedRecipe),
	}); !errors.Is(err, registry.ErrSizeExceeded) {
		t.Errorf("oversized recipe err = %v, want ErrSizeExceeded", err)
	}

	// Oversized pack (>10 MiB) refused with ErrSizeExceeded (also exercises empty BaseURL fallback).
	if _, _, err := cBigRec.FetchAndVerifyPack(t.Context(), registry.Index{SchemaVersion: 1}, registry.PackEntry{
		ID:     "big-pack",
		Domain: "big.example.com",
		Path:   "packs/big.json",
		SHA256: strings.Repeat("0", 64),
	}); !errors.Is(err, registry.ErrSizeExceeded) {
		t.Errorf("oversized pack err = %v, want ErrSizeExceeded", err)
	}
}

func TestRegistry_PathTraversalRejected(t *testing.T) {
	t.Parallel()

	badPaths := []string{
		"../secret.json",
		"packs/../../etc/passwd",
		"packs/%2e%2e/secret.json",
		"packs/%2fsecret.json",
		"/etc/passwd",
		`packs\evil.json`,
		"https://evil.com/pack.json",
		"http://evil.com/pack.json",
		"",
	}

	for _, p := range badPaths {
		t.Run("index_"+p, func(t *testing.T) {
			t.Parallel()
			var srv *httptest.Server
			srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				idx := registry.Index{
					SchemaVersion: 1,
					BaseURL:       srv.URL,
					Packs: []registry.PackEntry{
						{ID: "bad", Domain: "bad.com", Path: p, SHA256: strings.Repeat("a", 64)},
					},
				}
				_ = json.NewEncoder(w).Encode(idx) //nolint:errcheck // httptest local
			}))
			t.Cleanup(srv.Close)

			c := &registry.Client{IndexURL: srv.URL + "/index.json", AllowInsecureHTTP: true}
			if _, err := c.FetchIndex(t.Context()); !errors.Is(err, registry.ErrInvalidIndex) {
				t.Errorf("FetchIndex(path=%q) err = %v, want ErrInvalidIndex", p, err)
			}

			// Direct FetchAndVerifyPack with bad path also fails closed before HTTP.
			idx := registry.Index{SchemaVersion: 1, BaseURL: srv.URL}
			if _, _, err := c.FetchAndVerifyPack(t.Context(), idx, registry.PackEntry{
				ID:     "bad",
				Domain: "bad.com",
				Path:   p,
				SHA256: strings.Repeat("a", 64),
			}); !errors.Is(err, registry.ErrInvalidIndex) {
				t.Errorf("FetchAndVerifyPack(path=%q) err = %v, want ErrInvalidIndex", p, err)
			}
		})
	}
}
