package scrape

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"strings"

	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/core"
	"github.com/motherlodelab/magpie/crawl"
	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/selector"
	"github.com/motherlodelab/magpie/store"
	"github.com/motherlodelab/magpie/vertical"
)

// ErrHealTooFew marks a selector heal that collected fewer than 2 usable
// samples from the seed site (ExitCode → 3).
var ErrHealTooFew = errors.New("scrape: too few usable samples")

// ErrHealNoExtractor marks a selector heal that could not relocate
// deterministically and has no LLM extractor configured (ExitCode → 7).
var ErrHealNoExtractor = errors.New("scrape: heal requires an extractor")

// HealOptions configures one selector re-synthesis pass.
type HealOptions struct {
	Domain    string
	SeedURL   string
	Provider  string
	Model     string
	Schema    *extract.Schema
	Extractor extract.Extractor
	Fetcher   vertical.Fetcher // nil ⇒ fetch.NewStaticFetcher()
	MaxCost   float64
}

// HealResult summarizes a successful Heal pass.
type HealResult struct {
	Samples int
	Fields  int
	Method  string // "deterministic" | "llm"
}

// Heal runs a bounded BFS from o.SeedURL. When a prior cached SelectorDoc
// with ElementFP fingerprints exists for (o.Domain, SchemaHash), it tries
// truth-free deterministic relocation first (0 LLM calls). If relocation
// declines or no prior fingerprints exist, it falls back to LLM extraction
// + selector.Synthesize over the fetched pages (enforcing CheckCostCeiling
// before each LLM call).
func Heal(ctx context.Context, db *store.DB, runID string, o HealOptions) (HealResult, error) {
	if db == nil {
		return HealResult{}, fmt.Errorf("scrape: heal requires a store DB")
	}
	if strings.TrimSpace(o.Domain) == "" {
		return HealResult{}, fmt.Errorf("scrape: heal requires a domain")
	}
	if strings.TrimSpace(o.SeedURL) == "" {
		return HealResult{}, fmt.Errorf("scrape: heal requires a seed URL")
	}
	if o.Schema == nil {
		return HealResult{}, fmt.Errorf("scrape: heal requires a schema")
	}

	hash := selector.SchemaHash(o.Schema)
	var oldDoc selector.SelectorDoc
	hasPriorFPs := false
	if rawOld, ok, _ := db.GetSelectors(o.Domain, hash); ok && rawOld != "" {
		if uerr := json.Unmarshal([]byte(rawOld), &oldDoc); uerr == nil {
			if len(oldDoc.Fingerprints) > 0 || (oldDoc.Item != nil && oldDoc.Item.ContainerFP.Tag != "") {
				hasPriorFPs = true
			}
		}
	}
	if o.Extractor == nil && !hasPriorFPs {
		return HealResult{}, fmt.Errorf("%w", ErrHealNoExtractor)
	}

	f := o.Fetcher
	if f == nil {
		sf, err := fetch.NewStaticFetcher()
		if err != nil {
			return HealResult{}, err
		}
		defer func() { _ = sf.Close() }() //nolint:errcheck // close unactionable
		f = sf
	}

	type fetchedPage struct {
		rawURL   string
		finalURL string
		html     []byte
		cleaned  clean.CleanedPage
	}
	seen := map[string]bool{o.SeedURL: true}
	queue := []string{o.SeedURL}
	var fetched []fetchedPage
	// Fetch bounded BFS pages first (zero LLM calls). Cap at 6 fetched pages
	// (3 when deterministic heal is possible and succeeds on the first 3).
	maxFetch := 6
	for len(queue) > 0 && len(fetched) < maxFetch {
		if err := ctx.Err(); err != nil {
			return HealResult{}, err
		}
		rawURL := queue[0]
		queue = queue[1:]
		resp, ferr := f.Fetch(ctx, fetch.FetchRequest{URL: rawURL})
		if ferr != nil {
			if err := ctx.Err(); err != nil {
				return HealResult{}, err
			}
			continue
		}
		if resp == nil || resp.StatusCode/100 != 2 {
			continue
		}
		finalURL := resp.FinalURL
		if finalURL == "" {
			finalURL = rawURL
		}
		cleaned, cerr := clean.Clean(ctx, clean.RawPage{HTML: resp.HTML, URL: rawURL, FinalURL: finalURL})
		if cerr != nil {
			if err := ctx.Err(); err != nil {
				return HealResult{}, err
			}
			continue
		}
		fetched = append(fetched, fetchedPage{rawURL: rawURL, finalURL: finalURL, html: resp.HTML, cleaned: cleaned})
		for _, link := range harvestLinks(resp.HTML, finalURL, o.Domain) {
			if !seen[link] && len(queue)+len(fetched) < 6 {
				seen[link] = true
				queue = append(queue, link)
			}
		}
		// Once we have 3 fetched pages and prior fingerprints, try deterministic
		// heal immediately so we don't fetch extra pages unnecessarily.
		if hasPriorFPs && len(fetched) == 3 {
			break
		}
	}

	if hasPriorFPs && len(fetched) >= 2 {
		htmls := make([]string, len(fetched))
		for i, p := range fetched {
			htmls[i] = string(p.html)
		}
		if healed, ok := selector.RelocateDocBlind(htmls, oldDoc, o.Schema); ok {
			healed.Domain = o.Domain
			raw, err := json.Marshal(healed)
			if err != nil {
				return HealResult{}, err
			}
			if err := db.PutSelectors(o.Domain, hash, string(raw), healed.SamplesUsed); err != nil {
				return HealResult{}, err
			}
			if runID != "" {
				if cerr := db.IncrementRunCounters(runID, 0, 1, 0); cerr != nil {
					fmt.Fprintf(os.Stderr, "warning: increment run counters: %v\n", cerr)
				}
			}
			core.LogEvent(slog.LevelInfo, core.EventCacheHeal, core.LogFields{
				RunID:  runID,
				URL:    o.SeedURL,
				Domain: o.Domain,
				Status: "healed_deterministic",
			})
			fields := len(healed.Fields)
			if healed.Item != nil {
				fields += len(healed.Item.Fields)
			}
			return HealResult{Samples: len(fetched), Fields: fields, Method: "deterministic"}, nil
		}
	}

	if o.Extractor == nil {
		return HealResult{}, fmt.Errorf("%w: deterministic heal below threshold and no LLM extractor configured", ErrHealNoExtractor)
	}

	// LLM fallback: extract ground truth over the already-fetched pages first
	// (no duplicate fetches!), then continue BFS if more usable samples are needed.
	var samples []selector.SynthSample
	extractPage := func(p fetchedPage) error {
		if cerr := CheckCostCeiling(db, runID, o.Provider, o.Model, p.cleaned.Markdown, o.MaxCost); cerr != nil {
			return cerr
		}
		res, xerr := o.Extractor.Extract(ctx, extract.ExtractInput{
			Markdown: p.cleaned.Markdown, StructuredData: p.cleaned.StructuredData,
			Schema: o.Schema, Purpose: "synth",
		})
		if xerr != nil {
			if errors.Is(xerr, crawl.ErrCostCeiling) {
				return xerr
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			return nil
		}
		if !healRetains(res.Record, o.Schema) {
			return nil
		}
		samples = append(samples, selector.SynthSample{URL: p.finalURL, HTML: string(p.html), Sidecar: p.cleaned.StructuredData, Truth: res.Record})
		return nil
	}

	for _, p := range fetched {
		if len(samples) >= 3 {
			break
		}
		if err := ctx.Err(); err != nil {
			return HealResult{}, err
		}
		if err := extractPage(p); err != nil {
			return HealResult{}, err
		}
	}
	for len(queue) > 0 && len(samples) < 3 {
		if err := ctx.Err(); err != nil {
			return HealResult{}, err
		}
		rawURL := queue[0]
		queue = queue[1:]
		resp, ferr := f.Fetch(ctx, fetch.FetchRequest{URL: rawURL})
		if ferr != nil {
			if err := ctx.Err(); err != nil {
				return HealResult{}, err
			}
			continue
		}
		if resp == nil || resp.StatusCode/100 != 2 {
			continue
		}
		finalURL := resp.FinalURL
		if finalURL == "" {
			finalURL = rawURL
		}
		cleaned, cerr := clean.Clean(ctx, clean.RawPage{HTML: resp.HTML, URL: rawURL, FinalURL: finalURL})
		if cerr != nil {
			if err := ctx.Err(); err != nil {
				return HealResult{}, err
			}
			continue
		}
		p := fetchedPage{rawURL: rawURL, finalURL: finalURL, html: resp.HTML, cleaned: cleaned}
		if err := extractPage(p); err != nil {
			return HealResult{}, err
		}
		for _, link := range harvestLinks(resp.HTML, finalURL, o.Domain) {
			if !seen[link] && len(queue)+len(samples) < 6 {
				seen[link] = true
				queue = append(queue, link)
			}
		}
	}
	if len(samples) < 2 {
		return HealResult{}, fmt.Errorf("%w: only %d usable sample(s) from %s; need at least 2", ErrHealTooFew, len(samples), o.SeedURL)
	}
	var propose selector.ProposeFunc
	if hasPriorFPs {
		propose = selector.NewDeterministicProposer(oldDoc, o.Schema)
	}
	doc, err := selector.Synthesize(ctx, samples, o.Schema, propose, nil)
	if err != nil {
		return HealResult{}, err
	}
	doc.Domain = o.Domain
	raw, err := json.Marshal(doc)
	if err != nil {
		return HealResult{}, err
	}
	if err := db.PutSelectors(o.Domain, hash, string(raw), doc.SamplesUsed); err != nil {
		return HealResult{}, err
	}
	if runID != "" {
		if cerr := db.IncrementRunCounters(runID, 0, 1, 0); cerr != nil {
			fmt.Fprintf(os.Stderr, "warning: increment run counters: %v\n", cerr)
		}
	}
	core.LogEvent(slog.LevelInfo, core.EventCacheHeal, core.LogFields{
		RunID:  runID,
		URL:    o.SeedURL,
		Domain: o.Domain,
		Status: "healed",
	})
	fields := len(doc.Fields)
	if doc.Item != nil {
		fields += len(doc.Item.Fields)
	}
	return HealResult{Samples: len(samples), Fields: fields, Method: "llm"}, nil
}

// healRetains is the heal's sample retention rule: every required field
// non-null, and — for a list schema — at least one item (an empty items
// array is no evidence; the crawl's D8 rule).
func healRetains(rec map[string]any, sch *extract.Schema) bool {
	if !validRequiredLocal(rec, sch) {
		return false
	}
	if name, isList := selector.ListProperty(sch); isList {
		items, ok := rec[name].([]any)
		return ok && len(items) > 0
	}
	return true
}

func validRequiredLocal(rec map[string]any, sch *extract.Schema) bool {
	obj, ok := sch.Raw.(map[string]any)
	if !ok {
		return true
	}
	req, ok := obj["required"].([]any)
	if !ok {
		return true
	}
	for _, r := range req {
		if s, ok := r.(string); ok {
			if v, present := rec[s]; !present || v == nil {
				return false
			}
		}
	}
	return true
}

func harvestLinks(html []byte, pageURL, domain string) []string {
	u, err := url.Parse(pageURL)
	if err != nil || u.Host == "" {
		return nil
	}
	var out []string
	for _, href := range linkHrefs(html) {
		ref, err := url.Parse(href)
		if err != nil {
			continue
		}
		abs := u.ResolveReference(ref)
		if abs.Host == u.Host && abs.Host == domain {
			out = append(out, abs.String())
		}
	}
	return out
}

func linkHrefs(html []byte) []string {
	var out []string
	for _, part := range strings.Split(string(html), "href=\"") {
		if j := strings.Index(part, "\""); j > 0 {
			if h := part[:j]; !strings.Contains(h, " ") && !strings.Contains(h, ">") {
				out = append(out, h)
			}
		}
	}
	return out
}
