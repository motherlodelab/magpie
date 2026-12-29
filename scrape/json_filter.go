package scrape

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// JSONFilter is a zero-dependency compiled jq-subset filter for JSON-aware
// watch. Supported stages separated by '|':
//   - Path traversal: ., .a, .a.b, .["k"], .[0], .items[0], .items[]
//   - Parallel-array zip: rows (converts {colA:[...], colB:[...]} to [{colA, colB}, ...])
//   - Filtering: select(<expr>) with ==, !=, >, >=, <, <=, contains("sub"), and, or, (...)
//
// ponytail: upgrade to github.com/itchyny/gojq only if real users hit the
// subset ceiling (no new direct dep without asking).
type JSONFilter struct {
	raw    string
	stages []jfStage
}

type jfStage interface {
	apply(v any) (any, error)
}

// ParseJSONFilter parses and validates a jq-subset expression pre-I/O.
func ParseJSONFilter(expr string) (*JSONFilter, error) {
	s := strings.TrimSpace(expr)
	if s == "" {
		return nil, fmt.Errorf("empty jq expression")
	}
	rawStages, err := splitTopLevel(s, '|')
	if err != nil {
		return nil, fmt.Errorf("invalid jq expression %q: %w", expr, err)
	}
	stages := make([]jfStage, 0, len(rawStages))
	for _, raw := range rawStages {
		part := strings.TrimSpace(raw)
		if part == "" {
			return nil, fmt.Errorf("invalid jq expression %q: empty pipe stage", expr)
		}
		st, err := parseStage(part)
		if err != nil {
			return nil, fmt.Errorf("invalid jq expression %q: %w", expr, err)
		}
		stages = append(stages, st)
	}
	return &JSONFilter{raw: s, stages: stages}, nil
}

// Eval applies the compiled filter to a decoded JSON value.
func (f *JSONFilter) Eval(v any) (any, error) {
	cur := v
	var err error
	for _, st := range f.stages {
		cur, err = st.apply(cur)
		if err != nil {
			return nil, err
		}
	}
	return cur, nil
}

func parseStage(part string) (jfStage, error) {
	switch {
	case part == "rows":
		return jfRowsStage{}, nil
	case strings.HasPrefix(part, "select(") && strings.HasSuffix(part, ")"):
		inner := strings.TrimSpace(part[len("select(") : len(part)-1])
		if inner == "" {
			return nil, fmt.Errorf("select() requires a predicate")
		}
		pred, err := parsePredicate(inner)
		if err != nil {
			return nil, fmt.Errorf("select(%s): %w", inner, err)
		}
		return jfSelectStage{pred: pred}, nil
	case strings.HasPrefix(part, "."):
		segs, err := parsePath(part)
		if err != nil {
			return nil, err
		}
		return jfPathStage{segs: segs}, nil
	default:
		return nil, fmt.Errorf("unsupported stage %q", part)
	}
}

// --- Path stage ---

type pathSegKind int

const (
	segKey pathSegKind = iota
	segIndex
	segIter
)

type pathSeg struct {
	kind pathSegKind
	key  string
	idx  int
}

type jfPathStage struct {
	segs []pathSeg
}

func parsePath(s string) ([]pathSeg, error) {
	if s == "." {
		return nil, nil
	}
	if !strings.HasPrefix(s, ".") {
		return nil, fmt.Errorf("path %q must start with '.'", s)
	}
	var segs []pathSeg
	i := 0
	for i < len(s) {
		switch s[i] {
		case '.':
			i++
			if i >= len(s) {
				return nil, fmt.Errorf("trailing '.' in path %q", s)
			}
			if s[i] == '[' {
				continue
			}
			start := i
			for i < len(s) && s[i] != '.' && s[i] != '[' {
				c := s[i]
				if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
					return nil, fmt.Errorf("unexpected character %q in path %q", c, s)
				}
				i++
			}
			if i == start {
				return nil, fmt.Errorf("empty field name in path %q", s)
			}
			segs = append(segs, pathSeg{kind: segKey, key: s[start:i]})
		case '[':
			closeIdx := findMatchingBracket(s, i)
			if closeIdx < 0 {
				return nil, fmt.Errorf("unclosed '[' in path %q", s)
			}
			inner := strings.TrimSpace(s[i+1 : closeIdx])
			switch {
			case inner == "":
				segs = append(segs, pathSeg{kind: segIter})
			case strings.HasPrefix(inner, `"`) && strings.HasSuffix(inner, `"`):
				var key string
				if err := json.Unmarshal([]byte(inner), &key); err != nil {
					return nil, fmt.Errorf("invalid quoted key %s: %w", inner, err)
				}
				segs = append(segs, pathSeg{kind: segKey, key: key})
			default:
				idx, err := strconv.Atoi(inner)
				if err != nil {
					return nil, fmt.Errorf("invalid array index %q in path %q", inner, s)
				}
				segs = append(segs, pathSeg{kind: segIndex, idx: idx})
			}
			i = closeIdx + 1
		default:
			return nil, fmt.Errorf("unexpected token %q in path %q", s[i:], s)
		}
	}
	return segs, nil
}

func (st jfPathStage) apply(v any) (any, error) {
	return evalPath(v, st.segs), nil
}

func evalPath(v any, segs []pathSeg) any {
	if len(segs) == 0 || v == nil {
		return v
	}
	seg := segs[0]
	rest := segs[1:]
	switch seg.kind {
	case segKey:
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		return evalPath(m[seg.key], rest)
	case segIndex:
		arr, ok := v.([]any)
		if !ok {
			return nil
		}
		idx := seg.idx
		if idx < 0 {
			idx = len(arr) + idx
		}
		if idx < 0 || idx >= len(arr) {
			return nil
		}
		return evalPath(arr[idx], rest)
	case segIter:
		arr, ok := v.([]any)
		if !ok {
			return nil
		}
		out := make([]any, 0, len(arr))
		for _, item := range arr {
			out = append(out, evalPath(item, rest))
		}
		return out
	}
	return nil
}

// --- rows stage (parallel-array zip for SEC EDGAR filings.recent) ---

type jfRowsStage struct{}

func (jfRowsStage) apply(v any) (any, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("rows requires a JSON object of arrays")
	}
	rowCount := -1
	cols := make(map[string][]any, len(m))
	for k, raw := range m {
		arr, ok := raw.([]any)
		if !ok {
			continue
		}
		cols[k] = arr
		if rowCount < 0 || len(arr) < rowCount {
			rowCount = len(arr)
		}
	}
	if rowCount <= 0 {
		return []any{}, nil
	}
	out := make([]any, rowCount)
	for i := range rowCount {
		row := make(map[string]any, len(cols))
		for k, arr := range cols {
			row[k] = arr[i]
		}
		out[i] = row
	}
	return out, nil
}
