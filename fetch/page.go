package fetch

// Page plumbing shared by the fetch and screenshot paths: the page open
// sequence (pre-dial gate, hijack router, event subscriptions, header and
// cookie injection, navigation), the document/asset guard, and the
// load-with-one-retry wrapper. Split from actions.go at its topic seam.

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
	"github.com/motherlodelab/magpie/session"
)

// cookieParams parses a raw Cookie header value ("a=b; c=d") into CDP
// cookie params scoped to the URL's host with Path "/" — the browser
// path's counterpart to the static fetch's verbatim Cookie header
// (M0b: --cookies used to be static-only, so a JS-rendered login wall
// saw a logged-out page). Malformed pairs (no "=") are skipped: the
// static path passes garbage through for the origin to judge, and
// Chromium would drop attribute-less junk anyway. ponytail: no
// cookie-attribute grammar (Secure/SameSite/…) — the raw header form
// is name=value only; a cookie jar API is the upgrade path.
func cookieParams(rawURL, rawCookies string) []*proto.NetworkCookieParam {
	host := ""
	if u, err := url.Parse(rawURL); err == nil {
		host = strings.ToLower(u.Hostname()) // cookie domains are case-insensitive; normalize once
	}
	var out []*proto.NetworkCookieParam
	for _, part := range strings.Split(rawCookies, ";") {
		name, value, ok := strings.Cut(part, "=")
		name = strings.TrimSpace(name)
		if !ok || name == "" {
			continue
		}
		out = append(out, &proto.NetworkCookieParam{
			Name: name, Value: strings.TrimSpace(value), Domain: host, Path: "/",
		})
	}
	return out
}

// openPage creates the page, optionally sets the lang header, subscribes
// XHR capture (between creation and navigation — early responses must be
// seen), then navigates. One create-then-navigate shape for both lang
// paths: the blank-page round trip is sub-ms next to the fixed 2s settle.
// Run cookies are injected pre-navigation (CDP), so the document request
// itself carries them.
func (r *RodFetcher) openPage(cctx context.Context, req FetchRequest, caps *xhrCollector) (*rod.Page, *netIdle, error) {
	// The browser path honours the same pre-dial gate as StaticFetcher.do
	// (http.go:283): Browser render, actions, XHR capture and screenshots
	// otherwise reach loopback, link-local and file:// (desktop QA B2).
	// Checked before the tab exists; guardNavigation covers every later hop.
	if err := ValidateURL(cctx, req.URL, r.lookup, r.SSRF); err != nil {
		return nil, nil, err
	}
	page, err := r.browser.Context(cctx).Page(proto.TargetCreateTarget{})
	if err != nil {
		return nil, nil, fmt.Errorf("fetch: open page: %w", err)
	}
	refused, err := r.guardNavigation(page, req.BlockAssets)
	if err != nil {
		_ = page.Close() //nolint:errcheck // error path; teardown failure unactionable
		return nil, nil, err
	}
	// The network-quiet tracker subscribes before navigation so the
	// document request counts; its loop ends with the page ctx.
	idle, wait, err := trackIdle(page)
	if err != nil {
		_ = page.Close() //nolint:errcheck // error path; teardown failure unactionable
		return nil, nil, err
	}
	go wait()
	// Request-header plumbing splits on what Chromium actually honors:
	// User-Agent and Accept-Language are browser-controlled (rod emulates
	// a default device at page creation; setExtraHTTPHeaders ignores the
	// emulated pair), so a user-set UA rides ONE
	// Network.setUserAgentOverride — the same command rod's device
	// emulation uses — before navigation. Every other header rides ONE
	// merged SetExtraHeaders call: rod's setter maps to a single CDP
	// Network.setExtraHTTPHeaders, so a second call would clobber the
	// first. Colonless lines are skipped, the same documented skip the
	// static path applies to this field (fetcher.go) — one behavior per
	// struct field; ValidateOptions stays the loud boundary on the
	// scrape path.
	var uaOverride string
	others := make([]string, 0, 2*len(req.Headers))
	for _, h := range req.Headers {
		name, val, ok := strings.Cut(h, ":")
		if !ok {
			continue
		}
		name, val = strings.TrimSpace(name), strings.TrimSpace(val)
		if strings.EqualFold(name, "user-agent") {
			uaOverride = val
			continue
		}
		others = append(others, name, val)
	}
	var sessionCookies []*proto.NetworkCookieParam
	if req.Cookies == "" && req.Session != nil {
		if matched, merr := session.MatchingCookies(*req.Session, req.URL); merr == nil && len(matched) > 0 {
			sessionCookies = buildSessionCookieParams(req.URL, matched)
			if uaOverride == "" && req.Session.UserAgent != "" {
				uaOverride = req.Session.UserAgent
			}
		}
	}
	if uaOverride != "" {
		if err := page.SetUserAgent(&proto.NetworkSetUserAgentOverride{UserAgent: uaOverride, AcceptLanguage: req.Lang}); err != nil {
			_ = page.Close() //nolint:errcheck // error path; teardown failure unactionable
			return nil, nil, fmt.Errorf("fetch: set user agent: %w", err)
		}
	} else if req.Lang != "" {
		// No UA override: the emulated pair stays and lang rides extra
		// headers (the M0b path — proven to beat the emulated AL).
		others = append(others, "Accept-Language", req.Lang)
	}
	if len(others) > 0 {
		if _, err := page.SetExtraHeaders(others); err != nil {
			_ = page.Close() //nolint:errcheck // error path; teardown failure unactionable
			return nil, nil, fmt.Errorf("fetch: set extra headers: %w", err)
		}
	}
	if params := cookieParams(req.URL, req.Cookies); len(params) > 0 {
		if err := page.SetCookies(params); err != nil {
			_ = page.Close() //nolint:errcheck // error path; teardown failure unactionable
			return nil, nil, fmt.Errorf("fetch: set cookies: %w", err)
		}
	} else if len(sessionCookies) > 0 {
		if err := page.SetCookies(sessionCookies); err != nil {
			_ = page.Close() //nolint:errcheck // error path; teardown failure unactionable
			return nil, nil, fmt.Errorf("fetch: set session cookies: %w", err)
		}
	}
	if caps != nil {
		wait := caps.subscribe(page)
		go wait() // push-consume network events until the page ctx dies (void callbacks never satisfy the loop)
	}
	if err := page.Navigate(req.URL); err != nil {
		_ = page.Close() //nolint:errcheck // error path; teardown failure unactionable
		select {
		case rerr := <-refused: // a redirect hop was refused: the typed error, not ERR_BLOCKED_BY_CLIENT
			return nil, nil, rerr
		default:
		}
		return nil, nil, fmt.Errorf("fetch: navigate: %w", err)
	}
	return page, idle, nil
}

