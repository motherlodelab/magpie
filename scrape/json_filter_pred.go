package scrape

import (
	"encoding/json"
	"fmt"
	"strings"
)

// --- select(pred) stage ---

type jfSelectStage struct {
	pred jfPred
}

func (st jfSelectStage) apply(v any) (any, error) {
	if arr, ok := v.([]any); ok {
		out := make([]any, 0, len(arr))
		for _, item := range arr {
			if st.pred.match(item) {
				out = append(out, item)
			}
		}
		return out, nil
	}
	if st.pred.match(v) {
		return v, nil
	}
	return nil, nil
}

type jfPred interface {
	match(v any) bool
}

type jfOrPred struct{ left, right jfPred }

func (p jfOrPred) match(v any) bool { return p.left.match(v) || p.right.match(v) }

type jfAndPred struct{ left, right jfPred }

func (p jfAndPred) match(v any) bool { return p.left.match(v) && p.right.match(v) }

type jfCmpPred struct {
	path []pathSeg
	op   string
	rhs  any
}

func (p jfCmpPred) match(v any) bool {
	lhs := evalPath(v, p.path)
	switch p.op {
	case "==":
		return jsonEqual(lhs, p.rhs)
	case "!=":
		return !jsonEqual(lhs, p.rhs)
	case "<", "<=", ">", ">=":
		return jsonCompare(lhs, p.rhs, p.op)
	}
	return false
}

type jfContainsPred struct {
	path []pathSeg
	sub  string
}

func (p jfContainsPred) match(v any) bool {
	lhs := evalPath(v, p.path)
	s, ok := lhs.(string)
	return ok && strings.Contains(s, p.sub)
}

func parsePredicate(s string) (jfPred, error) {
	s = strings.TrimSpace(s)
	// Strip outer matching parentheses if they wrap the whole expression.
	for strings.HasPrefix(s, "(") && strings.HasSuffix(s, ")") && matchingParenAtEnd(s) {
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	if parts, err := splitKeyword(s, "or"); err != nil {
		return nil, err
	} else if len(parts) > 1 {
		cur, err := parsePredicate(parts[0])
		if err != nil {
			return nil, err
		}
		for _, part := range parts[1:] {
			rhs, err := parsePredicate(part)
			if err != nil {
				return nil, err
			}
			cur = jfOrPred{left: cur, right: rhs}
		}
		return cur, nil
	}
	if parts, err := splitKeyword(s, "and"); err != nil {
		return nil, err
	} else if len(parts) > 1 {
		cur, err := parsePredicate(parts[0])
		if err != nil {
			return nil, err
		}
		for _, part := range parts[1:] {
			rhs, err := parsePredicate(part)
			if err != nil {
				return nil, err
			}
			cur = jfAndPred{left: cur, right: rhs}
		}
		return cur, nil
	}

	// Support ".field | contains("sub")" or "contains("sub")"
	if pipeParts, err := splitTopLevel(s, '|'); err == nil && len(pipeParts) == 2 {
		lhsStr := strings.TrimSpace(pipeParts[0])
		rhsStr := strings.TrimSpace(pipeParts[1])
		if strings.HasPrefix(rhsStr, "contains(") && strings.HasSuffix(rhsStr, ")") {
			segs, err := parsePath(lhsStr)
			if err != nil {
				return nil, err
			}
			sub, err := parseStringArg(rhsStr[len("contains(") : len(rhsStr)-1])
			if err != nil {
				return nil, err
			}
			return jfContainsPred{path: segs, sub: sub}, nil
		}
	}
	if strings.HasPrefix(s, "contains(") && strings.HasSuffix(s, ")") {
		sub, err := parseStringArg(s[len("contains(") : len(s)-1])
		if err != nil {
			return nil, err
		}
		return jfContainsPred{path: nil, sub: sub}, nil
	}

	// Comparison: <path> <op> <literal>
	for _, op := range []string{"==", "!=", ">=", "<=", ">", "<"} {
		if idx := findTopLevelOp(s, op); idx >= 0 {
			lhsStr := strings.TrimSpace(s[:idx])
			rhsStr := strings.TrimSpace(s[idx+len(op):])
			segs, err := parsePath(lhsStr)
			if err != nil {
				return nil, err
			}
			var rhs any
			if err := json.Unmarshal([]byte(rhsStr), &rhs); err != nil {
				return nil, fmt.Errorf("invalid literal %q: %w", rhsStr, err)
			}
			return jfCmpPred{path: segs, op: op, rhs: rhs}, nil
		}
	}
	return nil, fmt.Errorf("unsupported predicate %q", s)
}

func parseStringArg(raw string) (string, error) {
	var sub string
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &sub); err != nil {
		return "", fmt.Errorf("contains() expects a JSON string literal: %w", err)
	}
	return sub, nil
}

