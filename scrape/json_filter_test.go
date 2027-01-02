package scrape_test

import (
	"encoding/json"
	"testing"

	"github.com/motherlodelab/magpie/scrape"
)

func TestJSONFilter_PathsAndSelect(t *testing.T) {
	t.Parallel()
	const sample = `{
		"a": {"b": "hello", "key-with-dash": 42},
		"items": [
			{"name": "alpha", "price": 25, "tag": "sale-spring"},
			{"name": "beta",  "price": 75, "tag": "regular"},
			{"name": "gamma", "price": 40, "tag": "sale-fall"}
		],
		"filings": {
			"recent": {
				"form": ["10-K", "8-K", "10-Q"],
				"filingDate": ["2025-11-01", "2026-01-15", "2026-02-01"]
			}
		}
	}`
	var doc any
	if err := json.Unmarshal([]byte(sample), &doc); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		expr string
		want string
	}{
		{"nested path", `.a.b`, `"hello"`},
		{"quoted key", `.a["key-with-dash"]`, `42`},
		{"array index", `.items[0].name`, `"alpha"`},
		{"select lt", `.items[] | select(.price < 50)`, `[{"name":"alpha","price":25,"tag":"sale-spring"},{"name":"gamma","price":40,"tag":"sale-fall"}]`},
		{"select and contains", `.items[] | select(.price < 50 and (.tag | contains("fall")))`, `[{"name":"gamma","price":40,"tag":"sale-fall"}]`},
		{"select or", `.items[] | select(.name == "alpha" or .price > 70)`, `[{"name":"alpha","price":25,"tag":"sale-spring"},{"name":"beta","price":75,"tag":"regular"}]`},
		{"sec parallel rows", `.filings.recent | rows | select(.form == "10-K")`, `[{"filingDate":"2025-11-01","form":"10-K"}]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, err := scrape.ParseJSONFilter(tc.expr)
			if err != nil {
				t.Fatalf("ParseJSONFilter(%q): %v", tc.expr, err)
			}
			got, err := f.Eval(doc)
			if err != nil {
				t.Fatalf("Eval(%q): %v", tc.expr, err)
			}
			b, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			if string(b) != tc.want {
				t.Errorf("Eval(%q) = %s, want %s", tc.expr, string(b), tc.want)
			}
		})
	}

	// Invalid expressions must fail loudly pre-I/O.
	for _, bad := range []string{"", "invalid[[[", ".a | unknown_stage(.x)", ".a | select()", `.a | select(.x == unquoted)`} {
		if _, err := scrape.ParseJSONFilter(bad); err == nil {
			t.Errorf("ParseJSONFilter(%q) = nil error, want parse error", bad)
		}
	}
}

func TestJSONFilter_ExtendedSubset(t *testing.T) {
	t.Parallel()
	const sample = `{
		"meta": {"b": 2, "a": 1, "c": 3},
		"items": [
			{"title": "gamma", "price": 40},
			{"title": "alpha", "price": 25},
			{"title": "beta",  "price": 75},
			{"title": "delta", "price": 10}
		]
	}`
	var doc any
	if err := json.Unmarshal([]byte(sample), &doc); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		expr string
		want string
	}{
		{"map", `.items | map(.price)`, `[40,25,75,10]`},
		{"slice_bounded", `.items[0:3] | map(.title)`, `["gamma","alpha","beta"]`},
		{"slice_from_root", `.items | .[1:3] | map(.title)`, `["alpha","beta"]`},
		{"slice_open_end", `.items[2:] | map(.title)`, `["beta","delta"]`},
		{"projection_single", `.items[0] | {name: .title, price: .price}`, `{"name":"gamma","price":40}`},
		{"projection_array", `.items[] | {name: .title, price: .price}`, `[{"name":"gamma","price":40},{"name":"alpha","price":25},{"name":"beta","price":75},{"name":"delta","price":10}]`},
		{"length_array", `.items | length`, `4`},
		{"length_object", `.meta | length`, `3`},
		{"keys_sorted", `.meta | keys`, `["a","b","c"]`},
		{"sort_by_numeric", `.items | sort_by(.price) | map(.title)`, `["delta","alpha","gamma","beta"]`},
		{"sort_by_string", `.items | sort_by(.title) | map(.title)`, `["alpha","beta","delta","gamma"]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, err := scrape.ParseJSONFilter(tc.expr)
			if err != nil {
				t.Fatalf("ParseJSONFilter(%q): %v", tc.expr, err)
			}
			got, err := f.Eval(doc)
			if err != nil {
				t.Fatalf("Eval(%q): %v", tc.expr, err)
			}
			b, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			if string(b) != tc.want {
				t.Errorf("Eval(%q) = %s, want %s", tc.expr, string(b), tc.want)
			}
		})
	}
}
