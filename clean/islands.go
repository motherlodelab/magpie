package clean

import (
	"encoding/json"
	"strings"

	"github.com/PuerkitoBio/goquery"
)

// BraceObjects yields top-level balanced-brace fragments of s (JSON aware:
// braces inside strings don't count). Shared primitive behind
// PlayerResponseHTML and vertical's JSON-LD fallback scan.
func BraceObjects(s string) []string {
	var out []string
	depth, start, inStr, esc := 0, -1, false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inStr {
			if esc {
				esc = false
			} else if c == '\\' {
				esc = true
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '{':
			if depth == 0 {
				start = i
			}
			depth++
		case '}':
			if depth > 0 {
				depth--
				if depth == 0 && start >= 0 {
					out = append(out, s[start:i+1])
					start = -1
				}
			}
		}
	}
	return out
}

// PlayerResponseHTML locates ytInitialPlayerResponse in page HTML and parses
// the balanced-brace object that follows it. Single home for the scan —
// vertical/youtube.go reuses this (vertical → clean is the allowed import
// direction; clean must never import vertical).
func PlayerResponseHTML(html []byte) (map[string]any, bool) {
	const marker = "ytInitialPlayerResponse"
	i := strings.Index(string(html), marker)
	if i < 0 {
		return nil, false
	}
	rest := string(html)[i+len(marker):]
	// Skip to the first opening brace (past "=" and whitespace).
	j := strings.IndexByte(rest, '{')
	if j < 0 {
		return nil, false
	}
	objs := BraceObjects(rest[j:])
	if len(objs) == 0 {
		return nil, false // truncated braces — fail closed, never panic
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(objs[0]), &m); err != nil {
		return nil, false
	}
	return m, true
}

// PlayerDetails picks videoDetails{title, author, shortDescription,
// viewCount} from a watch-shaped page. Nil when absent or title-less.
func PlayerDetails(html []byte) map[string]string {
	m, ok := PlayerResponseHTML(html)
	if !ok {
		return nil
	}
	vd, _ := m["videoDetails"].(map[string]any)
	if vd == nil {
		return nil
	}
	title, _ := vd["title"].(string)
	if strings.TrimSpace(title) == "" {
		return nil
	}
	author, _ := vd["author"].(string)
	desc, _ := vd["shortDescription"].(string)
	views, _ := vd["viewCount"].(string)
	return map[string]string{"title": title, "author": author, "description": desc, "views": views}
}

// IslandsReport is per-island presence in a page: how many usable
// JSON-LD blocks it carries and which framework hydration payload it
// embeds. Probe-oriented (which island carries the content) where
// HarvestSidecar returns the merged JSON of all of them.
type IslandsReport struct {
	JSONLDBlocks int  `json:"jsonld_blocks"`
	NextData     bool `json:"next_data"`
	Nuxt         bool `json:"nuxt"`
}

// Islands counts valid JSON-LD blocks (a malformed block carries nothing,
// same rule as HarvestSidecar) and reports __NEXT_DATA__ / __NUXT__
// presence. Zeros on plain, empty, or unparseable input; never panics.
func Islands(html string) IslandsReport {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil {
		return IslandsReport{}
	}
	var r IslandsReport
	doc.Find(`script[type="application/ld+json"]`).Each(func(_ int, s *goquery.Selection) {
		if json.Valid([]byte(strings.TrimSpace(s.Text()))) {
			r.JSONLDBlocks++
		}
	})
	r.NextData = doc.Find("#__NEXT_DATA__").Length() > 0
	r.Nuxt = nuxtRe.MatchString(html)
	return r
}

// IslandText walks sidecar JSON leaf strings (JSON-LD, __NEXT_DATA__,
// __NUXT__) and returns the content-bearing ones: drop <40-char noise and
// CSS/JS-smelling strings, dedupe preserving order, cap at maxChars on a
// paragraph boundary.
func IslandText(sidecar json.RawMessage, maxChars int) string {
	if len(sidecar) == 0 || maxChars <= 0 {
		return ""
	}
	var v any
	if err := json.Unmarshal(sidecar, &v); err != nil {
		return ""
	}
	var leaves []string
	var walk func(x any)
	walk = func(x any) {
		switch t := x.(type) {
		case string:
			if keepLeaf(t) {
				leaves = append(leaves, strings.TrimSpace(t))
			}
		case []any:
			for _, e := range t {
				walk(e)
			}
		case map[string]any:
			for _, e := range t {
				walk(e)
			}
		}
	}
	walk(v)
	if len(leaves) == 0 {
		return ""
	}
	seen := make(map[string]bool, len(leaves))
	out := leaves[:0]
	for _, l := range leaves {
		if !seen[l] {
			seen[l] = true
			out = append(out, l)
		}
	}
	joined := strings.Join(out, "\n\n")
	if len(joined) <= maxChars {
		return joined
	}
	cut := strings.LastIndex(joined[:maxChars], "\n\n")
	if cut <= 0 {
		return joined[:maxChars]
	}
	return joined[:cut]
}

func keepLeaf(s string) bool {
	s = strings.TrimSpace(s)
	if len(s) < 40 {
		return false
	}
	// ponytail: unranked leaf order with substring noise filters; ceiling =
	// boilerplate may precede content — upgrade = score leaves by length/density.
	if strings.ContainsAny(s, "{};") || strings.HasPrefix(s, "function(") {
		return false
	}
	return true
}

// isYouTubeHost reports watch-shaped hosts for the player-prepend rule.
func isYouTubeHost(rawURL string) bool {
	h := strings.ToLower(rawURL)
	return strings.Contains(h, "youtube.com") || strings.Contains(h, "youtu.be")
}
