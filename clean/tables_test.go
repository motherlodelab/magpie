package clean_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/PuerkitoBio/goquery"
	"github.com/motherlodelab/magpie/clean"
)

func docFromHTML(t *testing.T, raw string) *goquery.Document {
	t.Helper()
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("parse html: %v", err)
	}
	return doc
}

func TestTables_GridWithSpans(t *testing.T) {
	t.Parallel()
	const raw = `<html><body>
<table>
  <thead>
    <tr><th></th><th colspan="2">Q1</th><th>Q2</th></tr>
  </thead>
  <tbody>
    <tr><td rowspan="2">North</td><td>10</td><td>20</td><td>30</td></tr>
    <tr><td>40</td><td>50</td><td>60</td></tr>
    <tr><td colspan="2">Total</td><td>70</td></tr>
  </tbody>
</table>
</body></html>`

	got := clean.ExtractTables(docFromHTML(t, raw))
	if len(got) != 1 {
		t.Fatalf("ExtractTables len = %d, want 1", len(got))
	}
	wantHeaders := []string{"", "Q1", "Q1", "Q2"}
	if !reflect.DeepEqual(got[0].Headers, wantHeaders) {
		t.Errorf("Headers = %#v, want %#v", got[0].Headers, wantHeaders)
	}
	wantRows := [][]string{
		{"North", "10", "20", "30"},
		{"North", "40", "50", "60"},
		{"Total", "Total", "70", ""},
	}
	if !reflect.DeepEqual(got[0].Rows, wantRows) {
		t.Errorf("Rows = %#v, want %#v", got[0].Rows, wantRows)
	}
}

func TestTables_TheadAndCaption(t *testing.T) {
	t.Parallel()
	const raw = `<html><body>
<table aria-label="Fallback aria">
  <caption>  Quarterly   Sales  </caption>
  <thead><tr><th>Item</th><th>Amount</th></tr></thead>
  <tbody><tr><td>Widget</td><td>12.50</td></tr></tbody>
</table>

<table aria-label="Aria caption">
  <tr><th>Key</th><th>Val</th></tr>
  <tr><td>A</td><td>1</td></tr>
</table>

<figure>
  <figcaption>Figure caption</figcaption>
  <table>
    <tr><td>ColA</td><td>ColB</td></tr>
    <tr><td>x</td><td>y</td></tr>
  </table>
</figure>

<table>
  <tr><td>Plain1</td><td>Plain2</td></tr>
  <tr><td>v1</td><td>v2</td></tr>
</table>
</body></html>`

	got := clean.ExtractTables(docFromHTML(t, raw))
	if len(got) != 4 {
		t.Fatalf("ExtractTables len = %d, want 4", len(got))
	}
	wantCaptions := []string{"Quarterly Sales", "Aria caption", "Figure caption", ""}
	for i, want := range wantCaptions {
		if got[i].Caption != want {
			t.Errorf("table[%d].Caption = %q, want %q", i, got[i].Caption, want)
		}
	}
	if !reflect.DeepEqual(got[0].Headers, []string{"Item", "Amount"}) ||
		!reflect.DeepEqual(got[0].Rows, [][]string{{"Widget", "12.50"}}) {
		t.Errorf("table[0] = %#v", got[0])
	}
	if !reflect.DeepEqual(got[2].Headers, []string{"ColA", "ColB"}) ||
		!reflect.DeepEqual(got[2].Rows, [][]string{{"x", "y"}}) {
		t.Errorf("table[2] = %#v", got[2])
	}
	if !reflect.DeepEqual(got[3].Headers, []string{"Plain1", "Plain2"}) ||
		!reflect.DeepEqual(got[3].Rows, [][]string{{"v1", "v2"}}) {
		t.Errorf("table[3] = %#v", got[3])
	}
}

func TestTables_Nested(t *testing.T) {
	t.Parallel()
	const raw = `<html><body>
<table>
  <caption>Outer</caption>
  <tr><th>Name</th><th>Breakdown</th></tr>
  <tr>
    <td>Alpha</td>
    <td>
      Summary
      <table>
        <caption>Inner</caption>
        <tr><th>Part</th><th>Qty</th></tr>
        <tr><td>Bolt</td><td>4</td></tr>
        <tr><td>Nut</td><td>8</td></tr>
      </table>
    </td>
  </tr>
</table>
</body></html>`

	got := clean.ExtractTables(docFromHTML(t, raw))
	if len(got) != 2 {
		t.Fatalf("ExtractTables len = %d, want 2 (outer then inner)", len(got))
	}
	if got[0].Caption != "Outer" {
		t.Errorf("got[0].Caption = %q, want Outer", got[0].Caption)
	}
	if !reflect.DeepEqual(got[0].Headers, []string{"Name", "Breakdown"}) {
		t.Errorf("outer headers = %#v", got[0].Headers)
	}
	if !reflect.DeepEqual(got[0].Rows, [][]string{{"Alpha", "Summary"}}) {
		t.Errorf("outer rows = %#v, want [[Alpha Summary]] (must not swallow nested rows)", got[0].Rows)
	}
	if got[1].Caption != "Inner" {
		t.Errorf("got[1].Caption = %q, want Inner", got[1].Caption)
	}
	if !reflect.DeepEqual(got[1].Headers, []string{"Part", "Qty"}) ||
		!reflect.DeepEqual(got[1].Rows, [][]string{{"Bolt", "4"}, {"Nut", "8"}}) {
		t.Errorf("inner table = %#v", got[1])
	}
}

func TestTables_EmptySkipped(t *testing.T) {
	t.Parallel()
	const raw = `<html><body>
<table></table>
<table><thead></thead><tbody></tbody></table>
<table><tr></tr></table>
<table><tr><th>Keep</th></tr><tr><td>Ok</td></tr></table>
</body></html>`

	got := clean.ExtractTables(docFromHTML(t, raw))
	if len(got) != 1 {
		t.Fatalf("ExtractTables len = %d, want 1 (empty tables skipped)", len(got))
	}
	if !reflect.DeepEqual(got[0].Headers, []string{"Keep"}) ||
		!reflect.DeepEqual(got[0].Rows, [][]string{{"Ok"}}) {
		t.Errorf("kept table = %#v", got[0])
	}
	if clean.ExtractTables(nil) != nil {
		t.Error("ExtractTables(nil) must return nil")
	}
}
