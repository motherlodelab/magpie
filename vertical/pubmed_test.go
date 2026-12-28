package vertical_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/vertical"
)

func TestPubMedMatch_Table(t *testing.T) {
	t.Parallel()
	ex, ok := vertical.Lookup("pubmed")
	if !ok {
		t.Fatal("pubmed not registered")
	}
	yes := []string{
		"https://pubmed.ncbi.nlm.nih.gov/33301246/",
		"https://pubmed.ncbi.nlm.nih.gov/33301246",
		"https://www.ncbi.nlm.nih.gov/pubmed/33301246",
		"https://ncbi.nlm.nih.gov/pubmed/33301246/",
	}
	no := []string{
		"https://pubmed.ncbi.nlm.nih.gov/",
		"https://pubmed.ncbi.nlm.nih.gov/trending/",
		"https://pubmed.ncbi.nlm.nih.gov/?term=mrna",
		"https://www.ncbi.nlm.nih.gov/pmc/articles/PMC123/",
		"https://example.com/33301246/",
		"file:///33301246/",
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

func TestPubMedExtract(t *testing.T) {
	t.Parallel()
	ex, ok := vertical.Lookup("pubmed")
	if !ok {
		t.Fatal("pubmed not registered")
	}
	fx := &fakeVerticalFetcher{bodies: map[string]fakeResp{
		"eutils.ncbi.nlm.nih.gov/entrez/eutils/efetch.fcgi": {body: verticalFixture(t, "pubmed.xml")},
	}}
	rec, err := ex.Extract(t.Context(), fx, mustURL(t, "https://pubmed.ncbi.nlm.nih.gov/33301246/"))
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	want := map[string]any{
		"pmid":      "33301246",
		"title":     "Safety and Efficacy of the BNT162b2 mRNA Covid-19 Vaccine.",
		"authors":   []string{"Fernando P Polack", "Stephen J Thomas", "C4591001 Clinical Trial Group"},
		"abstract":  "BACKGROUND: Severe acute respiratory syndrome coronavirus 2 infection and the resulting coronavirus disease 2019 have afflicted tens of millions of people worldwide. RESULTS: A two-dose regimen of BNT162b2 conferred 95% protection against Covid-19.",
		"journal":   "The New England journal of medicine",
		"published": "2020-Dec-31",
		"doi":       "10.1056/NEJMoa2034577",
		"url":       "https://pubmed.ncbi.nlm.nih.gov/33301246/",
	}
	if !reflect.DeepEqual(rec, want) {
		t.Errorf("got:\n%#v\nwant:\n%#v", rec, want)
	}
	reqs := fx.requests()
	if len(reqs) != 1 || !strings.Contains(reqs[0], "id=33301246") || !strings.Contains(reqs[0], "retmode=xml") {
		t.Errorf("requests = %v, want efetch XML for id=33301246", reqs)
	}
}

func TestPubMedExtract_Errors(t *testing.T) {
	t.Parallel()
	ex, ok := vertical.Lookup("pubmed")
	if !ok {
		t.Fatal("pubmed not registered")
	}
	t.Run("malformed xml", func(t *testing.T) {
		t.Parallel()
		fx := &fakeVerticalFetcher{bodies: map[string]fakeResp{
			"eutils.ncbi.nlm.nih.gov": {body: []byte("<PubmedArticleSet><PubmedArticle>")},
		}}
		if _, err := ex.Extract(t.Context(), fx, mustURL(t, "https://pubmed.ncbi.nlm.nih.gov/12345/")); err == nil {
			t.Error("malformed XML: want error")
		}
	})
	t.Run("empty set", func(t *testing.T) {
		t.Parallel()
		fx := &fakeVerticalFetcher{bodies: map[string]fakeResp{
			"eutils.ncbi.nlm.nih.gov": {body: []byte("<PubmedArticleSet></PubmedArticleSet>")},
		}}
		_, err := ex.Extract(t.Context(), fx, mustURL(t, "https://pubmed.ncbi.nlm.nih.gov/999999999/"))
		if err == nil || !strings.Contains(err.Error(), "vertical: pubmed:") {
			t.Errorf("err = %v, want typed no-article error", err)
		}
	})
}
