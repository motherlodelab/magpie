package scrape

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func writeTestJSON(t *testing.T, w http.ResponseWriter, v any) {
	t.Helper()
	if err := json.NewEncoder(w).Encode(v); err != nil {
		t.Errorf("encode test JSON: %v", err)
	}
}

func mustAtoi(t *testing.T, s string) int {
	t.Helper()
	n, err := strconv.Atoi(s)
	if err != nil {
		t.Errorf("atoi(%q): %v", s, err)
		return 0
	}
	return n
}

// TestSearchMulti_PaginatesPerProvider verifies provider-side pagination
// against documented parameters for all six backends:
// - brave: count <= 20, offset 0, 1, 2 (3 requests for limit 50 -> 50 hits)
// - duckduckgo: single page only, no pagination -> reports Capped for the cell
// - serper: page 1, 2, 3 with num <= 20
// - serpapi: start 0, 20, 40 with num <= 20
// - searxng: pageno 1, 2, 3
// - exa: single request with numResults=50 (no pagination needed, not capped)
func TestSearchMulti_PaginatesPerProvider(t *testing.T) {
	// Ensure pagination fixture files exist and decode cleanly.
	for _, f := range []string{"brave_page2.json", "serper_page2.json", "serpapi_page2.json", "searxng_page2.json", "exa_multi.json", "duckduckgo_capped.html"} {
		if len(fixtureBody(t, f)) == 0 {
			t.Fatalf("empty fixture %s", f)
		}
	}

	t.Run("brave_paginates_and_duckduckgo_capped", func(t *testing.T) {
		var mu sync.Mutex
		var braveOffsets []string
		var braveCounts []int
		braveSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			off := q.Get("offset")
			cnt := mustAtoi(t, q.Get("count"))
			if cnt > 20 || cnt < 1 {
				http.Error(w, "count must be 1..20", http.StatusUnprocessableEntity)
				return
			}
			mu.Lock()
			braveOffsets = append(braveOffsets, off)
			braveCounts = append(braveCounts, cnt)
			mu.Unlock()
			pageNum := mustAtoi(t, off)
			results := make([]map[string]any, 0, cnt)
			for i := 0; i < cnt; i++ {
				// Real Brave API skips count * offset results.
				id := pageNum*cnt + i + 1
				results = append(results, map[string]any{
					"title":       fmt.Sprintf("Brave %d", id),
					"url":         fmt.Sprintf("https://brave.example/hit-%d", id),
					"description": fmt.Sprintf("Brave snippet %d", id),
				})
			}
			writeTestJSON(t, w, map[string]any{"web": map[string]any{"results": results}})
		}))
		t.Cleanup(braveSrv.Close)

		var ddgReqs atomic.Int32
		ddgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			ddgReqs.Add(1)
			var b strings.Builder
			b.WriteString("<html><body>")
			for i := 1; i <= 15; i++ {
				fmt.Fprintf(&b, `<div class="result"><a class="result__a" href="https://ddg.example/hit-%d">DDG %d</a><a class="result__snippet">snip %d</a></div>`, i, i, i)
			}
			b.WriteString("</body></html>")
			if _, err := w.Write([]byte(b.String())); err != nil {
				t.Errorf("write ddg: %v", err)
			}
		}))
		t.Cleanup(ddgSrv.Close)

		oldBrave, oldDDG := braveSearchURL, ddgSearchURL
		braveSearchURL = braveSrv.URL
		ddgSearchURL = ddgSrv.URL
		t.Cleanup(func() {
			braveSearchURL = oldBrave
			ddgSearchURL = oldDDG
		})

		res, err := SearchMulti(t.Context(), Deps{APIKeyFor: func(string) string { return "brave-key" }},
			[]string{"golang"}, []string{"brave", "duckduckgo"},
			SearchMultiOptions{Limit: 50, Merge: "rrf"})
		if err != nil {
			t.Fatalf("SearchMulti: %v", err)
		}
		// Brave must receive 3 requests with constant count=20 so count*offset
		// advances cleanly without rewinding: offset=0, 1, 2 (paginateHits slices to 50).
		if wantOff := []string{"0", "1", "2"}; !reflect.DeepEqual(braveOffsets, wantOff) {
			t.Errorf("brave offsets = %v, want %v", braveOffsets, wantOff)
		}
		if wantCnt := []int{20, 20, 20}; !reflect.DeepEqual(braveCounts, wantCnt) {
			t.Errorf("brave counts = %v, want %v", braveCounts, wantCnt)
		}
		// DuckDuckGo receives 1 request and reports Capped at 15.
		if got := ddgReqs.Load(); got != 1 {
			t.Errorf("ddg requests = %d, want 1", got)
		}
		if len(res.Records) != 65 {
			t.Errorf("records = %d, want 65 (50 brave + 15 ddg)", len(res.Records))
		}
		wantCap := []SearchCap{{Query: "golang", Engine: "duckduckgo", Count: 15}}
		if !reflect.DeepEqual(res.Capped, wantCap) {
			t.Errorf("Capped = %+v, want %+v", res.Capped, wantCap)
		}
	})

	t.Run("serper_serpapi_searxng_exa", func(t *testing.T) {
		var serperPages []int
		serperSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				Q    string `json:"q"`
				Num  int    `json:"num"`
				Page int    `json:"page"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode serper: %v", err)
				return
			}
			serperPages = append(serperPages, body.Page)
			items := make([]map[string]any, 0, body.Num)
			for i := 0; i < body.Num; i++ {
				// Real Serper API skips (page-1) * num results.
				id := (body.Page-1)*body.Num + i + 1
				items = append(items, map[string]any{
					"title":   fmt.Sprintf("Serper %d", id),
					"link":    fmt.Sprintf("https://serper.example/hit-%d", id),
					"snippet": "s",
				})
			}
			writeTestJSON(t, w, map[string]any{"organic": items})
		}))
		t.Cleanup(serperSrv.Close)

		var serpapiStarts []string
		serpapiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			start := q.Get("start")
			serpapiStarts = append(serpapiStarts, start)
			num := mustAtoi(t, q.Get("num"))
			st := mustAtoi(t, start)
			items := make([]map[string]any, 0, num)
			for i := 0; i < num; i++ {
				id := st + i + 1
				items = append(items, map[string]any{
					"title":   fmt.Sprintf("SerpAPI %d", id),
					"link":    fmt.Sprintf("https://serpapi.example/hit-%d", id),
					"snippet": "s",
				})
			}
			writeTestJSON(t, w, map[string]any{"organic_results": items})
		}))
		t.Cleanup(serpapiSrv.Close)

		var searxPages []string
		searxSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p := r.URL.Query().Get("pageno")
			searxPages = append(searxPages, p)
			pn := mustAtoi(t, p)
			items := make([]map[string]any, 0, 20)
			for i := 0; i < 20; i++ {
				id := (pn-1)*20 + i + 1
				items = append(items, map[string]any{
					"title":   fmt.Sprintf("SearX %d", id),
					"url":     fmt.Sprintf("https://searx.example/hit-%d", id),
					"content": "s",
				})
			}
			writeTestJSON(t, w, map[string]any{"results": items})
		}))
		t.Cleanup(searxSrv.Close)

		var exaCalls atomic.Int32
		var exaNumResults int
		exaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			exaCalls.Add(1)
			var body struct {
				Query      string `json:"query"`
				NumResults int    `json:"numResults"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode exa: %v", err)
				return
			}
			exaNumResults = body.NumResults
			items := make([]map[string]any, 0, body.NumResults)
			for i := 1; i <= body.NumResults; i++ {
				items = append(items, map[string]any{
					"title": fmt.Sprintf("Exa %d", i),
					"url":   fmt.Sprintf("https://exa.example/hit-%d", i),
					"text":  "s",
				})
			}
			writeTestJSON(t, w, map[string]any{"results": items})
		}))
		t.Cleanup(exaSrv.Close)

		oldSerper, oldSerpAPI, oldExa := serperSearchURL, serpapiSearchURL, exaSearchURL
		serperSearchURL = serperSrv.URL
		serpapiSearchURL = serpapiSrv.URL
		exaSearchURL = exaSrv.URL
		t.Cleanup(func() {
			serperSearchURL = oldSerper
			serpapiSearchURL = oldSerpAPI
			exaSearchURL = oldExa
		})
		t.Setenv("MAGPIE_SEARXNG_URL", searxSrv.URL)

		deps := Deps{APIKeyFor: func(string) string { return "test-key" }}
		res, err := SearchMulti(t.Context(), deps, []string{"go"}, []string{"serper", "serpapi", "searxng", "exa"},
			SearchMultiOptions{Limit: 50, Merge: "rrf"})
		if err != nil {
			t.Fatalf("SearchMulti: %v", err)
		}
		if want := []int{1, 2, 3}; !reflect.DeepEqual(serperPages, want) {
			t.Errorf("serper pages = %v, want %v", serperPages, want)
		}
		if want := []string{"0", "20", "40"}; !reflect.DeepEqual(serpapiStarts, want) {
			t.Errorf("serpapi starts = %v, want %v", serpapiStarts, want)
		}
		if want := []string{"1", "2", "3"}; !reflect.DeepEqual(searxPages, want) {
			t.Errorf("searxng pageno = %v, want %v", searxPages, want)
		}
		if exaCalls.Load() != 1 || exaNumResults != 50 {
			t.Errorf("exa calls=%d numResults=%d, want 1 and 50", exaCalls.Load(), exaNumResults)
		}
		if len(res.Records) != 200 {
			t.Errorf("records = %d, want 200 (50 each across 4 engines)", len(res.Records))
		}
		if len(res.Capped) != 0 {
			t.Errorf("Capped = %+v, want none", res.Capped)
		}
	})
}

