package crawl

import (
	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/selector"
)

// dedup drops repeated list items at the sink, per run, in memory.
type dedup struct {
	key  string // "" = exact CanonicalJSON of the item; else a field name
	seen map[string]struct{}
}

// maxDedupKeys caps the set; past it every item is kept (a 1M-item run
// has bigger problems than a few repeats).
// ponytail: persisted/cross-run dedup is F-31 territory.
const maxDedupKeys = 1 << 20

func newDedup(key string) *dedup {
	return &dedup{key: key, seen: map[string]struct{}{}}
}

// drop reports whether item was seen before in this run (and records it).
func (d *dedup) drop(item map[string]any) bool {
	var k string
	if d.key != "" {
		if v, ok := item[d.key]; ok && v != nil {
			k = selector.CanonicalJSON(v)
		} else {
			return false // no key value: not deduplicable, keep
		}
	} else {
		k = selector.CanonicalJSON(item)
	}
	if _, dup := d.seen[k]; dup {
		return true
	}
	if len(d.seen) < maxDedupKeys {
		d.seen[k] = struct{}{}
	}
	return false
}

// dedupKeyFor is the one home for the key chain: the explicit option, else
// the schema's x-magpie.dedup_key hint, else "" (exact).
func dedupKeyFor(opt string, sch *extract.Schema) string {
	if opt != "" {
		return opt
	}
	if sch != nil && sch.Hints.DedupKey != "" {
		return sch.Hints.DedupKey
	}
	return ""
}