// blockedAssetTypes are the subresource types --block-assets refuses.
var blockedAssetTypes = []proto.NetworkResourceType{proto.NetworkResourceTypeImage, proto.NetworkResourceTypeFont, proto.NetworkResourceTypeMedia}

// guardNavigation re-validates every document request the page makes
// (redirect hops, meta/JS navigations, frames) with the entry URL's rule
// and fails a refused one before Chrome dials; everything else continues
// untouched. With blockAssets, image/font/media requests are refused the
// same way. The router runs on the page ctx — the fetch budget every
// caller cancels on return — so its goroutine ends with the fetch. The
// channel carries the first refusal.
// ponytail: a refusal after Navigate returns (a JS or click navigation)
// is blocked but leaves Chrome's error page as the fetch result rather
// than failing it; and Chrome resolves DNS itself, so a rebind between
// this lookup and its dial is the ceiling (the static path re-checks the
// peer post-dial). A guarded proxy is the upgrade path for both.
// ponytail: no tracker-domain list — images/fonts/media are typed by
// Chrome; trackers are not, and a stale blocklist is a false-positive
// generator. Add one when a user asks for it.
func (r *RodFetcher) guardNavigation(page *rod.Page, blockAssets bool) (<-chan error, error) {
	refused := make(chan error, 1)
	router := page.HijackRequests()
	if blockAssets {
		// Registered FIRST: rod dispatches handlers by URL pattern only
		// (never by resource type), so this one must let non-asset requests
		// through explicitly — Skip — or the fallthrough would fulfill them
		// with an empty 200.
		block := func(h *rod.Hijack) {
			if !slices.Contains(blockedAssetTypes, h.Request.Type()) {
				h.Skip = true
				return
			}
			h.Response.Fail(proto.NetworkErrorReasonBlockedByClient)
		}
		for _, rt := range blockedAssetTypes {
			if err := router.Add("*", rt, block); err != nil {
				return nil, fmt.Errorf("fetch: guard navigation: %w", err)
			}
		}
	}
	err := router.Add("*", proto.NetworkResourceTypeDocument, func(h *rod.Hijack) {
		if verr := ValidateURL(h.Request.Req().Context(), h.Request.URL().String(), r.lookup, r.SSRF); verr != nil {
			select {
			case refused <- verr:
			default:
			}
			h.Response.Fail(proto.NetworkErrorReasonBlockedByClient)
			return
		}
		h.ContinueRequest(&proto.FetchContinueRequest{})
	})
	if err != nil {
		return nil, fmt.Errorf("fetch: guard navigation: %w", err)
	}
	go router.Run()
	return refused, nil
}

