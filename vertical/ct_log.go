package vertical

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"
)

const ctLogMaxCerts = 100

var crtShBaseURL = "https://crt.sh/"

func init() {
	register(Extractor{
		Info: Info{
			Name:     "ct_log",
			Label:    "CT Log",
			Desc:     "Certificate Transparency log entries and discovered subdomains via crt.sh (zero-key)",
			Patterns: []string{"example.com", "ct://example.com", "https://example.com"},
		},
		OptIn:          true,
		NormalizeInput: normalizeDomainInput,
		Match:          matchCTLog,
		Extract:        extractCTLog,
	})
}

func matchCTLog(u *url.URL) bool {
	if u == nil {
		return false
	}
	switch u.Scheme {
	case "http", "https", "ct":
		_, ok := domainFromURL(u)
		return ok
	default:
		return false
	}
}

type crtShEntry struct {
	ID         int64  `json:"id"`
	CommonName string `json:"common_name"`
	NameValue  string `json:"name_value"`
	IssuerName string `json:"issuer_name"`
	NotBefore  string `json:"not_before"`
	NotAfter   string `json:"not_after"`
}

func extractCTLog(ctx context.Context, f Fetcher, u *url.URL) (map[string]any, error) {
	domain, ok := domainFromURL(u)
	if !ok {
		return nil, fmt.Errorf("vertical: ct_log: invalid domain %q", u.String())
	}
	target := crtShBaseURL + "?q=%25." + url.QueryEscape(domain) + "&output=json"
	body, err := fetchBytes(ctx, f, target, "Accept: application/json")
	if err != nil {
		return nil, err
	}
	var entries []crtShEntry
	if err := json.Unmarshal(body, &entries); err != nil {
		return nil, fmt.Errorf("vertical: ct_log: decode crt.sh response: %w", err)
	}

	subSet := map[string]bool{}
	issuerSet := map[string]bool{}
	var earliestNotBefore, latestNotAfter string
	suffix := "." + domain

	for _, e := range entries {
		for _, raw := range strings.Split(e.NameValue, "\n") {
			name := strings.ToLower(strings.TrimSpace(raw))
			name = strings.TrimPrefix(name, "*.")
			name = strings.TrimSuffix(name, ".")
			if name == "" {
				continue
			}
			if name == domain || strings.HasSuffix(name, suffix) {
				subSet[name] = true
			}
		}
		if iss := strings.TrimSpace(e.IssuerName); iss != "" {
			issuerSet[iss] = true
		}
		if nb := strings.TrimSpace(e.NotBefore); nb != "" {
			if earliestNotBefore == "" || nb < earliestNotBefore {
				earliestNotBefore = nb
			}
		}
		if na := strings.TrimSpace(e.NotAfter); na != "" {
			if latestNotAfter == "" || na > latestNotAfter {
				latestNotAfter = na
			}
		}
	}

	subdomains := make([]string, 0, len(subSet))
	for s := range subSet {
		subdomains = append(subdomains, s)
	}
	sort.Strings(subdomains)

	issuers := make([]string, 0, len(issuerSet))
	for iss := range issuerSet {
		issuers = append(issuers, iss)
	}
	sort.Strings(issuers)

	// Sort newest first by ID and cap certs payload at ctLogMaxCerts.
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].ID > entries[j].ID
	})
	limit := min(len(entries), ctLogMaxCerts)
	certs := make([]map[string]any, 0, limit)
	for _, e := range entries[:limit] {
		var nvs []string
		for _, line := range strings.Split(e.NameValue, "\n") {
			if s := strings.TrimSpace(line); s != "" {
				nvs = append(nvs, s)
			}
		}
		certs = append(certs, map[string]any{
			"id":          e.ID,
			"common_name": strings.TrimSpace(e.CommonName),
			"name_values": nonNilStrings(nvs),
			"issuer_name": strings.TrimSpace(e.IssuerName),
			"not_before":  strings.TrimSpace(e.NotBefore),
			"not_after":   strings.TrimSpace(e.NotAfter),
		})
	}

	out := map[string]any{
		"domain":     domain,
		"cert_count": len(entries),
		"subdomains": subdomains,
		"issuers":    issuers,
		"certs":      certs,
	}
	if earliestNotBefore != "" {
		out["earliest_not_before"] = earliestNotBefore
	}
	if latestNotAfter != "" {
		out["latest_not_after"] = latestNotAfter
	}
	return out, nil
}
