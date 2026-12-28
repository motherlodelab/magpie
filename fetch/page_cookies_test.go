package fetch

import (
	"testing"
	"time"

	"github.com/motherlodelab/magpie/session"
)

func TestBuildSessionCookieParams_HostOnlyAndSecure(t *testing.T) {
	t.Parallel()
	exp := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)

	cookies := []session.Cookie{
		{Name: "host_nodot", Value: "v1", Domain: "example.com", Path: "/", HTTPOnly: true, Expires: exp},
		{Name: "host_forced", Value: "v2", Domain: ".example.com", HostOnly: true, Path: "/app"},
		{Name: "subdomain_ok", Value: "v3", Domain: ".example.com", HostOnly: false, Path: ""},
	}

	httpsParams := buildSessionCookieParams("https://example.com/app", cookies)
	if len(httpsParams) != 3 {
		t.Fatalf("len = %d, want 3", len(httpsParams))
	}

	// Host-only (no leading dot): URL must be set and Domain empty so CDP does not widen to *.example.com.
	if httpsParams[0].URL != "https://example.com/app" || httpsParams[0].Domain != "" {
		t.Errorf("host_nodot: URL=%q Domain=%q, want URL set & Domain empty", httpsParams[0].URL, httpsParams[0].Domain)
	}
	if !httpsParams[0].Secure || !httpsParams[0].HTTPOnly {
		t.Errorf("host_nodot: Secure=%t HTTPOnly=%t, want both true", httpsParams[0].Secure, httpsParams[0].HTTPOnly)
	}

	// Host-only forced via HostOnly=true despite leading dot in Domain.
	if httpsParams[1].URL != "https://example.com/app" || httpsParams[1].Domain != "" {
		t.Errorf("host_forced: URL=%q Domain=%q, want URL set & Domain empty", httpsParams[1].URL, httpsParams[1].Domain)
	}
	if !httpsParams[1].Secure {
		t.Errorf("host_forced: Secure=%t, want true on https://", httpsParams[1].Secure)
	}

	// Explicit subdomain cookie (leading dot + HostOnly=false): Domain set, URL empty, Path defaulted to "/".
	if httpsParams[2].Domain != ".example.com" || httpsParams[2].URL != "" || httpsParams[2].Path != "/" {
		t.Errorf("subdomain_ok: Domain=%q URL=%q Path=%q, want .example.com / '' / '/'",
			httpsParams[2].Domain, httpsParams[2].URL, httpsParams[2].Path)
	}
	if !httpsParams[2].Secure {
		t.Errorf("subdomain_ok: Secure=%t, want true on https://", httpsParams[2].Secure)
	}

	// Loopback http:// target keeps Secure=false.
	httpParams := buildSessionCookieParams("http://127.0.0.1:8080/login", cookies[:1])
	if httpParams[0].Secure {
		t.Errorf("http loopback cookie got Secure=true, want false")
	}
}
