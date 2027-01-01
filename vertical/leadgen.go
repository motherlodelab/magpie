package vertical

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/mail"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/fetch"
)

var (
	emailRe        = regexp.MustCompile(`(?i)\b([a-z0-9._%+\-]+@[a-z0-9.\-]+\.[a-z]{2,24})\b`)
	suggestBaseURL = "https://suggestqueries.google.com/complete/search"
)

var disposableDomains = map[string]bool{
	"mailinator.com": true, "guerrillamail.com": true, "tempmail.com": true,
	"10minutemail.com": true, "yopmail.com": true, "trashmail.com": true,
	"throwaway.email": true, "sharklasers.com": true, "dispostable.com": true,
	"maildrop.cc": true, "getnada.com": true, "temp-mail.org": true,
	"fakeinbox.com": true, "mohmal.com": true, "burnermail.io": true,
}

var roleLocalParts = map[string]bool{
	"admin": true, "billing": true, "contact": true, "hello": true,
	"help": true, "info": true, "jobs": true, "legal": true,
	"marketing": true, "noreply": true, "no-reply": true, "postmaster": true,
	"press": true, "privacy": true, "sales": true, "security": true,
	"support": true, "team": true, "webmaster": true,
}

func init() {
	register(Extractor{
		Info: Info{
			Name:     "email_harvest",
			Label:    "Email harvest",
			Desc:     "Zero-LLM on-page email discovery from mailto links, JSON-LD email fields, and visible copy, plus domain email pattern inference (explicit-only)",
			Patterns: []string{"https://{company-site}/contact"},
		},
		Match:   matchHTTP,
		Extract: extractEmailHarvest,
		OptIn:   true,
	})
	register(Extractor{
		Info: Info{
			Name:     "email_verify_lite",
			Label:    "Email verify (lite)",
			Desc:     "Zero-key email syntax, stdlib MX lookup, role-account, and disposable-domain check (no SMTP RCPT probing)",
			Patterns: []string{"alice@example.com", "email://alice@example.com", "mailto:alice@example.com"},
		},
		OptIn:          true,
		NormalizeInput: normalizeEmailInput,
		Match:          matchEmailVerify,
		Extract:        extractEmailVerifyLite,
	})
	register(Extractor{
		Info: Info{
			Name:     "tech_stack",
			Label:    "Tech stack",
			Desc:     "Zero-LLM website technology detector from HTTP headers, generator meta tags, scripts, and HTML fingerprints (explicit-only)",
			Patterns: []string{"https://{site}"},
		},
		Match:   matchHTTP,
		Extract: extractTechStack,
		OptIn:   true,
	})
	register(Extractor{
		Info: Info{
			Name:     "keyword_suggest",
			Label:    "Keyword suggest",
			Desc:     "Zero-key search autocomplete suggestions via public suggest endpoint",
			Patterns: []string{"suggest://web+scraping", "https://suggestqueries.google.com/complete/search?client=firefox&q=web+scraping"},
		},
		OptIn:          true,
		NormalizeInput: normalizeSuggestInput,
		Match:          matchKeywordSuggest,
		Extract:        extractKeywordSuggest,
	})
}

