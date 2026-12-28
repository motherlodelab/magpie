package clean

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"strings"
)

// Feed is a decoded RSS 2.0 or Atom syndication feed.
type Feed struct {
	Title       string     `json:"title,omitempty"`
	Link        string     `json:"link,omitempty"`
	Description string     `json:"description,omitempty"`
	Updated     string     `json:"updated,omitempty"`
	Items       []FeedItem `json:"items"`
}

// FeedItem is one entry in an RSS 2.0 or Atom feed.
type FeedItem struct {
	ID        string `json:"id,omitempty"`
	Title     string `json:"title,omitempty"`
	Link      string `json:"link,omitempty"`
	Published string `json:"published,omitempty"`
	Summary   string `json:"summary,omitempty"`
	Author    string `json:"author,omitempty"`
}

type rssDoc struct {
	Channel struct {
		Title         string   `xml:"title"`
		Links         []string `xml:"link"` // plain <link> plus namespaced atom:link copies; first non-empty wins
		Description   string   `xml:"description"`
		LastBuildDate string   `xml:"lastBuildDate"`
		PubDate       string   `xml:"pubDate"`
		Items         []struct {
			GUID        string   `xml:"guid"`
			Title       string   `xml:"title"`
			Links       []string `xml:"link"`
			PubDate     string   `xml:"pubDate"`
			Description string   `xml:"description"`
			Author      string   `xml:"author"`
			Creator     string   `xml:"creator"`
		} `xml:"item"`
	} `xml:"channel"`
}

type atomDoc struct {
	Title    string     `xml:"title"`
	Subtitle string     `xml:"subtitle"`
	Updated  string     `xml:"updated"`
	Links    []atomLink `xml:"link"`
	Entries  []struct {
		ID        string     `xml:"id"`
		Title     string     `xml:"title"`
		Links     []atomLink `xml:"link"`
		Published string     `xml:"published"`
		Updated   string     `xml:"updated"`
		Summary   string     `xml:"summary"`
		Content   string     `xml:"content"`
		Author    struct {
			Name string `xml:"name"`
		} `xml:"author"`
	} `xml:"entry"`
}

type atomLink struct {
	Href string `xml:"href,attr"`
	Rel  string `xml:"rel,attr"`
}

// ParseFeed decodes an RSS 2.0 or Atom XML feed. Malformed or non-feed inputs
// return an error prefixed with "clean: feed:".
func ParseFeed(data []byte) (Feed, error) {
	switch xmlRootElement(data) {
	case "rss":
		var doc rssDoc
		if err := xml.Unmarshal(data, &doc); err != nil {
			return Feed{}, fmt.Errorf("clean: feed: decode rss: %w", err)
		}
		updated := strings.TrimSpace(doc.Channel.LastBuildDate)
		if updated == "" {
			updated = strings.TrimSpace(doc.Channel.PubDate)
		}
		items := make([]FeedItem, 0, len(doc.Channel.Items))
		for _, it := range doc.Channel.Items {
			fi := FeedItem{
				ID:        strings.TrimSpace(it.GUID),
				Title:     strings.TrimSpace(it.Title),
				Link:      strings.TrimSpace(firstNonEmpty(it.Links)),
				Published: strings.TrimSpace(it.PubDate),
				Summary:   strings.TrimSpace(it.Description),
				Author:    strings.TrimSpace(firstNonEmpty([]string{it.Author, it.Creator})),
			}
			if !fi.empty() {
				items = append(items, fi)
			}
		}
		return Feed{
			Title:       strings.TrimSpace(doc.Channel.Title),
			Link:        strings.TrimSpace(firstNonEmpty(doc.Channel.Links)),
			Description: strings.TrimSpace(doc.Channel.Description),
			Updated:     updated,
			Items:       items,
		}, nil
	case "feed":
		var doc atomDoc
		if err := xml.Unmarshal(data, &doc); err != nil {
			return Feed{}, fmt.Errorf("clean: feed: decode atom: %w", err)
		}
		items := make([]FeedItem, 0, len(doc.Entries))
		for _, e := range doc.Entries {
			pub := strings.TrimSpace(e.Published)
			if pub == "" {
				pub = strings.TrimSpace(e.Updated)
			}
			summary := strings.TrimSpace(e.Summary)
			if summary == "" {
				summary = strings.TrimSpace(e.Content)
			}
			fi := FeedItem{
				ID:        strings.TrimSpace(e.ID),
				Title:     strings.TrimSpace(e.Title),
				Link:      strings.TrimSpace(atomLinkHref(e.Links)),
				Published: pub,
				Summary:   summary,
				Author:    strings.TrimSpace(e.Author.Name),
			}
			if !fi.empty() {
				items = append(items, fi)
			}
		}
		return Feed{
			Title:       strings.TrimSpace(doc.Title),
			Link:        strings.TrimSpace(atomLinkHref(doc.Links)),
			Description: strings.TrimSpace(doc.Subtitle),
			Updated:     strings.TrimSpace(doc.Updated),
			Items:       items,
		}, nil
	default:
		return Feed{}, fmt.Errorf("clean: feed: unsupported root element (expected rss or feed)")
	}
}

func (f FeedItem) empty() bool {
	return f.ID == "" && f.Title == "" && f.Link == "" && f.Published == "" && f.Summary == "" && f.Author == ""
}

// atomLinkHref picks a link: rel="alternate" first, then no-rel, then the
// first link of any rel (self-only feeds still get a URL).
func atomLinkHref(links []atomLink) string {
	var noRel, anyRel string
	for _, l := range links {
		if l.Rel == "alternate" {
			return l.Href
		}
		if l.Rel == "" && noRel == "" {
			noRel = l.Href
		}
		if anyRel == "" {
			anyRel = l.Href
		}
	}
	if noRel != "" {
		return noRel
	}
	return anyRel
}

// firstNonEmpty returns the first non-empty string. RSS <link> fields
// collect namespaced copies (e.g. <atom:link rel="self">, which decodes
// as empty chardata and would overwrite a plain string field).
func firstNonEmpty(vals []string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// xmlRootElement returns the first XML start-element local name. The stdlib
// decoder handles the prolog, comments and doctype (including '>' inside them).
func xmlRootElement(body []byte) string {
	dec := xml.NewDecoder(bytes.NewReader(body))
	for {
		tok, err := dec.Token()
		if err != nil {
			return ""
		}
		if se, ok := tok.(xml.StartElement); ok {
			return se.Name.Local
		}
	}
}
