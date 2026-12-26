// Endpoint suggestion: rank the XHR/fetch JSON responses a page loaded
// and name the API endpoints behind it. One pure, deterministic function
// — no I/O, no config, no registry. A suggestion is an observation:
// nothing here fetches it.

package scrape

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/motherlodelab/magpie/fetch"
)

// EndpointSuggestion is one ranked API endpoint candidate (XHRCapture
// house style: flat, explicit json tags — it crosses the page-json,
// markdown and MCP output envelopes).
type EndpointSuggestion struct {
	URL   string `json:"url"`
	Score int    `json:"score"`
	// Items is the object count of the array that earned the shape points.
	Items int `json:"items,omitempty"`
	// Keys are the first object's keys, in document order, capped at 12.
	Keys []string `json:"keys,omitempty"`
	// Reasons name every point earned, in scoring order.
	Reasons []string `json:"reasons,omitempty"`
	// Truncated marks a suggestion scored on the parsed prefix of a body
	// the collector cut at its 64 KiB cap: Items is then a lower bound.
	Truncated bool `json:"truncated,omitempty"`
}

const (
	suggestTopN      = 5   // candidates scrape.Run surfaces
	suggestSizeBytes = 512 // body length that earns the size point
	suggestMaxKeys   = 12  // keys reported per suggestion
)

// suggestPathHints each earn the path point when the capture's path
// contains them (".json" must END the path).
var suggestPathHints = []string{"/api", "/v1", "/v2", "/v3"}

// suggestDenylist hosts are dropped outright whatever their shape:
// analytics and error beacons carry perfect arrays and are never the
// page's data API. Matched as a registrable-domain suffix of the capture
// host. ponytail: the ten vendors' canonical beacon domains (two each for
// GA and Hotjar) — a vendor on another domain is the ceiling; no config.
var suggestDenylist = []string{
	"google-analytics.com", "analytics.google.com", "doubleclick.net",
	"googletagmanager.com", "facebook.com", "segment.io", "sentry.io",
	"hotjar.com", "hotjar.io", "amplitude.com", "mixpanel.com", "clarity.ms",
}

