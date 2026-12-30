package store_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/motherlodelab/magpie/embed"
	"github.com/motherlodelab/magpie/store"
)

// deterministicEmbedServer returns controlled 3D unit-ish vectors keyed by
// concept substrings so hybrid RRF ranking is 100% deterministic.
func deterministicEmbedServer(t *testing.T, fn func(text string) []float32) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/embeddings" {
			http.NotFound(w, r)
			return
		}
		calls.Add(1)
		var req struct {
			Model string   `json:"model"`
			Input []string `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		data := make([]map[string]any, len(req.Input))
		for i, text := range req.Input {
			data[i] = map[string]any{
				"index":     i,
				"embedding": fn(text),
			}
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{"data": data}); err != nil {
			t.Errorf("encode embed response: %v", err)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func TestArchiveEmbeddings_IndexIdempotentAndDeleteCascade(t *testing.T) {
	t.Parallel()
	db := openTempDB(t)

	// Seed 1 snapshot, 1 long snapshot (to verify chunking), 1 record, 1 research report.
	if _, err := db.PutSnapshot("https://shop.test/a", "h1", "# Deal\n\nEspresso machine discount.", true); err != nil {
		t.Fatal(err)
	}
	longBody := "# Long Guide\n\n" + strings.Repeat("Coffee brewing technique and temperature details. ", 80)
	if _, err := db.PutSnapshot("https://shop.test/long", "h2", longBody, true); err != nil {
		t.Fatal(err)
	}
	if err := db.BeginRun("run-rec", "crawl"); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertRecord("run-rec", "https://shop.test/item", `{"name":"Grinder","price":99}`); err != nil {
		t.Fatal(err)
	}
	if err := db.BeginRun("run-res", "research"); err != nil {
		t.Fatal(err)
	}
	if err := db.PutResearchRun(store.ResearchRun{RunID: "run-res", Question: "Market study", Plan: "{}", Options: "{}"}); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishResearchRun("run-res", "done", "# Report\n\nRevenue analysis complete."); err != nil {
		t.Fatal(err)
	}

	srv, calls := deterministicEmbedServer(t, func(string) []float32 {
		return []float32{1, 0, 0}
	})
	p, err := embed.NewProvider("ollama", "nomic-embed-text", srv.URL, "")
	if err != nil {
		t.Fatal(err)
	}

	indexed, pending, err := db.ArchiveEmbedStatus(p.Model())
	if err != nil {
		t.Fatalf("ArchiveEmbedStatus before: %v", err)
	}
	if indexed != 0 || pending != 4 {
		t.Fatalf("before status = (indexed=%d, pending=%d), want (0, 4)", indexed, pending)
	}

	var progressCalls int
	var lastDone, lastTotal int
	st, err := db.IndexArchiveEmbeddings(context.Background(), p, store.EmbedIndexOptions{
		MaxChunksPerDoc: 3,
		OnProgress: func(done, total int) {
			progressCalls++
			lastDone, lastTotal = done, total
		},
	})
	if err != nil {
		t.Fatalf("IndexArchiveEmbeddings: %v", err)
	}
	if st.Indexed != 4 || st.Skipped != 0 || st.Pending != 0 || st.Model != "nomic-embed-text" {
		t.Fatalf("first index stats = %+v, want Indexed=4 Skipped=0 Pending=0", st)
	}
	// Long doc should produce multiple chunks (capped at 3), so total chunks >= 5.
	if st.Chunks < 5 {
		t.Errorf("total chunks = %d, want >= 5 (long doc chunked)", st.Chunks)
	}
	if progressCalls == 0 || lastDone != 4 || lastTotal != 4 {
		t.Errorf("progress = (calls=%d, done=%d, total=%d), want done=4 total=4", progressCalls, lastDone, lastTotal)
	}
	if calls.Load() == 0 {
		t.Fatal("expected at least 1 embed HTTP call")
	}

	// Second index run on unchanged docs: 0 HTTP calls!
	beforeCalls := calls.Load()
	st2, err := db.IndexArchiveEmbeddings(context.Background(), p, store.EmbedIndexOptions{})
	if err != nil {
		t.Fatalf("second IndexArchiveEmbeddings: %v", err)
	}
	if calls.Load() != beforeCalls {
		t.Errorf("re-index made %d HTTP calls, want 0", calls.Load()-beforeCalls)
	}
	if st2.Indexed != 0 || st2.Skipped != 4 || st2.Pending != 0 {
		t.Errorf("re-index stats = %+v, want Indexed=0 Skipped=4 Pending=0", st2)
	}

	// Cascade delete by URL removes embeddings for that snapshot.
	if _, err := db.DeleteArchiveByURL("snapshot", "https://shop.test/long"); err != nil {
		t.Fatalf("DeleteArchiveByURL: %v", err)
	}
	indexed, pending, err = db.ArchiveEmbedStatus(p.Model())
	if err != nil {
		t.Fatal(err)
	}
	if indexed != 3 || pending != 0 {
		t.Errorf("after DeleteArchiveByURL status = (%d, %d), want (3, 0)", indexed, pending)
	}
	// Ensure no orphaned rows remain in archive_embeddings.
	cnt, err := db.TableCount("archive_embeddings")
	if err != nil {
		t.Fatal(err)
	}
	if cnt != 3 {
		t.Errorf("archive_embeddings rows after DeleteArchiveByURL = %d, want 3 (multi-chunk long doc gone)", cnt)
	}

	// Cascade delete by Run removes embeddings for run-rec.
	if _, err := db.DeleteArchiveByRun("run-rec"); err != nil {
		t.Fatalf("DeleteArchiveByRun: %v", err)
	}
	cnt, err = db.TableCount("archive_embeddings")
	if err != nil {
		t.Fatal(err)
	}
	if cnt != 2 {
		t.Errorf("archive_embeddings rows after DeleteArchiveByRun = %d, want 2", cnt)
	}

	// ResetArchive clears archive_embeddings completely.
	if err := db.ResetArchive(); err != nil {
		t.Fatalf("ResetArchive: %v", err)
	}
	cnt, err = db.TableCount("archive_embeddings")
	if err != nil {
		t.Fatal(err)
	}
	if cnt != 0 {
		t.Errorf("archive_embeddings rows after ResetArchive = %d, want 0", cnt)
	}
}

func TestArchiveHybrid_RRFParaphraseRanksFirst(t *testing.T) {
	t.Parallel()
	db := openTempDB(t)

	if _, err := db.PutSnapshot("https://finance.test/q3", "h1", "# Q3 Update\n\nquarterly revenue dropped 12% across retail.", true); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PutSnapshot("https://weather.test/today", "h2", "# Forecast\n\nweather forecast sunny all weekend.", true); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PutSnapshot("https://bake.test/bread", "h3", "# Baking\n\nrecipe for sourdough bread with starter.", true); err != nil {
		t.Fatal(err)
	}

	// Vacuity guard: pure FTS5 returns 0 hits for paraphrased query "earnings fell".
	ftsHits, err := db.SearchArchive("earnings fell", store.ArchiveQuery{})
	if err != nil {
		t.Fatalf("SearchArchive: %v", err)
	}
	if len(ftsHits) != 0 {
		t.Fatalf("FTS5 hits for paraphrase = %d, want 0", len(ftsHits))
	}

	conceptVec := func(text string) []float32 {
		low := strings.ToLower(text)
		switch {
		case strings.Contains(low, "revenue") || strings.Contains(low, "earnings"):
			return []float32{0.99, 0.1, 0}
		case strings.Contains(low, "weather") || strings.Contains(low, "sunny"):
			return []float32{0, 1, 0}
		default:
			return []float32{0, 0, 1}
		}
	}
	srv, _ := deterministicEmbedServer(t, conceptVec)
	p, err := embed.NewProvider("ollama", "nomic-embed-text", srv.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.IndexArchiveEmbeddings(context.Background(), p, store.EmbedIndexOptions{}); err != nil {
		t.Fatalf("IndexArchiveEmbeddings: %v", err)
	}

	qVecs, err := p.Embed(context.Background(), []string{"earnings fell"})
	if err != nil {
		t.Fatalf("Embed query: %v", err)
	}

	hits, err := db.SearchArchiveHybrid(context.Background(), "earnings fell", qVecs[0], p.Model(), store.ArchiveQuery{Limit: 10})
	if err != nil {
		t.Fatalf("SearchArchiveHybrid: %v", err)
	}
	if len(hits) == 0 {
		t.Fatal("SearchArchiveHybrid returned 0 hits, want finance doc ranked #1")
	}
	if hits[0].URL != "https://finance.test/q3" {
		t.Fatalf("top hit URL = %q, want https://finance.test/q3 (all=%+v)", hits[0].URL, hits)
	}
	if hits[0].Similarity <= 0.8 {
		t.Errorf("top hit Similarity = %v, want > 0.8", hits[0].Similarity)
	}
	if hits[0].Score <= 0 {
		t.Errorf("top hit Score = %v, want > 0", hits[0].Score)
	}
	if hits[0].Snippet == "" {
		t.Errorf("top hit Snippet is empty, want clean excerpt")
	}

	// Pure semantic search (empty q) also ranks finance doc #1.
	semHits, err := db.SearchArchiveSemantic(context.Background(), qVecs[0], p.Model(), store.ArchiveQuery{Limit: 5})
	if err != nil {
		t.Fatalf("SearchArchiveSemantic: %v", err)
	}
	if len(semHits) == 0 || semHits[0].URL != "https://finance.test/q3" {
		t.Fatalf("SearchArchiveSemantic top hit = %+v, want finance.test/q3", semHits)
	}
}

func TestArchiveHybrid_DegradesGracefullyWithoutEmbeddings(t *testing.T) {
	t.Parallel()
	db := openTempDB(t)

	if _, err := db.PutSnapshot("https://shop.test/a", "h1", "# Deal\n\nMajor price drop on grinders.", true); err != nil {
		t.Fatal(err)
	}

	// No embeddings indexed yet: SearchArchiveHybrid with a vector falls back cleanly to FTS5.
	hits, err := db.SearchArchiveHybrid(context.Background(), "price drop", []float32{1, 0, 0}, "nomic-embed-text", store.ArchiveQuery{})
	if err != nil {
		t.Fatalf("SearchArchiveHybrid without embeddings: %v", err)
	}
	if len(hits) != 1 || hits[0].URL != "https://shop.test/a" {
		t.Fatalf("degraded hits = %+v, want shop.test/a", hits)
	}

	// Nil query vector also falls back cleanly to FTS5.
	hits2, err := db.SearchArchiveHybrid(context.Background(), "price drop", nil, "nomic-embed-text", store.ArchiveQuery{})
	if err != nil {
		t.Fatalf("SearchArchiveHybrid nil vec: %v", err)
	}
	if len(hits2) != 1 || hits2[0].URL != "https://shop.test/a" {
		t.Fatalf("nil-vec hits = %+v, want shop.test/a", hits2)
	}
}

func TestArchiveHybrid_RRFBothSignalsOutrankSingle(t *testing.T) {
	t.Parallel()
	db := openTempDB(t)

	// Doc 1: strongest BM25 match ("espresso" repeated), orthogonal vector (0 similarity).
	if _, err := db.PutSnapshot("https://ex.test/fts-only", "h1", "# FTS\n\nespresso espresso espresso espresso machine.", true); err != nil {
		t.Fatal(err)
	}
	// Doc 2: exact vector match (similarity 1.0), zero BM25 keyword match.
	if _, err := db.PutSnapshot("https://ex.test/vec-only", "h2", "# Vec\n\ncoffee brewing device semantic match.", true); err != nil {
		t.Fatal(err)
	}
	// Doc 3: matches BOTH BM25 ("espresso") AND high vector similarity (~0.95).
	// RRF(both) = 0.5/62 + 0.5/62 = 0.01613 > RRF(single rank-1) = 0.5/61 = 0.00820.
	if _, err := db.PutSnapshot("https://ex.test/both", "h3", "# Both\n\nespresso brewing guide for home.", true); err != nil {
		t.Fatal(err)
	}

	srv, _ := deterministicEmbedServer(t, func(text string) []float32 {
		switch {
		case strings.Contains(text, "FTS"):
			return []float32{0, 1, 0}
		case strings.Contains(text, "Vec"):
			return []float32{1, 0, 0}
		case strings.Contains(text, "Both"):
			return []float32{0.95, 0.31, 0}
		default:
			return []float32{1, 0, 0}
		}
	})
	p, err := embed.NewProvider("ollama", "nomic-embed-text", srv.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.IndexArchiveEmbeddings(context.Background(), p, store.EmbedIndexOptions{}); err != nil {
		t.Fatal(err)
	}

	hits, err := db.SearchArchiveHybrid(context.Background(), "espresso", []float32{1, 0, 0}, p.Model(), store.ArchiveQuery{Limit: 10})
	if err != nil {
		t.Fatalf("SearchArchiveHybrid: %v", err)
	}
	if len(hits) != 3 {
		t.Fatalf("hits = %d (%+v), want 3", len(hits), hits)
	}
	if hits[0].URL != "https://ex.test/both" {
		t.Fatalf("rank #1 = %q (score=%.6f), want https://ex.test/both to outrank single-signal hits (all=%+v)", hits[0].URL, hits[0].Score, hits)
	}
	if hits[0].Score <= hits[1].Score || hits[0].Score <= hits[2].Score {
		t.Errorf("both-signal score %.6f did not strictly beat single-signal scores %.6f, %.6f", hits[0].Score, hits[1].Score, hits[2].Score)
	}
}