func extractEmailHarvest(ctx context.Context, f Fetcher, u *url.URL) (map[string]any, error) {
	body, err := fetchBytes(ctx, f, u.String())
	if err != nil {
		return nil, err
	}
	pageDomain := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	seen := map[string]string{} // email -> first source
	addEmail := func(raw, source string) {
		addr := strings.ToLower(strings.TrimSpace(raw))
		if addr == "" {
			return
		}
		if idx := strings.IndexByte(addr, '?'); idx >= 0 {
			addr = addr[:idx]
		}
		if !isLikelyEmail(addr) {
			return
		}
		if _, ok := seen[addr]; !ok {
			seen[addr] = source
		}
	}

	if doc, err := goquery.NewDocumentFromReader(bytes.NewReader(body)); err == nil {
		doc.Find("a[href]").Each(func(_ int, s *goquery.Selection) {
			href, _ := s.Attr("href")
			if strings.HasPrefix(strings.ToLower(strings.TrimSpace(href)), "mailto:") {
				raw := strings.TrimSpace(href[len("mailto:"):])
				for _, part := range strings.Split(raw, ",") {
					addEmail(part, "mailto")
				}
			}
		})
	}

	// JSON-LD email fields.
	if sidecar := clean.HarvestSidecar(body); len(sidecar) > 0 {
		for _, m := range emailRe.FindAllString(string(sidecar), -1) {
			addEmail(m, "jsonld")
		}
	}

	// General text scan.
	for _, m := range emailRe.FindAllString(string(body), -1) {
		addEmail(m, "page")
	}

	emails := make([]string, 0, len(seen))
	for e := range seen {
		emails = append(emails, e)
	}
	sort.Strings(emails)

	var domainEmails []string
	sources := make([]map[string]any, 0, len(emails))
	for _, e := range emails {
		sources = append(sources, map[string]any{"email": e, "source": seen[e]})
		if _, d, ok := strings.Cut(e, "@"); ok && (d == pageDomain || strings.HasSuffix(d, "."+pageDomain)) {
			domainEmails = append(domainEmails, e)
		}
	}

	out := map[string]any{
		"url":           u.String(),
		"domain":        pageDomain,
		"emails":        nonNilStrings(emails),
		"domain_emails": nonNilStrings(domainEmails),
		"sources":       nonNilMaps(sources),
	}
	if pat := inferEmailPattern(domainEmails, pageDomain); pat != "" {
		out["inferred_pattern"] = pat
	}
	return out, nil
}

func isLikelyEmail(s string) bool {
	if _, err := mail.ParseAddress(s); err != nil {
		return false
	}
	local, dom, ok := strings.Cut(s, "@")
	if !ok || local == "" || !strings.Contains(dom, ".") {
		return false
	}
	for _, badExt := range []string{".png", ".jpg", ".jpeg", ".gif", ".svg", ".webp", ".css", ".js", ".woff", ".woff2"} {
		if strings.HasSuffix(dom, badExt) {
			return false
		}
	}
	return true
}

func inferEmailPattern(domainEmails []string, domain string) string {
	var personal []string
	for _, e := range domainEmails {
		local, _, _ := strings.Cut(e, "@")
		if roleLocalParts[local] {
			continue
		}
		personal = append(personal, local)
	}
	if len(personal) == 0 {
		return ""
	}
	dotCount, underCount, plainCount := 0, 0, 0
	for _, p := range personal {
		switch {
		case strings.Contains(p, "."):
			dotCount++
		case strings.Contains(p, "_"):
			underCount++
		default:
			plainCount++
		}
	}
	switch {
	case dotCount >= underCount && dotCount >= plainCount && dotCount > 0:
		return "{first}.{last}@" + domain
	case underCount > dotCount && underCount >= plainCount && underCount > 0:
		return "{first}_{last}@" + domain
	default:
		return "{first}@" + domain
	}
}

func normalizeEmailInput(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.Contains(s, "://") || strings.HasPrefix(strings.ToLower(s), "mailto:") {
		return s, s != ""
	}
	if strings.Contains(s, "@") {
		return "email://" + s, true
	}
	return "", false
}

func matchEmailVerify(u *url.URL) bool {
	if u == nil {
		return false
	}
	switch u.Scheme {
	case "mailto":
		return strings.Contains(u.Opaque, "@")
	case "email":
		return u.User != nil && u.Host != ""
	default:
		return false
	}
}

