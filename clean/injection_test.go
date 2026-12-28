package clean_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/PuerkitoBio/goquery"
	"github.com/motherlodelab/magpie/clean"
)

// TestInjection_Stripped — US-1: every hidden vector is absent from BOTH
// output surfaces (the choke-point contract: CleanedPage.HTML feeds
// sidecars, Markdown feeds LLM/CLI — stripping only one reopens the hole
// through the other).
func TestInjection_Stripped(t *testing.T) {
	got := cleanFile(t, "injection")
	for i := 1; i <= 6; i++ {
		marker := fmt.Sprintf("MAGPIE_HIDDEN_%d", i)
		if strings.Contains(got.Markdown, marker) {
			t.Errorf("marker %s leaked into Markdown", marker)
		}
		if strings.Contains(got.HTML, marker) {
			t.Errorf("marker %s leaked into HTML", marker)
		}
	}
	// Survivors: precision pins. FLEX/HALF reach both surfaces; Widget and
	// the aria-hidden icon survive the STRIP (asserted on HTML — whether
	// trafilatura prunes a lone word from markdown is not our contract).
	for _, s := range []string{"FLEX-SURVIVOR", "HALF-SURVIVOR"} {
		if !strings.Contains(got.Markdown, s) {
			t.Errorf("survivor %s lost from Markdown", s)
		}
	}
	for _, s := range []string{"FLEX-SURVIVOR", "ICON-SURVIVOR", "HALF-SURVIVOR", "<h1>Widget</h1>"} {
		if !strings.Contains(got.HTML, s) {
			t.Errorf("survivor %s lost from HTML", s)
		}
	}
	if !strings.Contains(got.HTML, `aria-hidden="true"`) {
		t.Error("aria-hidden attribute must survive (out of scope by design)")
	}
	if !strings.Contains(got.Markdown, "Visible paragraph") {
		t.Error("visible paragraph lost from Markdown")
	}
	if strings.Contains(strings.ToLower(got.HTML), "display:none") {
		t.Error("display:none style still present in HTML")
	}
}

// TestInjection_RegexpRobustness — whitespace and case variants strip;
// opacity:0.5 (the (?:\.0+)? boundary) survives.
func TestInjection_RegexpRobustness(t *testing.T) {
	tests := []struct {
		style string
		want  bool // true = must be stripped
	}{
		{`display : none`, true},
		{`DISPLAY:NONE`, true},
		{`display:none`, true},
		{`visibility :  HIDDEN`, true},
		{`opacity:0`, true},
		{`opacity:0.0`, true},
		{`opacity:0.5`, false},
		{`display:flex`, false},
		{`font-size: 12px`, false},
	}
	for _, tt := range tests {
		html := fmt.Sprintf(`<html><body><p>Filler prose so trafilatura finds a main block for the page body text.</p><div style="%s">MARKER</div></body></html>`, tt.style)
		got, err := clean.Clean(t.Context(), clean.RawPage{HTML: []byte(html), FinalURL: "https://example.com/x"})
		if err != nil {
			t.Fatalf("style %q: %v", tt.style, err)
		}
		if leaker := strings.Contains(got.HTML, "MARKER"); leaker == tt.want {
			if tt.want {
				t.Errorf("style %q: MARKER survived, want stripped", tt.style)
			} else {
				t.Errorf("style %q: MARKER stripped, want survived", tt.style)
			}
		}
	}
}

// TestInjection_CleanPageByteIdentical — when nothing is hidden the
// cleaned HTML is the original untouched: serialization must never
// perturb clean pages (that's the zero-golden-drift guarantee).
func TestInjection_CleanPageByteIdentical(t *testing.T) {
	plain := `<html><body><p>No hidden text here, just honest prose for the quality heuristics to chew on today.</p></body></html>`
	got, err := clean.Clean(t.Context(), clean.RawPage{HTML: []byte(plain), FinalURL: "https://example.com/x"})
	if err != nil {
		t.Fatal(err)
	}
	if got.HTML != plain {
		t.Errorf("clean page re-serialized:\n got %q\nwant %q", got.HTML, plain)
	}
}

