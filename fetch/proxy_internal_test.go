package fetch

// Pool internals (Phase G G.1): parsePool/strategy/cooldown/{{session}}/
// RedactProxy tables. Package fetch — the pool's unexported glue is
// where G.1's security-adjacent decisions live (parsePool redaction,
// cooldown, substitution); same justification as
// ssrf_internal_test.go/utls_internal_test.go.

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-rod/rod/lib/launcher"
	"github.com/go-rod/rod/lib/launcher/flags"
	"github.com/go-rod/rod/lib/proto"
)

func TestParsePool(t *testing.T) {
	good := []struct {
		name  string
		line  string
		check func(t *testing.T, e poolEntry)
	}{
		{"http url", "http://proxy.example:3128", func(t *testing.T, e poolEntry) {
			if e.u.Host != "proxy.example:3128" || e.u.Scheme != "http" {
				t.Errorf("u = %v", e.u)
			}
		}},
		{"https url", "https://proxy.example", func(t *testing.T, e poolEntry) {
			if e.u.Scheme != "https" {
				t.Errorf("scheme = %s", e.u.Scheme)
			}
		}},
		{"socks5 tor", "socks5://127.0.0.1:9050", func(t *testing.T, e poolEntry) {
			if e.u.Scheme != "socks5" || e.u.Host != "127.0.0.1:9050" {
				t.Errorf("u = %v", e.u)
			}
		}},
		// Drift pin: stdlib treats socks5h the same as socks5
		// (net/http/transport.go: "socks5 is treated the same as socks5h"),
		// so both parse verbatim — if the stdlib union ever narrows, this
		// row and the docs change together.
		{"socks5h verbatim", "socks5h://127.0.0.1:9050", func(t *testing.T, e poolEntry) {
			if e.u.Scheme != "socks5h" {
				t.Errorf("scheme = %s, want socks5h preserved (stdlib handles it natively)", e.u.Scheme)
			}
		}},
		{"vendor paste", "1.2.3.4:8000:user:secret", func(t *testing.T, e poolEntry) {
			if e.u.Scheme != "http" || e.u.Host != "1.2.3.4:8000" {
				t.Errorf("u = %v", e.u)
			}
			if p, _ := e.u.User.Password(); e.u.User.Username() != "user" || p != "secret" {
				t.Errorf("userinfo = %v", e.u.User)
			}
		}},
		{"session template", "http://u:{{session}}@gw.example:7000", func(t *testing.T, e poolEntry) {
			if !strings.Contains(e.raw, "{{session}}") {
				t.Errorf("raw = %q, want the template preserved", e.raw)
			}
		}},
	}
	for _, c := range good {
		t.Run(c.name, func(t *testing.T) {
			entries, err := parsePool([]byte("# comment\n\n" + c.line + "\n# trailing\n"))
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 1 {
				t.Fatalf("entries = %d, want 1 (comments/blanks skipped)", len(entries))
			}
			c.check(t, entries[0])
		})
	}
	bad := []struct{ name, line string }{
		{"ftp scheme", "ftp://p.example:3128"},
		{"no host", "http://"},
		{"too few fields", "1.2.3.4:8000"},
		{"bare host", "proxy.example"},
	}
	for _, c := range bad {
		t.Run("bad/"+c.name, func(t *testing.T) {
			if _, err := parsePool([]byte(c.line)); err == nil {
				t.Fatalf("parsePool(%q) = nil error, want loud failure", c.line)
			}
		})
	}
}

// TestParsePool_LineNumbersAndRedaction: errors name the 1-based line
// and never echo credential-bearing line content.
func TestParsePool_LineNumbersAndRedaction(t *testing.T) {
	const secret = "hunter2password"
	content := "# header comment\n\nhttp://ok.example:3128\nnonsense-line\n"
	_, err := parsePool([]byte(content))
	if err == nil {
		t.Fatal("want error")
	}
	if !strings.Contains(err.Error(), "line 4") {
		t.Errorf("err = %v, want the 1-based line number 4", err)
	}
	credErr := "http://" + secret + "@\x7f:1\n" // control char ⇒ url.Parse error; raw must never echo
	_, err = parsePool([]byte(credErr))
	if err == nil {
		t.Fatal("want error for unparseable URL line")
	}
	if strings.Contains(err.Error(), secret) {
		t.Errorf("credential %q leaked in parse error: %v", secret, err)
	}
}

// TestParsePool_EmptyFileLoud: an all-comment file must fail, not
// silently become a zero-entry pool.
func TestParsePool_EmptyFileLoud(t *testing.T) {
	for _, content := range []string{"", "# only comments\n\n", "\n\n"} {
		if _, err := parsePool([]byte(content)); err == nil {
			t.Errorf("parsePool(%q) = nil error, want loud failure", content)
		}
	}
}

