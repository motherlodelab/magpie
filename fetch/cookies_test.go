package fetch

import (
	"testing"
	"time"

	"github.com/go-rod/rod/lib/proto"
)

func TestParseCookies_StructuredAttributes(t *testing.T) {
	t.Parallel()

	t.Run("legacy_pairs", func(t *testing.T) {
		t.Parallel()
		got := ParseCookies("https://Example.com/page", "a=1; b=2")
		if len(got) != 2 {
			t.Fatalf("len = %d, want 2: %+v", len(got), got)
		}
		if got[0].Name != "a" || got[0].Value != "1" || got[0].Domain != "example.com" || got[0].Path != "/" {
			t.Errorf("cookie[0] = %+v", got[0])
		}
		if got[1].Name != "b" || got[1].Value != "2" || got[1].Domain != "example.com" || got[1].Path != "/" {
			t.Errorf("cookie[1] = %+v", got[1])
		}
	})

	t.Run("structured_attributes_attach_to_preceding", func(t *testing.T) {
		t.Parallel()
		raw := "session=xyz; Domain=.example.com; Path=/app; SameSite=Lax; Secure; HttpOnly; theme=dark"
		got := ParseCookies("https://sub.example.com/app", raw)
		if len(got) != 2 {
			t.Fatalf("len = %d, want 2 (attributes must not become cookies): %+v", len(got), got)
		}
		c0 := got[0]
		if c0.Name != "session" || c0.Value != "xyz" {
			t.Errorf("c0 name/val = %q=%q, want session=xyz", c0.Name, c0.Value)
		}
		if c0.Domain != ".example.com" {
			t.Errorf("c0.Domain = %q, want .example.com", c0.Domain)
		}
		if c0.Path != "/app" {
			t.Errorf("c0.Path = %q, want /app", c0.Path)
		}
		if c0.SameSite != proto.NetworkCookieSameSiteLax {
			t.Errorf("c0.SameSite = %q, want Lax", c0.SameSite)
		}
		if !c0.Secure || !c0.HTTPOnly {
			t.Errorf("c0 Secure=%t HTTPOnly=%t, want both true", c0.Secure, c0.HTTPOnly)
		}

		c1 := got[1]
		if c1.Name != "theme" || c1.Value != "dark" || c1.Domain != "sub.example.com" || c1.Path != "/" {
			t.Errorf("c1 = %+v, want theme=dark on sub.example.com/", c1)
		}
		if c1.Secure || c1.HTTPOnly || c1.SameSite != "" {
			t.Errorf("c1 inherited attributes from c0: %+v", c1)
		}
	})

	t.Run("expires_and_max_age_and_case_insensitive", func(t *testing.T) {
		t.Parallel()
		raw := "tok=abc; samesite=strict; expires=Wed, 21 Oct 2037 07:28:00 GMT; sid=def; max-age=3600"
		got := ParseCookies("https://example.com/", raw)
		if len(got) != 2 {
			t.Fatalf("len = %d, want 2", len(got))
		}
		if got[0].SameSite != proto.NetworkCookieSameSiteStrict {
			t.Errorf("SameSite = %q, want Strict", got[0].SameSite)
		}
		wantExp := time.Date(2037, time.October, 21, 7, 28, 0, 0, time.UTC).Unix()
		if int64(got[0].Expires) != wantExp {
			t.Errorf("Expires = %v, want %d", got[0].Expires, wantExp)
		}
		if got[1].Expires <= 0 {
			t.Errorf("Max-Age did not set Expires: %v", got[1].Expires)
		}
	})

	t.Run("leading_attribute_ignored", func(t *testing.T) {
		t.Parallel()
		got := ParseCookies("https://example.com/", "Domain=.example.com; Secure; a=1")
		if len(got) != 1 || got[0].Name != "a" || got[0].Domain != "example.com" || got[0].Secure {
			t.Errorf("leading attributes leaked: %+v", got)
		}
	})
}
