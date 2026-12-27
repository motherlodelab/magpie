package selector

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/extract"

	"github.com/PuerkitoBio/goquery"
)

var nilHints extract.FieldHints

// TestExtractFieldValueIn_Scoped — US-5: a field resolves INSIDE its
// container, not anywhere on the page. Inside li.product-card: the h3 is
// found; the li itself is NOT (Find excludes the scope node); Multiple
// returns only in-scope matches. ExtractFieldValue(doc, …) delegates with
// identical output (zero behavior change for the single-record path).
func TestExtractFieldValueIn_Scoped(t *testing.T) {
	t.Parallel()
	const html = `<html><body><ul><li class="product-card"><h3>Widget A</h3><span class="tag">x</span><span class="tag">y</span></li>
	<li><h3>Other</h3></li></ul><h3>Page title</h3></body></html>`
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil {
		t.Fatal(err)
	}
	var sidecar json.RawMessage
	card := doc.Find("li.product-card")
	if card.Length() != 1 {
		t.Fatalf("fixture: %d cards", card.Length())
	}
	if v, ok := extractFieldValueIn(card, sidecar, "title", FieldSelector{Type: "css", Expr: "h3"}, nilHints); !ok || v != "Widget A" {
		t.Errorf("scoped h3 = (%v, %v), want Widget A — not the page-level h3", v, ok)
	}
	if _, ok := extractFieldValueIn(card, sidecar, "t", FieldSelector{Type: "css", Expr: "li.product-card"}, nilHints); ok {
		t.Error("the scope node itself matched — Find must exclude the scope")
	}
	if _, ok := extractFieldValueIn(card, sidecar, "t", FieldSelector{Type: "css", Expr: "h3:nth-of-type(1)"}, nilHints); !ok {
		t.Error("nested h3 should be found inside the scope")
	}
	hints := extract.FieldHints{Multiple: map[string]bool{"tags": true}}
	v, ok := extractFieldValueIn(card, sidecar, "tags", FieldSelector{Type: "css", Expr: ".tag"}, hints)
	if !ok || len(v.([]any)) != 2 { //nolint:forcetypeassert // shape under test
		t.Errorf("scoped Multiple = (%v, %v), want the two in-scope tags only", v, ok)
	}
	// Delegation: the document-scoped call is the page-scoped one over the root.
	for _, f := range []FieldSelector{{Type: "css", Expr: "h3"}, {Type: "css", Expr: ".tag"}} {
		a, okA := ExtractFieldValue(doc, sidecar, "title", f, hints)
		b, okB := extractFieldValueIn(doc.Selection, sidecar, "title", f, hints)
		if CanonicalJSON(a) != CanonicalJSON(b) || okA != okB {
			t.Errorf("%s: ExtractFieldValue=(%v,%v) root-scoped=(%v,%v)", f.Expr, a, okA, b, okB)
		}
	}
}
