// Package vertical holds zero-LLM typed extractors: registry JSON APIs +
// HTML/API fast paths. Leaf package: it may import fetch (types) and clean
// (HarvestSidecar, PlayerResponseHTML); nothing in vertical imports
// scrape/cli/mcp, and clean must never import vertical (cycle).
package vertical

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"github.com/motherlodelab/magpie/fetch"
)

// ErrNoMatch marks a URL no strict extractor handles (auto-dispatch miss).
var ErrNoMatch = errors.New("no vertical extractor matches")

// ErrURLMismatch marks an explicit --vertical name that does not handle the URL.
var ErrURLMismatch = errors.New("vertical extractor does not handle URL")

// ErrMissingKey marks a credentialed BYOK vertical whose required API key env
// var is unset (ExitCode → 7).
var ErrMissingKey = errors.New("vertical: missing API key")

// Fetcher is the single-method fetch surface extractors need. Satisfied by
// *fetch.StaticFetcher directly (one-way import: fetch never imports vertical).
type Fetcher interface {
	Fetch(ctx context.Context, req fetch.FetchRequest) (*fetch.FetchResponse, error)
}

var _ Fetcher = (*fetch.StaticFetcher)(nil)

// Info describes one extractor for List() output (Phase C renders these).
type Info struct {
	Name     string   `json:"name"`
	Label    string   `json:"label"`
	Desc     string   `json:"desc"`
	Patterns []string `json:"patterns"` // example URL shapes, human-readable only — never regexes
}

// Extractor is one zero-LLM typed extractor.
type Extractor struct {
	Info           Info
	Match          func(u *url.URL) bool
	Extract        func(ctx context.Context, f Fetcher, u *url.URL) (map[string]any, error)
	NormalizeInput func(raw string) (string, bool) // optional: rewrites bare identifiers (no "://") before URL validation
	OptIn          bool                            // true = explicit-only, skipped by MatchURL
}

// registry is the extractor set: built-ins self-register via init();
// embedders add more via Register. Writes happen at startup, before any
// serving — no mutex.
var registry []Extractor

func register(e Extractor) {
	registry = append(registry, e)
}

// Register adds a custom extractor to the registry (exported for
// embedders — the desktop app registers proprietary verticals at
// startup). Duplicate names are rejected: Lookup is name-addressed.
func Register(e Extractor) error {
	if e.Info.Name == "" || e.Match == nil || e.Extract == nil {
		return fmt.Errorf("vertical: register: Name, Match and Extract are required")
	}
	if _, exists := Lookup(e.Info.Name); exists {
		return fmt.Errorf("vertical: extractor %q already registered", e.Info.Name)
	}
	registry = append(registry, e)
	return nil
}

// List returns every extractor's Info, registry order.
func List() []Info {
	out := make([]Info, 0, len(registry))
	for _, e := range registry {
		out = append(out, e.Info)
	}
	return out
}

// Lookup resolves an extractor by name.
func Lookup(name string) (Extractor, bool) {
	for _, e := range registry {
		if e.Info.Name == name {
			return e, true
		}
	}
	return Extractor{}, false
}

// MatchURL returns the first strict (non-OptIn) extractor handling rawURL.
// Permissive OptIn extractors never auto-fire — explicit Lookup only.
func MatchURL(rawURL string) (Extractor, bool) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return Extractor{}, false
	}
	for _, e := range registry {
		if e.OptIn {
			continue
		}
		if e.Match(u) {
			return e, true
		}
	}
	return Extractor{}, false
}

// parseHTML parses fetched bytes for DOM extraction; the error names the
// vertical so a malformed page fails loudly at the right site (the
// degrade-to-fallback sites in social/jsonld keep their own inline call —
// parse failure is survivable there, a different contract).
func parseHTML(body []byte, name string) (*goquery.Document, error) {
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("vertical: %s: parse html: %w", name, err)
	}
	return doc, nil
}

// child walks nested maps by key path; nil when any hop misses.
func child(m map[string]any, keys ...string) map[string]any {
	cur := m
	for _, k := range keys {
		next, _ := cur[k].(map[string]any)
		if next == nil {
			return nil
		}
		cur = next
	}
	return cur
}

