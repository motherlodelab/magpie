package vertical_test

import (
	"context"
	"net/url"
	"testing"

	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/vertical"
)

type staticFetcher struct {
	body []byte
}

func (s staticFetcher) Fetch(_ context.Context, req fetch.FetchRequest) (*fetch.FetchResponse, error) {
	return &fetch.FetchResponse{URL: req.URL, FinalURL: req.URL, StatusCode: 200, HTML: s.body}, nil
}

func TestPubMed_PreservesInlineMarkup(t *testing.T) {
	t.Parallel()
	const sampleXML = `<?xml version="1.0" encoding="UTF-8"?>
<PubmedArticleSet>
  <PubmedArticle>
    <MedlineCitation>
      <PMID>12345678</PMID>
      <Article>
        <Journal><Title>J Bacteriol</Title><JournalIssue><PubDate><Year>2026</Year></PubDate></JournalIssue></Journal>
        <ArticleTitle>Growth of <i>Escherichia coli</i> at 10<sup>6</sup> CFU &amp; CO<sub>2</sub> stress</ArticleTitle>
        <Abstract>
          <AbstractText Label="METHODS">Cells of <i>E. coli</i> were exposed to <b>high</b> CO<sub>2</sub>.</AbstractText>
        </Abstract>
      </Article>
    </MedlineCitation>
  </PubmedArticle>
</PubmedArticleSet>`

	ex, ok := vertical.Lookup("pubmed")
	if !ok {
		t.Fatal("pubmed vertical not registered")
	}
	u, err := url.Parse("https://pubmed.ncbi.nlm.nih.gov/12345678/")
	if err != nil {
		t.Fatal(err)
	}
	rec, err := ex.Extract(t.Context(), staticFetcher{body: []byte(sampleXML)}, u)
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	wantTitle := "Growth of Escherichia coli at 106 CFU & CO2 stress"
	if got := rec["title"]; got != wantTitle {
		t.Errorf("title = %q, want %q", got, wantTitle)
	}
	wantAbs := "METHODS: Cells of E. coli were exposed to high CO2."
	if got := rec["abstract"]; got != wantAbs {
		t.Errorf("abstract = %q, want %q", got, wantAbs)
	}
}
