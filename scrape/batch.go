package scrape

import (
	"context"
	"fmt"

	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/plugin/wasm"

	"golang.org/x/sync/errgroup"
)

// MaxBatchURLs bounds one batch call: collect-then-write holds every
// result, so the cap is the memory bound.
const MaxBatchURLs = 100

// DefaultBatchConcurrency matches crawl's --concurrency default.
const DefaultBatchConcurrency = 8

// BatchOptions configures a batch scrape: every run shares one
// scope/profile/extraction config, bounded by Concurrency.
type BatchOptions struct {
	Concurrency int
	Render      string
	Profile     string
	Browser     string // TLS fingerprint: chrome|firefox|random ("" = stock)
	Cookies     string
	Session     string // saved login session domain (`magpie session ls`)
	Lang        string // verbatim Accept-Language override
	Scope       clean.Scope
	// Schema extracts records instead of markdown-only (nil = off);
	// Vertical selects a zero-LLM extractor (explicit ignores Schema).
	Schema   *extract.Schema
	Vertical string
	Headers  []string
	CDP      string
	// Provider/Model/MaxCost ride extraction runs (markdown-only ones
	// never build an extractor, so "" is fine there).
	Provider       string
	Model          string
	MaxCost        float64
	WASMTransforms []string
	// WASMChain is an optional caller-owned precompiled WASM chain applied
	// before any per-call WASMTransforms paths. Batch does not close WASMChain.
	WASMChain *wasm.Chain
}

// BatchItem is one per-URL record: errors are data (ok:false + error
// string), never a whole-batch abort.
type BatchItem struct {
	RunID    string `json:"-"`
	URL      string `json:"url"`
	OK       bool   `json:"ok"`
	Title    string `json:"title,omitempty"`
	Markdown string `json:"markdown,omitempty"`
	Error    string `json:"error,omitempty"`
	// Extracted (scalar schema / vertical) and Records (list schema) ride
	// extraction runs; absent on markdown-only ones.
	Extracted map[string]any   `json:"extracted,omitempty"`
	Records   []map[string]any `json:"records,omitempty"`
}

// Batch scrapes every URL with a bounded errgroup fan-out over Run (nil
// schema: markdown-only, zero LLM) and returns records in input order.
// Input validation fails pre-I/O, before any fetch.
func Batch(ctx context.Context, d Deps, urls []string, o BatchOptions) ([]BatchItem, error) {
	if len(urls) > MaxBatchURLs {
		return nil, fmt.Errorf("scrape: batch of %d URLs exceeds max %d", len(urls), MaxBatchURLs)
	}
	if o.Concurrency <= 0 {
		return nil, fmt.Errorf("scrape: batch concurrency %d must be positive", o.Concurrency)
	}
	if o.Session != "" {
		if _, err := resolveSession(o.Session, ""); err != nil {
			return nil, err
		}
	}
	extra, err := loadWASMChain(ctx, o.WASMTransforms)
	if err != nil {
		return nil, err
	}
	defer func() { _ = extra.Close(context.WithoutCancel(ctx)) }() //nolint:errcheck // teardown unactionable
	chain := wasm.JoinChains(o.WASMChain, extra)
	out := make([]BatchItem, len(urls))
	var g errgroup.Group
	g.SetLimit(o.Concurrency)
	for i, u := range urls {
		g.Go(func() error {
			item := runOne(ctx, d, u, o, chain)
			out[i] = item
			return nil
		})
	}
	_ = g.Wait() //nolint:errcheck // item errors are data in out[i]; Wait only reports group misuse
	return out, nil
}

// BatchStream is Batch without the cap or the collect step: every finished
// URL reaches sink at once (completion order, from the worker goroutines —
// sink must be safe for concurrent use), so a 10k-URL file never holds
// its results in RAM. The CLI streams through it; the MCP tool stays on
// the capped, input-ordered Batch.
func BatchStream(ctx context.Context, d Deps, urls []string, o BatchOptions, sink func(BatchItem)) error {
	if o.Concurrency <= 0 {
		return fmt.Errorf("scrape: batch concurrency %d must be positive", o.Concurrency)
	}
	if o.Session != "" {
		if _, err := resolveSession(o.Session, ""); err != nil {
			return err
		}
	}
	extra, err := loadWASMChain(ctx, o.WASMTransforms)
	if err != nil {
		return err
	}
	defer func() { _ = extra.Close(context.WithoutCancel(ctx)) }() //nolint:errcheck // teardown unactionable
	chain := wasm.JoinChains(o.WASMChain, extra)
	var g errgroup.Group
	g.SetLimit(o.Concurrency)
	for _, u := range urls {
		g.Go(func() error {
			sink(runOne(ctx, d, u, o, chain))
			return nil // item errors are data
		})
	}
	return g.Wait()
}

// runOne is one batch item: Run under the shared options, the outcome
// mapped to the item shape.
func runOne(ctx context.Context, d Deps, u string, o BatchOptions, chain *wasm.Chain) BatchItem {
	res, err := Run(ctx, d, u, Options{
		Render: o.Render, Profile: o.Profile, Browser: o.Browser, Cookies: o.Cookies, Session: o.Session, Lang: o.Lang, Scope: o.Scope,
		Schema: o.Schema, Vertical: o.Vertical, Headers: o.Headers, CDP: o.CDP,
		Provider: o.Provider, Model: o.Model, MaxCost: o.MaxCost,
		WASMChain: chain,
	})
	if err != nil {
		return BatchItem{RunID: res.RunID, URL: u, Error: err.Error()}
	}
	return BatchItem{RunID: res.RunID, URL: u, OK: true, Title: res.Title, Markdown: res.Markdown, Extracted: res.Record, Records: res.Records}
}