// TestSearchMulti_RRFOrder verifies the exact hand-computed RRF score
// Σ 1/(60 + rank_i) order across two engines:
//
//	Engine A (brave): [u1 (rank 1), u2 (rank 2), u3 (rank 3)]
//	Engine B (exa):   [u3 (rank 1), u2 (rank 2), u4 (rank 3)]
//
// Hand-computed scores:
//
//	u2: 1/62 + 1/62 = 2/62 = 0.032258...
//	u3: 1/63 + 1/61 = 124/3843 = 0.032266...  (beats u2!)
//	u1: 1/61 = 0.016393...
//	u4: 1/63 = 0.015873...
//
// Expected order: u3, u2, u1, u4.
func TestSearchMulti_RRFOrder(t *testing.T) {
	braveSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeTestJSON(t, w, map[string]any{"web": map[string]any{"results": []map[string]any{
			{"title": "U1", "url": "https://example.com/u1", "description": "d1"},
			{"title": "U2", "url": "https://example.com/u2", "description": "d2"},
			{"title": "U3", "url": "https://example.com/u3", "description": "d3"},
		}}})
	}))
	t.Cleanup(braveSrv.Close)
	exaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeTestJSON(t, w, map[string]any{"results": []map[string]any{
			{"title": "U3-exa", "url": "https://example.com/u3", "text": "d3-exa"},
			{"title": "U2-exa", "url": "https://example.com/u2", "text": "d2-exa"},
			{"title": "U4", "url": "https://example.com/u4", "text": "d4"},
		}})
	}))
	t.Cleanup(exaSrv.Close)

	oldBrave, oldExa := braveSearchURL, exaSearchURL
	braveSearchURL, exaSearchURL = braveSrv.URL, exaSrv.URL
	t.Cleanup(func() { braveSearchURL, exaSearchURL = oldBrave, oldExa })

	res, err := SearchMulti(t.Context(), Deps{APIKeyFor: func(string) string { return "k" }},
		[]string{"q"}, []string{"brave", "exa"}, SearchMultiOptions{Limit: 10})
	if err != nil {
		t.Fatalf("SearchMulti: %v", err)
	}
	gotURLs := make([]string, len(res.Records))
	for i, r := range res.Records {
		if r.Position != i+1 {
			t.Errorf("record %d position = %d, want %d", i, r.Position, i+1)
		}
		gotURLs[i] = r.URL
	}
	wantURLs := []string{
		"https://example.com/u3",
		"https://example.com/u2",
		"https://example.com/u1",
		"https://example.com/u4",
	}
	if !reflect.DeepEqual(gotURLs, wantURLs) {
		t.Errorf("RRF order = %v, want %v", gotURLs, wantURLs)
	}
}

