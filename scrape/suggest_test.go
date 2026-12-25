package scrape_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/scrape"
)

const suggestTarget = "https://shop.example/app"

// itemsJSON is a top-level array of n objects, padded with trailing
// spaces to at least size bytes (json.Valid accepts them; len counts them).
func itemsJSON(n, size int) string {
	var b strings.Builder
	b.WriteString("[")
	for i := 1; i <= n; i++ {
		if i > 1 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"id":%d,"name":"item %d"}`, i, i)
	}
	b.WriteString("]")
	for b.Len() < size {
		b.WriteByte(' ')
	}
	return b.String()
}

func jsonCap(rawURL, body string, status int) fetch.XHRCapture {
	return fetch.XHRCapture{URL: rawURL, Status: status, Body: body}
}

// TestSuggestEndpoints_Scoring — one row per scoring rule (BB D4). Each
// row is a single capture scored exactly: points, items, keys and the
// reason strings in scoring order.
func TestSuggestEndpoints_Scoring(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		cap  fetch.XHRCapture
		want scrape.EndpointSuggestion
	}{
		{
			name: "array of objects: shape 3 + same host 2",
			cap:  jsonCap("https://shop.example/things", itemsJSON(3, 0), 200),
			want: scrape.EndpointSuggestion{URL: "https://shop.example/things", Score: 5, Items: 3,
				Keys: []string{"id", "name"}, Reasons: []string{"array of 3 objects", "same host"}},
		},
		{
			name: "flat object (config-ish): shape 0 + same host 2",
			cap:  jsonCap("https://shop.example/config", `{"a":1,"b":true}`, 200),
			want: scrape.EndpointSuggestion{URL: "https://shop.example/config", Score: 2,
				Reasons: []string{"same host"}},
		},
		{
			name: "envelope: {data: [...], next: ...} recognized",
			cap: jsonCap("https://shop.example/api/feed",
				`{"data":[{"id":1,"name":"a"},{"id":2,"name":"b"}],"next":"page2"}`, 200),
			want: scrape.EndpointSuggestion{URL: "https://shop.example/api/feed", Score: 6, Items: 2,
				Keys:    []string{"id", "name"},
				Reasons: []string{"envelope data[]", "same host", "path hint /api"}},
		},
		{
			name: "array of scalars: shape 0, no items",
			cap:  jsonCap("https://shop.example/flags", `[1,2,3]`, 200),
			want: scrape.EndpointSuggestion{URL: "https://shop.example/flags", Score: 2,
				Reasons: []string{"same host"}},
		},
		{
			name: "object with an array of scalars: shape 0, no items",
			cap:  jsonCap("https://shop.example/tags", `{"tags":["a","b"],"n":2}`, 200),
			want: scrape.EndpointSuggestion{URL: "https://shop.example/tags", Score: 2,
				Reasons: []string{"same host"}},
		},
		{
			name: "path hint .json",
			cap:  jsonCap("https://shop.example/things.json", itemsJSON(2, 0), 200),
			want: scrape.EndpointSuggestion{URL: "https://shop.example/things.json", Score: 6, Items: 2,
				Keys:    []string{"id", "name"},
				Reasons: []string{"array of 2 objects", "same host", "path hint .json"}},
		},
		{
			name: "size +1 at exactly 512 B",
			cap:  jsonCap("https://shop.example/things", itemsJSON(1, 512), 200),
			want: scrape.EndpointSuggestion{URL: "https://shop.example/things", Score: 6, Items: 1,
				Keys:    []string{"id", "name"},
				Reasons: []string{"array of 1 objects", "same host", "body >= 512 B"}},
		},
		{
			name: "no size point at 511 B",
			cap:  jsonCap("https://shop.example/things", itemsJSON(1, 511), 200),
			want: scrape.EndpointSuggestion{URL: "https://shop.example/things", Score: 5, Items: 1,
				Keys:    []string{"id", "name"},
				Reasons: []string{"array of 1 objects", "same host"}},
		},
		{
			name: "cross host with a path hint: eligible, no same-host point",
			cap:  jsonCap("https://cdn.example.org/api/things", itemsJSON(2, 0), 200),
			want: scrape.EndpointSuggestion{URL: "https://cdn.example.org/api/things", Score: 4, Items: 2,
				Keys:    []string{"id", "name"},
				Reasons: []string{"array of 2 objects", "path hint /api"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := scrape.SuggestEndpoints(suggestTarget, []fetch.XHRCapture{tc.cap}, 5)
			want := []scrape.EndpointSuggestion{tc.want}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("got %+v\nwant %+v", got, want)
			}
		})
	}
}

// TestSuggestEndpoints_PathHints — every hint token earns the point.
func TestSuggestEndpoints_PathHints(t *testing.T) {
	t.Parallel()
	for hint, path := range map[string]string{
		"/api": "/api/things", "/v1": "/v1/things", "/v2": "/v2/things", "/v3": "/v3/things", ".json": "/things.json",
	} {
		got := scrape.SuggestEndpoints(suggestTarget, []fetch.XHRCapture{jsonCap("https://shop.example"+path, itemsJSON(1, 0), 200)}, 5)
		if len(got) != 1 || got[0].Score != 6 || !contains(got[0].Reasons, "path hint "+hint) {
			t.Errorf("path %s: got %+v, want score 6 with reason %q", path, got, "path hint "+hint)
		}
	}
	if got := scrape.SuggestEndpoints(suggestTarget, []fetch.XHRCapture{jsonCap("https://shop.example/things.v2", itemsJSON(1, 0), 200)}, 5); len(got) != 1 || got[0].Score != 5 {
		t.Errorf("a version in the file stem is not a path hint: got %+v, want score 5", got)
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// TestSuggestEndpoints_Skips — the skip rules: non-2xx, empty body, a
// body that is not valid JSON (Truncated unset — a capture the collector
// actually truncated is scored on its prefix: TestSuggestEndpoints_Truncated),
// and top-level scalar JSON. Every row alone → nil; the vacuity guard is
// the Scoring table (the same shapes on a 200 are returned).
func TestSuggestEndpoints_Skips(t *testing.T) {
	t.Parallel()
	arr := itemsJSON(2, 0)
	for _, tc := range []struct {
		name string
		cap  fetch.XHRCapture
	}{
		{"301", jsonCap("https://shop.example/api/x", arr, 301)},
		{"404", jsonCap("https://shop.example/api/x", arr, 404)},
		{"500", jsonCap("https://shop.example/api/x", arr, 500)},
		{"status 0", jsonCap("https://shop.example/api/x", arr, 0)},
		{"empty body", jsonCap("https://shop.example/api/x", "", 200)},
		{"invalid json", jsonCap("https://shop.example/api/x", `{"a":`, 200)},
		{"invalid body over 64 KiB, Truncated unset", jsonCap("https://shop.example/api/x", strings.Repeat(`{"a":[1,2,`, 5000), 200)},
		{"scalar string", jsonCap("https://shop.example/api/x", `"x"`, 200)},
		{"scalar number", jsonCap("https://shop.example/api/x", `7`, 200)},
		{"scalar bool", jsonCap("https://shop.example/api/x", `true`, 200)},
		{"scalar null", jsonCap("https://shop.example/api/x", `null`, 200)},
		{"cross host without a path hint", jsonCap("https://cdn.example.org/things", arr, 200)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := scrape.SuggestEndpoints(suggestTarget, []fetch.XHRCapture{tc.cap}, 5); got != nil {
				t.Errorf("got %+v, want nil (skipped)", got)
			}
		})
	}
}

// TestSuggestEndpoints_Truncated — a capture the collector cut at the
// 64 KiB cap (Truncated set) is scored on its parsed prefix: COMPLETE
// elements only (items is a lower bound), keys from the first complete
// object, tagged truncated. A truncated body with no complete object
// element is still skipped — the prefix proved no data shape. The
// non-truncated invalid pin lives in TestSuggestEndpoints_Skips.
func TestSuggestEndpoints_Truncated(t *testing.T) {
	t.Parallel()
	full := itemsJSON(60, 0)
	cut := full[:strings.Index(full, `{"id":41`)] // 40 complete elements, cut before the 41st
	got := scrape.SuggestEndpoints(suggestTarget, []fetch.XHRCapture{{URL: "https://shop.example/api/items", Status: 200, Body: cut, Truncated: true}}, 5)
	want := []scrape.EndpointSuggestion{{URL: "https://shop.example/api/items", Score: 7, Items: 40,
		Keys: []string{"id", "name"}, Truncated: true,
		Reasons: []string{"array of ≥40 objects (truncated)", "same host", "path hint /api", "body >= 512 B"}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("truncated array = %+v, want %+v", got, want)
	}
	got = scrape.SuggestEndpoints(suggestTarget, []fetch.XHRCapture{{URL: "https://shop.example/api/v2/list", Status: 200,
		Body: `{"data":[{"id":1,"title":"a"},{"id":2,"title":"b"},{"id":3,"ti`, Truncated: true}}, 5)
	want = []scrape.EndpointSuggestion{{URL: "https://shop.example/api/v2/list", Score: 6, Items: 2,
		Keys: []string{"id", "title"}, Truncated: true,
		Reasons: []string{"envelope data[] (truncated, ≥2 objects)", "same host", "path hint /api"}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("truncated envelope = %+v, want %+v", got, want)
	}
	// A COMPLETE array before the data array (errors[], ids[]) must not end
	// the envelope walk: prefixArray consumes its closing bracket so the
	// walk reaches the next field.
	for _, tc := range []struct {
		name, body, reason string
		items              int
	}{
		{"empty sibling array", `{"errors":[], "data":[{"id":1},{"id":2},{"id`, "envelope data[] (truncated, ≥2 objects)", 2},
		{"scalar sibling array", `{"ids":[1,2,3],"data":[{"id":1},{"id`, "envelope data[] (truncated, ≥1 objects)", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := scrape.SuggestEndpoints(suggestTarget, []fetch.XHRCapture{{URL: "https://shop.example/api/v2/list", Status: 200, Body: tc.body, Truncated: true}}, 5)
			want := []scrape.EndpointSuggestion{{URL: "https://shop.example/api/v2/list", Score: 6, Items: tc.items,
				Keys: []string{"id"}, Truncated: true,
				Reasons: []string{tc.reason, "same host", "path hint /api"}}}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("truncated envelope after a complete sibling array = %+v, want %+v", got, want)
			}
		})
	}
	for _, tc := range []struct{ name, body string }{
		{"no complete element", `[{"id":1,"na`},
		{"scalars only", `[1,2,`},
		{"object without an array", `{"a":1,"b":{"c"`},
		{"empty cut", `[`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := scrape.SuggestEndpoints(suggestTarget, []fetch.XHRCapture{{URL: "https://shop.example/api/x", Status: 200, Body: tc.body, Truncated: true}}, 5); got != nil {
				t.Errorf("got %+v, want nil (no proven shape)", got)
			}
		})
	}
	// The same cut body WITHOUT the collector's flag is an invalid body: skipped.
	if got := scrape.SuggestEndpoints(suggestTarget, []fetch.XHRCapture{{URL: "https://shop.example/api/items", Status: 200, Body: cut}}, 5); got != nil {
		t.Errorf("cut body without Truncated = %+v, want nil", got)
	}
}

// TestSuggestEndpoints_Denylist — analytics/error beacons are dropped
// whatever their shape (a cross-host path-hinted array would otherwise
// score 4); the guard pair: the same body on the target host is kept,
// and a look-alike host (label-boundary match) is not denied.
func TestSuggestEndpoints_Denylist(t *testing.T) {
	t.Parallel()
	for _, host := range []string{
		"www.google-analytics.com", "analytics.google.com", "securepubads.g.doubleclick.net",
		"www.googletagmanager.com", "www.facebook.com", "api.segment.io", "o42.ingest.sentry.io",
		"in.hotjar.com", "vc.hotjar.io", "api2.amplitude.com", "api-js.mixpanel.com", "www.clarity.ms",
	} {
		for _, url := range []string{"https://" + host + "/api/collect", "https://" + host + ":443/api/collect"} {
			got := scrape.SuggestEndpoints(suggestTarget, []fetch.XHRCapture{jsonCap(url, itemsJSON(9, 600), 200)}, 5)
			if got != nil {
				t.Errorf("%s: got %+v, want the denylisted host dropped", url, got)
			}
		}
	}
	if got := scrape.SuggestEndpoints(suggestTarget, []fetch.XHRCapture{
		jsonCap("https://notfacebook.com/api/collect", itemsJSON(2, 0), 200),
	}, 5); len(got) != 1 {
		t.Errorf("look-alike host denied (suffix must match on a label boundary): got %+v, want it returned", got)
	}
	if got := scrape.SuggestEndpoints(suggestTarget, []fetch.XHRCapture{
		jsonCap("https://shop.example/api/collect", itemsJSON(9, 600), 200),
	}, 5); len(got) != 1 || got[0].Score != 7 {
		t.Errorf("same body on the target host: got %+v, want it kept with score 7", got)
	}
}

// TestSuggestEndpoints_SameHostBeatsCrossHost — equal shape, equal hint:
// the same-host capture (+2) ranks first.
func TestSuggestEndpoints_SameHostBeatsCrossHost(t *testing.T) {
	t.Parallel()
	caps := []fetch.XHRCapture{
		jsonCap("https://cdn.example.org/api/data", itemsJSON(4, 0), 200),
		jsonCap("https://shop.example/api/data", itemsJSON(4, 0), 200),
	}
	got := scrape.SuggestEndpoints(suggestTarget, caps, 5)
	if len(got) != 2 || got[0].URL != "https://shop.example/api/data" || got[0].Score != 6 || got[1].Score != 4 {
		t.Errorf("got %+v, want the same-host capture (6) ahead of the cross-host one (4)", got)
	}
	// Host compare is case-insensitive and port-aware (host:port).
	mixed := scrape.SuggestEndpoints("https://SHOP.Example:8443/app", []fetch.XHRCapture{
		jsonCap("https://shop.example:8443/data", arr2(), 200),
	}, 5)
	if len(mixed) != 1 || mixed[0].Score != 5 {
		t.Errorf("case-insensitive same host: got %+v, want score 5", mixed)
	}
	if other := scrape.SuggestEndpoints("https://shop.example:8443/app", []fetch.XHRCapture{
		jsonCap("https://shop.example/data", arr2(), 200),
	}, 5); other != nil {
		t.Errorf("another port is another host (no hint → not eligible): got %+v", other)
	}
}

func arr2() string { return itemsJSON(2, 0) }

// TestSuggestEndpoints_TieBreak — score desc → items desc → URL asc; the
// input order never matters (reversed input, identical output).
func TestSuggestEndpoints_TieBreak(t *testing.T) {
	t.Parallel()
	caps := []fetch.XHRCapture{
		jsonCap("https://shop.example/zeta", itemsJSON(3, 0), 200),
		jsonCap("https://shop.example/many", itemsJSON(9, 0), 200),
		jsonCap("https://shop.example/alpha", itemsJSON(3, 0), 200),
	}
	want := []string{"https://shop.example/many", "https://shop.example/alpha", "https://shop.example/zeta"}
	for _, in := range [][]fetch.XHRCapture{caps, {caps[2], caps[0], caps[1]}} {
		got := scrape.SuggestEndpoints(suggestTarget, in, 5)
		var urls []string
		for _, s := range got {
			urls = append(urls, s.URL)
		}
		if !reflect.DeepEqual(urls, want) {
			t.Errorf("order = %v, want %v", urls, want)
		}
	}
}

// TestSuggestEndpoints_Max — truncation and the nil contracts.
func TestSuggestEndpoints_Max(t *testing.T) {
	t.Parallel()
	var ten []fetch.XHRCapture
	for i := 0; i < 10; i++ {
		ten = append(ten, jsonCap(fmt.Sprintf("https://shop.example/api/items/%d", i), itemsJSON(1, 0), 200))
	}
	got := scrape.SuggestEndpoints(suggestTarget, ten, 5)
	if len(got) != 5 {
		t.Fatalf("len = %d, want max 5", len(got))
	}
	for i, s := range got { // equal score and items → URL asc
		if want := fmt.Sprintf("https://shop.example/api/items/%d", i); s.URL != want {
			t.Errorf("got[%d] = %s, want %s", i, s.URL, want)
		}
	}
	if got := scrape.SuggestEndpoints(suggestTarget, ten, 50); len(got) != 10 {
		t.Errorf("max above the candidate count: len = %d, want all 10", len(got))
	}
	for _, max := range []int{0, -1} {
		if got := scrape.SuggestEndpoints(suggestTarget, ten, max); got != nil {
			t.Errorf("max %d: got %+v, want nil", max, got)
		}
	}
	for _, caps := range [][]fetch.XHRCapture{nil, {}} {
		if got := scrape.SuggestEndpoints(suggestTarget, caps, 5); got != nil {
			t.Errorf("no captures: got %+v, want nil", got)
		}
	}
	// Nothing that qualifies → nil too (never an empty non-nil slice).
	if got := scrape.SuggestEndpoints(suggestTarget, []fetch.XHRCapture{jsonCap("https://shop.example/x", `"s"`, 200)}, 5); got != nil {
		t.Errorf("all skipped: got %+v, want nil", got)
	}
}

// TestSuggestEndpoints_Keys — the first object's keys in document order
// (map decoding would sort them), capped at 12.
func TestSuggestEndpoints_Keys(t *testing.T) {
	t.Parallel()
	body := `[` + strings.Repeat(`{"z":1,"a":2,"m":3,"b":4,"y":5,"c":6,"x":7,"d":8,"w":9,"e":10,"v":11,"u":12,"t":13},`, 2) + `{"other":1}]`
	got := scrape.SuggestEndpoints(suggestTarget, []fetch.XHRCapture{jsonCap("https://shop.example/api/x", body, 200)}, 5)
	want := []string{"z", "a", "m", "b", "y", "c", "x", "d", "w", "e", "v", "u"}
	if len(got) != 1 || !reflect.DeepEqual(got[0].Keys, want) {
		t.Errorf("keys = %+v, want the first object's first 12 keys in document order %v", got, want)
	}
	// A top-level array whose first element is a scalar: keys come from
	// the first OBJECT element.
	got = scrape.SuggestEndpoints(suggestTarget, []fetch.XHRCapture{
		jsonCap("https://shop.example/api/y", `[0,{"id":7}]`, 200),
	}, 5)
	if len(got) != 1 || !reflect.DeepEqual(got[0].Keys, []string{"id"}) || got[0].Items != 2 {
		t.Errorf("got %+v, want items 2 and keys [id] from the first object element", got)
	}
}

// TestSuggestEndpoints_EnvelopeOrder — the envelope is the FIRST
// top-level array-of-objects field in document order.
func TestSuggestEndpoints_EnvelopeOrder(t *testing.T) {
	t.Parallel()
	body := `{"meta":{"page":1},"included":[{"id":9}],"data":[{"id":1},{"id":2},{"id":3}],"links":["n"]}`
	got := scrape.SuggestEndpoints(suggestTarget, []fetch.XHRCapture{jsonCap("https://shop.example/api/x", body, 200)}, 5)
	if len(got) != 1 || got[0].Items != 1 || !contains(got[0].Reasons, "envelope included[]") {
		t.Errorf("got %+v, want the first qualifying field (included[], 1 item) as the envelope", got)
	}
}

// TestSuggestEndpoints_UseNumber — big integers survive the decode path
// (a float64 round trip would round ids above 2^53).
func TestSuggestEndpoints_UseNumber(t *testing.T) {
	t.Parallel()
	got := scrape.SuggestEndpoints(suggestTarget, []fetch.XHRCapture{
		jsonCap("https://shop.example/api/x", `[{"id":9007199254740993,"ratio":1.5,"n":1e3}]`, 200),
	}, 5)
	if len(got) != 1 || !reflect.DeepEqual(got[0].Keys, []string{"id", "ratio", "n"}) {
		t.Errorf("got %+v, want keys [id ratio n] read off the unrounded document", got)
	}
}

// TestSuggestEndpoints_JSONShape — the DTO's JSON shape (the key names
// the CLI envelopes and the MCP output carry) and the omitempty contract:
// zero items/keys/reasons emit nothing.
func TestSuggestEndpoints_JSONShape(t *testing.T) {
	t.Parallel()
	raw, err := json.Marshal(scrape.EndpointSuggestion{URL: "u", Score: 2, Reasons: []string{"same host"}})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"url":"u","score":2,"reasons":["same host"]}`; string(raw) != want {
		t.Errorf("json = %s, want %s", raw, want)
	}
	raw, err = json.Marshal(scrape.EndpointSuggestion{URL: "u", Score: 6, Items: 3, Keys: []string{"id"}})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"url":"u","score":6,"items":3,"keys":["id"]}`; string(raw) != want {
		t.Errorf("json = %s, want %s", raw, want)
	}
}

// TestSuggestEndpoints_WalkerOddBodies — the token walker must terminate
// and classify correctly on valid JSON that trips naive parsing: empty
// containers, nested arrays, delimiter characters inside strings, escape
// sequences, non-ASCII keys, exponent numbers and deep nesting.
func TestSuggestEndpoints_WalkerOddBodies(t *testing.T) {
	t.Parallel()
	deep := `[{"a":` + strings.Repeat(`{"a":`, 200) + `1` + strings.Repeat(`}`, 200) + `}]`
	for _, tc := range []struct {
		body     string
		score    int
		items    int
		keys     []string
		envelope string
	}{
		{body: `[]`, score: 2},
		{body: `{}`, score: 2},
		{body: `[[{"id":1}],[{"id":2}]]`, score: 2}, // nested arrays: no top-level object element
		{body: `{"s":"a,]}{[","o":{"k":[1,{"x":2}]},"list":[{"id":1}]}`, score: 5, items: 1, keys: []string{"id"}, envelope: "list"},
		{body: `[null,true,{"id":1,"k":"\"}, {"}]`, score: 5, items: 3, keys: []string{"id", "k"}},
		{body: `[{"é":1,"emoji":"😀"},{"id":2}]`, score: 5, items: 2, keys: []string{"é", "emoji"}},
		{body: `[{"a":1e3,"b":-0.5E-2,"c":123456789012345678901234567890}]`, score: 5, items: 1, keys: []string{"a", "b", "c"}},
		{body: deep, score: 6, items: 1, keys: []string{"a"}},                         // > 512 B: earns the size point
		{body: " \n[" + `{"id":1}]` + "\t", score: 5, items: 1, keys: []string{"id"}}, // surrounding whitespace
	} {
		got := scrape.SuggestEndpoints(suggestTarget, []fetch.XHRCapture{jsonCap("https://shop.example/x", tc.body, 200)}, 5)
		if len(got) != 1 || got[0].Score != tc.score || got[0].Items != tc.items || !reflect.DeepEqual(got[0].Keys, tc.keys) {
			t.Errorf("%s: got %+v, want score %d items %d keys %v", tc.body[:min(len(tc.body), 60)], got, tc.score, tc.items, tc.keys)
			continue
		}
		for _, r := range got[0].Reasons {
			if strings.HasPrefix(r, "envelope ") && r != "envelope "+tc.envelope+"[]" {
				t.Errorf("%s: reason %q, want envelope %s[]", tc.body, r, tc.envelope)
			}
		}
	}
}
