package recdiff

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// ErrInvalidAlertRule reports a malformed alert rule set (unknown operator,
// missing field, invalid regex, non-numeric threshold, or empty predicates).
var ErrInvalidAlertRule = errors.New("recdiff: invalid alert rule")

// AlertPredicate is one condition evaluated against a single diff row.
//
// Supported operators:
//   - Scalar numeric on current field value: "<", "<=", ">", ">="
//   - Equality / text on current field value: "==", "!=", "contains", "regex"
//   - Delta numeric on changed field (Old -> New): "changes-by-pct", "delta-abs"
//   - Row change kind: "change-type" (Value must be "added", "changed", or "gone")
//
// For "changes-by-pct" and "delta-abs", Value may include an optional leading
// comparator ("<=", ">=", "<", ">", "==", "!="), e.g. "<= -15" or ">= 25".
// Without a comparator prefix, a negative threshold matches <= threshold (a
// drop of at least |threshold|), a positive threshold matches >= threshold (an
// increase of at least threshold), and 0 matches != 0.
type AlertPredicate struct {
	Field string `json:"field"`
	Op    string `json:"op"`
	Value string `json:"value"`
}

// AlertRuleSet is a named conjunction (AND) of predicates that must all hold on
// the same diff row to emit an AlertMatch.
type AlertRuleSet struct {
	Name       string           `json:"name"`
	Predicates []AlertPredicate `json:"predicates"`
}

// AlertMatch records one diff row that satisfied every predicate in a rule set.
type AlertMatch struct {
	RuleName string        `json:"rule_name"`
	RowKey   string        `json:"row_key"`
	Change   string        `json:"change"`
	Summary  string        `json:"summary"`
	Fields   []FieldChange `json:"fields,omitempty"`
}

// ParseNumeric deterministically parses a scalar numeric string, stripping
// surrounding whitespace, currency symbols (e.g. $, €, £, ¥), and thousands
// commas. Non-finite values (NaN, Inf) and malformed strings return (0, false).
func ParseNumeric(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}

	// Reject explicit non-finite spellings before parsing.
	lower := strings.ToLower(s)
	if strings.Contains(lower, "nan") || strings.Contains(lower, "inf") {
		return 0, false
	}

	// Strip leading sign (if before currency), currency symbols, and whitespace.
	sign := ""
	if s[0] == '+' || s[0] == '-' {
		sign = s[:1]
		s = strings.TrimSpace(s[1:])
	}
	s = strings.TrimLeftFunc(s, func(r rune) bool {
		return unicode.Is(unicode.Sc, r) || unicode.IsSpace(r)
	})
	s = strings.TrimRightFunc(s, func(r rune) bool {
		return unicode.Is(unicode.Sc, r) || unicode.IsSpace(r)
	})
	if sign == "" && len(s) > 0 && (s[0] == '+' || s[0] == '-') {
		sign = s[:1]
		s = strings.TrimSpace(s[1:])
	}
	if s == "" {
		return 0, false
	}

	// Remove thousands commas only when strictly between digits (rejects ",500", "500,", "1,,000").
	if strings.ContainsRune(s, ',') {
		var b strings.Builder
		b.Grow(len(s))
		for i := 0; i < len(s); i++ {
			if s[i] == ',' {
				if i == 0 || i == len(s)-1 || s[i-1] < '0' || s[i-1] > '9' || s[i+1] < '0' || s[i+1] > '9' {
					return 0, false
				}
				continue
			}
			b.WriteByte(s[i])
		}
		s = b.String()
	}

	v, err := strconv.ParseFloat(sign+s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	return v, true
}

type compiledRule struct {
	name       string
	predicates []compiledPredicate
}

type compiledPredicate struct {
	raw        AlertPredicate
	cmpOp      string
	numVal     float64
	hasNum     bool
	re         *regexp.Regexp
	changeType string
}

// EvaluateRowAlerts validates all rules up front and evaluates each rule set
// row-by-row against res.Rows. Every predicate in an AlertRuleSet must hold on
// the same Row for an AlertMatch to be returned.
func EvaluateRowAlerts(res Result, rules []AlertRuleSet) ([]AlertMatch, error) {
	compiled := make([]compiledRule, 0, len(rules))
	for i, rs := range rules {
		cr, err := compileRuleSet(rs, i)
		if err != nil {
			return nil, err
		}
		compiled = append(compiled, cr)
	}

	var matches []AlertMatch
	for _, cr := range compiled {
		for _, row := range res.Rows {
			reasons, ok := evalRow(row, cr.predicates)
			if !ok {
				continue
			}
			matches = append(matches, AlertMatch{
				RuleName: cr.name,
				RowKey:   row.Key,
				Change:   row.Change,
				Summary:  strings.Join(reasons, "; "),
				Fields:   row.Fields,
			})
		}
	}
	return matches, nil
}

