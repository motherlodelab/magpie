//go:build browser

package fetch

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeAuthProxy starts a local HTTP proxy requiring Proxy-Authorization: Basic
// user:pass and forwarding authenticated requests to originURL.
func fakeAuthProxy(t *testing.T, user, pass, originURL string) (proxyHost string, authOK, authReject *atomic.Int32) {
	t.Helper()
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
	var okHits, rejHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Proxy-Authorization") != wantAuth {
			rejHits.Add(1)
			w.Header().Set("Proxy-Authenticate", `Basic realm="magpie-test"`)
			http.Error(w, "proxy auth required", http.StatusProxyAuthRequired)
			return
		}
		okHits.Add(1)
		target := originURL + r.URL.RequestURI()
		if strings.HasPrefix(r.URL.RequestURI(), "http://") || strings.HasPrefix(r.URL.RequestURI(), "https://") {
			target = originURL + r.URL.Path
			if r.URL.RawQuery != "" {
				target += "?" + r.URL.RawQuery
			}
		}
		req, err := http.NewRequestWithContext(r.Context(), r.Method, target, r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		client := &http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
		resp, err := client.Do(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer func() { _ = resp.Body.Close() }() //nolint:errcheck // test proxy
		for k, vals := range resp.Header {
			for _, v := range vals {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body) //nolint:errcheck // test proxy
	}))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://"), &okHits, &rejHits
}

func authProxyLookup(ctx context.Context, host string) ([]net.IP, error) {
	if host == "origin.test" {
		return []net.IP{net.ParseIP("93.184.216.34")}, nil
	}
	return net.DefaultResolver.LookupIP(ctx, "ip", host)
}

func TestBrowser_AuthProxy_ValidCreds(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html><body><h1>authenticated-proxy-ok</h1></body></html>")) //nolint:errcheck // test server
	}))
	t.Cleanup(origin.Close)

	proxyHost, okHits, _ := fakeAuthProxy(t, "alice", "s3cret", origin.URL)

	r := NewRodFetcher()
	r.Proxy = "http://alice:s3cret@" + proxyHost
	r.lookup = authProxyLookup
	t.Cleanup(func() { _ = r.Close() })

	resp, err := r.Fetch(t.Context(), FetchRequest{
		URL:     "http://origin.test/hello",
		Timeout: 20 * time.Second,
	})
	skipNoBrowser(t, err)
	if err != nil {
		t.Fatalf("Fetch via authenticated HTTP proxy failed: %v", err)
	}
	if !strings.Contains(string(resp.HTML), "authenticated-proxy-ok") {
		t.Errorf("HTML = %q, want authenticated-proxy-ok", resp.HTML)
	}
	if n := okHits.Load(); n < 1 {
		t.Errorf("authenticated proxy hits = %d, want >= 1", n)
	}
}

func TestBrowser_AuthProxy_WrongCreds(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("<html><body>should-not-reach</body></html>")) //nolint:errcheck // test server
	}))
	t.Cleanup(origin.Close)

	proxyHost, okHits, rejHits := fakeAuthProxy(t, "alice", "s3cret", origin.URL)

	r := NewRodFetcher()
	r.Proxy = "http://alice:wrongpass@" + proxyHost
	r.lookup = authProxyLookup
	t.Cleanup(func() { _ = r.Close() })

	_, err := r.Fetch(t.Context(), FetchRequest{
		URL:     "http://origin.test/hello",
		Timeout: 15 * time.Second,
	})
	skipNoBrowser(t, err)
	if !errors.Is(err, ErrProxyConfig) {
		t.Fatalf("err = %v, want ErrProxyConfig on wrong proxy credentials", err)
	}
	if strings.Contains(err.Error(), "wrongpass") || strings.Contains(err.Error(), "alice") {
		t.Errorf("error leaked proxy credentials: %v", err)
	}
	if !strings.Contains(err.Error(), proxyHost) {
		t.Errorf("err = %v, want redacted proxy host %s", err, proxyHost)
	}
	if n := okHits.Load(); n != 0 {
		t.Errorf("origin proxy okHits = %d, want 0", n)
	}
	if n := rejHits.Load(); n < 1 {
		t.Errorf("proxy rejections = %d, want >= 1", n)
	}
}

func TestBrowser_AuthProxy_WithSSRFAndBlockAssets(t *testing.T) {
	var imgHits, fontHits, secretHits atomic.Int32
	var origin *httptest.Server
	origin = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/page":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><head><style>@font-face{font-family:t;src:url(/font.woff)}body{font-family:t}</style></head><body><p>proxied-assets-guarded</p><img src="/pixel.png"></body></html>`)) //nolint:errcheck // test server
		case "/pixel.png":
			imgHits.Add(1)
			w.Header().Set("Content-Type", "image/png")
			w.WriteHeader(http.StatusOK)
		case "/font.woff":
			fontHits.Add(1)
			w.Header().Set("Content-Type", "font/woff")
			w.WriteHeader(http.StatusOK)
		case "/redirect":
			http.Redirect(w, r, origin.URL+"/secret", http.StatusFound)
		case "/secret":
			secretHits.Add(1)
			_, _ = w.Write([]byte("<html><body>internal-secret</body></html>")) //nolint:errcheck // test server
		}
	}))
	t.Cleanup(origin.Close)

	proxyHost, okHits, _ := fakeAuthProxy(t, "alice", "s3cret", origin.URL)

	r := NewRodFetcher()
	r.Proxy = "http://alice:s3cret@" + proxyHost
	r.SSRF = SSRFOptions{} // strict: loopback redirects must be refused
	r.lookup = authProxyLookup
	t.Cleanup(func() { _ = r.Close() })

	// 1. BlockAssets still blocks images and fonts on an auth-proxy render.
	resp, err := r.Fetch(t.Context(), FetchRequest{
		URL:         "http://origin.test/page",
		BlockAssets: true,
		Timeout:     20 * time.Second,
	})
	skipNoBrowser(t, err)
	if err != nil {
		t.Fatalf("Fetch with BlockAssets via auth proxy failed: %v", err)
	}
	if !strings.Contains(string(resp.HTML), "proxied-assets-guarded") {
		t.Errorf("HTML = %q, want proxied-assets-guarded", resp.HTML)
	}
	if n := imgHits.Load(); n != 0 {
		t.Errorf("image fetched %d times with BlockAssets=true", n)
	}
	if n := fontHits.Load(); n != 0 {
		t.Errorf("font fetched %d times with BlockAssets=true", n)
	}
	if n := okHits.Load(); n < 1 {
		t.Errorf("proxy okHits = %d, want >= 1", n)
	}

	// 2. SSRF redirect to loopback is still refused on the unified Fetch guard.
	_, err = r.Fetch(t.Context(), FetchRequest{
		URL:     "http://origin.test/redirect",
		Timeout: 20 * time.Second,
	})
	if !errors.Is(err, ErrPrivateAddress) {
		t.Fatalf("redirect to loopback err = %v, want ErrPrivateAddress", err)
	}
	if n := secretHits.Load(); n != 0 {
		t.Errorf("/secret hit %d times — SSRF redirect was not blocked", n)
	}
}
