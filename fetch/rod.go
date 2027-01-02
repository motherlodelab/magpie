package fetch

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"runtime"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/launcher"
)

// RodFetcher renders JS via go-rod. The browser launches on first Fetch,
// never at import or startup. Standalone it owns ONE browser (pool size 1,
// closed with the fetcher); borrowed from a Pool it owns a fresh incognito
// context on a warm browser instead.
type RodFetcher struct {
	browser *rod.Browser
	// launcher is the local launch (nil with CDP): Close removes its temp
	// profile, which holds the read's cookie jar.
	launcher *launcher.Launcher
	// CDP is an optional remote browser endpoint (ws://, wss://, or
	// http(s)://). When set, ensureBrowser connects to it and the local
	// launcher never runs — no download, no local Chrome (farms/CI).
	// Proxy is a per-run egress override (scrape.Options.Proxy): passed
	// to the launcher as --proxy-server. Only read at first launch —
	// the browser is lazily created once per fetcher.
	CDP   string
	Proxy string
	// SSRF gates every document request the page makes — the entry URL,
	// redirect hops, later navigations — with ValidateURL, the static
	// path's pre-dial rule. The zero value is strict; NewRodFetcher sets
	// resolvedSSRFOptions (strict in production, relaxed under go test).
	SSRF SSRFOptions

	lookup LookupFunc               // test seam: nil = the default resolver
	launch func(*launcher.Launcher) // test seam: extra launch flags before Launch; nil = none
	// pool is non-nil for a pooled session: browser is an incognito
	// context on slot's warm browser, and Close returns the slot instead
	// of shutting anything down — unless ownPool is set (a per-run pool).
	pool       *Pool
	ownPool    *Pool
	slot       *pooledBrowser
	proxyCreds *proxyCreds // HTTP/HTTPS proxy credentials for CDP Fetch.authRequired; never passed on CLI
}

// proxyCreds holds authenticated HTTP/HTTPS proxy credentials in memory so
// CDP Fetch.authRequired can answer 407 challenges without placing secrets
// on Chromium's --proxy-server flag or leaking them into errors.
type proxyCreds struct {
	User         string
	Pass         string
	RedactedHost string
}

// lookPath finds an installed Chrome/Edge (a test seam over rod's list).
var lookPath = launcher.LookPath

// containerMarkers are sentinel files created by Docker/Podman runtimes.
var containerMarkers = []string{"/.dockerenv", "/run/.containerenv"}

// BrowserInfo reports offline browser availability without launching or
// downloading Chromium.
type BrowserInfo struct {
	Found       bool   `json:"found"`
	Source      string `json:"source"` // "system"|"managed"|""
	Path        string `json:"path"`
	InContainer bool   `json:"in_container"`
	NoSandbox   bool   `json:"no_sandbox"`
}

// BrowserStatus checks whether a usable browser is already installed
// (system Chrome/Edge or Rod's managed Chromium) using only filesystem
// checks — zero network calls, zero browser launches or downloads.
func BrowserStatus() BrowserInfo {
	info := BrowserInfo{
		InContainer: inContainer(),
		NoSandbox:   os.Getenv("MAGPIE_CHROME_NO_SANDBOX") == "1",
	}
	if p := installedBrowser(); p != "" {
		info.Found = true
		info.Source = "system"
		info.Path = p
		return info
	}
	if p := launcher.NewBrowser().BinPath(); isExecutableFile(p) {
		info.Found = true
		info.Source = "managed"
		info.Path = p
		return info
	}
	return info
}

