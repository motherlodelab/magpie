package session

import (
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"

	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
)

// CookieHeader builds an RFC 6265 host-scoped Cookie header value ("n=v; ...")
// for targetURL from s.
//
// Rules enforced:
//   - Only HTTPS targets or loopback hosts (127.0.0.0/8, ::1, localhost) carry
//     session cookies; cleartext HTTP to non-loopback hosts returns "".
//   - The session's own domain must cover targetURL's host (e.g. a session for
//     example.com never attaches cookies to other.com).
//   - Each cookie must satisfy RFC 6265 §5.1.3 domain matching: host-only
//     cookies (no leading dot, or HostOnly == true) match ONLY their exact host;
//     domain cookies (leading dot and HostOnly == false) match their host and
//     subdomains, never a bare public suffix (.co.uk, .com).
//   - Each cookie must satisfy RFC 6265 §5.1.4 path matching.
//   - Expired cookies (non-zero Expires <= now) are skipped.
func CookieHeader(s Session, targetURL string) (string, error) {
	return cookieHeaderAt(s, targetURL, time.Now())
}

// MatchingCookies returns the subset of s.Cookies allowed for targetURL under
// the same RFC 6265 host/subdomain/path/expiry/TLS rules as CookieHeader.
func MatchingCookies(s Session, targetURL string) ([]Cookie, error) {
	return matchingCookiesAt(s, targetURL, time.Now())
}

func cookieHeaderAt(s Session, targetURL string, now time.Time) (string, error) {
	matched, err := matchingCookiesAt(s, targetURL, now)
	if err != nil || len(matched) == 0 {
		return "", err
	}
	parts := make([]string, 0, len(matched))
	for _, c := range matched {
		if c.Name == "" {
			continue
		}
		parts = append(parts, c.Name+"="+c.Value)
	}
	return strings.Join(parts, "; "), nil
}

func matchingCookiesAt(s Session, targetURL string, now time.Time) ([]Cookie, error) {
	u, err := url.Parse(strings.TrimSpace(targetURL))
	if err != nil || u.Scheme == "" || u.Hostname() == "" {
		return nil, fmt.Errorf("session: invalid target URL %q", targetURL)
	}
	host := NormalizeDomain(targetURL)
	if host == "" {
		return nil, nil
	}
	// Login cookies only ride TLS or loopback (never cleartext over the wire).
	if !strings.EqualFold(u.Scheme, "https") && !isLoopback(host) {
		return nil, nil
	}
	// Session-level host fence: a session saved for example.com never attaches
	// cookies to another domain.
	if s.Domain != "" && !Covers(s.Domain, host) {
		return nil, nil
	}
	reqPath := u.Path
	if reqPath == "" {
		reqPath = "/"
	}
	var out []Cookie
	for _, c := range s.Cookies {
		if c.Name == "" {
			continue
		}
		if !c.Expires.IsZero() && !c.Expires.After(now) {
			continue
		}
		if !cookieDomainMatches(c, host) {
			continue
		}
		if !cookiePathMatches(c.Path, reqPath) {
			continue
		}
		out = append(out, c)
	}
	return out, nil
}

// Attach loads the session saved for domain, computes the host-scoped Cookie
// header for targetURL, and bumps LastUsedAt when cookies attach.
//
// Missing sessions return ErrNoSession. When the session exists but no cookies
// apply to targetURL (e.g. cross-host or cleartext), Attach returns ("", "", nil).
func (s *Store) Attach(domain, targetURL string) (cookies string, ua string, err error) {
	d := NormalizeDomain(domain)
	if d == "" {
		return "", "", fmt.Errorf("%w: empty domain", ErrNoSession)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, err := s.getLocked(d)
	if err != nil {
		return "", "", err
	}
	now := s.now()
	hdr, err := cookieHeaderAt(sess, targetURL, now)
	if err != nil || hdr == "" {
		return "", "", err
	}
	sess.LastUsedAt = now.UTC()
	if err := s.pair.Save(sess); err != nil {
		return "", "", fmt.Errorf("session: update last-used for %s: %w", d, err)
	}
	return hdr, sess.UserAgent, nil
}

// cookieDomainMatches enforces RFC 6265 §5.1.3 plus eTLD+1/public-suffix safety.
func cookieDomainMatches(c Cookie, host string) bool {
	rawDomain := strings.TrimSpace(strings.ToLower(c.Domain))
	bare, dot := strings.CutPrefix(rawDomain, ".")
	bare = strings.TrimSuffix(bare, ".")
	if bare == "" {
		return false
	}
	if a, err := idna.Lookup.ToASCII(bare); err == nil {
		bare = a
	}
	if host == bare {
		return true
	}
	// Host-only cookies never match subdomains; IP literals never match subdomains.
	if c.HostOnly || !dot || net.ParseIP(host) != nil {
		return false
	}
	// Reject bare public suffixes (e.g. ".co.uk", ".com") so supercookies never attach.
	if ps, _ := publicsuffix.PublicSuffix(bare); ps == bare {
		return false
	}
	if _, err := publicsuffix.EffectiveTLDPlusOne(bare); err != nil {
		return false
	}
	return strings.HasSuffix(host, "."+bare)
}

// cookiePathMatches implements RFC 6265 §5.1.4 path matching.
func cookiePathMatches(cookiePath, reqPath string) bool {
	if cookiePath == "" || cookiePath == "/" {
		return true
	}
	if reqPath == cookiePath {
		return true
	}
	if strings.HasPrefix(reqPath, cookiePath) {
		if strings.HasSuffix(cookiePath, "/") || reqPath[len(cookiePath)] == '/' {
			return true
		}
	}
	return false
}

func isLoopback(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || (ip != nil && ip.IsLoopback())
}
