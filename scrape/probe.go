// Probe: the zero-LLM, zero-browser pre-flight behind `magpie probe` and
// the MCP probe_url tool. One static fetch plus robots.txt and one
// sitemap document, eleven signals, one recommended strategy (spec: plan
// §3.3 D1–D7). A probe never launches a browser — it reports whether one
// is needed — and never writes a run row (a probe is not a run).

package scrape

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/crawl"
	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/selector"
	"github.com/motherlodelab/magpie/store"
	"github.com/motherlodelab/magpie/vertical"
)

// ProbeStrategy is the recommended scrape strategy (ProbeRec.Strategy).
type ProbeStrategy string

const (
	ProbeStrategyUnreachable ProbeStrategy = "unreachable"
	ProbeStrategyBrowser     ProbeStrategy = "browser"
	ProbeStrategyVertical    ProbeStrategy = "vertical"
	ProbeStrategyAPI         ProbeStrategy = "api"
	ProbeStrategyStatic      ProbeStrategy = "static"
	ProbeStrategySchema      ProbeStrategy = "schema"
)

// robotsWarning is appended to Reason whenever robots.txt disallows the
// path, whatever the strategy (verbatim contract, plan §3.3).
const robotsWarning = "warning: robots.txt disallows this path; magpie refuses without --ignore-robots (exit 5)"

// ProbeReport is one probe: eleven signals about a URL plus the recommended
// strategy. A completed probe always yields a report — blocked, challenged
// and robots-disallowed pages are findings, not errors. Pointer sections
// are omitted (nil) when there was nothing to check.
type ProbeReport struct {
	URL         string `json:"url"`
	FinalURL    string `json:"final_url"`
	ContentType string `json:"content_type"`
	StatusCode  int    `json:"status_code"`
	Bytes       int    `json:"bytes"`
	Ms          int64  `json:"ms"`
	// Quality is clean's verdict ("" = ok). A clean failure (e.g.
	// trafilatura finding no text) is not a Classify verdict and stays "".
	Quality   clean.Issue         `json:"quality"`
	Challenge string              `json:"challenge"` // vendor; "" = none
	JS        ProbeJS             `json:"js"`
	Islands   clean.IslandsReport `json:"islands"`
	OG        bool                `json:"og"` // og:site_name or og:image present
	// Verticals lists the strict match first, then every OptIn extractor
	// whose Match accepts the URL (explicit-only: alternatives, never the
	// recommendation).
	Verticals      []ProbeVertical `json:"verticals"`
	Robots         *ProbeRobots    `json:"robots,omitempty"`         // nil = not checked (non-http(s) URL or unreachable host)
	Sitemap        *ProbeSitemap   `json:"sitemap,omitempty"`        // nil = unknown (not checked, or an unparseable document)
	SelectorCache  *ProbeCache     `json:"selector_cache,omitempty"` // nil = no DB
	Recommendation ProbeRec        `json:"recommendation"`

	// fetchErr is rule 1's input (the main fetch's transport error) and
	// bodyJSON rule 4's second arm; neither belongs to the wire shape.
	fetchErr error
	bodyJSON bool
}

// ProbeJS is the spec §1.2 heuristic's raw verdict on the static body.
type ProbeJS struct {
	Score        int  `json:"score"`
	NeedsBrowser bool `json:"needs_browser"`
	Embedded     bool `json:"embedded"` // __NEXT_DATA__ / __NUXT__ hydration payload
}

// ProbeVertical is one extractor that handles the URL.
type ProbeVertical struct {
	Name  string `json:"name"`
	OptIn bool   `json:"opt_in"` // true = explicit `--vertical <name>` only
}

// ProbeRobots is the robots.txt finding for the final URL's host.
type ProbeRobots struct {
	Allowed      bool  `json:"allowed"`
	CrawlDelayMS int64 `json:"crawl_delay_ms"`
	Fetched      bool  `json:"fetched"` // false = 5xx or unfetchable (RFC 9309: disallow)
}

// ProbeSitemap is the site's sitemap finding: one document, never followed.
type ProbeSitemap struct {
	Present bool     `json:"present"`
	URLs    []string `json:"urls,omitempty"` // page <loc> entries, or child sitemaps for an index
	// Truncated: the document listed more than MaxProbeSitemapURLs entries
	// (`map` shares the ceiling, so the full list is reachable from neither
	// tool).
	Truncated bool `json:"truncated,omitempty"`
}

// MaxProbeSitemapURLs bounds the URL list a probe reports — the same ceiling
// as crawl's unexported maxSitemapURLs for `map`, which therefore cannot list
// the rest either: a 50k-URL urlset must not become a multi-megabyte
// probe_url response that buries `recommendation`. The CLI prints it.
const MaxProbeSitemapURLs = 10000

