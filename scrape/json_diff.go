package scrape

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
)

// ArrayGrowth records newly added items in a JSON array at Path.
type ArrayGrowth struct {
	Path       string `json:"path"`
	AddedCount int    `json:"added_count"`
	AddedItems []any  `json:"added_items,omitempty"`
}

// JSONDiff describes the structural differences between two JSON snapshots.
type JSONDiff struct {
	AddedKeys   []string      `json:"added_keys,omitempty"`
	RemovedKeys []string      `json:"removed_keys,omitempty"`
	ChangedKeys []string      `json:"changed_keys,omitempty"`
	ArrayGrew   []ArrayGrowth `json:"array_grew,omitempty"`
	Summary     string        `json:"summary,omitempty"`
}

// Empty reports whether no structural differences were found.
func (d *JSONDiff) Empty() bool {
	return d == nil || (len(d.AddedKeys) == 0 && len(d.RemovedKeys) == 0 && len(d.ChangedKeys) == 0 && len(d.ArrayGrew) == 0)
}

// CanonicalJSON serializes v with deterministic key ordering (Go's
// encoding/json always sorts map keys).
func CanonicalJSON(v any) (string, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return "", err
	}
	return string(b) + "\n", nil
}

// DiffJSON computes a structural semantic diff between two JSON strings.
// Identical content with reordered object keys returns an empty JSONDiff.
func DiffJSON(prevRaw, curRaw string) (*JSONDiff, error) {
	var prevVal, curVal any
	if err := json.Unmarshal([]byte(prevRaw), &prevVal); err != nil {
		return nil, fmt.Errorf("scrape: json diff: decode previous snapshot: %w", err)
	}
	if err := json.Unmarshal([]byte(curRaw), &curVal); err != nil {
		return nil, fmt.Errorf("scrape: json diff: decode current snapshot: %w", err)
	}
	out := &JSONDiff{}
	var lines []string
	diffJSONWalk("", prevVal, curVal, out, &lines)
	sort.Strings(out.AddedKeys)
	sort.Strings(out.RemovedKeys)
	sort.Strings(out.ChangedKeys)
	if len(lines) > 0 {
		out.Summary = strings.Join(lines, "\n") + "\n"
	}
	return out, nil
}

func diffJSONWalk(path string, prev, cur any, out *JSONDiff, lines *[]string) {
	if reflect.DeepEqual(prev, cur) {
		return
	}
	pm, pok := prev.(map[string]any)
	cm, cok := cur.(map[string]any)
	if pok && cok {
		keySet := make(map[string]bool, len(pm)+len(cm))
		for k := range pm {
			keySet[k] = true
		}
		for k := range cm {
			keySet[k] = true
		}
		keys := make([]string, 0, len(keySet))
		for k := range keySet {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			childPath := k
			if path != "" {
				childPath = path + "." + k
			}
			pv, inP := pm[k]
			cv, inC := cm[k]
			switch {
			case !inP && inC:
				out.AddedKeys = append(out.AddedKeys, childPath)
				*lines = append(*lines, fmt.Sprintf("+ key %s: %s", childPath, compactJSON(cv)))
			case inP && !inC:
				out.RemovedKeys = append(out.RemovedKeys, childPath)
				*lines = append(*lines, fmt.Sprintf("- key %s: %s", childPath, compactJSON(pv)))
			default:
				diffJSONWalk(childPath, pv, cv, out, lines)
			}
		}
		return
	}

	pa, pokA := prev.([]any)
	ca, cokA := cur.([]any)
	if pokA && cokA {
		label := path
		if label == "" {
			label = "$"
		}
		// Count canonical occurrences in prev to identify genuinely new elements.
		prevCounts := make(map[string]int, len(pa))
		for _, item := range pa {
			prevCounts[compactJSON(item)]++
		}
		var added []any
		for _, item := range ca {
			key := compactJSON(item)
			if prevCounts[key] > 0 {
				prevCounts[key]--
			} else {
				added = append(added, item)
			}
		}
		if len(ca) > len(pa) && len(added) > 0 {
			out.ArrayGrew = append(out.ArrayGrew, ArrayGrowth{
				Path:       label,
				AddedCount: len(added),
				AddedItems: added,
			})
			*lines = append(*lines, fmt.Sprintf("+ array[%s]: %d new item(s): %s", label, len(added), compactJSON(added)))
			return
		}
		out.ChangedKeys = append(out.ChangedKeys, label)
		*lines = append(*lines, fmt.Sprintf("~ array[%s]: %d -> %d item(s)", label, len(pa), len(ca)))
		return
	}

	label := path
	if label == "" {
		label = "$"
	}
	out.ChangedKeys = append(out.ChangedKeys, label)
	*lines = append(*lines, fmt.Sprintf("~ key %s: %s -> %s", label, compactJSON(prev), compactJSON(cur)))
}

func compactJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}
