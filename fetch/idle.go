package fetch

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
)

// Network-quiet settle — the one policy behind the implicit post-load
// settle and the wait-idle verb (it replaced the fixed 2 s pause). A page
// is idle once no request has been in flight for netQuietWindow; every
// wait is bounded by a cap so a long-polling or streaming page still
// returns.

// DefaultIdleWait (ms) bounds a bare wait-idle and the implicit post-load
// settle: the old fixed 2 s, kept as the CEILING — a static page now
// returns in ~500 ms, a hydrating one gets up to the same 2 s as before.
const DefaultIdleWait = 2000

const (
	netQuietWindow = 500 * time.Millisecond
	idlePoll       = 50 * time.Millisecond
)

// netIdle tracks in-flight requests on one page. rod pushes events on
// the consumer goroutine (the wait loop trackIdle returns); quietFor
// reads under mu from the fetch goroutine. Requests are a SET, not a
// counter: a redirect re-announces the same request id (RedirectResponse
// set) and only its final hop reports completion — a counter would drift
// positive and the page would never look idle.
type netIdle struct {
	mu       sync.Mutex
	inflight map[proto.NetworkRequestID]struct{}
	last     time.Time
}

// trackIdle enables the Network domain and subscribes BEFORE navigation
// — the document request itself must count, or a slow subresource would
// read as "quiet". Run the returned wait on its own goroutine; it ends
// with the page ctx (a void callback never resolves it).
func trackIdle(page *rod.Page) (idle *netIdle, wait func(), err error) {
	if err := (proto.NetworkEnable{}).Call(page); err != nil {
		return nil, nil, fmt.Errorf("fetch: enable network events: %w", err)
	}
	n := &netIdle{inflight: map[proto.NetworkRequestID]struct{}{}, last: time.Now()}
	return n, page.EachEvent(
		func(e *proto.NetworkRequestWillBeSent) { n.start(e.RequestID) },
		func(e *proto.NetworkLoadingFinished) { n.done(e.RequestID) },
		func(e *proto.NetworkLoadingFailed) { n.done(e.RequestID) },
	), nil
}

func (n *netIdle) start(id proto.NetworkRequestID) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.inflight[id] = struct{}{}
	n.last = time.Now()
}

func (n *netIdle) done(id proto.NetworkRequestID) {
	n.mu.Lock()
	defer n.mu.Unlock()
	delete(n.inflight, id)
	n.last = time.Now()
}

// quietFor reports how long the wire has been silent; 0 while anything
// is in flight.
func (n *netIdle) quietFor() time.Duration {
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.inflight) > 0 {
		return 0
	}
	return time.Since(n.last)
}

// wait blocks until the page has been quiet for netQuietWindow or cap
// elapses, whichever comes first. A cap reached is not an error: the
// caller's budget was spent, the page is taken as it is.
func (n *netIdle) wait(ctx context.Context, cap time.Duration) error {
	deadline := time.NewTimer(cap)
	defer deadline.Stop()
	tick := time.NewTicker(idlePoll)
	defer tick.Stop()
	for {
		if n.quietFor() >= netQuietWindow {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return nil
		case <-tick.C:
		}
	}
}