// navRetryable reports the WaitLoad navigation race: the page JS-redirected
// mid-load (consent walls, auth bounces), destroying the execution context
// rod was waiting on. A fresh navigation usually clears it; budget timeouts
// and real failures are not retryable.
func navRetryable(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "execution context was destroyed")
}

// openLoadedPage navigates and waits for load. prepare runs post-open,
// pre-wait (the viewport override). A retryable WaitLoad race gets exactly
// one fresh navigation; every other error surfaces as-is. The event
// consumers start inside openPage, pre-navigation, on every attempt; the
// returned tracker is the last attempt's (an earlier one died with its
// page). When the retry fails, its error joins the original — the race
// stays the primary wrap.
// ponytail: with CaptureXHR set, a retry's response can carry partial
// bodies from the aborted first navigation — acceptable for a race guard.
func (r *RodFetcher) openLoadedPage(cctx context.Context, req FetchRequest, caps *xhrCollector, prepare func(*rod.Page) error) (*rod.Page, *netIdle, error) {
	var firstErr error
	for attempt := 0; attempt < 2; attempt++ {
		page, idle, err := r.openPage(cctx, req, caps)
		if err != nil {
			if firstErr != nil {
				return nil, nil, fmt.Errorf("fetch: wait load: %w", errors.Join(firstErr, err))
			}
			return nil, nil, err
		}
		if prepare != nil {
			if err := prepare(page); err != nil {
				_ = page.Close() //nolint:errcheck // error path; teardown failure unactionable
				if firstErr != nil {
					return nil, nil, fmt.Errorf("fetch: wait load: %w", errors.Join(firstErr, err))
				}
				return nil, nil, err
			}
		}
		werr := page.WaitLoad()
		if werr == nil {
			return page, idle, nil
		}
		_ = page.Close() //nolint:errcheck // error path; teardown failure unactionable
		if firstErr == nil {
			firstErr = werr
		}
		if !navRetryable(werr) {
			return nil, nil, fmt.Errorf("fetch: wait load: %w", werr)
		}
	}
	return nil, nil, fmt.Errorf("fetch: wait load: %w", firstErr)
}

// buildSessionCookieParams converts RFC 6265-matched session cookies into
// Chromium CDP NetworkCookieParam entries. Host-only cookies (HostOnly == true
// or no leading dot in Domain) pass URL with Domain omitted so Chromium keeps
// them host-only instead of turning them into subdomain-wide cookies; HTTPS
// targets always set Secure so cookies never ride cleartext HTTP downgrades.
func buildSessionCookieParams(reqURL string, matched []session.Cookie) []*proto.NetworkCookieParam {
	isHTTPS := strings.HasPrefix(strings.ToLower(strings.TrimSpace(reqURL)), "https://")
	out := make([]*proto.NetworkCookieParam, 0, len(matched))
	for _, c := range matched {
		p := c.Path
		if p == "" {
			p = "/"
		}
		param := &proto.NetworkCookieParam{
			Name:     c.Name,
			Value:    c.Value,
			Path:     p,
			Secure:   isHTTPS,
			HTTPOnly: c.HTTPOnly,
		}
		if c.HostOnly || !strings.HasPrefix(c.Domain, ".") {
			param.URL = reqURL
		} else {
			param.Domain = c.Domain
		}
		if !c.Expires.IsZero() {
			param.Expires = proto.TimeSinceEpoch(c.Expires.Unix())
		}
		out = append(out, param)
	}
	return out
}
