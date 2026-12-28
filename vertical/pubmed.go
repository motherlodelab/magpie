package vertical

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
)

func init() {
	register(Extractor{
		Info: Info{
			Name:  "pubmed",
			Label: "PubMed",
			Desc:  "Biomedical article metadata via the NCBI E-utilities efetch XML API (title, authors, abstract, journal, published date, DOI). Auto-fires on pubmed.ncbi.nlm.nih.gov/{pmid}/.",
			Patterns: []string{
				"https://pubmed.ncbi.nlm.nih.gov/{pmid}/",
				"https://www.ncbi.nlm.nih.gov/pubmed/{pmid}",
			},
		},
		Match:   matchPubMed,
		Extract: extractPubMed,
	})
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func pubmedID(u *url.URL) string {
	segs := pathSegs(u.Path)
	if hostIs(u, "pubmed.ncbi.nlm.nih.gov") && len(segs) == 1 && isAllDigits(segs[0]) {
		return segs[0]
	}
	if hostIs(u, "www.ncbi.nlm.nih.gov", "ncbi.nlm.nih.gov") && len(segs) == 2 && segs[0] == "pubmed" && isAllDigits(segs[1]) {
		return segs[1]
	}
	return ""
}

func matchPubMed(u *url.URL) bool {
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	return pubmedID(u) != ""
}

type pubmedArticleSet struct {
	Articles []pubmedArticle `xml:"PubmedArticle"`
}

type pubmedArticle struct {
	Medline struct {
		PMID    string `xml:"PMID"`
		Article struct {
			Journal struct {
				Issue struct {
					PubDate struct {
						Year        string `xml:"Year"`
						Month       string `xml:"Month"`
						Day         string `xml:"Day"`
						MedlineDate string `xml:"MedlineDate"`
					} `xml:"PubDate"`
				} `xml:"JournalIssue"`
				Title string `xml:"Title"`
			} `xml:"Journal"`
			Title struct {
				Inner string `xml:",innerxml"`
			} `xml:"ArticleTitle"`
			Abstract struct {
				Texts []struct {
					Label string `xml:"Label,attr"`
					Body  string `xml:",innerxml"`
				} `xml:"AbstractText"`
			} `xml:"Abstract"`
			Authors []struct {
				LastName       string `xml:"LastName"`
				ForeName       string `xml:"ForeName"`
				CollectiveName string `xml:"CollectiveName"`
			} `xml:"AuthorList>Author"`
		} `xml:"Article"`
	} `xml:"MedlineCitation"`
	PubmedData struct {
		ArticleIDs []struct {
			Type string `xml:"IdType,attr"`
			Val  string `xml:",chardata"`
		} `xml:"ArticleIdList>ArticleId"`
	} `xml:"PubmedData"`
}

func extractPubMed(ctx context.Context, f Fetcher, u *url.URL) (map[string]any, error) {
	pmid := pubmedID(u)
	if pmid == "" {
		return nil, fmt.Errorf("vertical: pubmed: no PMID in %s", u.String())
	}
	body, err := fetchBytes(ctx, f, "https://eutils.ncbi.nlm.nih.gov/entrez/eutils/efetch.fcgi?db=pubmed&id="+pmid+"&retmode=xml")
	if err != nil {
		return nil, err
	}
	var set pubmedArticleSet
	if err := xml.Unmarshal(body, &set); err != nil {
		return nil, fmt.Errorf("vertical: pubmed: decode xml: %w", err)
	}
	if len(set.Articles) == 0 {
		return nil, fmt.Errorf("vertical: pubmed: no article for PMID %s", pmid)
	}
	art := set.Articles[0]
	id := strings.TrimSpace(art.Medline.PMID)
	if id == "" {
		id = pmid
	}
	rec := map[string]any{
		"pmid": id,
		"url":  "https://pubmed.ncbi.nlm.nih.gov/" + id + "/",
	}
	if title := foldSpaces(stripXMLInline(art.Medline.Article.Title.Inner)); title != "" {
		rec["title"] = title
	}
	var authors []string
	for _, a := range art.Medline.Article.Authors {
		switch {
		case strings.TrimSpace(a.ForeName) != "" && strings.TrimSpace(a.LastName) != "":
			authors = append(authors, foldSpaces(a.ForeName+" "+a.LastName))
		case strings.TrimSpace(a.LastName) != "":
			authors = append(authors, foldSpaces(a.LastName))
		case strings.TrimSpace(a.CollectiveName) != "":
			authors = append(authors, foldSpaces(a.CollectiveName))
		}
	}
	if len(authors) > 0 {
		rec["authors"] = authors
	}
	var absParts []string
	for _, part := range art.Medline.Article.Abstract.Texts {
		txt := foldSpaces(stripXMLInline(part.Body))
		if txt == "" {
			continue
		}
		if lbl := strings.TrimSpace(part.Label); lbl != "" {
			absParts = append(absParts, lbl+": "+txt)
		} else {
			absParts = append(absParts, txt)
		}
	}
	if len(absParts) > 0 {
		rec["abstract"] = strings.Join(absParts, " ")
	}
	if j := foldSpaces(art.Medline.Article.Journal.Title); j != "" {
		rec["journal"] = j
	}
	pd := art.Medline.Article.Journal.Issue.PubDate
	var pubParts []string
	for _, p := range []string{strings.TrimSpace(pd.Year), strings.TrimSpace(pd.Month), strings.TrimSpace(pd.Day)} {
		if p != "" {
			pubParts = append(pubParts, p)
		}
	}
	if len(pubParts) > 0 {
		rec["published"] = strings.Join(pubParts, "-")
	} else if md := foldSpaces(pd.MedlineDate); md != "" {
		rec["published"] = md
	}
	for _, aid := range art.PubmedData.ArticleIDs {
		if strings.EqualFold(aid.Type, "doi") {
			if doi := strings.TrimSpace(aid.Val); doi != "" {
				rec["doi"] = doi
				break
			}
		}
	}
	return rec, nil
}

// stripXMLInline extracts all character data from an XML fragment, preserving
// text inside inline PubMed tags (<i>, <b>, <sup>, <sub>, <u>) and decoding
// XML character entities.
func stripXMLInline(inner string) string {
	if !strings.ContainsAny(inner, "<&") {
		return inner
	}
	dec := xml.NewDecoder(strings.NewReader("<r>" + inner + "</r>"))
	var b strings.Builder
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return inner
		}
		if cd, ok := tok.(xml.CharData); ok {
			b.Write(cd)
		}
	}
	return b.String()
}
