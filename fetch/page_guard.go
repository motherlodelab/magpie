package fetch

import (
	"context"
	"fmt"
	"slices"
	"sync"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
)

// maxProxyAuthFailures caps consecutive proxy 407 rejections on one page so
// wrong credentials fail promptly with ErrProxyConfig instead of looping.
const maxProxyAuthFailures = 3

// blockedAssetTypes are the subresource types --block-assets refuses.
var blockedAssetTypes = []proto.NetworkResourceType{
	proto.NetworkResourceTypeImage,
	proto.NetworkResourceTypeFont,
	proto.NetworkResourceTypeMedia,
}

// guardOptions configures the unified CDP Fetch guard for a single page.
type guardOptions struct {
	BlockAssets   bool
	BlockTrackers bool
	ProxyCreds    *proxyCreds
	SSRF          SSRFOptions
	Lookup        LookupFunc
	IsTracker     func(string) bool // optional tracker matcher hook (wired by H10-T06)
}

// authTracker enforces bounded proxy authentication per page so wrong
// credentials fail fast with ErrProxyConfig instead of looping on 407.
type authTracker struct {
	creds         *proxyCreds
	mu            sync.Mutex
	seenReq       map[proto.FetchRequestID]int
	totalFailures int
}

func newAuthTracker(creds *proxyCreds) *authTracker {
	return &authTracker{
		creds:   creds,
		seenReq: make(map[proto.FetchRequestID]int),
	}
}

// decide returns the CDP FetchAuthChallengeResponse for one authRequired
// event. Non-proxy challenges defer to Chromium's Default behavior. Proxy
// challenges supply credentials once per RequestID; a repeat challenge on
// the same RequestID or any challenge after maxProxyAuthFailures consecutive
// rejections cancels auth and returns ErrProxyConfig with the redacted host.
func (a *authTracker) decide(reqID proto.FetchRequestID, ch *proto.FetchAuthChallenge) (*proto.FetchAuthChallengeResponse, error) {
	if ch == nil || ch.Source != proto.FetchAuthChallengeSourceProxy || a.creds == nil {
		return &proto.FetchAuthChallengeResponse{
			Response: proto.FetchAuthChallengeResponseResponseDefault,
		}, nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.seenReq[reqID] > 0 || a.totalFailures >= maxProxyAuthFailures {
		a.seenReq[reqID]++
		a.totalFailures++
		return &proto.FetchAuthChallengeResponse{
			Response: proto.FetchAuthChallengeResponseResponseCancelAuth,
		}, fmt.Errorf("%w: proxy %s rejected credentials (407)", ErrProxyConfig, a.creds.RedactedHost)
	}
	a.seenReq[reqID] = 1
	return &proto.FetchAuthChallengeResponse{
		Response: proto.FetchAuthChallengeResponseResponseProvideCredentials,
		Username: a.creds.User,
		Password: a.creds.Pass,
	}, nil
}

// guardPatterns returns the CDP Fetch.enable pattern list for opts.
// Non-auth, non-tracker renders keep a narrow pattern set (Document + optional
// Image/Font/Media) with zero overhead on other subresources. Auth-proxy and
// tracker-blocking renders use a wildcard "*" pattern, which intercepts all
// requests in CDP and disables Chromium's HTTP cache for that page.
func guardPatterns(opts guardOptions) []*proto.FetchRequestPattern {
	if opts.BlockTrackers || opts.ProxyCreds != nil {
		return []*proto.FetchRequestPattern{{URLPattern: "*"}}
	}
	patterns := make([]*proto.FetchRequestPattern, 0, 1+len(blockedAssetTypes))
	patterns = append(patterns, &proto.FetchRequestPattern{
		URLPattern:   "*",
		ResourceType: proto.NetworkResourceTypeDocument,
	})
	if opts.BlockAssets {
		for _, rt := range blockedAssetTypes {
			patterns = append(patterns, &proto.FetchRequestPattern{
				URLPattern:   "*",
				ResourceType: rt,
			})
		}
	}
	return patterns
}

// shouldBlockTracker reports whether a paused subresource request should be
// aborted by --block-trackers. Top-level Document navigations are never
// aborted so first-party pages on domains that also host trackers remain
// reachable.
func shouldBlockTracker(opts guardOptions, ev *proto.FetchRequestPaused) bool {
	if !opts.BlockTrackers || opts.IsTracker == nil || ev == nil || ev.Request == nil {
		return false
	}
	if ev.ResourceType == proto.NetworkResourceTypeDocument {
		return false
	}
	return opts.IsTracker(ev.Request.URL)
}

// startPageGuard enables a single unified CDP Fetch session on page covering
// SSRF document validation, --block-assets, optional tracker blocking, and
// HTTP/HTTPS proxy authentication (Fetch.authRequired). The returned error
// channel carries the first fatal guard refusal (SSRF or proxy 407). The
// returned stop function cancels the guard context and waits for the event
// goroutine to exit.
func startPageGuard(page *rod.Page, opts guardOptions) (<-chan error, func(), error) {
	if err := (proto.FetchEnable{
		Patterns:           guardPatterns(opts),
		HandleAuthRequests: opts.ProxyCreds != nil,
	}).Call(page); err != nil {
		return nil, nil, fmt.Errorf("fetch: guard navigation: %w", err)
	}

	refused := make(chan error, 1)
	recordErr := func(err error) {
		if err == nil {
			return
		}
		select {
		case refused <- err:
		default:
		}
	}

	guardCtx, cancel := context.WithCancel(page.GetContext())
	guardPage := page.Context(guardCtx)
	auth := newAuthTracker(opts.ProxyCreds)

	failReq := func(id proto.FetchRequestID) {
		if err := (proto.FetchFailRequest{
			RequestID:   id,
			ErrorReason: proto.NetworkErrorReasonBlockedByClient,
		}).Call(guardPage); err != nil {
			return // best-effort on closing/canceled page
		}
	}

	wait := guardPage.EachEvent(
		func(ev *proto.FetchRequestPaused) {
			if opts.BlockAssets && slices.Contains(blockedAssetTypes, ev.ResourceType) {
				failReq(ev.RequestID)
				return
			}
			if shouldBlockTracker(opts, ev) {
				failReq(ev.RequestID)
				return
			}
			if ev.ResourceType == proto.NetworkResourceTypeDocument && ev.Request != nil {
				if verr := ValidateURL(guardCtx, ev.Request.URL, opts.Lookup, opts.SSRF); verr != nil {
					recordErr(verr)
					failReq(ev.RequestID)
					return
				}
			}
			if err := (proto.FetchContinueRequest{
				RequestID: ev.RequestID,
			}).Call(guardPage); err != nil {
				return // best-effort on closing/canceled page
			}
		},
		func(ev *proto.FetchAuthRequired) {
			resp, err := auth.decide(ev.RequestID, ev.AuthChallenge)
			if err != nil {
				recordErr(err)
			}
			if err := (proto.FetchContinueWithAuth{
				RequestID:             ev.RequestID,
				AuthChallengeResponse: resp,
			}).Call(guardPage); err != nil {
				return // best-effort on closing/canceled page
			}
		},
	)

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		wait()
	}()

	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			cancel()
			wg.Wait()
		})
	}
	return refused, stop, nil
}
