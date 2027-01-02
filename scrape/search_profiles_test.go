package scrape

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestSearchProfiles_CatalogAndScoping(t *testing.T) {
	profiles := SearchProfiles()
	if len(profiles) != 3 {
		t.Fatalf("len(SearchProfiles()) = %d, want 3", len(profiles))
	}
	wantNames := []string{"general", "developer", "academic"}
	for i, name := range wantNames {
		if profiles[i].Name != name {
			t.Errorf("profiles[%d].Name = %q, want %q", i, profiles[i].Name, name)
		}
		if len(profiles[i].Domains) > 3 {
			t.Errorf("profile %q has %d domains (> 3 risks DDG throttling)", name, len(profiles[i].Domains))
		}
	}

	// Verify developer and academic catalogs & LookupSearchProfile.
	dev, ok := LookupSearchProfile("developer")
	if !ok {
		t.Fatal("LookupSearchProfile(developer) = false")
	}
	if strings.Join(dev.Domains, ",") != "github.com,stackoverflow.com,pkg.go.dev" {
		t.Errorf("developer domains = %v", dev.Domains)
	}
	if len(dev.Verticals) < 5 {
		t.Errorf("developer verticals = %v", dev.Verticals)
	}

	acad, ok := LookupSearchProfile("academic")
	if !ok {
		t.Fatal("LookupSearchProfile(academic) = false")
	}
	if strings.Join(acad.Domains, ",") != "arxiv.org,pubmed.ncbi.nlm.nih.gov,en.wikipedia.org" {
		t.Errorf("academic domains = %v", acad.Domains)
	}
	if len(acad.Verticals) < 3 {
		t.Errorf("academic verticals = %v", acad.Verticals)
	}

	if _, ok := LookupSearchProfile("nonexistent"); ok {
		t.Error("LookupSearchProfile(nonexistent) = true, want false")
	}

	// ApplySearchProfile scoping rules.
	if q, err := ApplySearchProfile("", "golang sqlite"); err != nil || q != "golang sqlite" {
		t.Errorf("empty profile = (%q, %v), want unchanged", q, err)
	}
	if q, err := ApplySearchProfile("general", "golang sqlite"); err != nil || q != "golang sqlite" {
		t.Errorf("general profile = (%q, %v), want unchanged", q, err)
	}
	if q, err := ApplySearchProfile("developer", "golang sqlite"); err != nil || q != "(site:github.com OR site:stackoverflow.com OR site:pkg.go.dev) golang sqlite" {
		t.Errorf("developer scoped = (%q, %v)", q, err)
	}
	if q, err := ApplySearchProfile("academic", "transformer attention"); err != nil || q != "(site:arxiv.org OR site:pubmed.ncbi.nlm.nih.gov OR site:en.wikipedia.org) transformer attention" {
		t.Errorf("academic scoped = (%q, %v)", q, err)
	}
	if _, err := ApplySearchProfile("bogus", "query"); err == nil {
		t.Error("unknown profile returned nil error, want *OptionsError")
	} else {
		var oe *OptionsError
		if !errors.As(err, &oe) {
			t.Errorf("unknown profile err = %T (%v), want *OptionsError", err, err)
		}
	}

	// Unknown profile fails before any HTTP I/O; valid profile scopes DDG query.
	var hits atomic.Int32
	var gotQ string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		gotQ = r.URL.Query().Get("q")
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><body><div class="result"><a class="result__a" href="https://github.com/motherlodelab/magpie">Magpie</a><a class="result__snippet">Go scraper</a></div></body></html>`))
	}))
	t.Cleanup(srv.Close)

	origDDG := ddgSearchURL
	ddgSearchURL = srv.URL
	t.Cleanup(func() { ddgSearchURL = origDDG })

	if _, err := Search(context.Background(), Deps{}, "go scraper", SearchOptions{Profile: "bogus"}); err == nil {
		t.Fatal("Search(bogus profile) = nil error, want error")
	}
	if _, err := SearchMulti(context.Background(), Deps{}, []string{"go scraper"}, []string{"duckduckgo"}, SearchMultiOptions{Profile: "bogus"}); err == nil {
		t.Fatal("SearchMulti(bogus profile) = nil error, want error")
	}
	if hits.Load() != 0 {
		t.Fatalf("unknown profile made %d HTTP requests, want 0", hits.Load())
	}

	recs, err := Search(context.Background(), Deps{}, "go scraper", SearchOptions{Profile: "developer", Limit: 5})
	if err != nil {
		t.Fatalf("Search(developer): %v", err)
	}
	if len(recs) != 1 || recs[0].URL != "https://github.com/motherlodelab/magpie" {
		t.Fatalf("Search(developer) recs = %#v", recs)
	}
	if gotQ != "(site:github.com OR site:stackoverflow.com OR site:pkg.go.dev) go scraper" {
		t.Errorf("DDG received q = %q, want developer-scoped query", gotQ)
	}

	mres, err := SearchMulti(context.Background(), Deps{}, []string{"attention"}, []string{"duckduckgo"}, SearchMultiOptions{Profile: "academic", Limit: 5})
	if err != nil {
		t.Fatalf("SearchMulti(academic): %v", err)
	}
	if len(mres.Records) != 1 {
		t.Fatalf("SearchMulti(academic) records = %#v", mres.Records)
	}
	if gotQ != "(site:arxiv.org OR site:pubmed.ncbi.nlm.nih.gov OR site:en.wikipedia.org) attention" {
		t.Errorf("SearchMulti DDG received q = %q, want academic-scoped query", gotQ)
	}
}
