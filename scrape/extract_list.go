package scrape

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/selector"
)

// isMultiOrNestedList reports whether sch declares multiple top-level
// array-of-objects properties or any depth-2 nested array-of-objects property.
func isMultiOrNestedList(sch *extract.Schema) bool {
	props := selector.ListProperties(sch)
	if len(props) > 1 {
		return true
	}
	for _, lp := range props {
		if len(selector.SubListProperties(sch, lp)) > 0 {
			return true
		}
	}
	return false
}

// selectorApplyAll applies a cached SelectorDoc via Applier.ApplyAll.
func selectorApplyAll(docJSON string, sch *extract.Schema, html []byte, sidecar json.RawMessage) (map[string]any, []string) {
	var doc selector.SelectorDoc
	if err := json.Unmarshal([]byte(docJSON), &doc); err != nil {
		return nil, []string{"*"}
	}
	return selector.NewApplier(doc, sch).ApplyAll(string(html), sidecar)
}

// mergeMissingFields fills only the missing dot-paths (e.g. "title",
// "products.name", "products.variants.promo_badge") from llmRec into cached,
// preserving all deterministically-extracted healthy fields.
func mergeMissingFields(cached, llmRec map[string]any, missing []string) map[string]any {
	if cached == nil {
		cached = map[string]any{}
	}
	if llmRec == nil {
		return cached
	}
	for _, path := range missing {
		parts := strings.Split(path, ".")
		switch len(parts) {
		case 1:
			if v, ok := llmRec[parts[0]]; ok {
				cached[parts[0]] = v
			}
		case 2:
			prop, field := parts[0], parts[1]
			cArr, cOK := cached[prop].([]any)
			lArr, lOK := llmRec[prop].([]any)
			if !lOK {
				continue
			}
			if !cOK || len(cArr) != len(lArr) {
				cached[prop] = lArr
				continue
			}
			for i := range cArr {
				cm, cok := cArr[i].(map[string]any)
				lm, lok := lArr[i].(map[string]any)
				if cok && lok {
					if v, present := lm[field]; present {
						cm[field] = v
					}
				}
			}
		case 3:
			prop, subProp, field := parts[0], parts[1], parts[2]
			cArr, cOK := cached[prop].([]any)
			lArr, lOK := llmRec[prop].([]any)
			if !lOK {
				continue
			}
			if !cOK || len(cArr) != len(lArr) {
				cached[prop] = lArr
				continue
			}
			for i := range cArr {
				cm, cok := cArr[i].(map[string]any)
				lm, lok := lArr[i].(map[string]any)
				if !cok || !lok {
					continue
				}
				cSub, csOK := cm[subProp].([]any)
				lSub, lsOK := lm[subProp].([]any)
				if !lsOK {
					continue
				}
				if !csOK || len(cSub) != len(lSub) {
					cm[subProp] = lSub
					continue
				}
				for j := range cSub {
					csm, csok := cSub[j].(map[string]any)
					lsm, lsok := lSub[j].(map[string]any)
					if csok && lsok {
						if v, present := lsm[field]; present {
							csm[field] = v
						}
					}
				}
			}
		}
	}
	return cached
}

// applyCachedWithFallback runs ApplyAll for multi-array / nested-list schemas:
// if all fields hit, returns 0-LLM cached result; if some fields are missing,
// runs LLM fallback and merges only the missing dot-paths into the cached record.
// For nested single-list schemas (selector.ListProperty ok), it iterates
// snapshots and populates base.Records and base.Pages to match the uncached path.
func applyCachedWithFallback(
	ctx context.Context,
	d Deps,
	runID string,
	ex extract.Extractor,
	o Options,
	html []byte,
	snapshots []fetch.PageSnapshot,
	cleaned clean.CleanedPage,
	finalDomain string,
	docJSON string,
	base Result,
) (Result, bool, error) {
	listProp, isSingleList := selector.ListProperty(o.Schema)
	if isSingleList {
		pages := snapshots
		if len(pages) == 0 {
			pages = []fetch.PageSnapshot{{URL: cleaned.FinalURL, HTML: html}}
		}
		var allItems []map[string]any
		var lastRec map[string]any
		var lastMissing []string
		allClean := true
		for _, snap := range pages {
			rec, missing := selectorApplyAll(docJSON, o.Schema, snap.HTML, cleaned.StructuredData)
			lastRec, lastMissing = rec, missing
			if len(missing) > 0 {
				allClean = false
				break
			}
			allItems = append(allItems, projectItems(rec, listProp)...)
		}
		if allClean {
			recordScrapeCacheHit(d.DB, runID, cleaned.FinalURL, finalDomain)
			base.Record = lastRec
			base.Records = dedupeItems(allItems, o.Schema)
			base.Pages = len(pages)
			base.FromCache = true
			return base, true, nil
		}
		if len(pages) > 1 {
			return base, false, nil
		}
		recordScrapeCacheMiss(d.DB, runID)
		promptText := "Extract structured data.\n" + string(cleaned.StructuredData) + "\n" + cleaned.Markdown
		if err := CheckCostCeiling(d.DB, runID, o.Provider, o.Model, promptText, o.MaxCost); err != nil {
			return base, true, err
		}
		start := time.Now()
		res, err := ex.Extract(ctx, extract.ExtractInput{
			Markdown: cleaned.Markdown, StructuredData: cleaned.StructuredData, Schema: o.Schema,
		})
		if err != nil {
			return base, true, err
		}
		logScrapeExtract(runID, cleaned.FinalURL, res.Provider, res.Model, time.Since(start).Milliseconds(), res.Usage.USDEstimate)
		base.Record = mergeMissingFields(lastRec, res.Record, lastMissing)
		base.Records = dedupeItems(projectItems(base.Record, listProp), o.Schema)
		base.Pages = 1
		base.Usage = res.Usage
		base.Provider = res.Provider
		base.Model = res.Model
		return base, true, nil
	}
	rec, missing := selectorApplyAll(docJSON, o.Schema, html, cleaned.StructuredData)
	if len(missing) == 0 {
		recordScrapeCacheHit(d.DB, runID, cleaned.FinalURL, finalDomain)
		base.Record = rec
		base.FromCache = true
		return base, true, nil
	}
	recordScrapeCacheMiss(d.DB, runID)
	promptText := "Extract structured data.\n" + string(cleaned.StructuredData) + "\n" + cleaned.Markdown
	if err := CheckCostCeiling(d.DB, runID, o.Provider, o.Model, promptText, o.MaxCost); err != nil {
		return base, true, err
	}
	start := time.Now()
	res, err := ex.Extract(ctx, extract.ExtractInput{
		Markdown: cleaned.Markdown, StructuredData: cleaned.StructuredData, Schema: o.Schema,
	})
	if err != nil {
		return base, true, err
	}
	logScrapeExtract(runID, cleaned.FinalURL, res.Provider, res.Model, time.Since(start).Milliseconds(), res.Usage.USDEstimate)
	base.Record = mergeMissingFields(rec, res.Record, missing)
	base.Usage = res.Usage
	base.Provider = res.Provider
	base.Model = res.Model
	return base, true, nil
}