func testPool(t *testing.T, lines ...string) *pool {
	t.Helper()
	p, err := buildPoolFile(t, strings.Join(lines, "\n"))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func buildPoolFile(t *testing.T, content string) (*pool, error) {
	t.Helper()
	entries, err := parsePool([]byte(content))
	if err != nil {
		return nil, err
	}
	return &pool{entries: entries, strategy: "round-robin", cooldown: 60 * time.Second, sessions: map[string]string{}}, nil
}

// TestPool_RoundRobin cycles 1→2→3→1 deterministically.
func TestPool_RoundRobin(t *testing.T) {
	p := testPool(t, "http://a:1", "http://b:2", "http://c:3")
	var got []string
	for i := 0; i < 4; i++ {
		u, _, err := p.get("target.example")
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, u.Host)
	}
	want := []string{"a:1", "b:2", "c:3", "a:1"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("cycle = %v, want %v", got, want)
		}
	}
}

// TestPool_StickyHost: the same host twice rides the same entry; five
// fixed hostnames touch more than one entry (FNV is deterministic —
// no statistics).
func TestPool_StickyHost(t *testing.T) {
	p := testPool(t, "http://a:1", "http://b:2", "http://c:3")
	p.strategy = "sticky-host"
	hosts := []string{"one.example", "two.example", "three.example", "four.example", "five.example"}
	touched := map[string]bool{}
	for _, h := range hosts {
		u1, _, err := p.get(h)
		if err != nil {
			t.Fatal(err)
		}
		u2, _, err := p.get(h)
		if err != nil {
			t.Fatal(err)
		}
		if u1.Host != u2.Host {
			t.Errorf("host %s: %s then %s — sticky must be stable", h, u1.Host, u2.Host)
		}
		touched[u1.Host] = true
	}
	if len(touched) < 2 {
		t.Errorf("5 hostnames touched %d entry, want >1 (deterministic spread)", len(touched))
	}
}

// TestPool_CooldownSkipAndRestore: a failed entry is skipped, then
// returns after the cooldown window (field set to 30ms; real clock).
func TestPool_CooldownSkipAndRestore(t *testing.T) {
	p := testPool(t, "http://dead:1", "http://alive:2")
	p.cooldown = 30 * time.Millisecond
	p.reportFailure(0)
	for i := 0; i < 3; i++ {
		u, idx, err := p.get("target.example")
		if err != nil {
			t.Fatal(err)
		}
		if u.Host != "alive:2" || idx != 1 {
			t.Fatalf("got %s (idx %d), want the alive entry only", u.Host, idx)
		}
	}
	time.Sleep(50 * time.Millisecond)
	seen := map[string]bool{}
	for i := 0; i < 4; i++ {
		u, _, err := p.get("target.example")
		if err != nil {
			t.Fatal(err)
		}
		seen[u.Host] = true
	}
	if !seen["dead:1"] {
		t.Errorf("after cooldown the failed entry never returned (got %v)", seen)
	}
}

