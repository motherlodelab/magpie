package vertical

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"
)

// DNSResolver is an optional interface that a Fetcher may implement to
// supply deterministic DNS answers (e.g. in hermetic tests). When a Fetcher
// does not implement DNSResolver, the dns vertical uses net.DefaultResolver.
type DNSResolver interface {
	LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error)
	LookupCNAME(ctx context.Context, host string) (string, error)
	LookupMX(ctx context.Context, name string) ([]*net.MX, error)
	LookupNS(ctx context.Context, name string) ([]*net.NS, error)
	LookupTXT(ctx context.Context, name string) ([]string, error)
}

var defaultDNSLookup DNSResolver = net.DefaultResolver

func init() {
	register(Extractor{
		Info: Info{
			Name:     "dns",
			Label:    "DNS",
			Desc:     "DNS records (A, AAAA, CNAME, MX, NS, TXT, SPF/DMARC presence) via stdlib resolver",
			Patterns: []string{"example.com", "dns://example.com", "https://example.com"},
		},
		OptIn:          true,
		NormalizeInput: normalizeDomainInput,
		Match:          matchDNS,
		Extract:        extractDNS,
	})
}

func matchDNS(u *url.URL) bool {
	if u == nil {
		return false
	}
	switch u.Scheme {
	case "http", "https", "dns":
		_, ok := domainFromURL(u)
		return ok
	default:
		return false
	}
}

func extractDNS(ctx context.Context, f Fetcher, u *url.URL) (map[string]any, error) {
	domain, ok := domainFromURL(u)
	if !ok {
		return nil, fmt.Errorf("vertical: dns: invalid domain %q", u.String())
	}
	var res DNSResolver
	if r, ok := f.(DNSResolver); ok {
		res = r
	} else {
		res = defaultDNSLookup
	}
	if res == nil {
		res = net.DefaultResolver
	}
	qctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	var aRecs, aaaaRecs []string
	if ips, err := res.LookupIPAddr(qctx, domain); err == nil {
		for _, ip := range ips {
			if ip4 := ip.IP.To4(); ip4 != nil {
				aRecs = append(aRecs, ip4.String())
			} else if ip.IP != nil {
				aaaaRecs = append(aaaaRecs, ip.IP.String())
			}
		}
	} else if qctx.Err() != nil {
		return nil, qctx.Err()
	}
	sort.Strings(aRecs)
	sort.Strings(aaaaRecs)

	var cname string
	if cn, err := res.LookupCNAME(qctx, domain); err == nil {
		cn = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(cn), "."))
		if cn != "" && cn != domain {
			cname = cn
		}
	} else if qctx.Err() != nil {
		return nil, qctx.Err()
	}

	var mxList []map[string]any
	if mxs, err := res.LookupMX(qctx, domain); err == nil {
		sorted := slices.Clone(mxs)
		sort.Slice(sorted, func(i, j int) bool {
			if sorted[i].Pref != sorted[j].Pref {
				return sorted[i].Pref < sorted[j].Pref
			}
			return sorted[i].Host < sorted[j].Host
		})
		for _, m := range sorted {
			mxList = append(mxList, map[string]any{
				"host": strings.ToLower(strings.TrimSuffix(m.Host, ".")),
				"pref": int(m.Pref),
			})
		}
	} else if qctx.Err() != nil {
		return nil, qctx.Err()
	}

	var nsRecs []string
	if nss, err := res.LookupNS(qctx, domain); err == nil {
		for _, n := range nss {
			if h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(n.Host), ".")); h != "" {
				nsRecs = append(nsRecs, h)
			}
		}
	} else if qctx.Err() != nil {
		return nil, qctx.Err()
	}
	sort.Strings(nsRecs)

	var txtRecs []string
	hasSPF := false
	if txts, err := res.LookupTXT(qctx, domain); err == nil {
		for _, t := range txts {
			t = strings.TrimSpace(t)
			if t == "" {
				continue
			}
			txtRecs = append(txtRecs, t)
			if strings.HasPrefix(strings.ToLower(t), "v=spf1") {
				hasSPF = true
			}
		}
	} else if qctx.Err() != nil {
		return nil, qctx.Err()
	}

	hasDMARC := false
	if dmarcTxts, err := res.LookupTXT(qctx, "_dmarc."+domain); err == nil {
		for _, t := range dmarcTxts {
			if strings.HasPrefix(strings.ToLower(strings.TrimSpace(t)), "v=dmarc1") {
				hasDMARC = true
				break
			}
		}
	} else if qctx.Err() != nil {
		return nil, qctx.Err()
	}

	out := map[string]any{
		"domain":    domain,
		"a":         nonNilStrings(aRecs),
		"aaaa":      nonNilStrings(aaaaRecs),
		"mx":        nonNilMaps(mxList),
		"ns":        nonNilStrings(nsRecs),
		"txt":       nonNilStrings(txtRecs),
		"has_spf":   hasSPF,
		"has_dmarc": hasDMARC,
	}
	if cname != "" {
		out["cname"] = cname
	}
	return out, nil
}

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func nonNilMaps(m []map[string]any) []map[string]any {
	if m == nil {
		return []map[string]any{}
	}
	return m
}
