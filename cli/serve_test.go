package cli

import (
	"bytes"
	"context"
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

	magpiemcp "github.com/motherlodelab/magpie/mcp"
)

func TestValidateServeBind(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		addr     string
		token    string
		wantCode int
	}{
		{"loopback ipv4 no token", "127.0.0.1:8080", "", 0},
		{"loopback localhost no token", "localhost:8080", "", 0},
		{"loopback ipv6 no token", "[::1]:8080", "", 0},
		{"wildcard empty host no token", ":8080", "", 2},
		{"wildcard 0.0.0.0 no token", "0.0.0.0:8080", "", 2},
		{"wildcard ipv6 no token", "[::]:8080", "", 2},
		{"lan ip no token", "192.168.1.10:8080", "", 2},
		{"wildcard empty host with token", ":8080", "secret-tok", 0},
		{"wildcard 0.0.0.0 with token", "0.0.0.0:8080", "secret-tok", 0},
		{"lan ip with token", "192.168.1.10:8080", "secret-tok", 0},
		{"malformed addr", "not-a-host-port", "secret-tok", 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := validateServeBind(tc.addr, tc.token)
			if got := codeOf(err); got != tc.wantCode {
				t.Fatalf("validateServeBind(%q, %q) code = %d (err=%v), want %d", tc.addr, tc.token, got, err, tc.wantCode)
			}
			if tc.wantCode == 2 && tc.token == "" && strings.Contains(tc.addr, ":") {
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
