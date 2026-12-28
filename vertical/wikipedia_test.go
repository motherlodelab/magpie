package vertical_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/vertical"
)

func TestWikipediaMatch_Table(t *testing.T) {
	t.Parallel()
	ex, ok := vertical.Lookup("wikipedia")
	if !ok {
		t.Fatal("wikipedia not registered")
	}
	yes := []string{
		"https://en.wikipedia.org/wiki/Go_(programming_language)",
		"https://de.wikipedia.org/wiki/Go_(Programmiersprache)",
		"https://en.m.wikipedia.org/wiki/Go_(programming_language)",
		"https://ja.wikipedia.org/wiki/Go",
		"https://en.wikipedia.org/wiki/Star_Wars:_Episode_IV",
	}
	no := []string{
		"https://www.wikipedia.org/wiki/Go",
		"https://en.wikipedia.org/wiki/",
		"https://en.wikipedia.org/wiki/Special:Search",
		"https://en.wikipedia.org/wiki/File:Go_Logo.svg",
		"https://en.wikipedia.org/wiki/Category:Programming_languages",
		"https://en.wikipedia.org/w/index.php?title=Go",
		"https://notwikipedia.org/wiki/Go",
		"file:///wiki/Go",
	}
	for _, raw := range yes {
		if !ex.Match(mustURL(t, raw)) {
			t.Errorf("Match(%s) = false, want true", raw)
		}
	}
	for _, raw := range no {
		if ex.Match(mustURL(t, raw)) {
			t.Errorf("Match(%s) = true, want false", raw)
		}
	}
}

func TestWikipediaExtract(t *testing.T) {
	t.Parallel()
	ex, ok := vertical.Lookup("wikipedia")
	if !ok {
		t.Fatal("wikipedia not registered")
	}
	const page = "https://en.wikipedia.org/wiki/Go_(programming_language)"
	fx := &fakeVerticalFetcher{bodies: map[string]fakeResp{
		"en.wikipedia.org/wiki/": {body: verticalFixture(t, "wikipedia.html")},
	}}
	rec, err := ex.Extract(t.Context(), fx, mustURL(t, page))
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if rec["title"] != "Go (programming language)" {
		t.Errorf("title = %v", rec["title"])
	}
	if rec["lang"] != "en" {
		t.Errorf("lang = %v, want en", rec["lang"])
	}
	if rec["url"] != page {
		t.Errorf("url = %v, want %s", rec["url"], page)
	}
	wantSummary := "Go is a statically typed, compiled high-level programming language designed at Google."
	if rec["summary"] != wantSummary {
		t.Errorf("summary = %q, want %q", rec["summary"], wantSummary)
	}
	box, ok := rec["infobox"].(map[string]string)
	if !ok {
		t.Fatalf("infobox = %#v, want map[string]string", rec["infobox"])
	}
	if box["Designed by"] != "Robert Griesemer, Rob Pike, Ken Thompson" {
		t.Errorf("infobox[Designed by] = %q (reference footnote must be stripped)", box["Designed by"])
	}
	if box["License"] != "3-clause BSD" {
		t.Errorf("infobox[License] = %q", box["License"])
	}
	if _, hasHeader := box["Go"]; hasHeader {
		t.Errorf("header-only row leaked into infobox: %#v", box)
	}
	wantCats := []string{"Go (programming language)", "Concurrent programming languages"}
	if !reflect.DeepEqual(rec["categories"], wantCats) {
		t.Errorf("categories = %#v, want %#v", rec["categories"], wantCats)
	}
}

func TestWikipediaExtract_NoArticle(t *testing.T) {
	t.Parallel()
	ex, ok := vertical.Lookup("wikipedia")
	if !ok {
		t.Fatal("wikipedia not registered")
	}
	const page = "https://en.wikipedia.org/wiki/Missing_Page"
	fx := &fakeVerticalFetcher{bodies: map[string]fakeResp{
		"en.wikipedia.org/wiki/": {body: []byte(`<html><body><div>Empty shell</div></body></html>`)},
	}}
	_, err := ex.Extract(t.Context(), fx, mustURL(t, page))
	if err == nil || !strings.Contains(err.Error(), "vertical: wikipedia:") || !strings.Contains(err.Error(), page) {
		t.Fatalf("err = %v, want typed no-article error naming the URL", err)
	}
}
