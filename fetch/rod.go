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
	"github.com/go-rod/rod/lib/launcher/flags"
)

// RodFetcher renders JS via go-rod. The browser launches on first Fetch,
// never at import or startup. Pool size 1 in Phase 1.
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

// Fetch navigates, waits for DOMContentLoaded + 2s settle, returns HTML.
// Thin delegate to FetchWithActions(nil): one code path, so non-action
// browser behavior cannot drift from the actions path (rod_smoke_test.go
// is the behavior contract).
func (r *RodFetcher) Fetch(ctx context.Context, req FetchRequest) (*FetchResponse, error) {
	return r.FetchWithActions(ctx, req, nil)
}

// Close shuts the browser down (no zombies) and, for a local launch,
// removes its temp profile: rod's default $TMPDIR/rod/user-data/<rand>
// holds the cookie database, which must not outlive the read.
// ponytail: Launcher.Kill sleeps 1 s first (rod's guard for child
// processes), so every local browser read pays it; Cleanup alone would
// wait forever on a browser that ignored Browser.close.
func (r *RodFetcher) Close() error {
	var err error
	if r.browser != nil {
		if cerr := r.browser.Close(); cerr != nil {
			err = fmt.Errorf("fetch: close browser: %w", cerr)
		}
		r.browser = nil
	}
	if r.launcher != nil {
		dir := r.launcher.Get(flags.UserDataDir)
		r.launcher.Kill()
		r.launcher.Cleanup() // waits for exit, then removes dir — but drops RemoveAll's error
		r.launcher = nil
		if rerr := os.RemoveAll(dir); rerr != nil { // no-op when Cleanup removed it; else the failure surfaces
			err = errors.Join(err, fmt.Errorf("fetch: remove browser profile %s: %w", dir, rerr))
		}
	}
	return err
}

// ensureBrowser lazily launches and connects the browser exactly once
// per RodFetcher (pool size 1). With CDP set, it connects to the remote
// endpoint instead — the launcher (and its local download) never runs.
func (r *RodFetcher) ensureBrowser() error {
	if r.browser != nil {
		return nil
	}
	if r.CDP != "" {
		if r.Proxy != "" { // S2b N4: the remote browser owns its egress — refuse, never silently drop
			return fmt.Errorf("%w: a per-run proxy can't apply to a CDP browser — set the proxy on that browser, or drop the per-run proxy", ErrProxyConfig)
		}
		r.browser = rod.New().ControlURL(r.CDP)
		if err := r.browser.Connect(); err != nil {
			r.browser = nil // never-connected: Close() must stay a no-op
			return fmt.Errorf("fetch: connect remote browser %s: %w", RedactCDP(r.CDP), err)
		}
		return nil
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
			return ErrNoBrowser
		}
		l = l.Bin(b.BinPath()) // validated: Launch needn't validate it again
	}
	// Explicit opt-in for environments without a SUID/userns sandbox (CI
	// runners, some containers) — Chrome aborts at zygote init otherwise.
	if os.Getenv("MAGPIE_CHROME_NO_SANDBOX") == "1" {
		l.NoSandbox(true)
	}
	if r.Proxy != "" {
		u, err := ValidateRequestProxy(r.Proxy)
		if err != nil {
			return err
		}
		// QA S8: --proxy-server has no credential grammar, so an auth proxy
		// would only fail later as a 407 — refuse it before any launch.
		// ponytail: refused, not supported. Upgrade: a Fetch-domain auth
		// loop merged with guardNavigation's router (http(s) proxies only —
		// Chromium can't authenticate SOCKS5 at all).
		if u.User != nil {
			return fmt.Errorf("%w: the browser can't sign in to proxy %s (user:pass) — use an IP-allowlisted proxy for browser renders, or render static", ErrProxyConfig, RedactProxy(u))
		}
		scheme := u.Scheme
		if scheme == "socks5h" {
			scheme = "socks5" // Chromium's flag grammar has no socks5h
		}
		l = l.Proxy(scheme + "://" + u.Host)
	}
	if r.launch != nil {
		r.launch(l)
	}
	controlURL, err := l.Launch()
	if err != nil {
		return fmt.Errorf("fetch: launch browser: %w", err)
	}
	r.launcher = l // launched: Close kills it and removes the profile, connected or not
	r.browser = rod.New().ControlURL(controlURL)
	if err := r.browser.Connect(); err != nil {
		r.browser = nil // never connected: no browser to close, but Close still kills the launcher and removes its profile
		return fmt.Errorf("fetch: connect browser: %w", err)
	}
	return nil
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

// ScreenshotPage news + closes a throwaway RodFetcher for one capture —
// the same per-call browser pattern as scrape's fetchBrowser.
// ponytail: fresh browser per screenshot is the known ceiling; client
// reuse is the upgrade path if MCP load ever demands it.
func ScreenshotPage(ctx context.Context, rawURL string, width, height int) ([]byte, error) {
	r := NewRodFetcher()
	defer func() { _ = r.Close() }() //nolint:errcheck // browser teardown; failure unactionable
	return r.screenshot(ctx, rawURL, width, height, nil)
}
