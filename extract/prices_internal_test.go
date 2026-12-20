package extract

import (
	"strings"
	"testing"
)

// TestPriceTable_Shape — structural guards on the cost data (prices.go):
// a zero rate would book a metered model as free — the exact cap bypass the
// CostFor fallback exists to prevent — and an id that is not lower-case (or
// carries whitespace) can only be a typo no adapter would ever log.
func TestPriceTable_Shape(t *testing.T) {
	ids := map[string]bool{}
	for _, g := range priceGroups {
		for _, r := range g.models {
			if r.in <= 0 || r.out <= 0 {
				t.Errorf("%s: %s = %v: both rates must be > 0", g.name, r.model, r)
			}
			if r.model != strings.ToLower(r.model) || r.model != strings.TrimSpace(r.model) {
				t.Errorf("%s: %q is not a normalized model id", g.name, r.model)
			}
			ids[r.model] = true
		}
	}
	// The lookup view covers exactly the groups' ids, no more.
	for model := range priceTable {
		if !ids[model] {
			t.Errorf("priceTable has %q, no group lists it", model)
		}
	}
	if len(priceTable) != len(ids) {
		t.Errorf("priceTable has %d ids, the groups %d", len(priceTable), len(ids))
	}
}

// TestPriceTable_MaxAcrossGroups — the booking rule as data: an id two
// groups carry takes the higher rate per component (DeepSeek's peak output
// with Zen's higher input).
func TestPriceTable_MaxAcrossGroups(t *testing.T) {
	if p := priceTable["deepseek-v4-pro"]; p != [2]float64{1.74, 3.96} {
		t.Errorf("priceTable[deepseek-v4-pro] = %v, want {1.74 3.96} (Zen in, DeepSeek out)", p)
	}
}
