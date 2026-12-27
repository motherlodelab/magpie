package loopback

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
)

// addr is a stand-in LocalAddrContextKey value (what net/http stores).
func addr(s string) net.Addr {
	a, err := net.ResolveTCPAddr("tcp", s)
	if err != nil {
		panic(err)
	}
	return a
}

var okHandler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok")) //nolint:errcheck // fixed body
})

// do builds a request and runs it through h; mutate may return a
// modified copy (WithContext, Host, headers).
func do(t *testing.T, h http.Handler, method, target string, mutate func(*http.Request) *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, nil)
	if mutate != nil {
		req = mutate(req)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestIsLoopbackHost(t *testing.T) {
	t.Parallel()
	cases := map[string]bool{
		"localhost": true, "LOCALHOST": true, "Localhost": true,
		"127.0.0.1": true, "127.5.4.3": true, "::1": true, "[::1]": false, // brackets are hostname()'s job, not this function's (verbatim from cli)
		"": false, "0.0.0.0": false, "192.168.1.10": false, "evil.example": false,
		"127.0.0.1:8080": false, "localhost:8080": false, "[::1]:8080": false,
		"::": false, "localhost.": false,
	}
	for host, want := range cases {
		if got := IsLoopbackHost(host); got != want {
			t.Errorf("IsLoopbackHost(%q) = %v, want %v", host, got, want)
		}
	}
}

func TestOriginGuard(t *testing.T) {
	t.Parallel()
	h := OriginGuard([]string{"https://app.internal"})(okHandler)
	cases := []struct {
		name    string
		origins []string
		want    int
	}{
		{"no origin", nil, 200},
		{"loopback ipv4", []string{"http://127.0.0.1:3000"}, 200},
		{"loopback localhost", []string{"http://localhost:5173"}, 200},
		{"loopback ipv6", []string{"http://[::1]:4000"}, 200},
		{"allowed", []string{"https://app.internal"}, 200},
		{"foreign with bearer", []string{"https://evil.example"}, 403},
		{"other non-allowed", []string{"https://other.example"}, 403},
		{"null", []string{"null"}, 403},
		{"userinfo loopback", []string{"http://evil.com@localhost/path?q=1"}, 403},
		{"loopback with path", []string{"http://localhost:3000/path"}, 403},
		{"loopback with query", []string{"http://localhost:3000?q=1"}, 403},
		{"loopback with fragment", []string{"http://localhost:3000#frag"}, 403},
		{"no scheme", []string{"http:localhost"}, 403},
		{"empty origin", []string{""}, 403},
		{"empty then evil", []string{"", "https://evil.example"}, 403},
		{"loopback then evil", []string{"http://localhost:3000", "https://evil.example"}, 403},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := do(t, h, http.MethodPost, "/", func(r *http.Request) *http.Request {
				for _, o := range tc.origins {
					r.Header.Add("Origin", o)
				}
				return r
			})
			if rec.Code != tc.want {
				t.Errorf("status = %d, want %d (body %q)", rec.Code, tc.want, rec.Body.String())
			}
			if tc.want == 403 && rec.Body.String() != "forbidden origin\n" {
				t.Errorf("403 body = %q, want the exact cli text", rec.Body.String())
			}
		})
	}
}

func TestHostGuard(t *testing.T) {
	t.Parallel()
	h := HostGuard(okHandler)
	cases := []struct {
		name, local, host string
		want              int
	}{
		// Loopback arrivals: the Host must be loopback too (DNS rebinding).
		{"loopback arrival, ipv4 host", "127.0.0.1:8080", "127.0.0.1:8080", 200},
		{"loopback arrival, ipv4 host no port", "127.0.0.1:8080", "127.0.0.1", 200},
		{"loopback arrival, localhost host", "127.0.0.1:8080", "localhost:3000", 200},
		{"loopback arrival, ipv6 host", "127.0.0.1:8080", "[::1]:8080", 200},
		{"loopback arrival, evil host", "127.0.0.1:8080", "evil.example:8080", 403},
		{"loopback arrival, lan host", "127.0.0.1:8080", "192.168.1.10:8080", 403},
		{"loopback arrival, empty host", "127.0.0.1:8080", "", 403},
		{"ipv6 loopback arrival, evil host", "[::1]:8080", "evil.example", 403},
		// Non-loopback arrivals keep their LAN Hosts (a token-protected 0.0.0.0 bind) — vacuity guard.
		{"lan arrival, lan host", "192.168.1.10:8080", "192.168.1.10:8080", 200},
		{"lan arrival, evil host", "192.168.1.10:8080", "evil.example:8080", 200},
		{"lan arrival, loopback host", "192.168.1.10:8080", "127.0.0.1:8080", 200},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := do(t, h, http.MethodGet, "/", func(r *http.Request) *http.Request {
				r.Host = tc.host
				return r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, addr(tc.local)))
			})
			if rec.Code != tc.want {
				t.Errorf("status = %d, want %d (body %q)", rec.Code, tc.want, rec.Body.String())
			}
			if tc.want == 403 && !strings.Contains(rec.Body.String(), tc.host) {
				t.Errorf("403 body %q must name the refused Host", rec.Body.String())
			}
		})
	}
	// No local address in the context (a non-TLS in-process handler): pass.
	if rec := do(t, h, http.MethodGet, "/", func(r *http.Request) *http.Request {
		r.Host = "evil.example"
		return r
	}); rec.Code != 200 {
		t.Errorf("without a local addr the guard must not fire, got %d", rec.Code)
	}
}

// The guard chain serve composes: Host first, then Origin, then the
// handler. A request failing both is refused by the Host check.
func TestChain(t *testing.T) {
	t.Parallel()
	h := HostGuard(OriginGuard(nil)(okHandler))
	rec := do(t, h, http.MethodGet, "/", func(r *http.Request) *http.Request {
		r.Host = "evil.example:8080"
		r.Header.Set("Origin", "https://evil.example")
		return r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, addr("127.0.0.1:8080")))
	})
	if rec.Code != 403 || !strings.Contains(rec.Body.String(), `forbidden host "evil.example:8080"`) {
		t.Errorf("chain = %d %q; want the Host refusal (403 naming Host)", rec.Code, rec.Body.String())
	}
	rec = do(t, h, http.MethodGet, "/", func(r *http.Request) *http.Request {
		r.Host = "127.0.0.1:8080"
		r.Header.Set("Origin", "https://evil.example")
		return r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, addr("127.0.0.1:8080")))
	})
	if rec.Code != 403 || rec.Body.String() != "forbidden origin\n" {
		t.Errorf("chain = %d %q; want the Origin refusal", rec.Code, rec.Body.String())
	}
	rec = do(t, h, http.MethodGet, "/", func(r *http.Request) *http.Request {
		r.Host = "localhost:8080"
		return r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, addr("127.0.0.1:8080")))
	})
	if rec.Code != 200 {
		t.Errorf("chain on a clean loopback request = %d, want 200", rec.Code)
	}
}

// The desktop imports this package for its own mux (task-log H1-T20): it
// must stay a leaf — no magpie dependency, stdlib only.
func TestLoopback_ImportsNoMagpie(t *testing.T) {
	t.Parallel()
	out, err := exec.Command("go", "list", "-deps", ".").Output()
	if err != nil {
		t.Fatalf("go list -deps: %v", err)
	}
	var bad []string
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "github.com/motherlodelab/magpie") && !strings.HasSuffix(line, "/loopback") {
			bad = append(bad, line)
		}
	}
	if len(bad) > 0 {
		t.Fatalf("loopback must import no magpie package; found %v", bad)
	}
}