// str picks the first present non-empty string along the key paths.
func str(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, _ := m[k].(string); s != "" {
			return s
		}
	}
	return ""
}

// num picks a numeric field as float64; strings parse, anything else is 0.
func num(m map[string]any, keys ...string) float64 {
	for _, k := range keys {
		if n := numVal(m[k]); n != 0 {
			return n
		}
	}
	return 0
}

// numVal coerces a decoded JSON value to float64 (0 when not numeric).
func numVal(v any) float64 {
	switch v := v.(type) {
	case float64:
		return v
	case int:
		return float64(v)
	case int64:
		return float64(v)
	case json.Number:
		if f, err := v.Float64(); err == nil {
			return f
		}
	case string:
		if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
			return f
		}
	}
	return 0
}

// firstJSONArray unmarshals a top-level JSON array body and returns its
// first object element (GitHub releases list, Reddit .json listing).
func firstJSONArray(body []byte) (map[string]any, error) {
	var arr []any
	if err := json.Unmarshal(body, &arr); err != nil {
		return nil, fmt.Errorf("vertical: decode array: %w", err)
	}
	if len(arr) == 0 {
		return nil, fmt.Errorf("vertical: empty array response")
	}
	m, _ := arr[0].(map[string]any)
	if m == nil {
		return nil, fmt.Errorf("vertical: array element not an object")
	}
	return m, nil
}

// anyMap type-asserts a decoded JSON value to an object (nil when not).
func anyMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

// matchHTTP is the maximally permissive OptIn matcher shared by the
// JSON-LD standards extractors: any http(s) URL might carry the block.
func matchHTTP(u *url.URL) bool {
	return u.Scheme == "http" || u.Scheme == "https"
}

// hostIs folds the URL host for canonical-host checks.
func hostIs(u *url.URL, hosts ...string) bool {
	h := strings.ToLower(u.Hostname())
	for _, want := range hosts {
		if h == want {
			return true
		}
	}
	return false
}

// pathSegs splits a URL path into non-empty segments. Single home for
// path-shape matching (github kinds, reddit permalinks, arxiv, handles).
func pathSegs(p string) []string {
	raw := strings.Split(strings.Trim(p, "/"), "/")
	out := raw[:0]
	for _, s := range raw {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// lastSegment returns the last non-empty path segment (registry names,
// handles, IDs).
func lastSegment(p string) string {
	segs := pathSegs(p)
	if len(segs) == 0 {
		return ""
	}
	return segs[len(segs)-1]
}

// isValidDomain checks RFC 1035/1123 multi-label hostname syntax and rejects
// IP literals.
func isValidDomain(s string) bool {
	if s == "" || len(s) > 253 || !strings.Contains(s, ".") {
		return false
	}
	if net.ParseIP(s) != nil {
		return false
	}
	labels := strings.Split(s, ".")
	for _, lbl := range labels {
		if len(lbl) == 0 || len(lbl) > 63 {
			return false
		}
		if lbl[0] == '-' || lbl[len(lbl)-1] == '-' {
			return false
		}
		for i := 0; i < len(lbl); i++ {
			c := lbl[i]
			if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
				return false
			}
		}
	}
	return true
}

// normalizeDomainInput rewrites bare domain identifiers (e.g. "example.com")
// to "https://example.com" while leaving already-schemed URLs unchanged.
// Rejects IP literals, whitespace, and malformed hostnames.
func normalizeDomainInput(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	if strings.Contains(s, "://") {
		u, err := url.Parse(s)
		if err != nil {
			return "", false
		}
		host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
		if !isValidDomain(host) {
			return "", false
		}
		return s, true
	}
	if strings.ContainsAny(s, " \t\r\n/?#") {
		return "", false
	}
	host := strings.ToLower(strings.TrimSuffix(s, "."))
	if !isValidDomain(host) {
		return "", false
	}
	return "https://" + host, true
}

// domainFromURL extracts a validated lowercase domain from u.
func domainFromURL(u *url.URL) (string, bool) {
	if u == nil {
		return "", false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if !isValidDomain(host) {
		return "", false
	}
	return host, true
}
