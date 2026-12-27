package scrape

// List-schema helpers for Run (D10): a cached list doc applied to every
// snapshot, the LLM record's list property projected to items, and the
// dedup that cumulative scroll snapshots make mandatory. Split from
// scrape.go at the 500-line hygiene bar.

import (
	"encoding/json"

	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/selector"
)

// selectorApplyList applies a cached list doc to every snapshot and
// concatenates the items; nulls is the union across snapshots.
func selectorApplyList(docJSON string, sch *extract.Schema, snaps []fetch.PageSnapshot, sidecar json.RawMessage) ([]map[string]any, []string) {
	var doc selector.SelectorDoc
	if err := json.Unmarshal([]byte(docJSON), &doc); err != nil {
		return nil, []string{"*"}
	}
	applier := selector.NewApplier(doc, sch)
	var records []map[string]any
	seen := map[string]bool{}
	var nulls []string
	for _, snap := range snaps {
		recs, ns := applier.ApplyList(string(snap.HTML), sidecar)
		records = append(records, recs...)
		for _, n := range ns {
			if !seen[n] {
				seen[n] = true
				nulls = append(nulls, n)
			}
		}
	}
	return records, nulls
}

// projectItems turns an LLM record's list property into item records.
func projectItems(rec map[string]any, listProp string) []map[string]any {
	arr, ok := rec[listProp].([]any)
	if !ok {
		return nil
	}
	out := make([]map[string]any, 0, len(arr))
	for _, e := range arr {
		if m, ok := e.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// dedupeItems keeps the first occurrence per key: the schema's
// x-magpie.dedup_key field, else the exact canonical item (mandatory for
// cumulative scroll snapshots).
func dedupeItems(records []map[string]any, sch *extract.Schema) []map[string]any {
	key := sch.Hints.DedupKey
	seen := map[string]bool{}
	out := records[:0]
	for _, r := range records {
		k := selector.CanonicalJSON(r)
		if key != "" {
			if v, ok := r[key]; ok && v != nil {
				k = selector.CanonicalJSON(v)
			}
		}
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, r)
	}
	return out
}