func compileRuleSet(rs AlertRuleSet, idx int) (compiledRule, error) {
	if len(rs.Predicates) == 0 {
		return compiledRule{}, fmt.Errorf("%w: rule %d (%q) has no predicates", ErrInvalidAlertRule, idx, rs.Name)
	}
	preds := make([]compiledPredicate, 0, len(rs.Predicates))
	for j, p := range rs.Predicates {
		cp, err := compilePredicate(p)
		if err != nil {
			return compiledRule{}, fmt.Errorf("%w: rule %d (%q) predicate %d: %v", ErrInvalidAlertRule, idx, rs.Name, j, err)
		}
		preds = append(preds, cp)
	}
	return compiledRule{name: rs.Name, predicates: preds}, nil
}

func compilePredicate(p AlertPredicate) (compiledPredicate, error) {
	op := strings.TrimSpace(p.Op)
	field := strings.TrimSpace(p.Field)
	cp := compiledPredicate{
		raw: AlertPredicate{Field: field, Op: op, Value: p.Value},
	}

	switch op {
	case "change-type":
		v := strings.ToLower(strings.TrimSpace(p.Value))
		switch v {
		case "added", "changed", "gone":
			cp.changeType = v
		default:
			return compiledPredicate{}, fmt.Errorf("change-type value %q must be added|changed|gone", p.Value)
		}
		return cp, nil

	case "<", "<=", ">", ">=":
		if field == "" {
			return compiledPredicate{}, fmt.Errorf("operator %q requires a non-empty field", op)
		}
		n, ok := ParseNumeric(p.Value)
		if !ok {
			return compiledPredicate{}, fmt.Errorf("operator %q requires numeric value, got %q", op, p.Value)
		}
		cp.cmpOp = op
		cp.numVal = n
		cp.hasNum = true
		return cp, nil

	case "==", "!=":
		if field == "" {
			return compiledPredicate{}, fmt.Errorf("operator %q requires a non-empty field", op)
		}
		if n, ok := ParseNumeric(p.Value); ok {
			cp.numVal = n
			cp.hasNum = true
		}
		return cp, nil

	case "contains":
		if field == "" {
			return compiledPredicate{}, fmt.Errorf("operator %q requires a non-empty field", op)
		}
		return cp, nil

	case "regex":
		if field == "" {
			return compiledPredicate{}, fmt.Errorf("operator %q requires a non-empty field", op)
		}
		re, err := regexp.Compile(p.Value)
		if err != nil {
			return compiledPredicate{}, fmt.Errorf("invalid regex %q: %v", p.Value, err)
		}
		cp.re = re
		return cp, nil

	case "changes-by-pct", "delta-abs":
		if field == "" {
			return compiledPredicate{}, fmt.Errorf("operator %q requires a non-empty field", op)
		}
		cmpOp, n, ok := parseDeltaThreshold(p.Value, op == "changes-by-pct")
		if !ok {
			return compiledPredicate{}, fmt.Errorf("operator %q requires numeric threshold, got %q", op, p.Value)
		}
		cp.cmpOp = cmpOp
		cp.numVal = n
		cp.hasNum = true
		return cp, nil

	default:
		return compiledPredicate{}, fmt.Errorf("unknown operator %q", p.Op)
	}
}

func parseDeltaThreshold(raw string, allowPctSuffix bool) (cmpOp string, threshold float64, ok bool) {
	s := strings.TrimSpace(raw)
	if allowPctSuffix {
		s = strings.TrimSpace(strings.TrimSuffix(s, "%"))
	}
	for _, prefix := range []string{"<=", ">=", "==", "!=", "<", ">"} {
		if strings.HasPrefix(s, prefix) {
			cmpOp = prefix
			s = strings.TrimSpace(s[len(prefix):])
			break
		}
	}
	if allowPctSuffix {
		s = strings.TrimSpace(strings.TrimSuffix(s, "%"))
	}
	n, ok := ParseNumeric(s)
	if !ok {
		return "", 0, false
	}
	if cmpOp == "" {
		switch {
		case n < 0:
			cmpOp = "<="
		case n > 0:
			cmpOp = ">="
		default:
			cmpOp = "!="
		}
	}
	return cmpOp, n, true
}

