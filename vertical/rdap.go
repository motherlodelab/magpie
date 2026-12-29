package vertical

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"sync"
)

var (
	rdapBootstrapURL   = "https://data.iana.org/rdap/dns.json"
	rdapBootstrapMu    sync.Mutex
	rdapBootstrapCache map[string]string
)

// resetRDAPBootstrapCache clears the process-level IANA bootstrap cache (tests).
func resetRDAPBootstrapCache() {
	rdapBootstrapMu.Lock()
	rdapBootstrapCache = nil
	rdapBootstrapMu.Unlock()
}

func init() {
	register(Extractor{
		Info: Info{
			Name:     "rdap",
			Label:    "RDAP",
			Desc:     "Domain registration metadata via IANA RDAP bootstrap + RFC 7483 (zero-key)",
			Patterns: []string{"example.com", "rdap://example.com", "https://example.com"},
		},
		OptIn:          true,
		NormalizeInput: normalizeDomainInput,
		Match:          matchRDAP,
		Extract:        extractRDAP,
	})
}

func matchRDAP(u *url.URL) bool {
	if u == nil {
		return false
	}
	switch u.Scheme {
	case "http", "https", "rdap":
		_, ok := domainFromURL(u)
		return ok
	default:
		return false
	}
}

func rdapServerForDomain(ctx context.Context, f Fetcher, domain string) (string, error) {
	rdapBootstrapMu.Lock()
	cached := rdapBootstrapCache
	rdapBootstrapMu.Unlock()

	if cached == nil {
		body, err := fetchBytes(ctx, f, rdapBootstrapURL, "Accept: application/json")
		if err != nil {
			return "", fmt.Errorf("vertical: rdap: fetch IANA bootstrap: %w", err)
		}
		var doc struct {
			Services [][][]string `json:"services"`
		}
		if err := json.Unmarshal(body, &doc); err != nil {
			return "", fmt.Errorf("vertical: rdap: decode IANA bootstrap: %w", err)
		}
		m := make(map[string]string)
		for _, svc := range doc.Services {
			if len(svc) < 2 || len(svc[1]) == 0 {
				continue
			}
			// RFC 9224 §4: prefer HTTPS base URL over HTTP.
			base := ""
			for _, u := range svc[1] {
				if strings.HasPrefix(strings.ToLower(strings.TrimSpace(u)), "https://") {
					base = strings.TrimRight(strings.TrimSpace(u), "/")
					break
				}
			}
			if base == "" {
				base = strings.TrimRight(strings.TrimSpace(svc[1][0]), "/")
			}
			for _, label := range svc[0] {
				l := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(label), "."))
				if l != "" && base != "" {
					m[l] = base
				}
			}
		}
		rdapBootstrapMu.Lock()
		if rdapBootstrapCache == nil {
			rdapBootstrapCache = m
		}
		cached = rdapBootstrapCache
		rdapBootstrapMu.Unlock()
	}

	// RFC 9224 §5: longest-suffix match right-to-left.
	parts := strings.Split(strings.ToLower(domain), ".")
	for i := 0; i < len(parts); i++ {
		suffix := strings.Join(parts[i:], ".")
		if base, ok := cached[suffix]; ok && base != "" {
			return base, nil
		}
	}
	tld := parts[len(parts)-1]
	return "", fmt.Errorf("vertical: rdap: no RDAP server for TLD %q", tld)
}

func extractRDAP(ctx context.Context, f Fetcher, u *url.URL) (map[string]any, error) {
	domain, ok := domainFromURL(u)
	if !ok {
		return nil, fmt.Errorf("vertical: rdap: invalid domain %q", u.String())
	}
	base, err := rdapServerForDomain(ctx, f, domain)
	if err != nil {
		return nil, err
	}
	rdapURL := base + "/domain/" + url.PathEscape(domain)
	raw, err := fetchJSON(ctx, f, rdapURL, "Accept: application/rdap+json")
	if err != nil {
		return nil, err
	}

	out := map[string]any{
		"domain":        domain,
		"rdap_url":      rdapURL,
		"dnssec_signed": false,
	}
	if ldh := strings.ToLower(strings.TrimSuffix(str(raw, "ldhName"), ".")); ldh != "" {
		out["domain"] = ldh
	}
	if h := str(raw, "handle"); h != "" {
		out["handle"] = h
	}

	// Status codes
	var status []string
	if arr, ok := raw["status"].([]any); ok {
		for _, item := range arr {
			if s, ok := item.(string); ok && s != "" {
				status = append(status, s)
			}
		}
	}
	out["status"] = nonNilStrings(status)

	// Nameservers
	var nameservers []string
	if arr, ok := raw["nameservers"].([]any); ok {
		for _, item := range arr {
			if m := anyMap(item); m != nil {
				if ns := strings.ToLower(strings.TrimSuffix(str(m, "ldhName"), ".")); ns != "" {
					nameservers = append(nameservers, ns)
				}
			}
		}
	}
	sort.Strings(nameservers)
	out["nameservers"] = nonNilStrings(nameservers)

	// Events: registration, expiration, last changed
	if arr, ok := raw["events"].([]any); ok {
		for _, item := range arr {
			m := anyMap(item)
			if m == nil {
				continue
			}
			action := strings.ToLower(str(m, "eventAction"))
			date := str(m, "eventDate")
			if date == "" {
				continue
			}
			switch action {
			case "registration":
				out["registered_at"] = date
			case "expiration":
				out["expires_at"] = date
			case "last changed":
				out["updated_at"] = date
			}
		}
	}

	// DNSSEC
	if sd := child(raw, "secureDNS"); sd != nil {
		if signed, ok := sd["delegationSigned"].(bool); ok {
			out["dnssec_signed"] = signed
		}
	}

	// Registrar (never fall back to port-43 WHOIS; redacted registrant vCards are ignored)
	if reg := rdapRegistrar(raw); reg != "" {
		out["registrar"] = reg
	}
	return out, nil
}

func rdapRegistrar(raw map[string]any) string {
	entities, ok := raw["entities"].([]any)
	if !ok {
		return ""
	}
	for _, item := range entities {
		ent := anyMap(item)
		if ent == nil || !rdapHasRole(ent, "registrar") {
			continue
		}
		if fn := rdapVCardFN(ent); fn != "" {
			return fn
		}
		if h := str(ent, "handle"); h != "" {
			return h
		}
	}
	return ""
}

func rdapHasRole(ent map[string]any, want string) bool {
	roles, ok := ent["roles"].([]any)
	if !ok {
		return false
	}
	for _, r := range roles {
		if s, ok := r.(string); ok && strings.EqualFold(s, want) {
			return true
		}
	}
	return false
}

// rdapVCardFN extracts the "fn" text property from a jCard ("vcardArray").
func rdapVCardFN(ent map[string]any) string {
	vc, ok := ent["vcardArray"].([]any)
	if !ok || len(vc) < 2 {
		return ""
	}
	props, ok := vc[1].([]any)
	if !ok {
		return ""
	}
	for _, p := range props {
		row, ok := p.([]any)
		if !ok || len(row) < 4 {
			continue
		}
		if name, _ := row[0].(string); strings.EqualFold(name, "fn") {
			if val, _ := row[3].(string); strings.TrimSpace(val) != "" {
				return strings.TrimSpace(val)
			}
		}
	}
	return ""
}