// SuggestEndpoints ranks captured XHR/fetch responses against the target
// page's URL and returns at most max candidates, best first.
//
// Scoring, one line each:
//   - skip: status outside 2xx, empty body, a body that fails json.Valid
//     (unless the collector truncated it — then it is scored on its parsed
//     prefix, complete elements only, and tagged truncated; skipped again
//     when the prefix proves no array-of-objects shape), denylisted host,
//     top-level scalar JSON, and a cross-host capture without a path hint;
//   - +3: a top-level array with ≥1 object, or a top-level object with a
//     field that is such an array (the {data: [...], next: ...} envelope;
//     the first such field in document order). Any other array or object: 0;
//   - +2: capture host == target host (case-insensitive host:port);
//   - +1: path hint (/api, /v1, /v2, /v3 anywhere in the path, or a path
//     ending .json). A cross-host capture is eligible ONLY with a hint;
//   - +1: body ≥ 512 B (tiny payloads are rarely the data).
//
// Sort: score desc → items desc → URL asc (deterministic). nil when
// nothing qualified, or when max ≤ 0 or caps is empty.
func SuggestEndpoints(targetURL string, caps []fetch.XHRCapture, max int) []EndpointSuggestion {
	if len(caps) == 0 || max <= 0 {
		return nil
	}
	targetHost := ""
	if u, err := url.Parse(targetURL); err == nil {
		targetHost = strings.ToLower(u.Host)
	}
	var out []EndpointSuggestion
	for _, c := range caps {
		if s, ok := scoreCapture(c, targetHost); ok {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return nil
	}
	slices.SortFunc(out, func(a, b EndpointSuggestion) int {
		switch {
		case a.Score != b.Score:
			return b.Score - a.Score
		case a.Items != b.Items:
			return b.Items - a.Items
		}
		return strings.Compare(a.URL, b.URL)
	})
	return out[:min(len(out), max)]
}

// FormatSuggestHints renders suggestions as the hint text both error
// surfaces print beside a quality-gate error — the CLI on stderr (exit
// 8), MCP scrape_url in its error content — one line each, so they cannot
// drift. No trailing newline (the CLI adds it). A capture cut at the
// 64 KiB cap reports items as "≥M truncated": a lower bound.
// "" when there is nothing to print.
func FormatSuggestHints(sugg []EndpointSuggestion) string {
	lines := make([]string, 0, len(sugg))
	for _, s := range sugg {
		items := fmt.Sprintf("%d", s.Items)
		if s.Truncated {
			items = fmt.Sprintf("≥%d truncated", s.Items)
		}
		lines = append(lines, fmt.Sprintf("suggested_api: %s  (score %d, items %s, keys: %s)", s.URL, s.Score, items, strings.Join(s.Keys, ",")))
	}
	return strings.Join(lines, "\n")
}

// scoreCapture applies the skip rules and the point table to one capture;
// ok is false when the capture is skipped.
func scoreCapture(c fetch.XHRCapture, targetHost string) (EndpointSuggestion, bool) {
	if c.Status < 200 || c.Status > 299 || c.Body == "" {
		return EndpointSuggestion{}, false
	}
	u, err := url.Parse(c.URL)
	if err != nil {
		return EndpointSuggestion{}, false
	}
	if host := strings.ToLower(u.Hostname()); slices.ContainsFunc(suggestDenylist, func(d string) bool {
		return host == d || strings.HasSuffix(host, "."+d)
	}) {
		return EndpointSuggestion{}, false
	}
	var (
		shape, items int
		keys         []string
		reason       string
		ok           bool
	)
	if c.Truncated {
		// Cut at the capture cap: the big list APIs are exactly the ones
		// worth naming, so score what arrived instead of dropping it.
		shape, items, keys, reason, ok = prefixShape(c.Body)
	} else {
		if !json.Valid([]byte(c.Body)) {
			return EndpointSuggestion{}, false
		}
		shape, items, keys, reason, ok = jsonShape(c.Body)
	}
	if !ok {
		return EndpointSuggestion{}, false
	}
	sameHost := targetHost != "" && strings.ToLower(u.Host) == targetHost
	hint := pathHint(u.Path)
	if !sameHost && hint == "" {
		return EndpointSuggestion{}, false // cross-host: eligible only with a path hint
	}
	s := EndpointSuggestion{URL: c.URL, Score: shape, Items: items, Keys: keys, Truncated: c.Truncated}
	if reason != "" {
		s.Reasons = append(s.Reasons, reason)
	}
	if sameHost {
		s.Score += 2
		s.Reasons = append(s.Reasons, "same host")
	}
	if hint != "" {
		s.Score++
		s.Reasons = append(s.Reasons, "path hint "+hint)
	}
	if len(c.Body) >= suggestSizeBytes {
		s.Score++
		s.Reasons = append(s.Reasons, "body >= 512 B")
	}
	return s, true
}

// filterXHR keeps the captures whose URL matches a CaptureXHR pattern:
// the collector's admit rule re-applied to an all-mode drain, so
// Result.XHR keeps meaning "pattern matches". nil without patterns (and
// when nothing matches). The patterns were validated pre-I/O; a compile
// failure here is unreachable and surfaces as the same typed error.
func filterXHR(caps []fetch.XHRCapture, patterns []string) ([]fetch.XHRCapture, error) {
	if len(patterns) == 0 {
		return nil, nil
	}
	res, err := fetch.ValidateXHRPatterns(patterns)
	if err != nil {
		return nil, &OptionsError{fmt.Sprintf("scrape: %v", err)}
	}
	var out []fetch.XHRCapture
	for _, c := range caps {
		if slices.ContainsFunc(res, func(re *regexp.Regexp) bool { return re.MatchString(c.URL) }) {
			out = append(out, c)
		}
	}
	return out, nil
}

// pathHint returns the first hint the path carries, or "".
func pathHint(path string) string {
	for _, h := range suggestPathHints {
		if strings.Contains(path, h) {
			return h
		}
	}
	if strings.HasSuffix(path, ".json") {
		return ".json"
	}
	return ""
}

// jsonShape scores a valid JSON body by its top-level structure: 3 for
// an array with ≥1 object element or an object with such a field, 0 for
// any other array or object, and ok=false for top-level scalar JSON.
// items/keys come from the array that earned the points.
func jsonShape(body string) (points, items int, keys []string, reason string, ok bool) {
	w := jsonWalker{dec: json.NewDecoder(strings.NewReader(body))}
	w.dec.UseNumber()
	tok := w.token()
	if w.err != nil {
		return 0, 0, nil, "", false
	}
	delim, isDelim := tok.(json.Delim)
	switch {
	case !isDelim:
		return 0, 0, nil, "", false // scalar document
	case delim == '[':
		items, keys, hasObj := w.arrayStats()
		if w.err != nil {
			return 0, 0, nil, "", false
		}
		if !hasObj {
			return 0, 0, nil, "", true
		}
		return 3, items, keys, fmt.Sprintf("array of %d objects", items), true
	case delim == '{':
		for w.err == nil && w.dec.More() {
			key, _ := w.token().(string)
			val := w.token()
			if w.err != nil {
				return 0, 0, nil, "", false
			}
			if d, isDelim := val.(json.Delim); isDelim && d == '[' {
				n, ks, hasObj := w.arrayStats()
				if w.err != nil {
					return 0, 0, nil, "", false
				}
				if hasObj && reason == "" {
					points, items, keys = 3, n, ks
					reason = fmt.Sprintf("envelope %s[]", key)
				}
				continue
			}
			w.consumeRest(val)
		}
		w.token() // closing brace
		if w.err != nil {
			return 0, 0, nil, "", false
		}
		return points, items, keys, reason, true
	}
	return 0, 0, nil, "", false
}

// prefixShape scores the parsed prefix of a truncated body with the same
// two shapes jsonShape awards: a top-level array with ≥1 object, or an
// object with such a field (envelope). Only COMPLETE elements count, so
// items is a lower bound; the stream ending mid-element is the expected
// stop, not a failure. ok is false when the prefix proved no such shape —
// a truncated body is never scored on a guess.
func prefixShape(body string) (points, items int, keys []string, reason string, ok bool) {
	w := jsonWalker{dec: json.NewDecoder(strings.NewReader(body))}
	w.dec.UseNumber()
	tok := w.token()
	if w.err != nil {
		return 0, 0, nil, "", false
	}
	delim, isDelim := tok.(json.Delim)
	switch {
	case !isDelim:
		return 0, 0, nil, "", false // scalar document
	case delim == '[':
		items, keys, hasObj := w.prefixArray()
		if !hasObj {
			return 0, 0, nil, "", false
		}
		return 3, items, keys, fmt.Sprintf("array of ≥%d objects (truncated)", items), true
	case delim == '{':
		for w.err == nil && w.dec.More() {
			key, _ := w.token().(string)
			val := w.token()
			if w.err != nil {
				break
			}
			if d, isDelim := val.(json.Delim); isDelim && d == '[' {
				n, ks, hasObj := w.prefixArray()
				if hasObj && reason == "" {
					points, items, keys = 3, n, ks
					reason = fmt.Sprintf("envelope %s[] (truncated, ≥%d objects)", key, n)
				}
				continue
			}
			w.consumeRest(val)
		}
		// A truncated envelope without a qualifying field proved nothing.
		return points, items, keys, reason, reason != ""
	}
	return 0, 0, nil, "", false
}

// jsonWalker reads a JSON document token by token. Document order is the
// point: decoding into map[string]any would sort every object's keys, and
// the suggestion reports the first object's keys as written. err is the
// first decoder error; every method is a no-op once it is set.
type jsonWalker struct {
	dec *json.Decoder
	err error
}

func (w *jsonWalker) token() json.Token {
	if w.err != nil {
		return nil
	}
	tok, err := w.dec.Token()
	w.err = err
	return tok
}

// arrayStats consumes an array whose '[' was read: its element count,
// the document-ordered keys of its first object element, and whether it
// has one at all.
func (w *jsonWalker) arrayStats() (items int, keys []string, hasObject bool) {
	for w.err == nil && w.dec.More() {
		items++
		tok := w.token()
		if d, isDelim := tok.(json.Delim); isDelim && d == '{' {
			hasObject = true
			if keys == nil {
				keys = w.objectKeys()
				continue
			}
		}
		w.consumeRest(tok)
	}
	w.token() // closing bracket
	return items, keys, hasObject
}

// objectKeys consumes an object whose '{' was read and returns its keys
// in document order, capped at suggestMaxKeys.
func (w *jsonWalker) objectKeys() []string {
	var keys []string
	for w.err == nil && w.dec.More() {
		key, _ := w.token().(string)
		keys = append(keys, key)
		w.consumeRest(w.token())
	}
	w.token() // closing brace
	return keys[:min(len(keys), suggestMaxKeys)]
}

// prefixArray consumes an array whose '[' was read, counting COMPLETE
// elements only (items is a lower bound on the real array) and taking the
// keys of the first complete object. Stops where the stream ends; an
// element cut mid-way is not counted.
func (w *jsonWalker) prefixArray() (items int, keys []string, hasObject bool) {
	for w.err == nil && w.dec.More() {
		tok := w.token()
		if w.err != nil {
			break
		}
		if d, isDelim := tok.(json.Delim); isDelim && d == '{' {
			ks := w.prefixObjectKeys()
			if w.err != nil {
				break
			}
			items++
			hasObject = true
			if keys == nil {
				keys = ks
			}
			continue
		}
		w.consumeRest(tok)
		if w.err != nil {
			break
		}
		items++
	}
	if w.err == nil {
		w.token() // closing bracket: a complete inner array lets the envelope walk continue
	}
	return items, keys, hasObject
}

// prefixObjectKeys consumes an object whose '{' was read and returns its
// keys in document order (capped); err is set when the object was cut
// before its closing brace, so the caller does not count it.
func (w *jsonWalker) prefixObjectKeys() []string {
	var keys []string
	for w.err == nil && w.dec.More() {
		key, _ := w.token().(string)
		keys = append(keys, key)
		w.consumeRest(w.token())
	}
	w.token() // closing brace
	return keys[:min(len(keys), suggestMaxKeys)]
}

// consumeRest finishes a value whose opening token was already read (a
// scalar is already complete; an array or object closes at depth 0).
func (w *jsonWalker) consumeRest(opened json.Token) {
	if d, isDelim := opened.(json.Delim); !isDelim || d == ']' || d == '}' {
		return
	}
	for depth := 1; depth > 0; {
		tok := w.token()
		if w.err != nil {
			return
		}
		switch tok {
		case json.Delim('['), json.Delim('{'):
			depth++
		case json.Delim(']'), json.Delim('}'):
			depth--
		}
	}
}