// TestSearchMulti_Dedupe verifies canonical URL deduplication across
// engines and across pages: uppercase host, utm_* params, #fragment, and
// trailing slash all collapse to one record.
func TestSearchMulti_Dedupe(t *testing.T) {
	braveSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeTestJSON(t, w, map[string]any{"web": map[string]any{"results": []map[string]any{
			{"title": "Canonical", "url": "https://example.com/article", "description": "clean"},
			{"title": "With UTM", "url": "https://EXAMPLE.COM/article/?utm_source=x&utm_medium=cpc#sec1", "description": "utm"},
		}}})
	}))
	t.Cleanup(braveSrv.Close)
	exaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeTestJSON(t, w, map[string]any{"results": []map[string]any{
			{"title": "Exa UTM", "url": "https://example.com/article?utm_campaign=y#top", "text": "utm2"},
			{"title": "Distinct", "url": "https://example.com/other?id=2", "text": "other"},
		}})
	}))
	t.Cleanup(exaSrv.Close)

	oldBrave, oldExa := braveSearchURL, exaSearchURL
	braveSearchURL, exaSearchURL = braveSrv.URL, exaSrv.URL
	t.Cleanup(func() { braveSearchURL, exaSearchURL = oldBrave, oldExa })

	res, err := SearchMulti(t.Context(), Deps{APIKeyFor: func(string) string { return "k" }},
		[]string{"q"}, []string{"brave", "exa"}, SearchMultiOptions{Limit: 10, Merge: "rrf"})
	if err != nil {
		t.Fatalf("SearchMulti: %v", err)
	}
	if len(res.Records) != 2 {
		t.Fatalf("records = %d (%+v), want 2 after canonical dedupe", len(res.Records), res.Records)
	}
	if res.Records[0].URL != "https://example.com/article" {
		t.Errorf("first hit = %q, want https://example.com/article (boosted by both engines)", res.Records[0].URL)
	}
	if res.Records[1].URL != "https://example.com/other?id=2" {
		t.Errorf("second hit = %q, want https://example.com/other?id=2", res.Records[1].URL)
	}
}