// ProbeCache mirrors the selector cache for the page's domain.
type ProbeCache struct {
	Domain     string   `json:"domain"`
	SchemaRows int      `json:"schema_rows"`
	Fields     []string `json:"fields,omitempty"` // sorted union of the cached docs' field names
}

// ProbeRec is the recommendation: strategy, why, and the scrape to run.
type ProbeRec struct {
	Strategy     ProbeStrategy `json:"strategy"`
	Reason       string        `json:"reason"`
	Command      string        `json:"command,omitempty"` // copy-pasteable `magpie scrape …`; "" when unreachable
	Alternatives []string      `json:"alternatives,omitempty"`
}

// Probe pre-flights rawURL through the Fetcher seam (nil = the static
// fetcher): one page fetch, then robots.txt and one sitemap document
// through the same fetcher, then the selector cache when a DB is given.
// Static-only by construction: a probe has no options of its own to
// validate. The only error is a pre-I/O OptionsError (unusable URL); every
// fetch outcome is a finding in the report. Zero LLM, zero browser, no run
// row.
func Probe(ctx context.Context, d Deps, rawURL string) (ProbeReport, error) {
	u, err := probeURL(rawURL)
	if err != nil {
		return ProbeReport{}, err
	}
	var vf = d.Fetcher
	if vf == nil {
		static, serr := fetch.NewStaticFetcher()
		if serr != nil {
			return ProbeReport{}, serr
		}
		vf = static
	}
	start := time.Now()
	r := ProbeReport{URL: rawURL, Verticals: []ProbeVertical{}}
	resp, ferr := vf.Fetch(ctx, fetch.FetchRequest{URL: rawURL})
	var ce *fetch.ChallengeError
	switch {
	case ferr == nil:
		collectPage(ctx, &r, resp)
	case errors.As(ferr, &ce):
		// The fetcher raises a typed challenge as an error once it survives
		// the warmup retry: a finding (rule 3), never a transport failure.
		r.FinalURL, r.StatusCode, r.Challenge = rawURL, ce.StatusCode, ce.Vendor
	default:
		// Three requests are a ceiling, not a quota: a dead host gets no
		// robots/sitemap attempts (each would only add its own timeout).
		r.fetchErr = ferr
		r.Ms = time.Since(start).Milliseconds()
		r.Recommendation = recommend(r)
		return r, nil
	}
	if u.Scheme == "http" || u.Scheme == "https" {
		collectSite(ctx, &r, vf, r.FinalURL)
	}
	if d.DB != nil {
		r.SelectorCache = cacheSection(d.DB, domainOfURL(r.FinalURL))
	}
	r.Ms = time.Since(start).Milliseconds()
	r.Recommendation = recommend(r)
	return r, nil
}

// ValidateProbeURL is the usage boundary for a probe target — the same
// check Probe applies. Exported so the CLI can reject a bad URL before it
// opens the cache DB (usage errors do no I/O).
func ValidateProbeURL(rawURL string) error {
	_, err := probeURL(rawURL)
	return err
}

// probeURL accepts what the static fetcher can serve: http(s) with a
// host, or file://.
func probeURL(rawURL string) (*url.URL, error) {
	u, err := url.Parse(rawURL)
	if err != nil || ((u.Scheme != "http" && u.Scheme != "https") || u.Host == "") && u.Scheme != "file" {
		return nil, &OptionsError{fmt.Sprintf("scrape: probe: URL must be absolute http(s):// or file://, got %q", rawURL)}
	}
	return u, nil
}

// collectPage derives the page signals from the one static response.
func collectPage(ctx context.Context, r *ProbeReport, resp *fetch.FetchResponse) {
	r.FinalURL = orURL(resp.FinalURL, resp.URL)
	r.ContentType = resp.Headers.Get("Content-Type")
	r.StatusCode, r.Bytes = resp.StatusCode, len(resp.HTML)
	r.Challenge = fetch.DetectChallenge(resp.HTML, resp.Headers, resp.StatusCode)
	score, embedded := fetch.ScoreJSRequired(resp.HTML, resp.Headers)
	r.JS = ProbeJS{Score: score, NeedsBrowser: fetch.NeedsBrowser(score), Embedded: embedded}
	r.Islands = clean.Islands(string(resp.HTML))
	meta := clean.HarvestMetadata(resp.HTML, r.FinalURL, "")
	// ponytail: og:site_name / og:image stand in for "any og:* meta" — they
	// are what HarvestMetadata (the one meta home) exposes; an og:title-only
	// page reads false. Ceiling: a dedicated og:* scan.
	r.OG = meta.SiteName != "" || meta.Image != ""
	r.bodyJSON = json.Valid(resp.HTML)
	if cleaned, err := clean.Clean(ctx, clean.RawPage{
		HTML: resp.HTML, URL: resp.URL, FinalURL: r.FinalURL,
		StatusCode: resp.StatusCode, ContentType: r.ContentType,
	}); err == nil {
		r.Quality = cleaned.Quality
	}
	r.Verticals = matchingVerticals(r.URL)
}

