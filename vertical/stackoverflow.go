package vertical

import (
	"context"
	"fmt"
	"net/url"
	"strings"
)

func init() {
	register(Extractor{
		Info: Info{
			Name:  "stackoverflow",
			Label: "Stack Overflow",
			Desc:  "Question + top-voted answers via the Stack Exchange API across Stack Overflow, *.stackexchange.com, superuser.com, serverfault.com, askubuntu.com, and mathoverflow.net (bodies stay raw HTML; consumers clean).",
			Patterns: []string{
				"https://stackoverflow.com/questions/{id}/{slug}",
				"https://{site}.stackexchange.com/questions/{id}/{slug}",
				"https://superuser.com/questions/{id}/{slug}",
				"https://serverfault.com/questions/{id}/{slug}",
				"https://askubuntu.com/questions/{id}/{slug}",
				"https://mathoverflow.net/questions/{id}/{slug}",
			},
		},
		Match:   matchStackOverflow,
		Extract: extractStackOverflow,
	})
}

var stackExchangeHosts = map[string]string{
	"stackoverflow.com": "stackoverflow",
	"superuser.com":     "superuser",
	"serverfault.com":   "serverfault",
	"askubuntu.com":     "askubuntu",
	"mathoverflow.net":  "mathoverflow",
}

// stackExchangeSite derives the Stack Exchange API `site` parameter from a
// canonical host across the Stack Exchange network.
func stackExchangeSite(u *url.URL) (string, bool) {
	h := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	if site, ok := stackExchangeHosts[h]; ok {
		return site, true
	}
	if sub, ok := strings.CutSuffix(h, ".stackexchange.com"); ok && sub != "" && !strings.Contains(sub, ".") {
		return sub, true
	}
	return "", false
}

// matchStackOverflow accepts Stack Exchange network hosts with /questions/{id}(/slug)?.
func matchStackOverflow(u *url.URL) bool {
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	if _, ok := stackExchangeSite(u); !ok {
		return false
	}
	segs := pathSegs(u.Path)
	return len(segs) >= 2 && segs[0] == "questions" && segs[1] != ""
}

func extractStackOverflow(ctx context.Context, f Fetcher, u *url.URL) (map[string]any, error) {
	site, ok := stackExchangeSite(u)
	if !ok {
		site = "stackoverflow"
	}
	id := pathSegs(u.Path)[1]
	q, err := fetchJSON(ctx, f, fmt.Sprintf("https://api.stackexchange.com/2.3/questions/%s?site=%s&filter=withbody", id, site))
	if err != nil {
		return nil, err
	}
	items, _ := q["items"].([]any)
	if len(items) == 0 {
		return nil, fmt.Errorf("vertical: stackoverflow: no question for id %s", id)
	}
	qi := anyMap(items[0])
	a, err := fetchJSON(ctx, f, fmt.Sprintf("https://api.stackexchange.com/2.3/questions/%s/answers?site=%s&filter=withbody&sort=votes&pagesize=10", id, site))
	if err != nil {
		return nil, err
	}
	aitems, _ := a["items"].([]any)
	answers := make([]any, 0, len(aitems))
	for _, it := range aitems {
		ai := anyMap(it)
		if ai == nil {
			continue
		}
		accepted, _ := ai["is_accepted"].(bool)
		answers = append(answers, map[string]any{
			"score":       num(ai, "score"),
			"body":        str(ai, "body"),
			"is_accepted": accepted,
		})
	}
	return map[string]any{
		"kind":    "question",
		"title":   str(qi, "title"),
		"score":   num(qi, "score"),
		"tags":    qi["tags"],
		"body":    str(qi, "body"),
		"owner":   str(child(qi, "owner"), "display_name"),
		"answers": answers,
	}, nil
}
