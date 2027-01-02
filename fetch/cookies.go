package fetch

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-rod/rod/lib/proto"
)

// ParseCookies parses a cookie string into Chromium CDP NetworkCookieParam
// entries per H10-D-H. Tokens separated by ";" are scanned left-to-right:
// reserved case-insensitive attribute keys (Domain, Path, SameSite, Secure,
// HttpOnly, Expires, Max-Age) attach to the preceding cookie pair; any other
// name=value pair starts a new cookie scoped to rawURL's host with Path "/".
// Legacy "a=1; b=2" strings behave identically to before.
func ParseCookies(rawURL, rawCookies string) []*proto.NetworkCookieParam {
	host := ""
	if u, err := url.Parse(rawURL); err == nil {
		host = strings.ToLower(u.Hostname())
	}
	var out []*proto.NetworkCookieParam
	for _, part := range strings.Split(rawCookies, ";") {
		tok := strings.TrimSpace(part)
		if tok == "" {
			continue
		}
		name, value, hasEq := strings.Cut(tok, "=")
		name = strings.TrimSpace(name)
		value = strings.TrimSpace(value)
		if name == "" {
			continue
		}
		if isCookieAttribute(name, hasEq) {
			if len(out) > 0 {
				applyCookieAttribute(out[len(out)-1], name, value)
			}
			continue
		}
		if !hasEq {
			continue
		}
		out = append(out, &proto.NetworkCookieParam{
			Name:   name,
			Value:  value,
			Domain: host,
			Path:   "/",
		})
	}
	return out
}

func isCookieAttribute(name string, hasEq bool) bool {
	switch strings.ToLower(name) {
	case "secure", "httponly":
		return true
	case "domain", "path", "samesite", "expires", "max-age":
		return hasEq
	default:
		return false
	}
}

func applyCookieAttribute(c *proto.NetworkCookieParam, name, value string) {
	switch strings.ToLower(name) {
	case "domain":
		if value != "" {
			c.Domain = strings.ToLower(value)
		}
	case "path":
		if value != "" {
			c.Path = value
		}
	case "samesite":
		switch strings.ToLower(value) {
		case "strict":
			c.SameSite = proto.NetworkCookieSameSiteStrict
		case "lax":
			c.SameSite = proto.NetworkCookieSameSiteLax
		case "none":
			c.SameSite = proto.NetworkCookieSameSiteNone
		}
	case "secure":
		if value == "" || !strings.EqualFold(value, "false") {
			c.Secure = true
		}
	case "httponly":
		if value == "" || !strings.EqualFold(value, "false") {
			c.HTTPOnly = true
		}
	case "expires":
		if t, ok := parseCookieExpires(value); ok {
			c.Expires = proto.TimeSinceEpoch(t.Unix())
		}
	case "max-age":
		if secs, err := strconv.ParseInt(value, 10, 64); err == nil {
			c.Expires = proto.TimeSinceEpoch(time.Now().Add(time.Duration(secs) * time.Second).Unix())
		}
	}
}

func parseCookieExpires(v string) (time.Time, bool) {
	if t, err := http.ParseTime(v); err == nil {
		return t, true
	}
	for _, layout := range []string{
		"Mon, 02-Jan-2006 15:04:05 MST",
		time.RFC1123Z,
		time.RFC1123,
	} {
		if t, err := time.Parse(layout, v); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}
