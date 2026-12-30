package embed_test

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/motherlodelab/magpie/embed"
)

func TestEmbed_OpenAICompatAndOllamaFallback404(t *testing.T) {
	t.Parallel()

	t.Run("openai-compat sorted by index with auth header", func(t *testing.T) {
		t.Parallel()
		var gotAuth, gotPath, gotModel string
		var gotInputs []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotAuth = r.Header.Get("Authorization")
			gotPath = r.URL.Path
			var req struct {
				Model string   `json:"model"`
				Input []string `json:"input"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			gotModel = req.Model
			gotInputs = req.Input
			w.Header().Set("Content-Type", "application/json")
			// Intentionally return indices out of order to verify index sorting.
			if err := json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"index": 1, "embedding": []float32{0, 1, 0}},
					{"index": 0, "embedding": []float32{1, 0, 0}},
				},
			}); err != nil {
				t.Errorf("encode response: %v", err)
			}
		}))
		t.Cleanup(srv.Close)

		p, err := embed.NewProvider("openai", "text-embedding-3-small", srv.URL+"/v1", "test-secret-key")
		if err != nil {
			t.Fatalf("NewProvider: %v", err)
		}
		if p.Model() != "text-embedding-3-small" {
			t.Fatalf("Model() = %q, want text-embedding-3-small", p.Model())
		}
		vecs, err := p.Embed(context.Background(), []string{"alpha", "beta"})
		if err != nil {
			t.Fatalf("Embed: %v", err)
		}
		if gotPath != "/v1/embeddings" {
			t.Errorf("path = %q, want /v1/embeddings", gotPath)
		}
		if gotAuth != "Bearer test-secret-key" {
			t.Errorf("Authorization = %q, want Bearer test-secret-key", gotAuth)
		}
		if gotModel != "text-embedding-3-small" {
			t.Errorf("model = %q, want text-embedding-3-small", gotModel)
		}
		if len(gotInputs) != 2 || gotInputs[0] != "alpha" || gotInputs[1] != "beta" {
			t.Errorf("inputs = %v, want [alpha beta]", gotInputs)
		}
		if len(vecs) != 2 || vecs[0][0] != 1 || vecs[1][1] != 1 {
			t.Fatalf("vecs = %v, want [[1 0 0] [0 1 0]]", vecs)
		}
	})

	t.Run("ollama legacy 404 fallback to /api/embeddings", func(t *testing.T) {
		t.Parallel()
		var v1Calls, legacyCalls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/embeddings":
				v1Calls.Add(1)
				http.NotFound(w, r)
			case "/api/embeddings":
				legacyCalls.Add(1)
				var req struct {
					Model  string `json:"model"`
					Prompt string `json:"prompt"`
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				vec := []float32{0.5, 0.5}
				switch req.Prompt {
				case "earnings fell":
					vec = []float32{1, 0}
				case "sunny weather":
					vec = []float32{0, 1}
				}
				w.Header().Set("Content-Type", "application/json")
				if err := json.NewEncoder(w).Encode(map[string]any{"embedding": vec}); err != nil {
					t.Errorf("encode legacy response: %v", err)
				}
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(srv.Close)

		// Pass host root without /v1; ollama provider normalizes to /v1 and falls back to /api/embeddings.
		p, err := embed.NewProvider("ollama", "", srv.URL, "")
		if err != nil {
			t.Fatalf("NewProvider(ollama): %v", err)
		}
		if p.Model() != "nomic-embed-text" {
			t.Fatalf("default ollama model = %q, want nomic-embed-text", p.Model())
		}
		vecs, err := p.Embed(context.Background(), []string{"earnings fell", "sunny weather"})
		if err != nil {
			t.Fatalf("Embed with 404 fallback: %v", err)
		}
		if v1Calls.Load() != 1 {
			t.Errorf("/v1/embeddings calls = %d, want 1", v1Calls.Load())
		}
		if legacyCalls.Load() != 2 {
			t.Errorf("/api/embeddings calls = %d, want 2", legacyCalls.Load())
		}
		if len(vecs) != 2 || vecs[0][0] != 1 || vecs[1][1] != 1 {
			t.Fatalf("fallback vecs = %v, want [[1 0] [0 1]]", vecs)
		}
	})

	t.Run("non-404 error does not fallback and invalid provider fails", func(t *testing.T) {
		t.Parallel()
		var legacyCalls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/embeddings" {
				legacyCalls.Add(1)
			}
			http.Error(w, "upstream down", http.StatusInternalServerError)
		}))
		t.Cleanup(srv.Close)

		p, err := embed.NewProvider("ollama", "nomic-embed-text", srv.URL, "")
		if err != nil {
			t.Fatalf("NewProvider: %v", err)
		}
		if _, err := p.Embed(context.Background(), []string{"hi"}); err == nil {
			t.Fatal("Embed on 500 = nil, want error")
		}
		if legacyCalls.Load() != 0 {
			t.Errorf("legacy fallback called %d times on 500, want 0", legacyCalls.Load())
		}
		if _, err := embed.NewProvider("bogus", "", "", ""); err == nil {
			t.Fatal("NewProvider(bogus) = nil, want error")
		}
	})

	t.Run("non-2xx error body truncated to <= 512 bytes", func(t *testing.T) {
		t.Parallel()
		bigBody := strings.Repeat("X", 2048)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/embeddings" {
				if r.Header.Get("Authorization") == "Bearer legacy" {
					http.NotFound(w, r)
					return
				}
			}
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(bigBody)) //nolint:errcheck // httptest local
		}))
		t.Cleanup(srv.Close)

		p, err := embed.NewProvider("openai", "text-embedding-3-small", srv.URL+"/v1", "")
		if err != nil {
			t.Fatalf("NewProvider: %v", err)
		}
		_, err = p.Embed(context.Background(), []string{"hi"})
		if err == nil {
			t.Fatal("Embed on 502 = nil, want error")
		}
		if strings.Contains(err.Error(), strings.Repeat("X", 513)) {
			t.Errorf("Embed error did not truncate body to <= 512 bytes (len=%d)", len(err.Error()))
		}

		pLegacy, err := embed.NewProvider("ollama", "nomic-embed-text", srv.URL, "legacy")
		if err != nil {
			t.Fatalf("NewProvider(ollama): %v", err)
		}
		_, err = pLegacy.Embed(context.Background(), []string{"hi"})
		if err == nil {
			t.Fatal("Embed legacy on 502 = nil, want error")
		}
		if strings.Contains(err.Error(), strings.Repeat("X", 513)) {
			t.Errorf("legacy Embed error did not truncate body to <= 512 bytes (len=%d)", len(err.Error()))
		}
	})
}

func TestEmbed_Float32LEAndCosine(t *testing.T) {
	t.Parallel()

	// Exact IEEE-754 little-endian encoding of 1.0f is 00 00 80 3f.
	oneBytes := embed.EncodeFloat32LE([]float32{1.0})
	if !bytes.Equal(oneBytes, []byte{0x00, 0x00, 0x80, 0x3f}) {
		t.Fatalf("EncodeFloat32LE([1.0]) = %x, want 0000803f", oneBytes)
	}

	orig := []float32{3.0, -4.0, 0.0, 1.25}
	raw := embed.EncodeFloat32LE(orig)
	if len(raw) != 16 {
		t.Fatalf("len(raw) = %d, want 16", len(raw))
	}
	dec := embed.DecodeFloat32LE(raw)
	if len(dec) != len(orig) {
		t.Fatalf("len(dec) = %d, want %d", len(dec), len(orig))
	}
	for i := range orig {
		if dec[i] != orig[i] {
			t.Errorf("dec[%d] = %v, want %v", i, dec[i], orig[i])
		}
	}
	if bad := embed.DecodeFloat32LE([]byte{1, 2, 3}); bad != nil {
		t.Errorf("DecodeFloat32LE(3 bytes) = %v, want nil", bad)
	}

	// L2Norm on [3, 4] = 5.
	v34 := []float32{3, 4}
	n34 := embed.L2Norm(v34)
	if math.Abs(float64(n34)-5.0) > 1e-6 {
		t.Fatalf("L2Norm([3,4]) = %v, want 5", n34)
	}
	if z := embed.L2Norm([]float32{0, 0}); z != 0 {
		t.Fatalf("L2Norm([0,0]) = %v, want 0", z)
	}

	// CosineSimilarity cases.
	v68 := []float32{6, 8}
	n68 := embed.L2Norm(v68)
	if got := embed.CosineSimilarity(v34, n34, v68, n68); math.Abs(got-1.0) > 1e-6 {
		t.Errorf("collinear cosine = %v, want 1.0", got)
	}
	vOrtho := []float32{-4, 3}
	nOrtho := embed.L2Norm(vOrtho)
	if got := embed.CosineSimilarity(v34, n34, vOrtho, nOrtho); math.Abs(got) > 1e-6 {
		t.Errorf("orthogonal cosine = %v, want 0.0", got)
	}
	vOpp := []float32{-3, -4}
	nOpp := embed.L2Norm(vOpp)
	if got := embed.CosineSimilarity(v34, n34, vOpp, nOpp); math.Abs(got+1.0) > 1e-6 {
		t.Errorf("opposite cosine = %v, want -1.0", got)
	}
	// Guards: zero norm and mismatched dims return 0.
	if got := embed.CosineSimilarity([]float32{0, 0}, 0, v34, n34); got != 0 {
		t.Errorf("zero-norm cosine = %v, want 0", got)
	}
	if got := embed.CosineSimilarity([]float32{1, 0, 0}, 1, v34, n34); got != 0 {
		t.Errorf("mismatched-dims cosine = %v, want 0", got)
	}
}
