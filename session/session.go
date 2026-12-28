// Package session provides sealed login-session storage (OS keyring primary
// with AES-GCM 0600 file fallback) and RFC 6265 host-scoped cookie attachment.
//
// Invariant (§5.7.1): cookie values appear ONLY inside sealed blobs and
// outbound Cookie headers — never in Meta, List(), String(), logs, or errors.
// Layering: session is a leaf package importing zero other magpie packages.
package session

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"golang.org/x/net/idna"
)

// ErrNoSession marks a lookup or deletion for a domain with no saved session
// (CLI maps this sentinel to exit 7).
var ErrNoSession = errors.New("session: no saved session")

// ErrSessionsDisallowed marks a headless surface (MCP or REST API) refusing
// session attachment because MAGPIE_ALLOW_SESSIONS=1 is not set.
var ErrSessionsDisallowed = errors.New("session: headless session attachment is disabled")

// Session is one captured login per site. Its JSON tags match Desktop's
// sessions_store.go verbatim so sealed blobs interchange unchanged.
// It marshals ONLY inside the sealed blob — never across a log, error, or list.
type Session struct {
	Domain     string    `json:"domain"`
	Cookies    []Cookie  `json:"cookies"`
	UserAgent  string    `json:"userAgent"`
	CapturedAt time.Time `json:"capturedAt"`
	LastUsedAt time.Time `json:"lastUsedAt"`
	ExpiredAt  time.Time `json:"expiredAt,omitempty"`
}

// String formats metadata only; cookie values are never included (§5.7.1).
func (s Session) String() string {
	return fmt.Sprintf("session{domain=%q cookies=%d expired=%t}", s.Domain, len(s.Cookies), !s.ExpiredAt.IsZero())
}

// Cookie is one jar entry. JSON tags match Desktop's sessions_store.go verbatim.
type Cookie struct {
	Name     string    `json:"name"`
	Value    string    `json:"value"`
	Domain   string    `json:"domain"`
	Path     string    `json:"path"`
	Expires  time.Time `json:"expires"`
	HTTPOnly bool      `json:"httpOnly"`
	// HostOnly optionally forces host-only matching even if Domain carries a
	// leading dot. When false (including legacy blobs), a leading dot in Domain
	// permits subdomain matching and no leading dot is host-only.
	HostOnly bool `json:"hostOnly,omitempty"`
}

// String formats cookie metadata only; Value is never included (§5.7.1).
func (c Cookie) String() string {
	return fmt.Sprintf("cookie{name=%q domain=%q path=%q}", c.Name, c.Domain, c.Path)
}

// Meta is the metadata-only summary returned by Store.List and printed by
// `magpie session ls`. Cookie values are structurally absent.
type Meta struct {
	Domain      string    `json:"domain"`
	CapturedAt  time.Time `json:"captured_at"`
	LastUsedAt  time.Time `json:"last_used_at,omitempty"`
	Expired     bool      `json:"expired"`
	ExpiredAt   time.Time `json:"expired_at,omitempty"`
	CookieCount int       `json:"cookie_count"`
}

// CheckHeadless enforces D-F: headless surfaces (MCP, REST API) refuse
// session attachment unless MAGPIE_ALLOW_SESSIONS=1 is set.
func CheckHeadless(domain string) error {
	if strings.TrimSpace(domain) == "" {
		return nil
	}
	if os.Getenv("MAGPIE_ALLOW_SESSIONS") != "1" {
		return fmt.Errorf("%w: set MAGPIE_ALLOW_SESSIONS=1 to opt in", ErrSessionsDisallowed)
	}
	return nil
}

// NormalizeDomain maps a bare host or full URL onto the stored canonical host:
// scheme, userinfo, port, path, case, and trailing FQDN dot stripped, and IDN
// converted to ASCII punycode. Unparsable input returns "".
func NormalizeDomain(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "://") {
		s = "//" + s
	}
	u, err := url.Parse(s)
	if err != nil {
		return ""
	}
	h := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if h == "" {
		return ""
	}
	if a, err := idna.Lookup.ToASCII(h); err == nil {
		h = a
	}
	return h
}

// Covers reports whether a session stored under stored covers host (equal
// domain or subdomain after trimming a leading "www." when a dot remains).
func Covers(stored, host string) bool {
	d, h := trimWWW(NormalizeDomain(stored)), trimWWW(NormalizeDomain(host))
	if d == "" || h == "" {
		return false
	}
	return h == d || strings.HasSuffix(h, "."+d)
}

func trimWWW(d string) string {
	if rest, ok := strings.CutPrefix(d, "www."); ok && strings.Contains(rest, ".") {
		return rest
	}
	return d
}
