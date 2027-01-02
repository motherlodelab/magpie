package scrape

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// SearchProfile describes a zero-key composed search preset that scopes queries
// to at most 3 high-signal domains (reliable against single-query DDG HTML
// search without triggering concurrent fan-out rate limits) and pairs them with
// built-in zero-LLM verticals when ScrapeTop > 0.
type SearchProfile struct {
	Name             string   `json:"name"`
	Label            string   `json:"label"`
	Description      string   `json:"description"`
	Domains          []string `json:"domains,omitempty"`
	Verticals        []string `json:"verticals,omitempty"`
	DefaultProviders []string `json:"default_providers,omitempty"`
}

var searchProfileCatalog = []SearchProfile{
	{
		Name:             "general",
		Label:            "General",
		Description:      "Unscoped web search across the default SERP engine",
		DefaultProviders: []string{DefaultSearchProvider},
	},
	{
		Name:        "developer",
		Label:       "Developer",
		Description: "Code, docs, and Q&A across GitHub, Stack Overflow, and pkg.go.dev",
		Domains:     []string{"github.com", "stackoverflow.com", "pkg.go.dev"},
		Verticals: []string{
			"github_repo", "hackernews", "stackoverflow", "dev_to_article",
			"pypi", "npm", "crates_io", "dockerhub", "huggingface",
		},
		DefaultProviders: []string{DefaultSearchProvider},
	},
	{
		Name:        "academic",
		Label:       "Academic",
		Description: "Papers, biomedical literature, and references across arXiv, PubMed, and Wikipedia",
		Domains:     []string{"arxiv.org", "pubmed.ncbi.nlm.nih.gov", "en.wikipedia.org"},
		Verticals: []string{
			"arxiv", "pubmed", "wikipedia", "sec_filing", "sec_financials",
		},
		DefaultProviders: []string{DefaultSearchProvider},
	},
}

func cloneSearchProfile(p SearchProfile) SearchProfile {
	return SearchProfile{
		Name:             p.Name,
		Label:            p.Label,
		Description:      p.Description,
		Domains:          slices.Clone(p.Domains),
		Verticals:        slices.Clone(p.Verticals),
		DefaultProviders: slices.Clone(p.DefaultProviders),
	}
}

// SearchProfiles returns the built-in search profile catalog in display order.
func SearchProfiles() []SearchProfile {
	out := make([]SearchProfile, len(searchProfileCatalog))
	for i, p := range searchProfileCatalog {
		out[i] = cloneSearchProfile(p)
	}
	return out
}

// LookupSearchProfile finds a built-in search profile by name (case-insensitive).
func LookupSearchProfile(name string) (SearchProfile, bool) {
	key := strings.ToLower(strings.TrimSpace(name))
	for _, p := range searchProfileCatalog {
		if p.Name == key {
			return cloneSearchProfile(p), true
		}
	}
	return SearchProfile{}, false
}

func searchProfileNames() []string {
	names := make([]string, len(searchProfileCatalog))
	for i, p := range searchProfileCatalog {
		names[i] = p.Name
	}
	return names
}

// ApplySearchProfile scopes query with profile's site: clauses as
// `(site:d1 OR site:d2 OR site:d3) <query>`. Empty or "general" leaves query
// unchanged. An unknown profile name returns *OptionsError.
func ApplySearchProfile(profile, query string) (string, error) {
	key := strings.ToLower(strings.TrimSpace(profile))
	if key == "" || key == "general" {
		return query, nil
	}
	p, ok := LookupSearchProfile(key)
	if !ok {
		return "", &OptionsError{fmt.Sprintf("scrape: search profile %q unknown (want %s)", profile, strings.Join(searchProfileNames(), "|"))}
	}
	if len(p.Domains) == 0 {
		return query, nil
	}
	clauses := make([]string, len(p.Domains))
	for i, d := range p.Domains {
		clauses[i] = "site:" + d
	}
	scope := "(" + strings.Join(clauses, " OR ") + ")"
	trimmed := strings.TrimSpace(query)
	if trimmed == "" {
		return scope, nil
	}
	return scope + " " + trimmed, nil
}

// profileScrapeVertical returns "auto" when profile activates built-in verticals
// for ScrapeTop > 0, or "" for unscoped general search.
func profileScrapeVertical(profile string) string {
	key := strings.ToLower(strings.TrimSpace(profile))
	if key == "" || key == "general" {
		return ""
	}
	if p, ok := LookupSearchProfile(key); ok && len(p.Verticals) > 0 {
		return "auto"
	}
	return ""
}

func scrapeTopHits(ctx context.Context, d Deps, records []SearchRecord, scrapeTop int, vertical string) error {
	if scrapeTop <= 0 || len(records) == 0 {
		return nil
	}
	n := min(scrapeTop, len(records))
	urls := make([]string, n)
	for i := 0; i < n; i++ {
		urls[i] = records[i].URL
	}
	items, err := Batch(ctx, d, urls, BatchOptions{Concurrency: DefaultBatchConcurrency, Vertical: vertical})
	if err != nil {
		return fmt.Errorf("scrape: search scrape-top: %w", err)
	}
	for i := range items {
		records[i].Page = &items[i]
	}
	return nil
}