func inContainer() bool {
	for _, p := range containerMarkers {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return false
}

func isExecutableFile(path string) bool {
	if path == "" {
		return false
	}
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() {
		return false
	}
	if runtime.GOOS == "windows" {
		return true
	}
	return fi.Mode().Perm()&0o111 != 0
}

// NewRodFetcher constructs without launching (launch is lazy), with the
// same SSRF resolution as NewStaticFetcher.
func NewRodFetcher() *RodFetcher { return &RodFetcher{SSRF: resolvedSSRFOptions()} }

// CanHandle is true; the caller decides escalation via ScoreJSRequired.
func (r *RodFetcher) CanHandle(req FetchRequest) bool { return true }

// Fetch navigates, waits for DOMContentLoaded + the network-quiet settle,
// returns HTML. Thin delegate to FetchWithActions(nil): one code path, so
// non-action browser behavior cannot drift from the actions path
// (rod_smoke_test.go is the behavior contract).
func (r *RodFetcher) Fetch(ctx context.Context, req FetchRequest) (*FetchResponse, error) {
	return r.FetchWithActions(ctx, req, nil)
}

// Close shuts the browser down (no zombies) and, for a local launch,
// removes its temp profile: rod's default $TMPDIR/rod/user-data/<rand>
// holds the cookie database, which must not outlive the read. A pooled
// session instead disposes its incognito context and returns the warm
// browser to its pool.
// ponytail: Launcher.Kill sleeps 1 s first (rod's guard for child
// processes), so every standalone local read pays it; the pool never
// does — warm browsers are killed once, at Close.
func (r *RodFetcher) Close() error {
	if r.pool != nil {
		return r.closePooled()
	}
	err := shutdownBrowser(r.browser, r.launcher)
	r.browser, r.launcher, r.proxyCreds = nil, nil, nil
	return err
}

// closePooled disposes the session's incognito context (Chrome closes any
// page still in it), returns the warm browser, and shuts a per-run pool
// down with it.
func (r *RodFetcher) closePooled() error {
	var err error
	if r.browser != nil {
		if cerr := r.browser.Close(); cerr != nil { // BrowserContextID set: disposes the context, not the browser
			err = fmt.Errorf("fetch: close incognito context: %w", cerr)
		}
		r.browser = nil
	}
	if r.slot != nil {
		r.pool.release(r.slot)
		r.slot = nil
	}
	r.proxyCreds = nil
	if r.ownPool != nil {
		r.ownPool = nil
		err = errors.Join(err, r.pool.Close())
	}
	return err
}

// ensureBrowser lazily launches and connects the browser exactly once
// per standalone RodFetcher (pool size 1); a pooled session borrows.
// With CDP set, it connects to the remote endpoint instead — the
// launcher (and its local download) never runs.
func (r *RodFetcher) ensureBrowser() error {
	if r.browser != nil {
		return nil
	}
	if r.pool != nil {
		return r.borrow()
	}
	b, l, creds, err := startBrowser(r.CDP, r.Proxy, r.launch)
	if err != nil {
		return err
	}
	r.browser, r.launcher, r.proxyCreds = b, l, creds
	return nil
}

// borrow takes a warm browser from the pool and opens a fresh incognito
// context on it — the session's isolation: cookies, storage and service
// workers never cross sessions, the guarantee a throwaway browser gave.
func (r *RodFetcher) borrow() error {
	if r.CDP != r.pool.cfg.CDP || r.Proxy != r.pool.cfg.Proxy {
		return fmt.Errorf("fetch: a pooled session's CDP and proxy are fixed by its pool (use NewRodFetcher for another launch config)")
	}
	pb, err := r.pool.acquire()
	if err != nil {
		return err
	}
	inc, err := pb.b.Incognito()
	if err != nil {
		r.pool.release(pb)
		return fmt.Errorf("fetch: open incognito context: %w", err)
	}
	r.browser, r.slot, r.proxyCreds = inc, pb, pb.creds
	return nil
}

// parseBrowserProxy validates a per-run browser proxy and splits it into
// the credential-free --proxy-server flag value and optional in-memory
// HTTP/HTTPS credentials for CDP Fetch.authRequired. Authenticated SOCKS5
// proxies are refused pre-launch because Chromium cannot authenticate them.
func parseBrowserProxy(proxy string) (string, *proxyCreds, error) {
	u, err := ValidateRequestProxy(proxy)
	if err != nil || u == nil {
		return "", nil, err
	}
	var creds *proxyCreds
	if u.User != nil {
		switch u.Scheme {
		case "socks5", "socks5h":
			return "", nil, fmt.Errorf("%w: Chromium does not support authenticated SOCKS5 proxy %s — use an HTTP/HTTPS proxy, an IP-allowlisted SOCKS5 proxy, or static render", ErrProxyConfig, RedactProxy(u))
		case "http", "https":
			pass, _ := u.User.Password()
			creds = &proxyCreds{
				User:         u.User.Username(),
				Pass:         pass,
				RedactedHost: RedactProxy(u),
			}
		}
	}
	scheme := u.Scheme
	if scheme == "socks5h" {
		scheme = "socks5" // Chromium's flag grammar has no socks5h
	}
	return scheme + "://" + u.Host, creds, nil
}

// startBrowser launches (or, with CDP, connects to) a browser and returns
// it with its launcher (nil with CDP) and optional HTTP/HTTPS proxy
// credentials. prep, when non-nil, adds launch flags before Launch (the
// test seam).
func startBrowser(cdp, proxy string, prep func(*launcher.Launcher)) (*rod.Browser, *launcher.Launcher, *proxyCreds, error) {
	if cdp != "" {
		if proxy != "" { // S2b N4: the remote browser owns its egress — refuse, never silently drop
			return nil, nil, nil, fmt.Errorf("%w: a per-run proxy can't apply to a CDP browser — set the proxy on that browser, or drop the per-run proxy", ErrProxyConfig)
		}
		b := rod.New().ControlURL(cdp)
		if err := b.Connect(); err != nil {
			return nil, nil, nil, fmt.Errorf("fetch: connect remote browser %s: %w", RedactCDP(cdp), err)
		}
		return b, nil, nil, nil
	}
	l := launcher.New()
	// QA §4: an installed Chrome/Edge first (Windows always has Edge) — rod's
	// download is ~150 MB, unannounced, and fails offline. With neither that
	// nor rod's downloaded copy, an embedder's consent hook (QA §3) asks
	// instead; without one (the CLI), Launch downloads as before. Not cached:
	// the next run checks again.
	if p := installedBrowser(); p != "" {
		l = l.Bin(p)
	} else if AskBeforeDownload != nil {
		b := launcher.NewBrowser()
		if b.Validate() != nil {
			AskBeforeDownload()
			return nil, nil, nil, ErrNoBrowser
		}
		l = l.Bin(b.BinPath()) // validated: Launch needn't validate it again
	}
	// Explicit opt-in for environments without a SUID/userns sandbox (CI
	// runners, some containers) — Chrome aborts at zygote init otherwise.
	if os.Getenv("MAGPIE_CHROME_NO_SANDBOX") == "1" {
		l.NoSandbox(true)
	}
	var creds *proxyCreds
	if proxy != "" {
		proxyFlag, c, err := parseBrowserProxy(proxy)
		if err != nil {
			return nil, nil, nil, err
		}
		creds = c
		l = l.Proxy(proxyFlag)
	}
	if prep != nil {
		prep(l)
	}
	controlURL, err := launchBrowser(l)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("fetch: launch browser: %w", err)
	}
	b := rod.New().ControlURL(controlURL)
	if err := b.Connect(); err != nil {
		_ = shutdownBrowser(nil, l) //nolint:errcheck // launched: kill it and remove its profile
		return nil, nil, nil, fmt.Errorf("fetch: connect browser: %w", err)
	}
	return b, l, creds, nil
}