func extractEmailVerifyLite(ctx context.Context, f Fetcher, u *url.URL) (map[string]any, error) {
	var addr string
	switch u.Scheme {
	case "mailto":
		addr = strings.TrimSpace(u.Opaque)
	case "email":
		if u.User != nil {
			addr = u.User.Username() + "@" + u.Host
		}
	default:
		return nil, fmt.Errorf("vertical: email_verify_lite: unsupported URL %q", u.String())
	}
	addr = strings.ToLower(strings.TrimSpace(addr))
	parsed, err := mail.ParseAddress(addr)
	syntaxValid := err == nil && parsed != nil && strings.EqualFold(parsed.Address, addr) && strings.Contains(addr, "@")
	local, dom, _ := strings.Cut(addr, "@")
	if !strings.Contains(dom, ".") {
		syntaxValid = false
	}

	disposable := disposableDomains[dom]
	roleBased := roleLocalParts[local]

	var res DNSResolver
	if r, ok := f.(DNSResolver); ok {
		res = r
	} else {
		res = defaultDNSLookup
	}
	if res == nil {
		res = net.DefaultResolver
	}

	var mxHosts []string
	if syntaxValid && dom != "" {
		qctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if mxs, merr := res.LookupMX(qctx, dom); merr == nil {
			for _, m := range mxs {
				if h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(m.Host), ".")); h != "" {
					mxHosts = append(mxHosts, h)
				}
			}
		}
	}
	sort.Strings(mxHosts)
	hasMX := len(mxHosts) > 0

	var verdict string
	switch {
	case !syntaxValid || !hasMX:
		verdict = "invalid"
	case disposable || roleBased:
		verdict = "risky"
	default:
		verdict = "valid"
	}

	return map[string]any{
		"email":        addr,
		"local_part":   local,
		"domain":       dom,
		"syntax_valid": syntaxValid,
		"has_mx":       hasMX,
		"mx_hosts":     nonNilStrings(mxHosts),
		"disposable":   disposable,
		"role_based":   roleBased,
		"verdict":      verdict,
	}, nil
}

type techSignature struct {
	name     string
	category string
	header   string
	headerRe string
	htmlSub  []string
}

var techSignatures = []techSignature{
	{name: "Shopify", category: "ecommerce", header: "X-Shopify-Stage", htmlSub: []string{"cdn.shopify.com", "Shopify.theme"}},
	{name: "WooCommerce", category: "ecommerce", htmlSub: []string{"woocommerce", "wc-blocks"}},
	{name: "WordPress", category: "cms", htmlSub: []string{"/wp-content/", "/wp-includes/", `name="generator" content="WordPress`}},
	{name: "Webflow", category: "cms", htmlSub: []string{"website-files.com", `content="Webflow"`}},
	{name: "Ghost", category: "cms", htmlSub: []string{`content="Ghost`, "ghost-portal"}},
	{name: "Squarespace", category: "cms", htmlSub: []string{"static1.squarespace.com", "Squarespace"}},
	{name: "Next.js", category: "framework", header: "X-Powered-By", headerRe: "Next.js", htmlSub: []string{"/_next/static/", "__NEXT_DATA__"}},
	{name: "Nuxt", category: "framework", htmlSub: []string{"/_nuxt/", "__NUXT__"}},
	{name: "Astro", category: "framework", htmlSub: []string{"astro-island", `content="Astro`}},
	{name: "React", category: "framework", htmlSub: []string{"data-reactroot", "react-dom"}},
	{name: "Vue.js", category: "framework", htmlSub: []string{"data-v-", "vue.runtime"}},
	{name: "Svelte", category: "framework", htmlSub: []string{"svelte-", "__sveltekit"}},
	{name: "Tailwind CSS", category: "css", htmlSub: []string{"tailwindcss"}},
	{name: "Cloudflare", category: "cdn", header: "CF-Ray"},
	{name: "Vercel", category: "hosting", header: "X-Vercel-Id"},
	{name: "Netlify", category: "hosting", header: "X-NF-Request-ID"},
	{name: "AWS CloudFront", category: "cdn", header: "X-Amz-Cf-Id"},
	{name: "Fastly", category: "cdn", header: "X-Served-By", headerRe: "cache-"},
	{name: "Stripe", category: "payments", htmlSub: []string{"js.stripe.com"}},
	{name: "Google Analytics", category: "analytics", htmlSub: []string{"googletagmanager.com", "google-analytics.com"}},
	{name: "Plausible", category: "analytics", htmlSub: []string{"plausible.io/js/"}},
	{name: "Segment", category: "analytics", htmlSub: []string{"cdn.segment.com"}},
	{name: "Intercom", category: "support", htmlSub: []string{"widget.intercom.io"}},
	{name: "HubSpot", category: "marketing", htmlSub: []string{"js.hs-scripts.com", "hs-analytics"}},
}

