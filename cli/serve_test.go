package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/motherlodelab/magpie/api"
	"github.com/motherlodelab/magpie/jobs"
	magpiemcp "github.com/motherlodelab/magpie/mcp"
	"github.com/motherlodelab/magpie/scrape"
	"github.com/motherlodelab/magpie/store"
)

func newServeHTTPHandler(srv *mcp.Server, token string, allowOrigins []string) http.Handler {
	return buildServeHTTPHandler(serveHTTPDeps{mcp: srv, token: token, origins: allowOrigins})
}

func TestValidateServeBind(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name          string
		addr          string
		token         string
		wantCode      int
		wantTokenHint bool
	}{
		{"loopback ipv4 no token", "127.0.0.1:8080", "", 0, false},
		{"loopback localhost no token", "localhost:8080", "", 0, false},
		{"loopback uppercase LOCALHOST no token", "LOCALHOST:8080", "", 0, false},
		{"loopback ipv6 no token", "[::1]:8080", "", 0, false},
		{"ipv6 zone id no token fails closed", "[::1%lo]:8080", "", 2, true},
		{"ipv6 zone id with token", "[::1%lo]:8080", "secret-tok", 0, false},
		{"empty port no token", "127.0.0.1:", "", 2, false},
		{"empty port with token", "127.0.0.1:", "secret-tok", 2, false},
		{"wildcard empty host no token", ":8080", "", 2, true},
		{"wildcard 0.0.0.0 no token", "0.0.0.0:8080", "", 2, true},
		{"wildcard ipv6 no token", "[::]:8080", "", 2, true},
		{"lan ip no token", "192.168.1.10:8080", "", 2, true},
		{"wildcard empty host with token", ":8080", "secret-tok", 0, false},
		{"wildcard 0.0.0.0 with token", "0.0.0.0:8080", "secret-tok", 0, false},
		{"lan ip with token", "192.168.1.10:8080", "secret-tok", 0, false},
		{"malformed addr", "not-a-host-port", "secret-tok", 2, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := validateServeBind(tc.addr, tc.token)
			if got := codeOf(err); got != tc.wantCode {
				t.Fatalf("validateServeBind(%q, %q) code = %d (err=%v), want %d", tc.addr, tc.token, got, err, tc.wantCode)
			}
			if tc.wantTokenHint {
				msg := err.Error()
				if !strings.Contains(msg, "MAGPIE_SERVE_TOKEN") || !strings.Contains(msg, "--token-file") {
					t.Errorf("error %q must mention both MAGPIE_SERVE_TOKEN and --token-file", msg)
				}
			}
		})
	}
}