// matchingVerticals lists the strict match first, then every OptIn
// extractor whose Match accepts the URL.
func matchingVerticals(rawURL string) []ProbeVertical {
	out := []ProbeVertical{}
	if ex, ok := vertical.MatchURL(rawURL); ok {
		out = append(out, ProbeVertical{Name: ex.Info.Name})
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return out
	}
	for _, info := range vertical.List() {
		ex, ok := vertical.Lookup(info.Name)
		if ok && ex.OptIn && ex.Match(u) {
			out = append(out, ProbeVertical{Name: info.Name, OptIn: true})
		}
	}
	return out
}

// collectSite checks robots.txt and the sitemap through the page's own
// fetcher. The checker fetches robots.txt once; its Sitemap: lines (else
// the conventional /sitemap.xml) name the ONE document read. Nothing here
// is fatal: a missing sitemap is {present:false}, an unparseable one is
// unknown (nil).
func collectSite(ctx context.Context, r *ProbeReport, vf vertical.Fetcher, pageURL string) {
	checker := crawl.NewChecker()
	checker.UseFetcher(vf)
	allowed, err := checker.Allowed(ctx, pageURL)
	r.Robots = &ProbeRobots{Allowed: allowed, Fetched: err == nil, CrawlDelayMS: checker.CrawlDelay(ctx, pageURL).Milliseconds()}
	u, uerr := url.Parse(pageURL)
	if uerr != nil || u.Host == "" {
		return
	}
	u.Path, u.RawQuery, u.Fragment = "", "", ""
	base := u.String()
	target := base + "/sitemap.xml"
	if seeds := checker.Sitemaps(ctx, pageURL); len(seeds) > 0 {
		target = clean.ResolveURL(base+"/", seeds[0])
	}
	resp, serr := vf.Fetch(ctx, fetch.FetchRequest{URL: target, Timeout: 10 * time.Second})
	if serr != nil || resp.StatusCode < 200 || resp.StatusCode > 299 {
		r.Sitemap = &ProbeSitemap{}
		return
	}
	// ponytail: one document, children listed not followed (D1 bounds a
	// probe to three requests; `map`/`crawl` are the recursion tools); a
	// .gz body reads as unparseable, i.e. unknown.
	urls, _, perr := crawl.ParseSitemap(resp.HTML)
	if perr != nil {
		return
	}
	for i, loc := range urls {
		urls[i] = clean.ResolveURL(target, loc)
	}
	truncated := false
	if len(urls) > MaxProbeSitemapURLs {
		urls, truncated = urls[:MaxProbeSitemapURLs], true
	}
	r.Sitemap = &ProbeSitemap{Present: true, URLs: urls, Truncated: truncated}
}

// cacheSection mirrors ListSelectors for the domain: one row per cached
// schema plus the sorted union of their field names. A DB error omits the
// section (warned) — never fatal for a probe.
func cacheSection(db *store.DB, domain string) *ProbeCache {
	entries, err := db.ListSelectors(domain)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: probe: list selectors: %v\n", err)
		return nil
	}
	c := &ProbeCache{Domain: domain, SchemaRows: len(entries)}
	seen := map[string]bool{}
	for _, e := range entries {
		var doc selector.SelectorDoc
		if json.Unmarshal([]byte(e.FieldsJSON), &doc) != nil {
			continue
		}
		for name := range doc.Fields {
			if !seen[name] {
				seen[name] = true
				c.Fields = append(c.Fields, name)
			}
		}
	}
	slices.Sort(c.Fields)
	return c
}