// TestSearchMulti_Interleave verifies round-robin interleaving across
// cells yields A1, B1, A2, B2, ...
func TestSearchMulti_Interleave(t *testing.T) {
	braveSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeTestJSON(t, w, map[string]any{"web": map[string]any{"results": []map[string]any{
			{"title": "A1", "url": "https://a.example/1", "description": "a1"},
			{"title": "A2", "url": "https://a.example/2", "description": "a2"},
			{"title": "A3", "url": "https://a.example/3", "description": "a3"},
		}}})
	}))
	t.Cleanup(braveSrv.Close)
	exaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeTestJSON(t, w, map[string]any{"results": []map[string]any{
			{"title": "B1", "url": "https://b.example/1", "text": "b1"},
			{"title": "B2", "url": "https://b.example/2", "text": "b2"},
		}})
	}))
	t.Cleanup(exaSrv.Close)

	oldBrave, oldExa := braveSearchURL, exaSearchURL
	braveSearchURL, exaSearchURL = braveSrv.URL, exaSrv.URL
	t.Cleanup(func() { braveSearchURL, exaSearchURL = oldBrave, oldExa })

	res, err := SearchMulti(t.Context(), Deps{APIKeyFor: func(string) string { return "k" }},
		[]string{"q"}, []string{"brave", "exa"}, SearchMultiOptions{Limit: 10, Merge: "interleave"})
	if err != nil {
		t.Fatalf("SearchMulti: %v", err)
	}
	gotTitles := make([]string, len(res.Records))
	for i, r := range res.Records {
		if r.Position != i+1 {
			t.Errorf("pos[%d] = %d, want %d", i, r.Position, i+1)
		}
		gotTitles[i] = r.Title
	}
	wantTitles := []string{"A1", "B1", "A2", "B2", "A3"}
	if !reflect.DeepEqual(gotTitles, wantTitles) {
		t.Errorf("interleave = %v, want %v", gotTitles, wantTitles)
	}
}

// TestSearchMulti_Tags verifies every SearchMulti record carries Engine
// and Query while single-query Search omits them.
func TestSearchMulti_Tags(t *testing.T) {
	braveSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		writeTestJSON(t, w, map[string]any{"web": map[string]any{"results": []map[string]any{
			{"title": "Brave " + q, "url": "https://brave.example/" + q, "description": "d"},
		}}})
	}))
	t.Cleanup(braveSrv.Close)
	exaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Query string `json:"query"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode exa: %v", err)
			return
		}
		writeTestJSON(t, w, map[string]any{"results": []map[string]any{
			{"title": "Exa " + body.Query, "url": "https://exa.example/" + body.Query, "text": "t"},
		}})
	}))
	t.Cleanup(exaSrv.Close)

	oldBrave, oldExa := braveSearchURL, exaSearchURL
	braveSearchURL, exaSearchURL = braveSrv.URL, exaSrv.URL
	t.Cleanup(func() { braveSearchURL, exaSearchURL = oldBrave, oldExa })

	deps := Deps{APIKeyFor: func(string) string { return "k" }}
	res, err := SearchMulti(t.Context(), deps, []string{"alpha", "beta"}, []string{"brave", "exa"},
		SearchMultiOptions{Limit: 10, Merge: "interleave"})
	if err != nil {
		t.Fatalf("SearchMulti: %v", err)
	}
	if len(res.Records) != 4 {
		t.Fatalf("len = %d, want 4", len(res.Records))
	}
	for _, r := range res.Records {
		if r.Engine == "" || r.Query == "" {
			t.Errorf("missing tags on record: %+v", r)
		}
		if !strings.Contains(r.URL, r.Engine+".example/"+r.Query) {
			t.Errorf("tag mismatch: url=%s engine=%s query=%s", r.URL, r.Engine, r.Query)
		}
	}

	// Single-query Search omits engine and query from JSON.
	single, err := Search(t.Context(), deps, "alpha", SearchOptions{Provider: "brave", Limit: 5})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	raw, err := json.Marshal(single[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"engine"`) || strings.Contains(string(raw), `"query"`) {
		t.Errorf("single-query Search marshaled engine/query keys: %s", raw)
	}
}