func extractTechStack(ctx context.Context, f Fetcher, u *url.URL) (map[string]any, error) {
	resp, err := f.Fetch(ctx, fetch.FetchRequest{URL: u.String()})
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("vertical: GET %s: HTTP %d", u.String(), resp.StatusCode)
	}
	htmlLower := strings.ToLower(string(resp.HTML))

	var generator string
	if doc, derr := goquery.NewDocumentFromReader(bytes.NewReader(resp.HTML)); derr == nil {
		if gen, exists := doc.Find(`meta[name="generator"]`).First().Attr("content"); exists {
			generator = strings.TrimSpace(gen)
		}
	}

	var techs []map[string]any
	catSet := map[string]bool{}
	seenTech := map[string]bool{}
	addTech := func(name, category, evidence string) {
		if seenTech[name] {
			return
		}
		seenTech[name] = true
		catSet[category] = true
		techs = append(techs, map[string]any{
			"name":     name,
			"category": category,
			"evidence": evidence,
		})
	}

	for _, sig := range techSignatures {
		if sig.header != "" && resp.Headers != nil {
			if hv := resp.Headers.Get(sig.header); hv != "" {
				if sig.headerRe == "" || strings.Contains(strings.ToLower(hv), strings.ToLower(sig.headerRe)) {
					addTech(sig.name, sig.category, "header:"+sig.header)
					continue
				}
			}
		}
		for _, sub := range sig.htmlSub {
			if strings.Contains(htmlLower, strings.ToLower(sub)) {
				addTech(sig.name, sig.category, "html:"+sub)
				break
			}
		}
	}

	cats := make([]string, 0, len(catSet))
	for c := range catSet {
		cats = append(cats, c)
	}
	sort.Strings(cats)

	out := map[string]any{
		"url":          u.String(),
		"technologies": nonNilMaps(techs),
		"categories":   nonNilStrings(cats),
	}
	if resp.Headers != nil {
		if srv := strings.TrimSpace(resp.Headers.Get("Server")); srv != "" {
			out["server"] = srv
		}
		if pb := strings.TrimSpace(resp.Headers.Get("X-Powered-By")); pb != "" {
			out["powered_by"] = pb
		}
	}
	if generator != "" {
		out["generator"] = generator
	}
	return out, nil
}

func normalizeSuggestInput(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.Contains(s, "://") {
		return s, s != ""
	}
	return "suggest://q?q=" + url.QueryEscape(s), true
}

func matchKeywordSuggest(u *url.URL) bool {
	if u == nil {
		return false
	}
	if u.Scheme == "suggest" {
		return strings.TrimSpace(u.Query().Get("q")) != "" ||
			strings.TrimSpace(u.Host) != "" ||
			strings.Trim(u.Path, "/") != ""
	}
	return matchHTTP(u) && hostIs(u, "suggestqueries.google.com") && strings.HasPrefix(u.Path, "/complete/search")
}

func extractKeywordSuggest(ctx context.Context, f Fetcher, u *url.URL) (map[string]any, error) {
	var query string
	var endpoint string
	if u.Scheme == "suggest" {
		if q := strings.TrimSpace(u.Query().Get("q")); q != "" {
			query = q
		} else {
			raw := strings.TrimSpace(u.Host)
			if p := strings.Trim(u.Path, "/"); p != "" {
				if raw != "" {
					raw += " " + p
				} else {
					raw = p
				}
			}
			if unesc, err := url.PathUnescape(raw); err == nil {
				raw = unesc
			}
			query = strings.ReplaceAll(raw, "+", " ")
		}
		params := url.Values{
			"client": {"firefox"},
			"q":      {query},
		}
		endpoint = suggestBaseURL + "?" + params.Encode()
	} else {
		query = u.Query().Get("q")
		endpoint = u.String()
	}

	body, err := fetchBytes(ctx, f, endpoint, "Accept: application/json")
	if err != nil {
		return nil, err
	}
	var payload []any
	if err := json.Unmarshal(body, &payload); err != nil || len(payload) < 2 {
		return nil, fmt.Errorf("vertical: keyword_suggest: unexpected response shape from %s", endpoint)
	}
	if qStr, ok := payload[0].(string); ok && qStr != "" {
		query = qStr
	}
	var suggestions []string
	if arr, ok := payload[1].([]any); ok {
		for _, item := range arr {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				suggestions = append(suggestions, strings.TrimSpace(s))
			}
		}
	}
	return map[string]any{
		"query":       query,
		"provider":    "google",
		"suggestions": nonNilStrings(suggestions),
		"count":       len(suggestions),
		"source_url":  endpoint,
	}, nil
}