func jsonEqual(a, b any) bool {
	if af, aok := toFloat(a); aok {
		if bf, bok := toFloat(b); bok {
			return af == bf
		}
	}
	ab, err1 := json.Marshal(a)
	bb, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && string(ab) == string(bb)
}

func jsonCompare(a, b any, op string) bool {
	if af, aok := toFloat(a); aok {
		if bf, bok := toFloat(b); bok {
			switch op {
			case "<":
				return af < bf
			case "<=":
				return af <= bf
			case ">":
				return af > bf
			case ">=":
				return af >= bf
			}
		}
	}
	as, aok := a.(string)
	bs, bok := b.(string)
	if aok && bok {
		switch op {
		case "<":
			return as < bs
		case "<=":
			return as <= bs
		case ">":
			return as > bs
		case ">=":
			return as >= bs
		}
	}
	return false
}

func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	}
	return 0, false
}

// --- Lexing helpers ---

func splitTopLevel(s string, sep byte) ([]string, error) {
	var parts []string
	depthParen, depthBrack, depthBrace := 0, 0, 0
	inStr, esc := false, false
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inStr {
			if esc {
				esc = false
				continue
			}
			switch c {
			case '\\':
				esc = true
			case '"':
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '(':
			depthParen++
		case ')':
			depthParen--
			if depthParen < 0 {
				return nil, fmt.Errorf("unmatched ')'")
			}
		case '[':
			depthBrack++
		case ']':
			depthBrack--
			if depthBrack < 0 {
				return nil, fmt.Errorf("unmatched ']'")
			}
		case '{':
			depthBrace++
		case '}':
			depthBrace--
			if depthBrace < 0 {
				return nil, fmt.Errorf("unmatched '}'")
			}
		default:
			if c == sep && depthParen == 0 && depthBrack == 0 && depthBrace == 0 {
				parts = append(parts, s[start:i])
				start = i + 1
			}
		}
	}
	if inStr {
		return nil, fmt.Errorf("unterminated string literal")
	}
	if depthParen != 0 {
		return nil, fmt.Errorf("unclosed '('")
	}
	if depthBrack != 0 {
		return nil, fmt.Errorf("unclosed '['")
	}
	if depthBrace != 0 {
		return nil, fmt.Errorf("unclosed '{'")
	}
	parts = append(parts, s[start:])
	return parts, nil
}

func findMatchingBracket(s string, open int) int {
	inStr, esc := false, false
	for i := open + 1; i < len(s); i++ {
		c := s[i]
		if inStr {
			if esc {
				esc = false
				continue
			}
			switch c {
			case '\\':
				esc = true
			case '"':
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case ']':
			return i
		}
	}
	return -1
}

func matchingParenAtEnd(s string) bool {
	depth := 0
	inStr, esc := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inStr {
			if esc {
				esc = false
				continue
			}
			switch c {
			case '\\':
				esc = true
			case '"':
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 && i < len(s)-1 {
				return false
			}
		}
	}
	return depth == 0
}

func splitKeyword(s, kw string) ([]string, error) {
	var parts []string
	depthParen, depthBrack := 0, 0
	inStr, esc := false, false
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inStr {
			if esc {
				esc = false
				continue
			}
			switch c {
			case '\\':
				esc = true
			case '"':
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '(':
			depthParen++
		case ')':
			depthParen--
		case '[':
			depthBrack++
		case ']':
			depthBrack--
		}
		if depthParen == 0 && depthBrack == 0 && strings.HasPrefix(s[i:], kw) {
			beforeOK := i > 0 && (s[i-1] == ' ' || s[i-1] == '\t' || s[i-1] == ')')
			afterIdx := i + len(kw)
			afterOK := afterIdx < len(s) && (s[afterIdx] == ' ' || s[afterIdx] == '\t' || s[afterIdx] == '(')
			if beforeOK && afterOK {
				parts = append(parts, s[start:i])
				start = afterIdx
				i = afterIdx - 1
			}
		}
	}
	parts = append(parts, s[start:])
	return parts, nil
}

func findTopLevelOp(s, op string) int {
	depthParen, depthBrack := 0, 0
	inStr, esc := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inStr {
			if esc {
				esc = false
				continue
			}
			switch c {
			case '\\':
				esc = true
			case '"':
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '(':
			depthParen++
		case ')':
			depthParen--
		case '[':
			depthBrack++
		case ']':
			depthBrack--
		}
		if depthParen == 0 && depthBrack == 0 && strings.HasPrefix(s[i:], op) {
			// Don't match '>' or '<' inside '>=' or '<='.
			if (op == ">" || op == "<") && i+1 < len(s) && s[i+1] == '=' {
				continue
			}
			return i
		}
	}
	return -1
}