// TestSearchMulti_Race fans out 3 queries × 3 providers (9 cells > SetLimit(4))
// concurrently under -race and verifies bounded concurrency and complete results.
func TestSearchMulti_Race(t *testing.T) {
	var inFlight, maxInFlight atomic.Int32
	handler := func(prefix string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			defer inFlight.Add(-1)

			var q string
			if r.Method == http.MethodPost {
				var b map[string]any
				if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
					t.Errorf("decode %s: %v", prefix, err)
					return
				}
				if s, ok := b["q"].(string); ok {
					q = s
				} else if s, ok := b["query"].(string); ok {
					q = s
				}
			} else {
				q = r.URL.Query().Get("q")
			}

			switch prefix {
			case "brave":
				writeTestJSON(t, w, map[string]any{"web": map[string]any{"results": []map[string]any{
					{"title": q, "url": "https://brave.example/" + q, "description": "d"},
				}}})
			case "serper":
				writeTestJSON(t, w, map[string]any{"organic": []map[string]any{
					{"title": q, "link": "https://serper.example/" + q, "snippet": "s"},
				}})
			case "exa":
				writeTestJSON(t, w, map[string]any{"results": []map[string]any{
					{"title": q, "url": "https://exa.example/" + q, "text": "t"},
				}})
			}
		}
	}

	bSrv := httptest.NewServer(handler("brave"))
	sSrv := httptest.NewServer(handler("serper"))
	eSrv := httptest.NewServer(handler("exa"))
	t.Cleanup(func() { bSrv.Close(); sSrv.Close(); eSrv.Close() })

	oldB, oldS, oldE := braveSearchURL, serperSearchURL, exaSearchURL
	braveSearchURL, serperSearchURL, exaSearchURL = bSrv.URL, sSrv.URL, eSrv.URL
	t.Cleanup(func() { braveSearchURL, serperSearchURL, exaSearchURL = oldB, oldS, oldE })

	res, err := SearchMulti(t.Context(), Deps{APIKeyFor: func(string) string { return "k" }},
		[]string{"q1", "q2", "q3"}, []string{"brave", "serper", "exa"},
		SearchMultiOptions{Limit: 10, Merge: "rrf"})
	if err != nil {
		t.Fatalf("SearchMulti: %v", err)
	}
	if len(res.Records) != 9 {
		t.Errorf("records = %d, want 9", len(res.Records))
	}
	if got := maxInFlight.Load(); got > 4 {
		t.Errorf("max concurrent cells = %d, want <= 4 (SetLimit(4))", got)
	}
}

func TestSearchMulti_Validation(t *testing.T) {
	var oe *OptionsError
	for _, tc := range []struct {
		name      string
		queries   []string
		providers []string
		opts      SearchMultiOptions
		wantErr   error
	}{
		{"empty queries", nil, []string{"duckduckgo"}, SearchMultiOptions{}, nil},
		{"blank query", []string{"  "}, []string{"duckduckgo"}, SearchMultiOptions{}, nil},
		{"unknown provider", []string{"q"}, []string{"altavista"}, SearchMultiOptions{}, nil},
		{"unknown merge", []string{"q"}, []string{"duckduckgo"}, SearchMultiOptions{Merge: "zip"}, nil},
		{"limit negative", []string{"q"}, []string{"duckduckgo"}, SearchMultiOptions{Limit: -1}, nil},
		{"limit over 100", []string{"q"}, []string{"duckduckgo"}, SearchMultiOptions{Limit: 101}, nil},
		{"scrape-top negative", []string{"q"}, []string{"duckduckgo"}, SearchMultiOptions{ScrapeTop: -1}, nil},
		{"missing key", []string{"q"}, []string{"brave"}, SearchMultiOptions{Limit: 10}, ErrMissingKey},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := SearchMulti(t.Context(), Deps{}, tc.queries, tc.providers, tc.opts)
			if err == nil {
				t.Fatalf("%s: expected error", tc.name)
			}
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Errorf("%s: err = %v, want %v", tc.name, err, tc.wantErr)
				}
				return
			}
			if !errors.As(err, &oe) {
				t.Errorf("%s: err = %v, want *OptionsError", tc.name, err)
			}
		})
	}
}
