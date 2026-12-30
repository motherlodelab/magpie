package recdiff

import (
	"errors"
	"math"
	"strings"
	"testing"
)

func TestParseNumeric(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in   string
		want float64
		ok   bool
	}{
		{"$1,299.50", 1299.50, true},
		{"$1,099.50", 1099.50, true},
		{"-$1,299.50", -1299.50, true},
		{"$-1,299.50", -1299.50, true},
		{"€ 49.99", 49.99, true},
		{"£1,000", 1000, true},
		{"¥500", 500, true},
		{"0", 0, true},
		{"10", 10, true},
		{"-15.5", -15.5, true},
		{"  +42.25  ", 42.25, true},
		{"1,234,567.89", 1234567.89, true},
		{"in_stock", 0, false},
		{"out_of_stock", 0, false},
		{"", 0, false},
		{"   ", 0, false},
		{"$", 0, false},
		{"NaN", 0, false},
		{"nan", 0, false},
		{"Inf", 0, false},
		{"+Inf", 0, false},
		{"-Inf", 0, false},
		{"Infinity", 0, false},
		{"1,,000", 0, false},
		{",500", 0, false},
		{"500,", 0, false},
	}
	for _, tc := range cases {
		got, ok := ParseNumeric(tc.in)
		if ok != tc.ok {
			t.Errorf("ParseNumeric(%q): ok=%v, want %v (got=%v)", tc.in, ok, tc.ok, got)
			continue
		}
		if ok && math.Abs(got-tc.want) > 1e-9 {
			t.Errorf("ParseNumeric(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

// TestEvaluateRowAlerts_CorrelatedMultiPredicate is the vacuity guard from
// horizon-4-tests.md §4 H4-T01: two predicates split across two different rows
// MUST produce 0 matches; adding a third row that satisfies both predicates
// simultaneously produces 1 match (Row 3 only).
func TestEvaluateRowAlerts_CorrelatedMultiPredicate(t *testing.T) {
	t.Parallel()
	rules := []AlertRuleSet{
		{
			Name: "price-drop-in-stock",
			Predicates: []AlertPredicate{
				{Field: "price", Op: "changes-by-pct", Value: "<= -15"},
				{Field: "stock", Op: "==", Value: "in_stock"},
			},
		},
	}

	// Row 1: price 100 -> 80 (-20%), stock out_of_stock (price matches, stock does not).
	// Row 2: price 100 -> 100 (0%), stock in_stock, title changed so Row 2 is in the diff
	//        (stock matches, price does not).
	prevNoMatch := load(t, `
{"sku":"row-1","price":"100","stock":"out_of_stock","title":"A"}
{"sku":"row-2","price":"100","stock":"in_stock","title":"B1"}
`, Options{Key: "sku"})
	curNoMatch := load(t, `
{"sku":"row-1","price":"80","stock":"out_of_stock","title":"A"}
{"sku":"row-2","price":"100","stock":"in_stock","title":"B2"}
`, Options{Key: "sku"})

	resNoMatch := Diff(prevNoMatch, curNoMatch, Options{})
	if resNoMatch.Changed != 2 {
		t.Fatalf("expected 2 changed rows in fixture, got %d", resNoMatch.Changed)
	}
	matches, err := EvaluateRowAlerts(resNoMatch, rules)
	if err != nil {
		t.Fatalf("EvaluateRowAlerts(no-match): %v", err)
	}
	if len(matches) != 0 {
		t.Fatalf("split predicates across rows must yield 0 matches, got %+v", matches)
	}

	// Add Row 3: price 100 -> 80 (-20%) AND stock unchanged at "in_stock".
	prevWithMatch := load(t, `
{"sku":"row-1","price":"100","stock":"out_of_stock","title":"A"}
{"sku":"row-2","price":"100","stock":"in_stock","title":"B1"}
{"sku":"row-3","price":"100","stock":"in_stock","title":"C"}
`, Options{Key: "sku"})
	curWithMatch := load(t, `
{"sku":"row-1","price":"80","stock":"out_of_stock","title":"A"}
{"sku":"row-2","price":"100","stock":"in_stock","title":"B2"}
{"sku":"row-3","price":"80","stock":"in_stock","title":"C"}
`, Options{Key: "sku"})

	resWithMatch := Diff(prevWithMatch, curWithMatch, Options{})
	matches, err = EvaluateRowAlerts(resWithMatch, rules)
	if err != nil {
		t.Fatalf("EvaluateRowAlerts(with-match): %v", err)
	}
	if len(matches) != 1 {
		t.Fatalf("want exactly 1 match (row-3), got %d: %+v", len(matches), matches)
	}
	m := matches[0]
	if m.RuleName != "price-drop-in-stock" || m.RowKey != "row-3" || m.Change != "changed" {
		t.Fatalf("unexpected match metadata: %+v", m)
	}
	if m.Summary == "" {
		t.Fatalf("expected non-empty summary: %+v", m)
	}
	if len(m.Fields) != 1 || m.Fields[0].Path != "price" {
		t.Fatalf("unexpected match fields: %+v", m.Fields)
	}

	// Hand-constructed Result (without Row.Values) also evaluates cleanly using Fields.
	handRes := Result{
		Changed: 1,
		Rows: []Row{
			{
				Key:    "manual-1",
				Change: "changed",
				Fields: []FieldChange{
					{Path: "price", Old: "100", New: "80"},
					{Path: "stock", Old: "out_of_stock", New: "in_stock"},
				},
			},
		},
	}
	handMatches, err := EvaluateRowAlerts(handRes, rules)
	if err != nil {
		t.Fatalf("EvaluateRowAlerts(hand): %v", err)
	}
	if len(handMatches) != 1 || handMatches[0].RowKey != "manual-1" {
		t.Fatalf("hand result matches = %+v, want [manual-1]", handMatches)
	}
}

func TestEvaluateRowAlerts_NumericPctAndAbs(t *testing.T) {
	t.Parallel()
	res := Result{
		Added:   1,
		Changed: 3,
		Gone:    1,
		Rows: []Row{
			{
				Key:    "sku-drop",
				Change: "changed",
				Fields: []FieldChange{
					{Path: "price", Old: "$1,299.50", New: "$1,099.50"}, // delta -200, pct -15.39%
				},
				Values: map[string]string{
					"price": "$1,099.50",
					"title": "Pro Laptop 16",
					"stock": "in_stock",
				},
			},
			{
				Key:    "sku-rise",
				Change: "changed",
				Fields: []FieldChange{
					{Path: "price", Old: "$100.00", New: "$125.00"}, // delta +25, pct +25%
				},
				Values: map[string]string{
					"price": "$125.00",
					"title": "USB Cable",
					"stock": "in_stock",
				},
			},
			{
				Key:    "sku-from-zero",
				Change: "changed",
				Fields: []FieldChange{
					{Path: "price", Old: "0", New: "10"}, // delta +10, pct undefined (old == 0)
				},
				Values: map[string]string{
					"price": "10",
					"title": "Freebie",
				},
			},
			{
				Key:    "sku-new",
				Change: "added",
				Values: map[string]string{
					"price": "$49.99",
					"title": "New Keyboard",
				},
			},
			{
				Key:    "sku-gone",
				Change: "gone",
			},
		},
	}

	tests := []struct {
		name     string
		rule     AlertRuleSet
		wantKeys []string
	}{
		{
			name: "bare negative pct means drop of at least 15%",
			rule: AlertRuleSet{
				Name:       "bare-neg-pct",
				Predicates: []AlertPredicate{{Field: "price", Op: "changes-by-pct", Value: "-15"}},
			},
			wantKeys: []string{"sku-drop"},
		},
		{
			name: "bare positive pct means increase of at least 20%",
			rule: AlertRuleSet{
				Name:       "bare-pos-pct",
				Predicates: []AlertPredicate{{Field: "price", Op: "changes-by-pct", Value: "20"}},
			},
			wantKeys: []string{"sku-rise"},
		},
		{
			name: "explicit pct comparator skips old==0",
			rule: AlertRuleSet{
				Name:       "explicit-gt-pct",
				Predicates: []AlertPredicate{{Field: "price", Op: "changes-by-pct", Value: "> 0"}},
			},
			wantKeys: []string{"sku-rise"},
		},
		{
			name: "delta-abs bare negative",
			rule: AlertRuleSet{
				Name:       "delta-abs-drop",
				Predicates: []AlertPredicate{{Field: "price", Op: "delta-abs", Value: "-150"}},
			},
			wantKeys: []string{"sku-drop"},
		},
		{
			name: "delta-abs explicit comparator matches old==0",
			rule: AlertRuleSet{
				Name:       "delta-abs-rise",
				Predicates: []AlertPredicate{{Field: "price", Op: "delta-abs", Value: ">= 10"}},
			},
			wantKeys: []string{"sku-rise", "sku-from-zero"},
		},
		{
			name: "numeric scalar comparison on current value",
			rule: AlertRuleSet{
				Name: "cheap-new",
				Predicates: []AlertPredicate{
					{Op: "change-type", Value: "added"},
					{Field: "price", Op: "<", Value: "50"},
				},
			},
			wantKeys: []string{"sku-new"},
		},
		{
			name: "contains and regex on current fields",
			rule: AlertRuleSet{
				Name: "laptop-regex",
				Predicates: []AlertPredicate{
					{Field: "title", Op: "contains", Value: "Laptop"},
					{Field: "title", Op: "regex", Value: `\b16$`},
					{Field: "stock", Op: "!=", Value: "out_of_stock"},
				},
			},
			wantKeys: []string{"sku-drop"},
		},
		{
			name: "change-type gone",
			rule: AlertRuleSet{
				Name:       "removed-item",
				Predicates: []AlertPredicate{{Op: "change-type", Value: "gone"}},
			},
			wantKeys: []string{"sku-gone"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			matches, err := EvaluateRowAlerts(res, []AlertRuleSet{tc.rule})
			if err != nil {
				t.Fatalf("EvaluateRowAlerts: %v", err)
			}
			var got []string
			for _, m := range matches {
				got = append(got, m.RowKey)
			}
			if strings.Join(got, ",") != strings.Join(tc.wantKeys, ",") {
				t.Fatalf("matched keys = %v, want %v", got, tc.wantKeys)
			}
		})
	}
}

func TestEvaluateRowAlerts_InvalidOpOrRegex(t *testing.T) {
	t.Parallel()
	// Empty Result proves validation runs UP FRONT before evaluating any rows.
	empty := Result{}

	invalidRules := []struct {
		name string
		rule AlertRuleSet
	}{
		{
			name: "unknown operator",
			rule: AlertRuleSet{
				Name:       "bad-op",
				Predicates: []AlertPredicate{{Field: "price", Op: "approx", Value: "10"}},
			},
		},
		{
			name: "invalid regex",
			rule: AlertRuleSet{
				Name:       "bad-regex",
				Predicates: []AlertPredicate{{Field: "title", Op: "regex", Value: "[unclosed"}},
			},
		},
		{
			name: "non-numeric threshold on lt",
			rule: AlertRuleSet{
				Name:       "bad-num",
				Predicates: []AlertPredicate{{Field: "price", Op: "<", Value: "abc"}},
			},
		},
		{
			name: "non-numeric threshold on changes-by-pct",
			rule: AlertRuleSet{
				Name:       "bad-pct",
				Predicates: []AlertPredicate{{Field: "price", Op: "changes-by-pct", Value: "<= nope"}},
			},
		},
		{
			name: "non-numeric threshold on delta-abs",
			rule: AlertRuleSet{
				Name:       "bad-delta",
				Predicates: []AlertPredicate{{Field: "price", Op: "delta-abs", Value: "NaN"}},
			},
		},
		{
			name: "invalid change-type value",
			rule: AlertRuleSet{
				Name:       "bad-change-type",
				Predicates: []AlertPredicate{{Op: "change-type", Value: "deleted"}},
			},
		},
		{
			name: "empty predicates",
			rule: AlertRuleSet{Name: "empty"},
		},
		{
			name: "missing field for scalar op",
			rule: AlertRuleSet{
				Name:       "no-field",
				Predicates: []AlertPredicate{{Field: "", Op: "==", Value: "x"}},
			},
		},
	}

	for _, tc := range invalidRules {
		t.Run(tc.name, func(t *testing.T) {
			matches, err := EvaluateRowAlerts(empty, []AlertRuleSet{tc.rule})
			if err == nil {
				t.Fatalf("expected error for %s, got nil (matches=%+v)", tc.name, matches)
			}
			if !errors.Is(err, ErrInvalidAlertRule) {
				t.Fatalf("error %v does not wrap ErrInvalidAlertRule", err)
			}
			if !strings.Contains(err.Error(), "recdiff: ") {
				t.Fatalf("error %q missing recdiff: prefix", err.Error())
			}
		})
	}
}
