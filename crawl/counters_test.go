package crawl

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"

	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/selector"
	"github.com/motherlodelab/magpie/store"
)

func TestCrawl_PersistsCacheHitsChallengesAndHeals(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "crawl.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }() //nolint:errcheck // test teardown

	sch, err := extract.ParseSchema([]byte(`{
		"type":"object",
		"required":["title","price"],
		"properties":{"title":{"type":"string"},"price":{"type":"number"}}
	}`))
	if err != nil {
		t.Fatal(err)
	}

	// Serve 4 pages: 2 normal pages matching cached selectors + 1 challenge page.
	mux := http.NewServeMux()
	mux.HandleFunc("/robots.txt", func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/blocked":
			w.Header().Set("cf-mitigated", "challenge")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`<html><head><title>Just a moment...</title></head><body>_cf_chl_opt</body></html>`)) //nolint:errcheck // httptest local
		default:
			links := ""
			if r.URL.Path == "/start" {
				links = `<a href="/p2">p2</a><a href="/blocked">b</a>`
			}
			w.Header().Set("Content-Type", "text/html")
			_, _ = fmt.Fprintf(w, `<html><body><h1>Widget</h1><span class="price">12.99</span>%s<p>Plenty of descriptive prose to keep static rendering happy across every page.</p></body></html>`, links) //nolint:errcheck // httptest local
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}

	// Pre-warm selector cache for this host.
	doc := selector.SelectorDoc{
		Domain: u.Host,
		Fields: map[string]selector.FieldSelector{
			"title": {Type: "css", Expr: "h1"},
			"price": {Type: "css", Expr: "span.price"},
		},
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.PutSelectors(u.Host, selector.SchemaHash(sch), string(raw), 3); err != nil {
		t.Fatal(err)
	}

	fx := &fakeExtractor{script: map[string]map[string]any{"default": {"title": "Widget", "price": 12.99}}}
	res, err := Run(context.Background(), Options{
		SeedURL:      srv.URL + "/start",
		Schema:       sch,
		MaxPages:     10,
		MaxDepth:     2,
		SameHost:     true,
		FetchWorkers: 2,
		Rate:         1000,
		Render:       "static",
		NoSitemap:    true,
		Out:          filepath.Join(t.TempDir(), "out.jsonl"),
		DB:           db,
		Extractor:    fx,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	info, err := db.GetRun(res.RunID)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if info.CacheHits < 2 {
		t.Errorf("CacheHits = %d, want >= 2", info.CacheHits)
	}
	if info.Challenges < 1 {
		t.Errorf("Challenges = %d, want >= 1", info.Challenges)
	}

	// Now serve a changed template (price moved from span.price to div.cost) across 11 pages
	// to cross the Healer's 10-page minimum evidence floor (window/5 = 50/5) and trigger heal.
	mux2 := http.NewServeMux()
	mux2.HandleFunc("/robots.txt", func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })
	mux2.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		links := ""
		if r.URL.Path == "/h0" {
			for i := 1; i <= 11; i++ {
				links += fmt.Sprintf(`<a href="/h%d">%d</a>`, i, i)
			}
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprintf(w, `<html><body><h1>Widget</h1><div class="cost">12.99</div>%s<p>Plenty of descriptive prose to keep static rendering happy across every page.</p></body></html>`, links) //nolint:errcheck // httptest local
	})
	srv2 := httptest.NewServer(mux2)
	t.Cleanup(srv2.Close)
	u2, err := url.Parse(srv2.URL)
	if err != nil {
		t.Fatal(err)
	}
	// Seed broken price selector for srv2 host.
	doc.Domain = u2.Host
	raw2, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.PutSelectors(u2.Host, selector.SchemaHash(sch), string(raw2), 3); err != nil {
		t.Fatal(err)
	}
	res2, err := Run(context.Background(), Options{
		SeedURL:      srv2.URL + "/h0",
		Schema:       sch,
		MaxPages:     12,
		MaxDepth:     2,
		SameHost:     true,
		FetchWorkers: 1,
		Rate:         1000,
		Render:       "static",
		NoSitemap:    true,
		Out:          filepath.Join(t.TempDir(), "out2.jsonl"),
		DB:           db,
		Extractor:    fx,
	})
	if err != nil {
		t.Fatalf("Run heal: %v", err)
	}
	info2, err := db.GetRun(res2.RunID)
	if err != nil {
		t.Fatalf("GetRun heal: %v", err)
	}
	if info2.CacheHeals < 1 {
		t.Errorf("CacheHeals = %d, want >= 1", info2.CacheHeals)
	}
	if info2.CacheMisses < 1 {
		t.Errorf("CacheMisses = %d, want >= 1", info2.CacheMisses)
	}
}
