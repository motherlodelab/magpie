package crawl

import (
	"context"
	"errors"

	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/core"
	"github.com/motherlodelab/magpie/selector"
)

// extractMultiOrNested serves cached multi-array or depth-2 nested-list pages
// via Applier.ApplyAll, observing missing dot-paths in the healer and falling
// back to per-page LLM extraction on miss.
func (c *crawlContext) extractMultiOrNested(
	ctx context.Context,
	st *domainState,
	cl core.Cleaned,
	domain, finalURL, html string,
	listProps []string,
	listProp string,
) (core.PageResult, error) {
	applier := selector.NewApplier(st.doc, c.opts.Schema)
	md := cl.Page.Markdown
	if md == "" && html != "" {
		if cleaned, cerr := clean.Clean(ctx, clean.RawPage{HTML: []byte(html), URL: cl.Task.URL, FinalURL: finalURL}); cerr == nil {
			md = cleaned.Markdown
		}
	}
	rec, nulls := applier.ApplyAll(html, cl.Sidecar)
	var triggered []string
	for _, f := range nulls {
		if trig := st.healer.Observe(f, true); len(trig) > 0 {
			triggered = append(triggered, trig...)
		}
	}
	for _, f := range observedDocKeys(st.doc) {
		if !containsString(nulls, f) {
			if trig := st.healer.Observe(f, false); len(trig) > 0 {
				triggered = append(triggered, trig...)
			}
		}
	}
	if len(nulls) == 0 {
		c.recordCacheHit(finalURL, domain)
	} else {
		c.recordCacheMiss()
		res, err := c.extractOne(ctx, md, cl.Sidecar, "extract", "")
		if err != nil {
			if errors.Is(err, ErrCostCeiling) {
				return core.PageResult{}, err
			}
			return core.PageResult{Task: cl.Task, Record: rec, Records: projectItems(rec, listProp)}, nil
		}
		rec = res.Record
		if validRequired(res.Record, c.required) && listRetainedAll(res.Record, listProps) {
			st.healer.Retain(selector.SynthSample{URL: finalURL, HTML: html, Sidecar: cl.Sidecar, Truth: res.Record})
		}
	}
	if len(triggered) > 0 {
		c.healField(ctx, st, domain, finalURL, html, md, cl.Sidecar, triggered)
	}
	st.cachedPages++
	if st.cachedPages%25 == 0 {
		c.flushNullRates(st, domain)
	}
	return core.PageResult{Task: cl.Task, Record: rec, Records: projectItems(rec, listProp)}, nil
}

func observedDocKeys(doc selector.SelectorDoc) []string {
	var out []string
	for f := range doc.Fields {
		out = append(out, f)
	}
	var walk func(it *selector.ItemSelector)
	walk = func(it *selector.ItemSelector) {
		if it == nil {
			return
		}
		for f := range it.Fields {
			out = append(out, f)
		}
		for _, sub := range it.SubItems {
			walk(sub)
		}
	}
	if len(doc.Items) > 0 {
		for _, it := range doc.Items {
			walk(it)
		}
	} else {
		walk(doc.Item)
	}
	return out
}