// screenshotBudget is the per-capture attempt ceiling — larger than the
// fetch budget because full-page captures include rendering + settle.
const screenshotBudget = 45 * time.Second

// Screenshot captures a full-page PNG of the URL (rod-only capability —
// the Fetcher interface is untouched; StaticFetcher can't screenshot).
// Non-positive width/height keeps the browser default viewport.
func (r *RodFetcher) Screenshot(ctx context.Context, rawURL string, width, height int) ([]byte, error) {
	return r.screenshot(ctx, rawURL, width, height, nil)
}

// RedactCDP renders a CDP endpoint without userinfo — credentials never
// appear in errors (RedactProxy's rule, different shape: the scheme and
// path are operationally useful for a browser endpoint). Unparseable or
// host-less input renders as a fixed placeholder. Shared with scrape's
// options validation — one redaction shape for CDP endpoints.
func RedactCDP(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "(cdp endpoint)"
	}
	return u.Scheme + "://" + u.Host + u.Path
}

// ScreenshotPage borrows a warm browser from the default pool for one
// capture — the same session pattern as every other browser read.
func ScreenshotPage(ctx context.Context, rawURL string, width, height int) ([]byte, error) {
	r := Session("", "")
	defer func() { _ = r.Close() }() //nolint:errcheck // browser teardown; failure unactionable
	return r.screenshot(ctx, rawURL, width, height, nil)
}
