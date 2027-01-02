package fetch

import "testing"

func TestDOMTextHash_DetectsInPlaceChange(t *testing.T) {
	t.Parallel()
	page1 := `<html><head><title>Catalog</title><script>var x = 1;</script></head><body><ul id="list"><li>Widget 1</li><li>Widget 2</li></ul></body></html>`
	page2 := `<html><head><title>Catalog</title><script>var x = 1;</script></head><body><ul id="list"><li>Widget 3</li><li>Widget 4</li></ul></body></html>`
	// Identical byte length, different visible text.
	if len(page1) != len(page2) {
		t.Fatalf("fixture lengths differ: %d vs %d", len(page1), len(page2))
	}
	h1 := domTextHash(page1)
	h2 := domTextHash(page2)
	if h1 == h2 {
		t.Fatalf("domTextHash failed to detect in-place text change (both %x)", h1)
	}

	// Whitespace-only or script-only differences produce identical hash.
	page1WS := `<html><head><title>Catalog</title><script>var x = 999;</script></head><body><ul id="list"><li>  Widget   1 </li><li>Widget 2</li></ul></body></html>`
	if got := domTextHash(page1WS); got != h1 {
		t.Errorf("domTextHash changed on whitespace/script-only diff: %x != %x", got, h1)
	}
}