// TestPool_AllDead_Redacted: the all-dead error lists host:port only —
// the grep belt over the redaction contract.
func TestPool_AllDead_Redacted(t *testing.T) {
	const secret = "hunter2password"
	p := testPool(t, "1.2.3.4:8000:user:"+secret, "http://5.6.7.8:3128")
	for i := range p.entries {
		p.reportFailure(i)
	}
	_, _, err := p.get("target.example")
	if err == nil {
		t.Fatal("all-dead pool must error")
	}
	if !strings.Contains(err.Error(), "1.2.3.4:8000") || !strings.Contains(err.Error(), "5.6.7.8:3128") {
		t.Errorf("err = %v, want redacted host:port endpoint list", err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Errorf("credential %q leaked in all-dead error: %v", secret, err)
	}
	if !errors.Is(err, ErrProxyConfig) {
		t.Errorf("all-dead error must wrap ErrProxyConfig: %v", err)
	}
}

// TestPool_Session: {{session}} resolves to a stable 8-hex token per
// target host; different hosts get different tokens.
func TestPool_Session(t *testing.T) {
	p := testPool(t, "http://u:{{session}}@gw.example:7000")
	u1, _, err := p.get("target-a.example")
	if err != nil {
		t.Fatal(err)
	}
	u2, _, err := p.get("target-a.example")
	if err != nil {
		t.Fatal(err)
	}
	u3, _, err := p.get("target-b.example")
	if err != nil {
		t.Fatal(err)
	}
	if u1.String() != u2.String() {
		t.Errorf("same host resolved %s then %s — session must be sticky", u1, u2)
	}
	if u3.String() == u1.String() {
		t.Errorf("different host resolved identical URL %s — token must vary per host", u1)
	}
	if u1.User.Username() != "u" {
		t.Fatalf("username = %q, want substituted template", u1.User.Username())
	}
	tok, _ := u1.User.Password()
	if len(tok) != 8 {
		t.Fatalf("token = %q, want 8 chars", tok)
	}
	for _, c := range tok {
		if !strings.ContainsRune("0123456789abcdef", c) {
			t.Errorf("token %q contains non-hex %q, want ^[0-9a-f]{8}$", tok, c)
		}
	}
}

func TestRedactProxy(t *testing.T) {
	mustURL := func(s string) *url.URL {
		t.Helper()
		u, err := url.Parse(s)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	cases := []struct {
		in   *url.URL
		want string
	}{
		{mustURL("http://user:pass@1.2.3.4:8080"), "1.2.3.4:8080"},
		{mustURL("socks5://u:p@127.0.0.1:9050"), "127.0.0.1:9050"},
		{mustURL("http://plain.example:3128"), "plain.example:3128"},
		{nil, ""},
	}
	for _, c := range cases {
		if got := RedactProxy(c.in); got != c.want {
			t.Errorf("RedactProxy(%v) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TestProxiedForHost pins the trust seam: pool/env presence ⇒ proxied;
// NO_PROXY naming the host ⇒ not proxied (peer check applies — safe
// default). The nothing-set case is deliberately unasserted: it falls
// through to ProxyFromEnvironment, whose env snapshot is process-cached.
func TestProxiedForHost(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "pool.txt")
	if err := os.WriteFile(file, []byte("socks5://127.0.0.1:9050\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MAGPIE_PROXY", "")
	t.Setenv("MAGPIE_PROXY_FILE", file)
	t.Setenv("NO_PROXY", "")
	if !proxiedForHost("target.example") {
		t.Error("pool set ⇒ proxiedForHost must be true (operator-chosen egress)")
	}
	t.Setenv("NO_PROXY", "target.example")
	if proxiedForHost("target.example") {
		t.Error("NO_PROXY-exempt host must NOT be proxied — the peer check applies")
	}
	t.Setenv("MAGPIE_PROXY_FILE", "")
	t.Setenv("NO_PROXY", "")
	t.Setenv("MAGPIE_PROXY", "http://127.0.0.1:3128")
	if !proxiedForHost("target.example") {
		t.Error("env-single proxy ⇒ proxiedForHost must be true")
	}
}

// TestPool_CacheKeyedByEnv: changing MAGPIE_PROXY_FILE re-parses —
// a process-once singleton would poison every t.Setenv test.
func TestPool_CacheKeyedByEnv(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.txt")
	b := filepath.Join(dir, "b.txt")
	if err := os.WriteFile(a, []byte("http://10.0.0.1:1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b, []byte("http://10.0.0.2:2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MAGPIE_PROXY", "")
	t.Setenv("MAGPIE_PROXY_STRATEGY", "")
	t.Setenv("NO_PROXY", "")
	t.Setenv("MAGPIE_PROXY_FILE", a)
	pa, err := currentPool()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("MAGPIE_PROXY_FILE", b)
	pb, err := currentPool()
	if err != nil {
		t.Fatal(err)
	}
	if pa.entries[0].u.Host != "10.0.0.1:1" || pb.entries[0].u.Host != "10.0.0.2:2" {
		t.Errorf("cache not keyed by env value: %v vs %v", pa.entries[0].u.Host, pb.entries[0].u.Host)
	}
}

// TestBuildPool_StrategyValidation: unknown strategies fail loud.
func TestBuildPool_StrategyValidation(t *testing.T) {
	if _, err := buildPool("", "http://1.2.3.4:1", "random-walk"); err == nil {
		t.Error("unknown strategy must fail loud")
	} else if !errors.Is(err, ErrProxyConfig) {
		t.Errorf("err = %v, want ErrProxyConfig wrap", err)
	}
}

// TestPool_FailoverMarksCooldown pins the END-TO-END wiring: a failed
// pooled fetch must put every dead entry on cooldown through
// doWithFailover → reportFailure. Regression for the pickRef-shadowing
// bug where do() overwrote the caller's ref and reportFailure was
// unreachable (failover only worked by round-robin coincidence).
func TestPool_FailoverMarksCooldown(t *testing.T) {
	deadPort := func() string {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		a := l.Addr().String()
		if err := l.Close(); err != nil {
			t.Fatal(err)
		}
		return a
	}
	poolPath := filepath.Join(t.TempDir(), "pool.txt")
	content := "http://" + deadPort() + "\nhttp://" + deadPort() + "\n"
	if err := os.WriteFile(poolPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MAGPIE_PROXY", "")
	t.Setenv("MAGPIE_PROXY_FILE", poolPath)
	t.Setenv("MAGPIE_PROXY_STRATEGY", "")
	t.Setenv("NO_PROXY", "")
	s, err := NewStaticFetcherWithOptions(SSRFOptions{AllowPrivate: true})
	if err != nil {
		t.Fatal(err)
	}
	p, err := currentPool()
	if err != nil {
		t.Fatal(err)
	}
	_, ferr := s.doWithFailover(t.Context(), FetchRequest{URL: "http://" + deadPort() + "/x"})
	if ferr == nil {
		t.Fatal("all-dead pool must error")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.dead) != 2 {
		t.Fatalf("cooldown map = %v, want BOTH entries marked by the real fetch path", p.dead)
	}
}

// TestRod_AuthProxyPolicy — F-71 + S2b N4:
//   - Authenticated SOCKS5/SOCKS5h proxies are refused pre-launch with
//     ErrProxyConfig (Chromium has no SOCKS5 auth support), never echoing
//     credentials.
//   - A per-run proxy over CDP is still refused pre-launch.
//   - Authenticated HTTP/HTTPS proxies (including host:port:user:pass pool
//     lines) pass validation, strip credentials from --proxy-server, and
//     retain redacted credentials internally for CDP Fetch.authRequired.
func TestRod_AuthProxyPolicy(t *testing.T) {
	noChrome := func(l *launcher.Launcher) { l.Delete(flags.Leakless).Bin(filepath.Join(t.TempDir(), "no-chrome")) }

	refused := []struct {
		name, proxy, cdp string
		wantSubstr       string
	}{
		{"socks5 userinfo", "socks5://alice:s3cret@127.0.0.1:1080", "", "SOCKS5"},
		{"socks5h userinfo", "socks5h://alice:s3cret@127.0.0.1:1080", "", "SOCKS5"},
		{"proxy over CDP", "http://127.0.0.1:2", "ws://127.0.0.1:1", "CDP"},
	}
	for _, c := range refused {
		t.Run("refused/"+c.name, func(t *testing.T) {
			r := NewRodFetcher()
			r.Proxy, r.CDP, r.launch = c.proxy, c.cdp, noChrome
			defer func() { _ = r.Close() }() //nolint:errcheck // nothing launched on the refused path
			_, err := r.Fetch(context.Background(), FetchRequest{URL: "http://127.0.0.1:1/"})
			if !errors.Is(err, ErrProxyConfig) {
				t.Fatalf("err = %v, want ErrProxyConfig before any launch", err)
			}
			if !strings.Contains(err.Error(), c.wantSubstr) {
				t.Errorf("err = %v, want %q", err, c.wantSubstr)
			}
			if strings.Contains(err.Error(), "s3cret") || strings.Contains(err.Error(), "alice") {
				t.Errorf("error echoes proxy credentials: %v", err)
			}
		})
	}

	allowed := []struct {
		name, proxy  string
		wantFlag     string
		wantRedacted string
	}{
		{"http userinfo", "http://alice:s3cret@127.0.0.1:8080", "http://127.0.0.1:8080", "127.0.0.1:8080"},
		{"https userinfo", "https://alice:s3cret@127.0.0.1:8443", "https://127.0.0.1:8443", "127.0.0.1:8443"},
		{"pool line", "127.0.0.1:8080:alice:s3cret", "http://127.0.0.1:8080", "127.0.0.1:8080"},
	}
	for _, c := range allowed {
		t.Run("allowed/"+c.name, func(t *testing.T) {
			var gotFlag string
			r := NewRodFetcher()
			r.Proxy = c.proxy
			r.launch = func(l *launcher.Launcher) {
				gotFlag = l.Get(flags.ProxyServer)
				noChrome(l)
			}
			defer func() { _ = r.Close() }() //nolint:errcheck // missing-chrome launch fails fast
			_, err := r.Fetch(context.Background(), FetchRequest{URL: "http://127.0.0.1:1/"})
			if errors.Is(err, ErrProxyConfig) {
				t.Fatalf("HTTP/HTTPS auth proxy must not be refused with ErrProxyConfig: %v", err)
			}
			if gotFlag != c.wantFlag {
				t.Errorf("--proxy-server = %q, want %q (credentials stripped)", gotFlag, c.wantFlag)
			}
			if strings.Contains(gotFlag, "s3cret") || strings.Contains(gotFlag, "alice") {
				t.Errorf("--proxy-server leaked credentials: %q", gotFlag)
			}
			flagVal, creds, perr := parseBrowserProxy(c.proxy)
			if perr != nil {
				t.Fatalf("parseBrowserProxy: %v", perr)
			}
			if flagVal != c.wantFlag {
				t.Errorf("parseBrowserProxy flag = %q, want %q", flagVal, c.wantFlag)
			}
			if creds == nil || creds.User != "alice" || creds.Pass != "s3cret" || creds.RedactedHost != c.wantRedacted {
				t.Errorf("creds = %+v, want user=alice pass=s3cret redacted=%q", creds, c.wantRedacted)
			}
		})
	}
}

func TestPageGuard_AuthLoopCap(t *testing.T) {
	t.Parallel()
	creds := &proxyCreds{User: "alice", Pass: "s3cret", RedactedHost: "127.0.0.1:8080"}
	tr := newAuthTracker(creds)
	proxyChallenge := &proto.FetchAuthChallenge{
		Source: proto.FetchAuthChallengeSourceProxy,
		Origin: "http://127.0.0.1:8080",
		Scheme: "basic",
	}
	serverChallenge := &proto.FetchAuthChallenge{
		Source: proto.FetchAuthChallengeSourceServer,
		Origin: "http://example.com",
		Scheme: "basic",
	}

	// Non-proxy (Server) challenges defer to Chromium's Default behavior and
	// never supply proxy credentials.
	resp, err := tr.decide("srv-1", serverChallenge)
	if err != nil {
		t.Fatalf("server challenge err = %v, want nil", err)
	}
	if resp.Response != proto.FetchAuthChallengeResponseResponseDefault || resp.Username != "" || resp.Password != "" {
		t.Fatalf("server challenge resp = %+v, want Default with empty creds", resp)
	}

	// First proxy challenge for req-1 provides credentials.
	resp, err = tr.decide("req-1", proxyChallenge)
	if err != nil {
		t.Fatalf("first proxy challenge err = %v, want nil", err)
	}
	if resp.Response != proto.FetchAuthChallengeResponseResponseProvideCredentials || resp.Username != "alice" || resp.Password != "s3cret" {
		t.Fatalf("first proxy challenge resp = %+v, want ProvideCredentials(alice, s3cret)", resp)
	}

	// Repeat challenge on the same RequestID cancels auth with ErrProxyConfig
	// and never echoes credentials.
	resp, err = tr.decide("req-1", proxyChallenge)
	if !errors.Is(err, ErrProxyConfig) {
		t.Fatalf("repeat challenge err = %v, want ErrProxyConfig", err)
	}
	if resp.Response != proto.FetchAuthChallengeResponseResponseCancelAuth {
		t.Fatalf("repeat challenge resp = %+v, want CancelAuth", resp)
	}
	if !strings.Contains(err.Error(), "127.0.0.1:8080") {
		t.Errorf("err = %v, want redacted host 127.0.0.1:8080", err)
	}
	if strings.Contains(err.Error(), "s3cret") || strings.Contains(err.Error(), "alice") {
		t.Errorf("err leaked credentials: %v", err)
	}

	// Reach the consecutive failure cap (3) across req-2 and req-3.
	for _, id := range []proto.FetchRequestID{"req-2", "req-3"} {
		if r, e := tr.decide(id, proxyChallenge); e != nil || r.Response != proto.FetchAuthChallengeResponseResponseProvideCredentials {
			t.Fatalf("%s first attempt = (%+v, %v), want ProvideCredentials", id, r, e)
		}
		if r, e := tr.decide(id, proxyChallenge); !errors.Is(e, ErrProxyConfig) || r.Response != proto.FetchAuthChallengeResponseResponseCancelAuth {
			t.Fatalf("%s repeat attempt = (%+v, %v), want CancelAuth + ErrProxyConfig", id, r, e)
		}
	}

	// After 3 consecutive failures, a brand-new RequestID is immediately
	// canceled without sending credentials again.
	resp, err = tr.decide("req-4", proxyChallenge)
	if !errors.Is(err, ErrProxyConfig) || resp.Response != proto.FetchAuthChallengeResponseResponseCancelAuth {
		t.Fatalf("req-4 after cap = (%+v, %v), want immediate CancelAuth + ErrProxyConfig", resp, err)
	}

	// Pattern selection: narrow when non-auth & non-tracker; wildcard otherwise.
	if p := guardPatterns(guardOptions{}); len(p) != 1 || p[0].ResourceType != proto.NetworkResourceTypeDocument {
		t.Errorf("plain patterns = %+v, want 1 Document pattern", p)
	}
	if p := guardPatterns(guardOptions{BlockAssets: true}); len(p) != 4 {
		t.Errorf("block-assets patterns = %d, want 4 (Document+Image+Font+Media)", len(p))
	}
	if p := guardPatterns(guardOptions{ProxyCreds: creds}); len(p) != 1 || p[0].URLPattern != "*" || p[0].ResourceType != "" {
		t.Errorf("auth-proxy patterns = %+v, want single wildcard pattern", p)
	}
	if p := guardPatterns(guardOptions{BlockTrackers: true}); len(p) != 1 || p[0].URLPattern != "*" || p[0].ResourceType != "" {
		t.Errorf("block-trackers patterns = %+v, want single wildcard pattern", p)
	}
}

func resetProxyPool(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		if err := ConfigureProxyPool(nil, ""); err != nil {
			t.Errorf("reset proxy pool: %v", err)
		}
	})
}

func TestPool_ConfigureBeatsEnv(t *testing.T) {
	resetProxyPool(t)
	envFile := filepath.Join(t.TempDir(), "env.txt")
	if err := os.WriteFile(envFile, []byte("http://env.example:9999\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MAGPIE_PROXY", "")
	t.Setenv("MAGPIE_PROXY_FILE", envFile)
	t.Setenv("MAGPIE_PROXY_STRATEGY", "")
	t.Setenv("NO_PROXY", "")

	if err := ConfigureProxyPool([]string{"http://a.example:1", "http://b.example:2"}, "round-robin"); err != nil {
		t.Fatalf("ConfigureProxyPool: %v", err)
	}
	want := []string{"a.example:1", "b.example:2", "a.example:1", "b.example:2"}
	for i, w := range want {
		u, err := proxyForHost("x.test")
		if err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
		if u == nil || u.Host != w {
			t.Fatalf("call %d: got %v, want %s", i, u, w)
		}
	}
}

func TestPool_ConfigureClearRestoresEnv(t *testing.T) {
	resetProxyPool(t)
	envFile := filepath.Join(t.TempDir(), "env.txt")
	if err := os.WriteFile(envFile, []byte("http://env.example:9999\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MAGPIE_PROXY", "")
	t.Setenv("MAGPIE_PROXY_FILE", envFile)
	t.Setenv("MAGPIE_PROXY_STRATEGY", "")
	t.Setenv("NO_PROXY", "")

	for _, clearLines := range [][]string{nil, {}} {
		if err := ConfigureProxyPool([]string{"http://override.example:1"}, "round-robin"); err != nil {
			t.Fatalf("ConfigureProxyPool(override): %v", err)
		}
		u, err := proxyForHost("x.test")
		if err != nil || u == nil || u.Host != "override.example:1" {
			t.Fatalf("override active: got (%v, %v), want override.example:1", u, err)
		}
		if err := ConfigureProxyPool(clearLines, ""); err != nil {
			t.Fatalf("ConfigureProxyPool(clear %#v): %v", clearLines, err)
		}
		u, err = proxyForHost("x.test")
		if err != nil || u == nil || u.Host != "env.example:9999" {
			t.Fatalf("after clear(%#v): got (%v, %v), want env.example:9999", clearLines, u, err)
		}
	}
}

func TestPool_ConfigureBadLineNamesIndex(t *testing.T) {
	resetProxyPool(t)
	err := ConfigureProxyPool([]string{"http://ok.example:1", "bad line secret_token_xyz"}, "round-robin")
	if err == nil {
		t.Fatal("expected error for bad line")
	}
	if !errors.Is(err, ErrProxyConfig) {
		t.Errorf("err = %v, want ErrProxyConfig", err)
	}
	if !strings.Contains(err.Error(), "line 2") {
		t.Errorf("err = %v, want line 2", err)
	}
	if strings.Contains(err.Error(), "bad line") || strings.Contains(err.Error(), "secret_token_xyz") {
		t.Errorf("err leaked raw line: %v", err)
	}
	// Embedded newline in line 1 must not shift line 2's index or leak credentials.
	err = ConfigureProxyPool([]string{"http://a:1\nhttp://b:2", "http://c:3"}, "round-robin")
	if err == nil || !errors.Is(err, ErrProxyConfig) || !strings.Contains(err.Error(), "line 1") {
		t.Errorf("embedded newline err = %v, want ErrProxyConfig naming line 1", err)
	}
}

func TestPool_ConfigureStrategy(t *testing.T) {
	resetProxyPool(t)
	t.Setenv("MAGPIE_PROXY", "")
	t.Setenv("MAGPIE_PROXY_FILE", "")
	t.Setenv("NO_PROXY", "")

	err := ConfigureProxyPool([]string{"http://a.example:1"}, "random")
	if err == nil {
		t.Fatal("expected error for strategy random")
	}
	if !errors.Is(err, ErrProxyConfig) || !strings.Contains(err.Error(), "round-robin|sticky-host") {
		t.Errorf("err = %v, want ErrProxyConfig naming round-robin|sticky-host", err)
	}

	// Empty strategy defaults to round-robin.
	if err := ConfigureProxyPool([]string{"http://a.example:1", "http://b.example:2"}, ""); err != nil {
		t.Fatalf("empty strategy: %v", err)
	}
	u1, err := proxyForHost("x.test")
	if err != nil {
		t.Fatal(err)
	}
	u2, err := proxyForHost("x.test")
	if err != nil {
		t.Fatal(err)
	}
	if u1.Host == u2.Host {
		t.Errorf("empty strategy did not round-robin: %s then %s", u1.Host, u2.Host)
	}

	// sticky-host routes same host to same entry.
	if err := ConfigureProxyPool([]string{"http://a.example:1", "http://b.example:2"}, "sticky-host"); err != nil {
		t.Fatalf("sticky-host: %v", err)
	}
	s1, err := proxyForHost("sticky.test")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		sn, err := proxyForHost("sticky.test")
		if err != nil {
			t.Fatal(err)
		}
		if sn.Host != s1.Host {
			t.Errorf("sticky-host drifted: %s vs %s", s1.Host, sn.Host)
		}
	}
}

func TestPool_RequestProxyStillWins(t *testing.T) {
	resetProxyPool(t)
	t.Setenv("MAGPIE_PROXY", "")
	t.Setenv("MAGPIE_PROXY_FILE", "")
	t.Setenv("NO_PROXY", "")

	if err := ConfigureProxyPool([]string{"http://pool-a.example:1", "http://pool-b.example:2"}, "round-robin"); err != nil {
		t.Fatal(err)
	}
	overrideURL, err := ValidateRequestProxy("http://req-only.example:8888")
	if err != nil {
		t.Fatal(err)
	}
	ref := &pickRef{}
	ctx := context.WithValue(WithRequestProxy(t.Context(), overrideURL), pickKey{}, ref)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://target.example/p", nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := proxyFunc(req)
	if err != nil {
		t.Fatalf("proxyFunc: %v", err)
	}
	if got == nil || got.Host != "req-only.example:8888" {
		t.Errorf("proxyFunc = %v, want req-only.example:8888", got)
	}
	if p, _, u := ref.chosen(); p != nil || u == nil || u.Host != "req-only.example:8888" {
		t.Errorf("pickRef = (pool=%v, u=%v), want nil pool and req-only.example:8888", p, u)
	}
}

func TestPool_TwoEntriesFreshFetchersRotate(t *testing.T) {
	resetProxyPool(t)
	t.Setenv("MAGPIE_PROXY", "")
	t.Setenv("MAGPIE_PROXY_FILE", "")
	t.Setenv("NO_PROXY", "")

	var hitsA, hitsB atomic.Int32
	mkProxy := func(hits *atomic.Int32, tag string) *httptest.Server {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<html><body>" + tag + "</body></html>")) //nolint:errcheck // httptest local
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	proxyA := mkProxy(&hitsA, "A")
	proxyB := mkProxy(&hitsB, "B")

	if err := ConfigureProxyPool([]string{proxyA.URL, proxyB.URL}, "round-robin"); err != nil {
		t.Fatal(err)
	}
	// Use a loopback target URL (with AllowPrivate) so ValidateURL needs no DNS,
	// while traffic routes through the HTTP proxies via absolute-form GET.
	for i := 0; i < 4; i++ {
		f, err := NewStaticFetcherWithOptions(SSRFOptions{AllowPrivate: true})
		if err != nil {
			t.Fatal(err)
		}
		resp, err := f.Fetch(t.Context(), FetchRequest{URL: "http://127.0.0.1:1/page"})
		_ = f.Close() //nolint:errcheck // test cleanup
		if err != nil {
			t.Fatalf("fetch %d: %v", i, err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("fetch %d status = %d, want 200", i, resp.StatusCode)
		}
	}
	if a, b := hitsA.Load(), hitsB.Load(); a != 2 || b != 2 {
		t.Errorf("proxy hits = (%d, %d), want (2, 2) across 4 fresh StaticFetchers", a, b)
	}
}

func TestPool_PerRequestNoFailoverRetries(t *testing.T) {
	resetProxyPool(t)
	t.Setenv("MAGPIE_PROXY", "")
	t.Setenv("MAGPIE_PROXY_FILE", "")
	t.Setenv("NO_PROXY", "")

	if err := ConfigureProxyPool([]string{
		"http://127.0.0.1:1",
		"http://127.0.0.1:2",
		"http://127.0.0.1:3",
	}, "round-robin"); err != nil {
		t.Fatal(err)
	}

	// Fake proxy that rejects CONNECT with 502 immediately, producing a
	// "proxyconnect" egress error on every attempt.
	var hits atomic.Int32
	badProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "bad gateway", http.StatusBadGateway)
	}))
	t.Cleanup(badProxy.Close)

	f, err := NewStaticFetcherWithOptions(SSRFOptions{AllowPrivate: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }() //nolint:errcheck // test cleanup

	// Case 1: FetchRequest.Proxy set.
	if _, err := f.doWithFailover(t.Context(), FetchRequest{
		URL:   "https://127.0.0.1:443/probe",
		Proxy: badProxy.URL,
	}); err == nil {
		t.Fatal("expected error from dead per-request proxy (req.Proxy)")
	}
	if got := hits.Load(); got != 1 {
		t.Errorf("req.Proxy attempts = %d, want 1 (no failover retries)", got)
	}

	// Case 2: WithRequestProxy on context.
	hits.Store(0)
	u, err := ValidateRequestProxy(badProxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.doWithFailover(WithRequestProxy(t.Context(), u), FetchRequest{
		URL: "https://127.0.0.1:443/probe",
	}); err == nil {
		t.Fatal("expected error from dead per-request proxy (WithRequestProxy)")
	}
	if got := hits.Load(); got != 1 {
		t.Errorf("WithRequestProxy attempts = %d, want 1 (no failover retries)", got)
	}
}

func TestPool_ConfigureCRLFLineAccepted(t *testing.T) {
	t.Cleanup(func() {
		if err := ConfigureProxyPool(nil, ""); err != nil {
			t.Error(err)
		}
	})
	if err := ConfigureProxyPool([]string{"http://10.0.0.1:8080\r", "http://10.0.0.2:8080\r"}, "round-robin"); err != nil {
		t.Fatalf("ConfigureProxyPool(CRLF): %v", err)
	}
	if err := ConfigureProxyPool([]string{"http://10.0.0.1:8080\r\nhttp://10.0.0.2:8080"}, "round-robin"); !errors.Is(err, ErrProxyConfig) {
		t.Errorf("embedded CRLF err = %v, want ErrProxyConfig", err)
	}
}

func TestProxyFunc_ClearsStalePickRefOnDirectHop(t *testing.T) {
	t.Setenv("MAGPIE_PROXY_FILE", "")
	t.Setenv("MAGPIE_PROXY", "")
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("HTTPS_PROXY", "")
	t.Setenv("http_proxy", "")
	t.Setenv("https_proxy", "")
	t.Setenv("NO_PROXY", "")
	t.Cleanup(func() {
		if err := ConfigureProxyPool(nil, ""); err != nil {
			t.Error(err)
		}
	})

	if err := ConfigureProxyPool([]string{"http://10.0.0.1:8080"}, "round-robin"); err != nil {
		t.Fatal(err)
	}
	ref := &pickRef{}
	ctx := context.WithValue(t.Context(), pickKey{}, ref)

	// Hop 1: pool active → ref records chosen proxy.
	req1, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://hop1.example/a", nil)
	if err != nil {
		t.Fatal(err)
	}
	u1, err := proxyFunc(req1)
	if err != nil || u1 == nil {
		t.Fatalf("hop 1 proxyFunc = (%v, %v), want proxy URL", u1, err)
	}
	if _, _, chosen := ref.chosen(); chosen == nil {
		t.Fatal("hop 1 did not record chosen proxy in pickRef")
	}

	// Pool cleared before redirect Hop 2 → direct hop must clear stale ref.u
	// so guardedDialFunc still enforces dialPeerAllowed on the direct connection.
	if err := ConfigureProxyPool(nil, ""); err != nil {
		t.Fatal(err)
	}
	req2, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://hop2.example/b", nil)
	if err != nil {
		t.Fatal(err)
	}
	u2, err := proxyFunc(req2)
	if err != nil || u2 != nil {
		t.Fatalf("hop 2 proxyFunc = (%v, %v), want (nil, nil)", u2, err)
	}
	if p, _, chosen := ref.chosen(); p != nil || chosen != nil {
		t.Errorf("hop 2 left stale pickRef = (%v, %v), want (nil, nil)", p, chosen)
	}
}
