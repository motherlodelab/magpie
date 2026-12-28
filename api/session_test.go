package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/motherlodelab/magpie/config"
	"github.com/motherlodelab/magpie/session"
	"github.com/zalando/go-keyring"
)

func TestAPISessions_RefusedByDefault(t *testing.T) {
	keyring.MockInit()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("MAGPIE_ALLOW_SESSIONS", "")

	_, _, _, _, ts := syncServer(t, "")
	var (
		mu      sync.Mutex
		cookies []string
	)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		cookies = append(cookies, r.Header.Get("Cookie"))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><head><title>API Auth</title></head><body><article><h1>Private</h1><p>` + strings.Repeat("Authenticated API page content. ", 15) + `</p></article></body></html>`)) //nolint:errcheck // test server
	}))
	t.Cleanup(target.Close)

	// 1. Refused by default on /scrape, /batch, and /crawl.
	for _, tc := range []struct {
		path string
		body string
	}{
		{"/api/v1/scrape", `{"url":"` + target.URL + `/","render":"static","session":"127.0.0.1"}`},
		{"/api/v1/batch", `{"urls":["` + target.URL + `/"],"render":"static","session":"127.0.0.1"}`},
		{"/api/v1/crawl", `{"url":"` + target.URL + `/","render":"static","session":"127.0.0.1"}`},
	} {
		code, body, _ := post(t, ts, tc.path, tc.body)
		if code != http.StatusBadRequest {
			t.Errorf("POST %s status = %d, want 400 (body=%s)", tc.path, code, body)
		}
		if !strings.Contains(body, "MAGPIE_ALLOW_SESSIONS=1") {
			t.Errorf("POST %s body = %s, want MAGPIE_ALLOW_SESSIONS=1", tc.path, body)
		}
	}
	mu.Lock()
	if len(cookies) != 0 {
		t.Fatalf("refused session calls made %d target requests, want 0", len(cookies))
	}
	mu.Unlock()

	// 2. Allowed when MAGPIE_ALLOW_SESSIONS=1 is set and session is saved.
	t.Setenv("MAGPIE_ALLOW_SESSIONS", "1")
	st, err := session.Open(config.DefaultConfigDir())
	if err != nil {
		t.Fatalf("session.Open: %v", err)
	}
	const sentinel = "API_SESSION_SENTINEL_8888"
	if err := st.Save(session.Session{
		Domain: "127.0.0.1",
		Cookies: []session.Cookie{
			{Name: "sid", Value: sentinel, Domain: "127.0.0.1", Path: "/"},
		},
		CapturedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("session.Save: %v", err)
	}

	code, body, _ := post(t, ts, "/api/v1/scrape", `{"url":"`+target.URL+`/","render":"static","session":"127.0.0.1"}`)
	if code != http.StatusOK {
		t.Fatalf("POST /api/v1/scrape with MAGPIE_ALLOW_SESSIONS=1: status=%d body=%s", code, body)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(cookies) != 1 || cookies[0] != "sid="+sentinel {
		t.Errorf("target Cookie = %v, want [sid=%s]", cookies, sentinel)
	}
}
