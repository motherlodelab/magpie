package fetch

import (
	"errors"
	"fmt"
	"os"
	"sync"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/launcher"
	"github.com/go-rod/rod/lib/launcher/flags"
)

// Pool is a bounded set of warm browsers shared across requests. Each
// session (Fetcher) borrows a browser on first use and returns it at
// Close, so a run pays the launch once instead of per read — and never
// the 1 s kill delay a throwaway browser paid. Browsers launch lazily and
// only under contention: a sequential run pays exactly one launch.
//
// CDP mode: the pool connects to the remote browser; anything that browser
// owns — its profile, extensions, policies, other clients — is shared by
// every request against it.
type Pool struct {
	cfg PoolOptions
	mu  sync.Mutex
	// live holds every started browser; a failed launch never lands here.
	live   []*pooledBrowser
	closed bool
}

// PoolOptions is a launch config plus the size cap. One pool serves ONE
// config: a launched browser's proxy and endpoint are fixed.
type PoolOptions struct {
	// Size is the max warm browsers; 0 = DefaultPoolSize.
	Size int
	// CDP is a remote endpoint (RodFetcher.CDP); empty = launch locally.
	CDP string
	// Proxy is the launcher --proxy-server line (RodFetcher.Proxy).
	Proxy string
}

// DefaultPoolSize: one browser serves a sequential run; a second absorbs
// a concurrent batch's tabs across two Chrome processes. More needs a
// caller that measured it.
const DefaultPoolSize = 2

// ErrPoolClosed: a session was requested from a pool that already shut down.
var ErrPoolClosed = errors.New("fetch: browser pool is closed")

type pooledBrowser struct {
	b     *rod.Browser
	l     *launcher.Launcher // nil with CDP: nothing to kill or clean up
	creds *proxyCreds        // optional HTTP/HTTPS proxy credentials for CDP auth
	busy  int                // sessions currently borrowed against it
}

func (o PoolOptions) size() int {
	if o.Size > 0 {
		return o.Size
	}
	return DefaultPoolSize
}

// NewPool constructs without launching (launch is lazy, on first borrow).
func NewPool(opts PoolOptions) *Pool { return &Pool{cfg: opts} }

// launchBrowser is the process-launch seam (rod's Launcher.Launch): the
// browser-tier launch counter wraps it.
var launchBrowser = func(l *launcher.Launcher) (string, error) { return l.Launch() }

// Fetcher returns a session on this pool: a RodFetcher whose browser is
// borrowed on first use and returned by Close. CDP and Proxy mirror the
// pool's launch config — the fetcher cannot choose another.
func (p *Pool) Fetcher() *RodFetcher {
	return &RodFetcher{pool: p, CDP: p.cfg.CDP, Proxy: p.cfg.Proxy, SSRF: resolvedSSRFOptions()}
}

// acquire borrows the least-busy browser, starting a new one only when
// every live one is busy and the cap allows. The launch runs under the
// lock on purpose: a concurrent borrower then sees this one busy and
// starts its own, while a later sequential borrower finds it idle.
func (p *Pool) acquire() (*pooledBrowser, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, ErrPoolClosed
	}
	var best *pooledBrowser
	for _, pb := range p.live {
		if best == nil || pb.busy < best.busy {
			best = pb
		}
	}
	if best != nil && (best.busy == 0 || len(p.live) >= p.cfg.size()) {
		best.busy++
		return best, nil
	}
	b, l, creds, err := startBrowser(p.cfg.CDP, p.cfg.Proxy, nil)
	if err != nil {
		return nil, err
	}
	pb := &pooledBrowser{b: b, l: l, creds: creds, busy: 1}
	p.live = append(p.live, pb)
	return pb, nil
}

func (p *Pool) release(pb *pooledBrowser) {
	p.mu.Lock()
	defer p.mu.Unlock()
	pb.busy--
}

// Close shuts every warm browser down and removes their temp profiles.
// Sessions still borrowed lose their browser (their next CDP call fails);
// shut the pool down after the run that used it, not under it.
func (p *Pool) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil
	}
	p.closed = true
	var err error
	for _, pb := range p.live {
		err = errors.Join(err, shutdownBrowser(pb.b, pb.l))
	}
	p.live = nil
	return err
}

func (p *Pool) isClosed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed
}

var (
	defaultPoolMu sync.Mutex
	defaultPool   *Pool
)

// DefaultPool is the process-wide warm pool for the plain launch config
// (no proxy, no CDP). It recreates itself after ClosePool, so a shutdown
// is never a wedge for the next caller.
func DefaultPool() *Pool {
	defaultPoolMu.Lock()
	defer defaultPoolMu.Unlock()
	if defaultPool == nil || defaultPool.isClosed() {
		defaultPool = NewPool(PoolOptions{})
	}
	return defaultPool
}

// ClosePool shuts the default pool down. cli.Execute defers it; a library
// embedder must call it at exit (Chrome outlives the process otherwise,
// bar rod's leakless guard).
func ClosePool() error {
	defaultPoolMu.Lock()
	defer defaultPoolMu.Unlock()
	if defaultPool == nil {
		return nil
	}
	return defaultPool.Close()
}

// Session returns a browser session for one run: the default warm pool
// for the plain launch config, or a dedicated single-browser pool when a
// per-run proxy or CDP endpoint is set — a launched browser's proxy and
// endpoint are fixed, so an override cannot share the warm pool. Close
// returns the browser either way; the dedicated pool is shut down too.
func Session(cdp, proxy string) *RodFetcher {
	if cdp == "" && proxy == "" {
		return DefaultPool().Fetcher()
	}
	p := NewPool(PoolOptions{Size: 1, CDP: cdp, Proxy: proxy})
	r := p.Fetcher()
	r.ownPool = p
	return r
}

// shutdownBrowser closes one browser and, for a local launch, removes
// its temp profile (the read's cookie jar must not outlive it).
func shutdownBrowser(b *rod.Browser, l *launcher.Launcher) error {
	var err error
	if b != nil {
		if cerr := b.Close(); cerr != nil {
			err = fmt.Errorf("fetch: close browser: %w", cerr)
		}
	}
	if l != nil {
		dir := l.Get(flags.UserDataDir)
		l.Kill()
		l.Cleanup()                                 // waits for exit, then removes dir — but drops RemoveAll's error
		if rerr := os.RemoveAll(dir); rerr != nil { // no-op when Cleanup removed it; else the failure surfaces
			err = errors.Join(err, fmt.Errorf("fetch: remove browser profile %s: %w", dir, rerr))
		}
	}
	return err
}
