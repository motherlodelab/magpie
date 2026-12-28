package session_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/motherlodelab/magpie/session"
	"github.com/zalando/go-keyring"
)

func TestAttach_HostScoped(t *testing.T) {
	keyring.MockInit()
	dir := t.TempDir()
	st, err := session.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	now := time.Now().UTC()
	hostOnlySess := session.Session{
		Domain: "example.com",
		Cookies: []session.Cookie{
			{
				Name:    "host_sid",
				Value:   "HOST_ONLY_SENTINEL",
				Domain:  "example.com", // no leading dot => host-only
				Path:    "/",
				Expires: now.Add(time.Hour),
			},
			{
				Name:    "expired_sid",
				Value:   "EXPIRED_SENTINEL",
				Domain:  "example.com",
				Path:    "/",
				Expires: now.Add(-time.Minute),
			},
			{
				Name:   "suffix_tracker",
				Value:  "SUFFIX_SENTINEL",
				Domain: ".co.uk", // public suffix => must never match
				Path:   "/",
			},
		},
		UserAgent:  "SessionUA/1.0",
		CapturedAt: now,
	}
	if err := st.Save(hostOnlySess); err != nil {
		t.Fatalf("Save hostOnlySess: %v", err)
	}

	// Vacuity guard: exact host match rides the sentinel cookie and skips expired ones.
	got, err := session.CookieHeader(hostOnlySess, "https://example.com/private")
	if err != nil {
		t.Fatalf("CookieHeader(example.com): %v", err)
	}
	if got != "host_sid=HOST_ONLY_SENTINEL" {
		t.Fatalf("CookieHeader(example.com) = %q, want host_sid=HOST_ONLY_SENTINEL", got)
	}

	// NEVER rides to other.com.
	gotOther, err := session.CookieHeader(hostOnlySess, "https://other.com/private")
	if err != nil {
		t.Fatalf("CookieHeader(other.com): %v", err)
	}
	if gotOther != "" {
		t.Errorf("CookieHeader(other.com) = %q, want empty (cross-host leak!)", gotOther)
	}

	// NEVER rides to sub.example.com when cookie is host-only.
	gotSub, err := session.CookieHeader(hostOnlySess, "https://sub.example.com/private")
	if err != nil {
		t.Fatalf("CookieHeader(sub.example.com): %v", err)
	}
	if gotSub != "" {
		t.Errorf("CookieHeader(sub.example.com) = %q, want empty (host-only leaked to subdomain!)", gotSub)
	}

	// NEVER rides over cleartext HTTP to non-loopback host.
	gotHTTP, err := session.CookieHeader(hostOnlySess, "http://example.com/private")
	if err != nil {
		t.Fatalf("CookieHeader(http://example.com): %v", err)
	}
	if gotHTTP != "" {
		t.Errorf("CookieHeader(http://example.com) = %q, want empty (cleartext leak!)", gotHTTP)
	}

	// Subdomain allowed ONLY when cookie domain rule permits subdomains (.example.com && !HostOnly).
	subAllowedSess := session.Session{
		Domain: "example.com",
		Cookies: []session.Cookie{
			{
				Name:     "sub_sid",
				Value:    "SUBDOMAIN_SENTINEL",
				Domain:   ".example.com",
				Path:     "/",
				HostOnly: false,
			},
			{
				Name:     "forced_host",
				Value:    "FORCED_HOST_ONLY",
				Domain:   ".example.com",
				Path:     "/",
				HostOnly: true, // explicit HostOnly overrides leading dot
			},
		},
		UserAgent:  "SubUA/2.0",
		CapturedAt: now,
	}
	gotSubOK, err := session.CookieHeader(subAllowedSess, "https://sub.example.com/app")
	if err != nil {
		t.Fatalf("CookieHeader(subAllowed): %v", err)
	}
	if gotSubOK != "sub_sid=SUBDOMAIN_SENTINEL" {
		t.Errorf("CookieHeader(sub.example.com with .example.com) = %q, want sub_sid=SUBDOMAIN_SENTINEL", gotSubOK)
	}
	// Still never rides to other.com or lookalike evil-example.com.
	for _, target := range []string{"https://other.com/", "https://evil-example.com/"} {
		if h, err := session.CookieHeader(subAllowedSess, target); err != nil || h != "" {
			t.Errorf("CookieHeader(%s) = %q (err=%v), want empty", target, h, err)
		}
	}

	// Loopback over plain http is allowed (dev / httptest).
	loopSess := session.Session{
		Domain: "127.0.0.1",
		Cookies: []session.Cookie{
			{Name: "dev", Value: "LOOP_SENTINEL", Domain: "127.0.0.1", Path: "/"},
		},
		CapturedAt: now,
	}
	if h, err := session.CookieHeader(loopSess, "http://127.0.0.1:8080/page"); err != nil || h != "dev=LOOP_SENTINEL" {
		t.Errorf("CookieHeader(loopback) = %q (err=%v), want dev=LOOP_SENTINEL", h, err)
	}

	// Store.Attach: returns cookies + UA for matching target, empty for other.com, ErrNoSession for unknown domain.
	cookies, ua, err := st.Attach("example.com", "https://example.com/dashboard")
	if err != nil {
		t.Fatalf("Attach(example.com): %v", err)
	}
	if cookies != "host_sid=HOST_ONLY_SENTINEL" || ua != "SessionUA/1.0" {
		t.Errorf("Attach(example.com) = (%q, %q), want (host_sid=HOST_ONLY_SENTINEL, SessionUA/1.0)", cookies, ua)
	}
	cookiesOther, uaOther, err := st.Attach("example.com", "https://other.com/dashboard")
	if err != nil {
		t.Fatalf("Attach(other.com): %v", err)
	}
	if cookiesOther != "" || uaOther != "" {
		t.Errorf("Attach(other.com) = (%q, %q), want empty", cookiesOther, uaOther)
	}
	if _, _, err := st.Attach("missing.example", "https://missing.example/"); !errors.Is(err, session.ErrNoSession) {
		t.Errorf("Attach(missing) err = %v, want ErrNoSession", err)
	}

	// Path scoping: /admin cookie does not ride to /public or /administrator.
	pathSess := session.Session{
		Domain: "example.com",
		Cookies: []session.Cookie{
			{Name: "adm", Value: "ADM_SECRET", Domain: "example.com", Path: "/admin"},
		},
		CapturedAt: now,
	}
	if h, err := session.CookieHeader(pathSess, "https://example.com/admin/panel"); err != nil || h != "adm=ADM_SECRET" {
		t.Errorf("path /admin/panel = %q (err=%v), want adm=ADM_SECRET", h, err)
	}
	for _, p := range []string{"https://example.com/public", "https://example.com/administrator"} {
		if h, err := session.CookieHeader(pathSess, p); err != nil || strings.Contains(h, "ADM_SECRET") {
			t.Errorf("path %s leaked /admin cookie: %q (err=%v)", p, h, err)
		}
	}
}
