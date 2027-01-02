//go:build browser

package fetch

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-rod/rod/lib/launcher"
)

func TestBrowser_BlockTrackers(t *testing.T) {
	var trackerHits, appHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.Host, "doubleclick.net"):
			trackerHits.Add(1)
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = w.Write([]byte("window.__ga = true;"))
		case r.URL.Path == "/app.js":
			appHits.Add(1)
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = w.Write([]byte("window.__app = true;"))
		default:
			_, port, _ := net.SplitHostPort(r.Host)
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprintf(w, `<html><body>
				<script src="http://doubleclick.net:%s/pixel.js"></script>
				<script src="http://app.example.test:%s/app.js"></script>
				<p>ok</p>
			</body></html>`, port, port)
		}
	}))
	t.Cleanup(srv.Close)

	_, port, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	pageURL := "http://app.example.test:" + port + "/"

	newRod := func() *RodFetcher {
		r := NewRodFetcher()
		r.SSRF = SSRFOptions{AllowPrivate: true}
		r.lookup = func(ctx context.Context, host string) ([]net.IP, error) {
			return []net.IP{net.ParseIP("127.0.0.1")}, nil
		}
		r.launch = func(l *launcher.Launcher) {
			l.Set("host-resolver-rules", "MAP doubleclick.net 127.0.0.1, MAP app.example.test 127.0.0.1")
		}
		t.Cleanup(func() { _ = r.Close() })
		return r
	}

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	// With BlockTrackers: true, google-analytics.com is aborted while app.js loads.
	_, err := newRod().FetchWithActions(ctx, FetchRequest{URL: pageURL, BlockTrackers: true}, nil)
	skipNoBrowser(t, err)
	if err != nil {
		t.Fatalf("FetchWithActions(BlockTrackers=true): %v", err)
	}
	if n := trackerHits.Load(); n != 0 {
		t.Fatalf("tracker hit %d times with BlockTrackers=true, want 0", n)
	}
	if n := appHits.Load(); n == 0 {
		t.Fatalf("first-party /app.js hit 0 times with BlockTrackers=true, want >= 1")
	}

	// Vacuity guard: BlockTrackers: false lets the tracker load.
	_, err = newRod().FetchWithActions(ctx, FetchRequest{URL: pageURL, BlockTrackers: false}, nil)
	if err != nil {
		t.Fatalf("FetchWithActions(BlockTrackers=false): %v", err)
	}
	if n := trackerHits.Load(); n == 0 {
		t.Fatalf("tracker hit 0 times with BlockTrackers=false — test setup did not request tracker")
	}
}

func TestBrowser_StructuredCookies(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, "<html><body><p>CK=%s</p></body></html>", r.Header.Get("Cookie"))
	}))
	t.Cleanup(srv.Close)

	_, port, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))

	r := NewRodFetcher()
	r.SSRF = SSRFOptions{AllowPrivate: true}
	r.lookup = func(ctx context.Context, host string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("127.0.0.1")}, nil
	}
	r.launch = func(l *launcher.Launcher) {
		l.Set("host-resolver-rules", "MAP sub.example.test 127.0.0.1")
	}
	t.Cleanup(func() { _ = r.Close() })

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	// Domain=.example.test and Path=/app: must be sent on sub.example.test/app,
	// and NOT sent on sub.example.test/other.
	cookies := "session=xyz; Domain=.example.test; Path=/app; SameSite=Lax; HttpOnly"
	resp, err := r.FetchWithActions(ctx, FetchRequest{
		URL:     "http://sub.example.test:" + port + "/app",
		Cookies: cookies,
	}, nil)
	skipNoBrowser(t, err)
	if err != nil {
		t.Fatalf("FetchWithActions(/app): %v", err)
	}
	if !strings.Contains(string(resp.HTML), "session=xyz") {
		t.Fatalf("/app body %q missing session=xyz", resp.HTML)
	}

	// Same browser jar, different path: /other must not receive the Path=/app cookie.
	resp2, err := r.FetchWithActions(ctx, FetchRequest{
		URL: "http://sub.example.test:" + port + "/other",
	}, nil)
	if err != nil {
		t.Fatalf("FetchWithActions(/other): %v", err)
	}
	if strings.Contains(string(resp2.HTML), "session=xyz") {
		t.Fatalf("/other body %q unexpectedly received Path=/app cookie", resp2.HTML)
	}
}
