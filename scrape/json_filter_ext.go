package scrape

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
)

// Extended jq-subset stages: map(...), object projections {k: expr, ...},
// length, keys, and sort_by(...). Split from json_filter.go at its topic seam.

type jfMapStage struct {
	inner *JSONFilter
}

func (st jfMapStage) apply(v any) (any, error) {
	arr, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("map() requires a JSON array")
	}
	isSelect := len(st.inner.stages) > 0
	if isSelect {
		_, isSelect = st.inner.stages[len(st.inner.stages)-1].(jfSelectStage)
	}
	out := make([]any, 0, len(arr))
	for _, item := range arr {
		got, err := st.inner.Eval(item)
		if err != nil {
			return nil, err
		}
		if isSelect && got == nil {
			continue
		}
		out = append(out, got)
	}
	return out, nil
}

type jfProjEntry struct {
	key  string
	expr *JSONFilter
}

type jfProjectStage struct {
	entries []jfProjEntry
}

func parseProjection(inner string) (jfStage, error) {
	inner = strings.TrimSpace(inner)
	if inner == "" {
		return jfProjectStage{}, nil
	}
	parts, err := splitTopLevel(inner, ',')
	if err != nil {
		return nil, err
	}
	entries := make([]jfProjEntry, 0, len(parts))
	for _, raw := range parts {
		part := strings.TrimSpace(raw)
		if part == "" {
			return nil, fmt.Errorf("empty object projection field")
		}
		k, vExpr, hasColon := strings.Cut(part, ":")
		k = strings.TrimSpace(k)
		if k == "" {
			return nil, fmt.Errorf("missing key in projection %q", part)
		}
		if strings.HasPrefix(k, `"`) && strings.HasSuffix(k, `"`) {
			var unq string
			if err := json.Unmarshal([]byte(k), &unq); err != nil {
				return nil, fmt.Errorf("invalid projection key %s: %w", k, err)
			}
			k = unq
		}
		if !hasColon {
			vExpr = "." + k
		}
		f, err := ParseJSONFilter(strings.TrimSpace(vExpr))
		if err != nil {
			return nil, fmt.Errorf("projection field %q: %w", k, err)
		}
		entries = append(entries, jfProjEntry{key: k, expr: f})
	}
	return jfProjectStage{entries: entries}, nil
}

func (st jfProjectStage) evalOne(v any) (any, error) {
	out := make(map[string]any, len(st.entries))
	for _, e := range st.entries {
		val, err := e.expr.Eval(v)
		if err != nil {
			return nil, err
		}
		out[e.key] = val
	}
	return out, nil
}

func (st jfProjectStage) apply(v any) (any, error) {
	if arr, ok := v.([]any); ok {
		out := make([]any, 0, len(arr))
		for _, item := range arr {
			proj, err := st.evalOne(item)
			if err != nil {
				return nil, err
			}
			out = append(out, proj)
		}
		return out, nil
	}
	return st.evalOne(v)
}

type jfLengthStage struct{}

func (jfLengthStage) apply(v any) (any, error) {
	switch val := v.(type) {
	case nil:
		return 0, nil
	case []any:
		return len(val), nil
	case map[string]any:
		return len(val), nil
	case string:
		return len([]rune(val)), nil
	default:
		return nil, fmt.Errorf("length requires array, object, string, or null")
	}
}

type jfKeysStage struct{}

func (jfKeysStage) apply(v any) (any, error) {
	switch val := v.(type) {
	case map[string]any:
		ks := make([]string, 0, len(val))
		for k := range val {
			ks = append(ks, k)
		}
		sort.Strings(ks)
		out := make([]any, len(ks))
		for i, k := range ks {
			out[i] = k
		}
		return out, nil
	case []any:
		out := make([]any, len(val))
		for i := range val {
			out[i] = i
		}
		return out, nil
	default:
		return nil, fmt.Errorf("keys requires object or array")
	}
}

type jfSortByStage struct {
	key *JSONFilter
}

func (st jfSortByStage) apply(v any) (any, error) {
	arr, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("sort_by() requires a JSON array")
	}
	type keyed struct {
		val any
		k   any
	}
	items := make([]keyed, len(arr))
	for i, item := range arr {
		k, err := st.key.Eval(item)
		if err != nil {
			return nil, err
		}
		items[i] = keyed{val: item, k: k}
	}
	slices.SortStableFunc(items, func(a, b keyed) int {
		return compareJSONOrder(a.k, b.k)
	})
	out := make([]any, len(items))
	for i, it := range items {
		out[i] = it.val
	}
	return out, nil
}

func jsonTypeRank(v any) int {
	switch v.(type) {
	case nil:
		return 0
	case bool:
		return 1
	case float64, int, int64, json.Number:
		return 2
	case string:
		return 3
	case []any:
		return 4
	case map[string]any:
		return 5
	default:
		return 6
	}
}

func compareJSONOrder(a, b any) int {
	ra, rb := jsonTypeRank(a), jsonTypeRank(b)
	if ra != rb {
		return cmp.Compare(ra, rb)
	}
	switch ra {
	case 0:
		return 0
	case 1:
		ab, bb := a.(bool), b.(bool)
		if ab == bb {
			return 0
		}
		if !ab {
			return -1
		}
		return 1
	case 2:
		af, _ := toFloat(a)
		bf, _ := toFloat(b)
		return cmp.Compare(af, bf)
	case 3:
		return cmp.Compare(a.(string), b.(string))
	default:
		ab, err := json.Marshal(a)
		if err != nil {
			ab = []byte(fmt.Sprint(a))
		}
		bb, err := json.Marshal(b)
		if err != nil {
			bb = []byte(fmt.Sprint(b))
		}
		return cmp.Compare(string(ab), string(bb))
	}
}