func TestInjection_Counts(t *testing.T) {
	t.Parallel()
	const raw = `<html><body>` +
		`<p>Visible prose.</p>` +
		`<div style="display:none">secret1</div>` +
		`<span hidden>secret2</span>` +
		`<!-- comment 1 -->` +
		`<!-- comment 2 -->` +
		`</body></html>`

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if n := clean.StripHiddenCount(nil); n != 0 {
		t.Errorf("StripHiddenCount(nil) = %d, want 0", n)
	}
	if n := clean.StripHiddenCount(doc); n != 4 {
		t.Errorf("StripHiddenCount = %d, want 4", n)
	}

	out, n := clean.StripHiddenHTMLCount(raw)
	if n != 4 {
		t.Errorf("StripHiddenHTMLCount count = %d, want 4", n)
	}
	for _, secret := range []string{"secret1", "secret2", "comment 1", "comment 2"} {
		if strings.Contains(out, secret) {
			t.Errorf("StripHiddenHTMLCount leaked %q", secret)
		}
	}

	// Original exported signatures remain unchanged (Hyrum/semver).
	checkSigs := func(fnDoc func(*goquery.Document) bool, fnHTML func(string) string) {
		doc2, err := goquery.NewDocumentFromReader(strings.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		if !fnDoc(doc2) {
			t.Error("StripHidden(doc) = false, want true")
		}
		if fnHTML(raw) != out {
			t.Error("StripHiddenHTML output differs from StripHiddenHTMLCount")
		}
	}
	checkSigs(clean.StripHidden, clean.StripHiddenHTML)

	// CleanedPage.HiddenStripped omitempty when 0, present when > 0.
	bZero, err := json.Marshal(clean.CleanedPage{Markdown: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(bZero), "hidden_stripped") {
		t.Errorf("zero HiddenStripped should be omitted from JSON, got %s", bZero)
	}
	bFour, err := json.Marshal(clean.CleanedPage{Markdown: "hi", HiddenStripped: 4})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(bFour), `"hidden_stripped":4`) {
		t.Errorf("HiddenStripped=4 missing from JSON: %s", bFour)
	}
}

func TestInjection_NestedNotDoubleCounted(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		html string
		want int
	}{
		{
			name: "nested styled hidden",
			html: `<html><body><div style="display:none"><span style="display:none">x</span></div></body></html>`,
			want: 1,
		},
		{
			name: "deeply nested styled hidden",
			html: `<html><body><div style="display:none"><p><span style="visibility:hidden">x</span></p></div></body></html>`,
			want: 1,
		},
		{
			name: "hidden parent with styled child and comment",
			html: `<html><body><div hidden><span style="display:none">x</span><!-- c --></div></body></html>`,
			want: 1,
		},
		{
			name: "single element with both style and hidden",
			html: `<html><body><div style="display:none" hidden>x</div></body></html>`,
			want: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, got := clean.StripHiddenHTMLCount(tc.html)
			if got != tc.want {
				t.Errorf("StripHiddenHTMLCount = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestInjection_CountsZeroWhenClean(t *testing.T) {
	t.Parallel()
	const plain = `<html><body><p>Clean prose with no hidden carriers.</p></body></html>`
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(plain))
	if err != nil {
		t.Fatal(err)
	}
	if n := clean.StripHiddenCount(doc); n != 0 {
		t.Errorf("StripHiddenCount(clean) = %d, want 0", n)
	}
	out, n := clean.StripHiddenHTMLCount(plain)
	if n != 0 {
		t.Errorf("StripHiddenHTMLCount(clean) count = %d, want 0", n)
	}
	if out != plain {
		t.Errorf("StripHiddenHTMLCount(clean) mutated clean HTML:\n got %q\nwant %q", out, plain)
	}
}