func TestServeHTTP_AuthAndOrigin(t *testing.T) {
	t.Parallel()
	srv := magpiemcp.NewServer(magpiemcp.Deps{})
	const tok = "test-serve-token-123"
	ts := httptest.NewServer(newServeHTTPHandler(srv, tok, []string{"https://app.internal"}))
	t.Cleanup(ts.Close)

	initBody := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"test","version":"1.0"}}}`

	doMCP := func(path, authHeader, origin string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, ts.URL+path, strings.NewReader(initBody))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if authHeader != "" {
			req.Header.Set("Authorization", authHeader)
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := resp.Body.Close(); err != nil {
				t.Errorf("close body: %v", err)
			}
		})
		return resp
	}

	// Unauthenticated /healthz -> 200 text/plain ok.
	hresp, err := ts.Client().Get(ts.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := hresp.Body.Close(); err != nil {
			t.Errorf("close healthz body: %v", err)
		}
	}()
	hbody, err := io.ReadAll(hresp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if hresp.StatusCode != http.StatusOK || string(hbody) != "ok" {
		t.Errorf("GET /healthz = %d %q, want 200 \"ok\"", hresp.StatusCode, string(hbody))
	}
	if ct := hresp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("GET /healthz Content-Type = %q, want text/plain", ct)
	}

	// Missing Authorization -> 401.
	if resp := doMCP("/mcp", "", ""); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("no auth status = %d, want 401", resp.StatusCode)
	}
	// Wrong Bearer -> 401.
	if resp := doMCP("/mcp", "Bearer wrong", ""); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("wrong bearer status = %d, want 401", resp.StatusCode)
	}
	// Valid Bearer, no Origin -> 200 on both /mcp and /.
	for _, p := range []string{"/mcp", "/"} {
		if resp := doMCP(p, "Bearer "+tok, ""); resp.StatusCode != http.StatusOK {
			b, rerr := io.ReadAll(resp.Body)
			t.Errorf("POST %s valid bearer status = %d body=%q (read err=%v), want 200", p, resp.StatusCode, string(b), rerr)
		}
	}
	// Foreign Origin even with valid Bearer -> 403.
	if resp := doMCP("/mcp", "Bearer "+tok, "https://evil.example"); resp.StatusCode != http.StatusForbidden {
		t.Errorf("foreign origin status = %d, want 403", resp.StatusCode)
	}
	// Loopback Origins with valid Bearer -> 200.
	for _, origin := range []string{"http://127.0.0.1:3000", "http://localhost:5173", "http://[::1]:4000"} {
		if resp := doMCP("/mcp", "Bearer "+tok, origin); resp.StatusCode != http.StatusOK {
			t.Errorf("loopback origin %q status = %d, want 200", origin, resp.StatusCode)
		}
	}
	// Explicitly allowed Origin -> 200; other origin -> 403.
	if resp := doMCP("/mcp", "Bearer "+tok, "https://app.internal"); resp.StatusCode != http.StatusOK {
		t.Errorf("allowed origin status = %d, want 200", resp.StatusCode)
	}
	if resp := doMCP("/mcp", "Bearer "+tok, "https://other.example"); resp.StatusCode != http.StatusForbidden {
		t.Errorf("other non-allowed origin status = %d, want 403", resp.StatusCode)
	}

	// Origin: null, malformed/userinfo/path/query/fragment loopback origins -> 403.
	for _, badOrigin := range []string{
		"null",
		"http://evil.com@localhost/path?q=1",
		"http://localhost:3000/path",
		"http://localhost:3000?q=1",
		"http://localhost:3000#frag",
		"http:localhost",
	} {
		if resp := doMCP("/mcp", "Bearer "+tok, badOrigin); resp.StatusCode != http.StatusForbidden {
			t.Errorf("bad origin %q status = %d, want 403", badOrigin, resp.StatusCode)
		}
	}

	// Empty Origin header and multiple Origin headers -> 403.
	for _, tc := range []struct {
		name    string
		origins []string
	}{
		{"empty_origin", []string{""}},
		{"empty_then_evil", []string{"", "https://evil.example"}},
		{"loopback_then_evil", []string{"http://localhost:3000", "https://evil.example"}},
	} {
		req, err := http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(initBody))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Authorization", "Bearer "+tok)
		for _, o := range tc.origins {
			req.Header.Add("Origin", o)
		}
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if err := resp.Body.Close(); err != nil {
			t.Errorf("close body: %v", err)
		}
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s (%v) status = %d, want 403", tc.name, tc.origins, resp.StatusCode)
		}
	}

	// DNS rebinding protection: non-localhost Host header arriving over loopback -> 403.
	reqRebind, err := http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(initBody))
	if err != nil {
		t.Fatal(err)
	}
	reqRebind.Host = "evil.example:8080"
	reqRebind.Header.Set("Content-Type", "application/json")
	reqRebind.Header.Set("Accept", "application/json, text/event-stream")
	reqRebind.Header.Set("Authorization", "Bearer "+tok)
	respRebind, err := ts.Client().Do(reqRebind)
	if err != nil {
		t.Fatal(err)
	}
	if err := respRebind.Body.Close(); err != nil {
		t.Errorf("close body: %v", err)
	}
	if respRebind.StatusCode != http.StatusForbidden {
		t.Errorf("DNS rebinding Host=evil.example:8080 status = %d, want 403", respRebind.StatusCode)
	}

	// Tokenless (loopback) server still enforces Origin guard while allowing unauthenticated MCP.
	tsOpen := httptest.NewServer(newServeHTTPHandler(srv, "", nil))
	t.Cleanup(tsOpen.Close)
	reqOpen, err := http.NewRequest(http.MethodPost, tsOpen.URL+"/mcp", strings.NewReader(initBody))
	if err != nil {
		t.Fatal(err)
	}
	reqOpen.Header.Set("Content-Type", "application/json")
	reqOpen.Header.Set("Accept", "application/json, text/event-stream")
	respOpen, err := tsOpen.Client().Do(reqOpen)
	if err != nil {
		t.Fatal(err)
	}
	if err := respOpen.Body.Close(); err != nil {
		t.Errorf("close body: %v", err)
	}
	if respOpen.StatusCode != http.StatusOK {
		t.Errorf("tokenless MCP without Origin status = %d, want 200", respOpen.StatusCode)
	}
	reqEvil, err := http.NewRequest(http.MethodPost, tsOpen.URL+"/mcp", strings.NewReader(initBody))
	if err != nil {
		t.Fatal(err)
	}
	reqEvil.Header.Set("Content-Type", "application/json")
	reqEvil.Header.Set("Accept", "application/json, text/event-stream")
	reqEvil.Header.Set("Origin", "https://evil.example")
	respEvil, err := tsOpen.Client().Do(reqEvil)
	if err != nil {
		t.Fatal(err)
	}
	if err := respEvil.Body.Close(); err != nil {
		t.Errorf("close body: %v", err)
	}
	if respEvil.StatusCode != http.StatusForbidden {
		t.Errorf("tokenless MCP foreign Origin status = %d, want 403", respEvil.StatusCode)
	}
}

func TestRunServe_NonLoopbackNoTokenExit2(t *testing.T) {
	testEnv(t, "cache.db")
	t.Setenv("MAGPIE_SERVE_TOKEN", "")
	t.Cleanup(resetGlobals)
	resetGlobals()

	err := runServe(t.Context(), serveOptions{Transport: "http", Addr: "0.0.0.0:8080"})
	if codeOf(err) != 2 {
		t.Fatalf("runServe(0.0.0.0:8080, no token) code = %d (err=%v), want 2", codeOf(err), err)
	}
}

func TestServeTokenFile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("MAGPIE_SERVE_TOKEN", "from-env")

	// Env fallback when no token-file given.
	var errBuf bytes.Buffer
	tok, err := resolveServeToken("", &errBuf)
	if err != nil || tok != "from-env" {
		t.Fatalf("env fallback = %q, %v; want from-env", tok, err)
	}

	// Valid 0600 file overrides env, trims whitespace, emits no warning.
	f600 := filepath.Join(dir, "tok600")
	if err := os.WriteFile(f600, []byte("  file-secret\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	errBuf.Reset()
	tok, err = resolveServeToken(f600, &errBuf)
	if err != nil || tok != "file-secret" {
		t.Fatalf("0600 file = %q, %v; want file-secret", tok, err)
	}
	if errBuf.Len() != 0 {
		t.Errorf("0600 file unexpected warning: %q", errBuf.String())
	}

	// 0644 file succeeds with stderr warning on non-Windows.
	if runtime.GOOS != "windows" {
		f644 := filepath.Join(dir, "tok644")
		if err := os.WriteFile(f644, []byte("loose-secret\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(f644, 0o644); err != nil {
			t.Fatal(err)
		}
		errBuf.Reset()
		tok, err = resolveServeToken(f644, &errBuf)
		if err != nil || tok != "loose-secret" {
			t.Fatalf("0644 file = %q, %v; want loose-secret", tok, err)
		}
		if !strings.Contains(errBuf.String(), "warning") {
			t.Errorf("0644 file expected stderr warning, got %q", errBuf.String())
		}
	}

	// Empty file fails exit 2.
	fEmpty := filepath.Join(dir, "empty")
	if err := os.WriteFile(fEmpty, []byte("   \n\t "), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveServeToken(fEmpty, &errBuf); codeOf(err) != 2 {
		t.Errorf("empty file code = %d (err=%v), want 2", codeOf(err), err)
	}

	// Missing file fails exit 2.
	if _, err := resolveServeToken(filepath.Join(dir, "missing"), &errBuf); codeOf(err) != 2 {
		t.Errorf("missing file code = %d (err=%v), want 2", codeOf(err), err)
	}

	// Directory fails exit 2.
	if _, err := resolveServeToken(dir, &errBuf); codeOf(err) != 2 {
		t.Errorf("directory token-file code = %d (err=%v), want 2", codeOf(err), err)
	}

	// Oversized file (>64 KiB) fails exit 2.
	fBig := filepath.Join(dir, "big")
	if err := os.WriteFile(fBig, bytes.Repeat([]byte("a"), 64*1024+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveServeToken(fBig, &errBuf); codeOf(err) != 2 {
		t.Errorf("oversized file code = %d (err=%v), want 2", codeOf(err), err)
	}
}

func TestServe_NoBareTokenFlag(t *testing.T) {
	t.Parallel()
	cmd := newServeCmd()
	if cmd.Flags().Lookup("token") != nil {
		t.Fatal("serve must NOT expose a bare --token flag (leaks via ps/history)")
	}
	if cmd.Flags().Lookup("token-file") == nil {
		t.Fatal("serve missing --token-file flag")
	}
	if cmd.Flags().Lookup("allow-origin") == nil {
		t.Fatal("serve missing --allow-origin flag")
	}
}

func TestServeHTTP_GracefulShutdown(t *testing.T) {
	t.Parallel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := magpiemcp.NewServer(magpiemcp.Deps{})
	httpSrv := &http.Server{
		Addr:              ln.Addr().String(),
		Handler:           newServeHTTPHandler(srv, "", nil),
		ReadHeaderTimeout: 10 * time.Second,
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- serveHTTP(ctx, httpSrv, ln)
	}()

	resp, err := http.Get("http://" + ln.Addr().String() + "/healthz")
	if err != nil {
		cancel()
		t.Fatalf("GET /healthz: %v", err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Errorf("close healthz body: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		cancel()
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serveHTTP shutdown err = %v, want nil", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("serveHTTP did not shut down after context cancellation")
	}
}

// --- serve --api (H1-T09) ---------------------------------------------------

// apiFixture is a scrape target the guard matrix can hit for a real 200:
// a file:// page (test binaries allow file://), cleaned without a browser.
func apiFixtureURL(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "page.html")
	if err := os.WriteFile(p, []byte(crawlPageHTML()), 0o644); err != nil {
		t.Fatal(err)
	}
	return "file://" + p
}

// apiHandler stands up the full --api handler on a real loopback
// listener (so the Host guard sees a loopback arrival, as in production):
// real guard, real registry on a temp DB, the api server with the given
// compat mode.
func apiHandler(t *testing.T, token string, origins []string, compat string) *httptest.Server {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "api.db"))
	if err != nil {
		t.Fatal(err)
	}
	reg, err := jobs.Open(jobs.Options{DB: db, MaxConcurrent: 1, Base: t.Context()})
	if err != nil {
		t.Fatal(err)
	}
	deps := scrape.Deps{DB: db}
	srv := magpiemcp.NewServer(magpiemcp.Deps{DB: db, ScrapeDeps: deps})
	apiSrv := api.New(api.Deps{DB: db, ScrapeDeps: deps, Jobs: reg, Compat: compat, Version: "test", SchemaDir: t.TempDir()})
	ts := httptest.NewServer(buildServeHTTPHandler(serveHTTPDeps{mcp: srv, token: token, origins: origins, api: apiSrv}))
	t.Cleanup(func() {
		ts.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = reg.Close(ctx) //nolint:errcheck // test teardown
		_ = db.Close()     //nolint:errcheck // test teardown
	})
	return ts
}

type apiResp struct {
	status int
	body   string
	hdr    http.Header
}

// apiDo sends a real request to the loopback listener; host overrides the
// Host header (the DNS-rebinding shape: a loopback arrival naming a
// foreign Host).
func apiDo(t *testing.T, ts *httptest.Server, method, path, token, origin, host, body string) apiResp {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, ts.URL+path, rd)
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if host != "" {
		req.Host = host
	}
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }() //nolint:errcheck // read-only
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return apiResp{status: resp.StatusCode, body: string(b), hdr: resp.Header}
}

func TestServe_APIGuardMatrix(t *testing.T) {
	const tok = "test-serve-token-123"
	target := apiFixtureURL(t)
	h := apiHandler(t, tok, []string{"https://app.internal"}, "firecrawl")
	scrapeBody := `{"url":"` + target + `"}`
	scrapeV2 := `{"url":"` + target + `","formats":["markdown"]}`
	// Each guarded path with the request that reaches its handler.
	guarded := []struct{ path, body string }{
		{"/api/v1/scrape", scrapeBody},
		{"/v2/scrape", scrapeV2},
	}
	for _, g := range guarded {
		// Missing / wrong Bearer → 401.
		if r := apiDo(t, h, http.MethodPost, g.path, "", "", "", g.body); r.status != http.StatusUnauthorized {
			t.Errorf("POST %s no bearer = %d, want 401", g.path, r.status)
		}
		if r := apiDo(t, h, http.MethodPost, g.path, "wrong", "", "", g.body); r.status != http.StatusUnauthorized {
			t.Errorf("POST %s wrong bearer = %d, want 401", g.path, r.status)
		}
		// Empty Bearer with a token configured → 401 (never a tokenless pass).
		if r := apiDo(t, h, http.MethodPost, g.path, " ", "", "", g.body); r.status != http.StatusUnauthorized {
			t.Errorf("POST %s empty bearer = %d, want 401", g.path, r.status)
		}
		// Valid Bearer → the handler's own 200.
		if r := apiDo(t, h, http.MethodPost, g.path, tok, "", "", g.body); r.status != http.StatusOK {
			t.Errorf("POST %s valid bearer = %d, want 200 (body %s)", g.path, r.status, r.body)
		}
		// Foreign Origin even with a valid Bearer → 403; loopback / allowed → 200.
		if r := apiDo(t, h, http.MethodPost, g.path, tok, "https://evil.example", "", g.body); r.status != http.StatusForbidden {
			t.Errorf("POST %s foreign origin = %d, want 403", g.path, r.status)
		}
		for _, origin := range []string{"http://127.0.0.1:3000", "http://localhost:5173", "https://app.internal"} {
			if r := apiDo(t, h, http.MethodPost, g.path, tok, origin, "", g.body); r.status != http.StatusOK {
				t.Errorf("POST %s origin %s = %d, want 200", g.path, origin, r.status)
			}
		}
		// DNS rebinding: a non-loopback Host on a loopback arrival → 403, with or without a token.
		for _, tk := range []string{"", tok} {
			if r := apiDo(t, h, http.MethodPost, g.path, tk, "", "evil.example:8080", g.body); r.status != http.StatusForbidden {
				t.Errorf("POST %s Host=evil.example:8080 (token=%t) = %d, want 403", g.path, tk != "", r.status)
			}
		}
		if r := apiDo(t, h, http.MethodPost, g.path, tok, "", "127.0.0.1:8080", g.body); r.status != http.StatusOK {
			t.Errorf("POST %s loopback Host = %d, want 200", g.path, r.status)
		}
	}
	// The bare, unauthenticated handlers get the same Host check.
	for _, p := range []string{"/healthz", "/openapi.json"} {
		if r := apiDo(t, h, http.MethodGet, p, "", "", "evil.example:8080", ""); r.status != http.StatusForbidden {
			t.Errorf("GET %s Host=evil.example:8080 = %d, want 403", p, r.status)
		}
		if r := apiDo(t, h, http.MethodGet, p, tok, "", "evil.example:8080", ""); r.status != http.StatusForbidden {
			t.Errorf("GET %s Host=evil.example:8080 with token = %d, want 403", p, r.status)
		}
		if r := apiDo(t, h, http.MethodGet, p, "", "", "localhost:8080", ""); r.status != http.StatusOK {
			t.Errorf("GET %s loopback Host = %d, want 200", p, r.status)
		}
	}
	// Tokenless (loopback) bind: the guard passes, Origin still enforced.
	open := apiHandler(t, "", nil, "")
	if r := apiDo(t, h, http.MethodPost, "/api/v1/scrape", "", "", "", scrapeBody); r.status != http.StatusUnauthorized {
		t.Errorf("token-required bind without token = %d, want 401", r.status)
	}
	if r := apiDo(t, open, http.MethodPost, "/api/v1/scrape", "", "", "", scrapeBody); r.status != http.StatusOK {
		t.Errorf("tokenless bind = %d %s, want 200", r.status, r.body)
	}
	if r := apiDo(t, open, http.MethodPost, "/api/v1/scrape", "", "https://evil.example", "", scrapeBody); r.status != http.StatusForbidden {
		t.Errorf("tokenless bind foreign origin = %d, want 403", r.status)
	}
	// Without --compat, /v2/* is not mounted: the / MCP alias answers, never the API.
	if r := apiDo(t, open, http.MethodPost, "/v2/scrape", "", "", "", scrapeV2); r.status < 400 || r.status == 422 || strings.Contains(r.body, `"success"`) {
		t.Errorf("POST /v2/scrape without --compat = %d %q, want the MCP alias's 4xx", r.status, r.body)
	}
	// Unlisted /api/v1 path → the API's own 404 envelope (the /api/v1/ subtree wins over /).
	if r := apiDo(t, open, http.MethodGet, "/api/v1/nope", "", "", "", ""); r.status != http.StatusNotFound || !strings.Contains(r.body, `"not_found"`) {
		t.Errorf("GET /api/v1/nope = %d %q, want 404 {not_found}", r.status, r.body)
	}
}

func TestServe_OpenAPIAndHealthzUnauthenticated(t *testing.T) {
	const tok = "test-serve-token-123"
	h := apiHandler(t, tok, nil, "")
	for _, p := range []string{"/healthz", "/openapi.json"} {
		r := apiDo(t, h, http.MethodGet, p, "", "", "", "")
		if r.status != http.StatusOK {
			t.Errorf("GET %s without token on a token-required bind = %d, want 200 (accepted, D2)", p, r.status)
		}
		if strings.Contains(r.body, tok) {
			t.Errorf("GET %s leaks the token", p)
		}
	}
	if r := apiDo(t, h, http.MethodGet, "/healthz", "", "", "", ""); r.body != "ok" {
		t.Errorf("GET /healthz = %q, want ok", r.body)
	}
	doc := apiDo(t, h, http.MethodGet, "/openapi.json", "", "", "", "")
	var v map[string]any
	if err := json.Unmarshal([]byte(doc.body), &v); err != nil {
		t.Fatalf("openapi.json: %v", err)
	}
	if v["openapi"] != "3.1.0" {
		t.Errorf("openapi = %v, want 3.1.0", v["openapi"])
	}
	if !strings.HasPrefix(doc.hdr.Get("Content-Type"), "application/json") {
		t.Errorf("openapi.json Content-Type = %q", doc.hdr.Get("Content-Type"))
	}
	// Only info.version is disclosed — no keys, no config paths.
	for _, secret := range []string{tok, "api_key", "/home/"} {
		if strings.Contains(doc.body, secret) {
			t.Errorf("openapi.json contains %q", secret)
		}
	}
}

func TestServe_NoAPIFlag_Unmounted(t *testing.T) {
	srv := magpiemcp.NewServer(magpiemcp.Deps{})
	ts := httptest.NewServer(newServeHTTPHandler(srv, "", nil))
	t.Cleanup(ts.Close)
	h := ts
	// GET on an API path: the / MCP alias answers 405 — never the API.
	if r := apiDo(t, h, http.MethodGet, "/api/v1/scrape", "", "", "", ""); r.status != http.StatusMethodNotAllowed || strings.Contains(r.body, `"error"`) {
		t.Errorf("GET /api/v1/scrape without --api = %d %q, want the MCP alias's 405", r.status, r.body)
	}
	if r := apiDo(t, h, http.MethodGet, "/openapi.json", "", "", "", ""); r.status != http.StatusMethodNotAllowed {
		t.Errorf("GET /openapi.json without --api = %d, want 405 (not mounted)", r.status)
	}
	// A non-MCP JSON POST: 415/400 from the alias, no API envelope.
	for _, p := range []string{"/v2/scrape", "/api/v1/scrape"} {
		r := apiDo(t, h, http.MethodPost, p, "", "", "", `{"url":"https://x"}`)
		if r.status != http.StatusUnsupportedMediaType && r.status != http.StatusBadRequest {
			t.Errorf("POST %s without --api = %d %q, want the MCP alias's 415/400", p, r.status, r.body)
		}
		if strings.Contains(r.body, `"error":{"code"`) || strings.Contains(r.body, `"success"`) {
			t.Errorf("POST %s answered with an API envelope: %q", p, r.body)
		}
	}
	// Flag validation, pre-I/O.
	t.Run("compat without api", func(t *testing.T) {
		testEnv(t, "cache.db")
		t.Cleanup(resetGlobals)
		resetGlobals()
		err := runServe(t.Context(), serveOptions{Transport: "http", Compat: "firecrawl"})
		if codeOf(err) != 2 || !strings.Contains(err.Error(), "--compat requires --api") {
			t.Errorf("compat without --api = %d %v, want 2 naming the requirement", codeOf(err), err)
		}
	})
	t.Run("compat bogus", func(t *testing.T) {
		testEnv(t, "cache.db")
		t.Cleanup(resetGlobals)
		resetGlobals()
		err := runServe(t.Context(), serveOptions{Transport: "http", API: true, Compat: "bogus"})
		if codeOf(err) != 2 || !strings.Contains(err.Error(), "--compat must be firecrawl") {
			t.Errorf("compat bogus = %d %v, want 2", codeOf(err), err)
		}
	})
	t.Run("api with stdio", func(t *testing.T) {
		for _, transport := range []string{"", "stdio"} {
			testEnv(t, "cache.db")
			t.Cleanup(resetGlobals)
			resetGlobals()
			err := runServe(t.Context(), serveOptions{Transport: transport, API: true})
			if codeOf(err) != 2 || !strings.Contains(err.Error(), "serve: --api requires --transport http") {
				t.Errorf("--api with transport %q = %d %v, want 2 with the exact message", transport, codeOf(err), err)
			}
		}
	})
	// The flags exist and --compat completes.
	cmd := newServeCmd()
	for _, f := range []string{"api", "compat", "max-jobs", "healthcheck"} {
		if cmd.Flags().Lookup(f) == nil {
			t.Errorf("serve missing --%s", f)
		}
	}
}

func TestServe_Healthcheck(t *testing.T) {
	t.Run("healthy_ignores_proxy_and_stdio_config_and_zero_db", func(t *testing.T) {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/healthz" {
				http.NotFound(w, r)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok")) //nolint:errcheck // test server response
		}))
		t.Cleanup(ts.Close)

		dir := t.TempDir()
		dbPath := filepath.Join(dir, "never-created.db")
		cfgPath := filepath.Join(dir, "config.yaml")
		if err := os.WriteFile(cfgPath, []byte("serve_transport: stdio\ncache_db: "+dbPath+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("MAGPIE_CONFIG", cfgPath)
		t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
		t.Setenv("http_proxy", "http://127.0.0.1:1")
		t.Cleanup(resetGlobals)
		resetGlobals()

		addr := strings.TrimPrefix(ts.URL, "http://")
		if err := runServe(t.Context(), serveOptions{Healthcheck: true, Addr: addr}); err != nil {
			t.Fatalf("healthcheck healthy server failed: %v", err)
		}
		if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
			t.Errorf("healthcheck must not create DB at %s (stat err=%v)", dbPath, err)
		}
	})

	t.Run("normalizes_wildcards", func(t *testing.T) {
		cases := map[string]string{
			"0.0.0.0:8080": "127.0.0.1:8080",
			":8080":        "127.0.0.1:8080",
			"[::]:8080":    "[::1]:8080",
			"127.0.0.1:90": "127.0.0.1:90",
		}
		for in, want := range cases {
			got, err := normalizeHealthcheckAddr(in)
			if err != nil || got != want {
				t.Errorf("normalizeHealthcheckAddr(%q) = (%q, %v), want (%q, nil)", in, got, err, want)
			}
		}
	})

	t.Run("unhealthy_503_and_closed_port_exit_1", func(t *testing.T) {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		t.Cleanup(ts.Close)
		addr := strings.TrimPrefix(ts.URL, "http://")
		if err := runServe(t.Context(), serveOptions{Healthcheck: true, Addr: addr}); codeOf(err) != 1 {
			t.Errorf("503 healthcheck code = %d (err=%v), want 1", codeOf(err), err)
		}
		ts.Close()
		if err := runServe(t.Context(), serveOptions{Healthcheck: true, Addr: addr}); codeOf(err) != 1 {
			t.Errorf("closed port healthcheck code = %d (err=%v), want 1", codeOf(err), err)
		}
	})

	t.Run("flag_conflicts_exit_2", func(t *testing.T) {
		bad := []serveOptions{
			{Healthcheck: true, API: true},
			{Healthcheck: true, Metrics: true},
			{Healthcheck: true, Compat: "firecrawl"},
			{Healthcheck: true, Transport: "stdio"},
		}
		for _, o := range bad {
			if err := runServe(t.Context(), o); codeOf(err) != 2 {
				t.Errorf("opts %+v: code = %d (err=%v), want 2", o, codeOf(err), err)
			}
		}
	})
}

func TestServe_TokenFileSecretsWarningException(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("posix file mode warning only")
	}
	if !isContainerSecretPath("/run/secrets/magpie_token") {
		t.Errorf("expected /run/secrets/magpie_token to be recognized as container secret path")
	}
	if isContainerSecretPath("/run/secrets/../etc/passwd") {
		t.Errorf("path traversal must not match /run/secrets/")
	}
	if isContainerSecretPath("/tmp/magpie.token") {
		t.Errorf("regular temp path must not match /run/secrets/")
	}

	tmp := filepath.Join(t.TempDir(), "magpie.token")
	if err := os.WriteFile(tmp, []byte("super-secret-token\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(tmp, 0o644); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	tok, err := resolveServeToken(tmp, &stderr)
	if err != nil {
		t.Fatalf("resolveServeToken: %v", err)
	}
	if tok != "super-secret-token" {
		t.Errorf("tok = %q, want super-secret-token", tok)
	}
	if !strings.Contains(stderr.String(), "chmod 0600") {
		t.Errorf("expected chmod 0600 warning for world-readable regular file, got %q", stderr.String())
	}
}

func TestServe_ReverseProxyHostHeader(t *testing.T) {
	t.Parallel()
	const tok = "proxy-test-token"
	h := apiHandler(t, tok, nil, "")
	// Simulates a reverse proxy (Caddy/nginx) forwarding to 127.0.0.1:8080:
	// preserving foreign Host fails HostGuard with 403; rewriting Host to
	// 127.0.0.1:8080 succeeds with 200.
	if r := apiDo(t, h, http.MethodGet, "/healthz", "", "", "mcp.example.com", ""); r.status != http.StatusForbidden {
		t.Errorf("GET /healthz with foreign Host = %d, want 403", r.status)
	}
	if r := apiDo(t, h, http.MethodGet, "/healthz", "", "", "127.0.0.1:8080", ""); r.status != http.StatusOK {
		t.Errorf("GET /healthz with rewritten Host 127.0.0.1:8080 = %d, want 200", r.status)
	}
}