func evalRow(row Row, preds []compiledPredicate) ([]string, bool) {
	reasons := make([]string, 0, len(preds))
	for _, p := range preds {
		reason, ok := evalPredicate(row, p)
		if !ok {
			return nil, false
		}
		reasons = append(reasons, reason)
	}
	return reasons, true
}

func evalPredicate(row Row, p compiledPredicate) (string, bool) {
	switch p.raw.Op {
	case "change-type":
		if strings.EqualFold(row.Change, p.changeType) {
			return fmt.Sprintf("change=%s", row.Change), true
		}
		return "", false

	case "<", "<=", ">", ">=":
		val, ok := rowCurrentValue(row, p.raw.Field)
		if !ok {
			return "", false
		}
		num, ok := ParseNumeric(val)
		if !ok {
			return "", false
		}
		if compareFloat(num, p.cmpOp, p.numVal) {
			return fmt.Sprintf("%s=%s (%s %s)", p.raw.Field, val, p.cmpOp, p.raw.Value), true
		}
		return "", false

	case "==", "!=":
		val, ok := rowCurrentValue(row, p.raw.Field)
		if !ok {
			return "", false
		}
		var eq bool
		if p.hasNum {
			if num, ok := ParseNumeric(val); ok {
				eq = num == p.numVal
			} else {
				eq = strings.TrimSpace(val) == strings.TrimSpace(p.raw.Value)
			}
		} else {
			eq = strings.TrimSpace(val) == strings.TrimSpace(p.raw.Value)
		}
		matched := eq
		if p.raw.Op == "!=" {
			matched = !eq
		}
		if matched {
			return fmt.Sprintf("%s=%s", p.raw.Field, val), true
		}
		return "", false

	case "contains":
		val, ok := rowCurrentValue(row, p.raw.Field)
		if !ok || !strings.Contains(val, p.raw.Value) {
			return "", false
		}
		return fmt.Sprintf("%s contains %q", p.raw.Field, p.raw.Value), true

	case "regex":
		val, ok := rowCurrentValue(row, p.raw.Field)
		if !ok || !p.re.MatchString(val) {
			return "", false
		}
		return fmt.Sprintf("%s matches /%s/", p.raw.Field, p.raw.Value), true

	case "changes-by-pct":
		fc, ok := rowFieldChange(row, p.raw.Field)
		if !ok || fc.Long {
			return "", false
		}
		oldNum, okOld := ParseNumeric(fc.Old)
		newNum, okNew := ParseNumeric(fc.New)
		if !okOld || !okNew || oldNum == 0 {
			return "", false
		}
		pct := ((newNum - oldNum) / math.Abs(oldNum)) * 100
		if math.IsNaN(pct) || math.IsInf(pct, 0) {
			return "", false
		}
		if compareFloat(pct, p.cmpOp, p.numVal) {
			return fmt.Sprintf("%s changed %.2f%% (%s -> %s)", p.raw.Field, pct, fc.Old, fc.New), true
		}
		return "", false

	case "delta-abs":
		fc, ok := rowFieldChange(row, p.raw.Field)
		if !ok || fc.Long {
			return "", false
		}
		oldNum, okOld := ParseNumeric(fc.Old)
		newNum, okNew := ParseNumeric(fc.New)
		if !okOld || !okNew {
			return "", false
		}
		delta := newNum - oldNum
		if math.IsNaN(delta) || math.IsInf(delta, 0) {
			return "", false
		}
		if compareFloat(delta, p.cmpOp, p.numVal) {
			return fmt.Sprintf("%s delta %+.4g (%s -> %s)", p.raw.Field, delta, fc.Old, fc.New), true
		}
		return "", false
	}
	return "", false
}

func rowFieldChange(row Row, field string) (FieldChange, bool) {
	for _, fc := range row.Fields {
		if fc.Path == field {
			return fc, true
		}
	}
	return FieldChange{}, false
}

func rowCurrentValue(row Row, field string) (string, bool) {
	if row.Values != nil {
		if v, ok := row.Values[field]; ok {
			return v, true
		}
	}
	if fc, ok := rowFieldChange(row, field); ok && !fc.Long {
		return fc.New, true
	}
	return "", false
}

func compareFloat(lhs float64, op string, rhs float64) bool {
	switch op {
	case "<":
		return lhs < rhs
	case "<=":
		return lhs <= rhs
	case ">":
		return lhs > rhs
	case ">=":
		return lhs >= rhs
	case "==":
		return lhs == rhs
	case "!=":
		return lhs != rhs
	}
	return false
}