// recommend maps a report to the strategy a scrape should use. Pure; the
// first rule that applies wins (plan §3.3's table, in order):
//  1. main fetch transport error            → unreachable
//  2. strict vertical match                 → vertical (a challenge or
//     quality finding rides along as the fallback alternative)
//  3. typed challenge or blocked/empty page → browser
//  4. JSON response                         → api
//  5. embedded data island                  → static
//  6. JS score says the shell needs a render → browser
//  7. cached selectors on this domain       → schema
//  8. otherwise                             → static
//
// Rules 2, 4 and 5 precede the rendering rules on purpose: a typed
// extractor or a JSON endpoint beats any rendering strategy. The vertical
// goes first because Run dispatches it from the URL alone, even when the
// main page is challenged or thin (API-backed extractors fetch their own
// targets) — the probe's advice must match what a scrape would do. The
// robots warning is appended to every strategy when robots.txt disallows
// the path.
func recommend(r ProbeReport) ProbeRec {
	base := "magpie scrape " + shellArg(r.URL)
	browser := func(reason string, alt ...string) ProbeRec {
		return ProbeRec{Strategy: ProbeStrategyBrowser, Reason: reason, Command: base + " --render browser", Alternatives: alt}
	}
	var rec ProbeRec
	strict := len(r.Verticals) > 0 && !r.Verticals[0].OptIn
	switch {
	case r.fetchErr != nil:
		rec = ProbeRec{Strategy: ProbeStrategyUnreachable, Reason: "fetch failed: " + r.fetchErr.Error()}
	case strict:
		name := r.Verticals[0].Name
		rec = ProbeRec{Strategy: ProbeStrategyVertical, Reason: "zero-LLM extractor " + name, Command: base + " --vertical " + name}
		for _, v := range r.Verticals[1:] {
			rec.Alternatives = append(rec.Alternatives, "--vertical "+v.Name+" (explicit)")
		}
		if alt := blockedFallback(r); alt != "" {
			rec.Alternatives = append(rec.Alternatives, alt)
		}
	case r.Challenge != "":
		rec = browser(fmt.Sprintf("bot challenge (%s)", r.Challenge))
	case r.Quality == clean.IssueEmpty:
		rec = browser(fmt.Sprintf("empty page (status %d)", r.StatusCode), "--suggest-api")
	case r.Quality == clean.IssueAccessDenied, r.Quality == clean.IssueLoginRequired, r.Quality == clean.IssueUnavailable:
		rec = browser("quality: " + string(r.Quality))
		if r.Quality == clean.IssueLoginRequired {
			rec.Alternatives = []string{"--as <profile>"}
		}
	case strings.Contains(strings.ToLower(r.ContentType), "json") || r.bodyJSON:
		// --render static: a JSON endpoint never needs the browser a thin
		// body's JS score would otherwise launch.
		rec = ProbeRec{Strategy: ProbeStrategyAPI, Reason: "the URL already returns JSON", Command: base + " --render static --page-format json"}
	case r.JS.Embedded || r.Islands.JSONLDBlocks > 0:
		// --render static: the island is already in the static body, so the
		// launch fetchURL would spend on a thin shell buys nothing.
		rec = ProbeRec{Strategy: ProbeStrategyStatic, Reason: "embedded data island carries the content", Command: base + " --render static", Alternatives: []string{"schema with jsonld_path hints"}}
	case r.JS.NeedsBrowser:
		rec = browser("JS-rendered shell", "--suggest-api to find the JSON API behind it")
	case r.SelectorCache != nil && r.SelectorCache.SchemaRows > 0:
		rec = ProbeRec{Strategy: ProbeStrategySchema, Reason: "cached selectors on this domain — 0-LLM", Command: base, Alternatives: []string{"--schema <same schema file>"}}
	default:
		rec = ProbeRec{Strategy: ProbeStrategyStatic, Reason: "server-rendered HTML", Command: base, Alternatives: []string{"--schema for typed extraction"}}
	}
	// An unreachable host has no robots finding (Probe never checks it), so
	// rule 1 never carries the warning.
	if r.fetchErr == nil && r.Robots != nil && !r.Robots.Allowed {
		rec.Reason += "; " + robotsWarning
	}
	return rec
}

// blockedFallback names the rule-3 finding a strict vertical outranked,
// as the fallback the user tries if the extractor fails on that page.
// "" when the page carries no such finding.
func blockedFallback(r ProbeReport) string {
	switch {
	case r.Challenge != "":
		return fmt.Sprintf("bot challenge (%s) — if the extractor fails, retry with --as <profile>", r.Challenge)
	case r.Quality == clean.IssueEmpty:
		return fmt.Sprintf("empty page (status %d) — if the extractor fails, retry with --suggest-api", r.StatusCode)
	case r.Quality == clean.IssueAccessDenied, r.Quality == clean.IssueLoginRequired:
		return fmt.Sprintf("quality: %s — if the extractor fails, retry with --as <profile>", r.Quality)
	case r.Quality == clean.IssueUnavailable:
		return "quality: unavailable — if the extractor fails, retry later"
	}
	return ""
}

// shellArg quotes a URL for the printed command only when a shell would
// otherwise read it (`?` globs in zsh, `&` backgrounds, …); plain URLs
// stay bare so the command reads like the one in the docs.
func shellArg(s string) string {
	for _, c := range s {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune(":/._~%+@,=-", c) {
			continue
		}
		return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
	}
	return s
}

func orURL(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
