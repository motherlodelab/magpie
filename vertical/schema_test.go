package vertical_test

import (
	"encoding/json"
	"flag"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/vertical"
)

// The vertical ↔ schema contract (vertical/schema.go): every registered
// extractor declares a JSON Schema (draft 2020-12) and the records its
// fixture-driven happy paths emit validate against it with
// additionalProperties:false — so a vertical that starts emitting a new
// key fails here until the schema (and its golden) is reviewed.

var update = flag.Bool("update", false, "regenerate golden files")

// schemaDialect is the one $schema every vertical schema declares.
const schemaDialect = "https://json-schema.org/draft/2020-12/schema"

// schemaCase is one fixture-driven happy path of a vertical: the URL its
// own test feeds, and what the fake fetcher serves — fixture files under
// testdata/vertical/ keyed by URL substring, plus optional literal bodies.
type schemaCase struct {
	label  string
	url    string
	served map[string]string // URL substring → testdata/vertical fixture
	raw    map[string]string // URL substring → literal body
}

// schemaCases lists every happy path the per-extractor tests run, so a
// vertical with several record shapes (github repo/issue/release, reddit
// thread/post/subreddit, rss/atom, JSON-LD vs DOM fallback…) has each
// shape checked. A vertical missing here fails by name.
var schemaCases = map[string][]schemaCase{
	"pypi": {
		{"package", "https://pypi.org/project/demo-pkg/", map[string]string{"pypi.org": "pypi.json"}, nil},
	},
	"npm": {
		{"package", "https://www.npmjs.com/package/demo-npm", map[string]string{"registry.npmjs.org": "npm.json"}, nil},
	},
	"crates_io": {
		{"crate", "https://crates.io/crates/demo-crate", map[string]string{"crates.io": "crates.json"}, nil},
	},
	"dockerhub": {
		{"repository", "https://hub.docker.com/r/demo/app", map[string]string{"hub.docker.com/v2/repositories/demo/app": "dockerhub.json"}, nil},
	},
	"huggingface": {
		{"model", "https://huggingface.co/org/demo-model", map[string]string{"api/models/org/demo-model": "huggingface.json"}, nil},
		{"dataset", "https://huggingface.co/datasets/org/demo-dataset", map[string]string{"api/datasets/org/demo-dataset": "huggingface-dataset.json"}, nil},
	},
	"github_repo": {
		{"repo", "https://github.com/o/r", map[string]string{"api.github.com": "github-repo.json"}, nil},
		{"issue", "https://github.com/o/r/issues/7", map[string]string{"api.github.com": "github-issue.json"}, nil},
		{"pull request", "https://github.com/o/r/pull/9", map[string]string{"api.github.com": "github-issue.json"}, nil},
		{"release", "https://github.com/o/r/releases", nil, map[string]string{"api.github.com": `[{"tag_name":"v1.0.0","name":"First release","body":"notes"}]`}},
		{"tagged release", "https://github.com/o/r/releases/tag/v1.0.0", nil, map[string]string{"api.github.com": `{"tag_name":"v1.0.0","name":"First release","body":"notes"}`}},
	},
	"arxiv": {
		{"paper", "https://arxiv.org/abs/2401.12345v2", map[string]string{"export.arxiv.org": "arxiv.xml"}, nil},
	},
	"stackoverflow": {
		{"question", "https://stackoverflow.com/questions/123456/how-do-i-parse-json", map[string]string{
			"api.stackexchange.com/2.3/questions/123456?": "stackoverflow.json",
			"api.stackexchange.com/2.3/questions/123456/": "stackoverflow-answers.json",
		}, nil},
		{"math stackexchange", "https://math.stackexchange.com/questions/123456/x", map[string]string{
			"api.stackexchange.com/2.3/questions/123456?site=math": "stackoverflow.json",
			"api.stackexchange.com/2.3/questions/123456/answers":   "stackoverflow-answers.json",
		}, nil},
	},
	"reddit": {
		{"permalink thread (.json)", "https://www.reddit.com/r/demo/comments/abc123/x/", map[string]string{".json$": "reddit-thread.json"}, nil},
		{"permalink post (html fallback)", "https://www.reddit.com/r/demo/comments/abc123/demo_post/", map[string]string{"old.reddit.com": "reddit-post.html"}, nil},
		{"subreddit", "https://www.reddit.com/r/demo/", map[string]string{"old.reddit.com": "reddit-subreddit.html"}, nil},
	},
	"hackernews": {
		{"story", "https://news.ycombinator.com/item?id=12345", map[string]string{"hn.algolia.com": "hn-story.json"}, nil},
		{"comment", "https://news.ycombinator.com/item?id=999", map[string]string{"hn.algolia.com": "hn-comment.json"}, nil},
	},
	"shopify_product": {
		{"product .js", "https://shop.example/products/demo-t-shirt", map[string]string{".js": "shopify-product.json"}, nil},
	},
	"ecommerce_product": {
		{"product json-ld", "https://shop.example/widget", map[string]string{"shop.example": "product-jsonld.html"}, nil},
	},
	"amazon_product": {
		{"buy-box dom (.com)", "https://www.amazon.com/dp/B08N5WRWNW", map[string]string{"amazon.com/dp/": "amazon-product.html"}, nil},
		{"buy-box dom (.co.uk)", "https://www.amazon.co.uk/dp/B08N5WRWNW", map[string]string{"amazon.co.uk/dp/": "amazon-product-uk.html"}, nil},
		{"buy-box dom (.de)", "https://www.amazon.de/dp/B08N5WRWNW", map[string]string{"amazon.de/dp/": "amazon-product-de.html"}, nil},
		{"buy-box dom (.co.jp)", "https://www.amazon.co.jp/dp/B08N5WRWNW", map[string]string{"amazon.co.jp/dp/": "amazon-product-jp.html"}, nil},
	},
	"ebay_item": {
		{"json-ld", "https://www.ebay.com/itm/1234567890", map[string]string{"ebay.com/itm/": "ebay-item.html"}, nil},
		{"dom fallback", "https://www.ebay.com/itm/1234567890", map[string]string{"ebay.com/itm/": "ebay-item-dom.html"}, nil},
	},
	"etsy_listing": {
		{"json-ld", "https://www.etsy.com/listing/1283746291/handmade-ceramic-mug", map[string]string{"etsy.com/listing/": "etsy-listing.html"}, nil},
		{"og meta fallback", "https://www.etsy.com/listing/1283746291/handmade-ceramic-mug", map[string]string{"etsy.com/listing/": "etsy-listing-dom.html"}, nil},
	},
	"woocommerce_product": {
		{"json-ld", "https://northwind.example/product/merino-beanie", map[string]string{"northwind.example/product/": "woo-product.html"}, nil},
		{"dom fallback", "https://northwind.example/product/merino-beanie", map[string]string{"northwind.example/product/": "woo-product-dom.html"}, nil},
	},
	"event": {
		{"event json-ld", "https://events.example/e/meetup", map[string]string{"events.example": "event.html"}, nil},
	},
	"og": {
		{"meta tags", "https://example.com/og-fixture", map[string]string{"example.com/og-fixture": "og.html"}, nil},
	},
	"article": {
		{"article json-ld", "https://news.example/post", map[string]string{"news.example": "article.html"}, nil},
	},
	"local_business": {
		{"local business json-ld", "https://bistro.example/", map[string]string{"bistro.example": "local-business.html"}, nil},
	},
	"job_posting": {
		{"job posting json-ld", "https://jobs.acme.example/boards/greenhouse/123", map[string]string{"jobs.acme.example": "job-posting.html"}, nil},
	},
	"dev_to_article": {
		{"crayons markup", "https://dev.to/alexdev/go-generics", map[string]string{"dev.to/alexdev/": "dev-to-article.html"}, nil},
	},
	"rss": {
		{"rss 2.0", "https://blog.example/feed.xml", map[string]string{"blog.example": "feed-rss.xml"}, nil},
		{"atom", "https://blog.example/feed.xml", map[string]string{"blog.example": "feed-atom.xml"}, nil},
	},
	"substack_post": {
		{"posts api", "https://demo.substack.com/p/hello-world", map[string]string{"demo.substack.com/api/v1/posts/": "substack-post.json"}, nil},
	},
	"trustpilot": {
		{"review page json-ld", "https://www.trustpilot.com/review/acme.com", map[string]string{"trustpilot.com": "trustpilot.html"}, nil},
	},
	"upwork_job": {
		{"meta + embedded", "https://www.upwork.com/jobs/senior-go-scraper~01a2b3c4", map[string]string{"upwork.com": "upwork_job.html"}, nil},
	},
	"youtube": {
		{"player response", "https://www.youtube.com/watch?v=dQw4w9WgXcQ", map[string]string{"youtube.com/watch": "youtube-watch.html"}, nil},
		{"oembed fallback", "https://www.youtube.com/watch?v=dQw4w9WgXcQ", nil, map[string]string{
			"youtube.com/watch":  `<html><head><title>nothing here</title></head><body><p>no player blob</p></body></html>`,
			"youtube.com/oembed": string(mustFixture("youtube-oembed.json")),
		}},
	},
	"wikipedia": {
		{"article infobox", "https://en.wikipedia.org/wiki/Go_(programming_language)", map[string]string{"en.wikipedia.org/wiki/": "wikipedia.html"}, nil},
	},
	"pubmed": {
		{"efetch xml", "https://pubmed.ncbi.nlm.nih.gov/33301246/", map[string]string{"eutils.ncbi.nlm.nih.gov": "pubmed.xml"}, nil},
	},
	"dns": {
		{"records and flags", "https://example.com", nil, nil},
	},
	"rdap": {
		{"rfc 7483 domain", "https://example.com", map[string]string{
			"data.iana.org/rdap/dns.json":                 "rdap_bootstrap.json",
			"rdap.verisign.com/com/v1/domain/example.com": "rdap_example.json",
		}, nil},
	},
	"ct_log": {
		{"crt.sh entries", "https://example.com", map[string]string{"crt.sh/": "ct_log_example.json"}, nil},
	},
	"fec": {
		{"openfec candidate", "fec://P80001571", map[string]string{"api.open.fec.gov/v1/candidate/P80001571/": "fec_candidate.json"}, nil},
	},
}

// registeredNames returns vertical.List() names in registry order.
func registeredNames(t *testing.T) []string {
	t.Helper()
	var names []string
	for _, info := range vertical.List() {
		names = append(names, info.Name)
	}
	if len(names) != 33 {
		t.Fatalf("vertical.List() = %d extractors (%v), want the 33 this contract was written against", len(names), names)
	}
	return names
}

func mustFixture(name string) []byte {
	b, err := os.ReadFile(filepath.Join("..", "testdata", "vertical", name))
	if err != nil {
		panic(err)
	}
	return b
}

// runSchemaCase runs one happy path through the extractor with a fresh
// fake fetcher and returns the record.
func runSchemaCase(t *testing.T, ex vertical.Extractor, tc schemaCase) map[string]any {
	t.Helper()
	bodies := map[string]fakeResp{}
	for k, f := range tc.served {
		bodies[k] = fakeResp{body: verticalFixture(t, f)}
	}
	for k, b := range tc.raw {
		bodies[k] = fakeResp{body: []byte(b)}
	}
	rec, err := ex.Extract(t.Context(), &fakeVerticalFetcher{bodies: bodies}, mustURL(t, tc.url))
	if err != nil {
		t.Fatalf("%s: Extract(%s): %v", tc.label, tc.url, err)
	}
	return rec
}

// TestVerticalSchema_Contract is the done-when: for every registered
// vertical, Schema(name) exists and every record its fixture-driven happy
// paths emit validates against it. A vertical with no reachable fixture
// fails by name — the test cannot pass vacuously. -v prints one
// "validated <name>" line per vertical (27 when green).
func TestVerticalSchema_Contract(t *testing.T) {
	names := registeredNames(t)
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			sch, ok := vertical.Schema(name)
			if !ok {
				t.Fatalf("vertical %q has no schema", name)
			}
			cases, ok := schemaCases[name]
			if !ok || len(cases) == 0 {
				t.Fatalf("vertical %q has no fixture-driven happy path in schemaCases — add one; the contract must not pass vacuously", name)
			}
			raw, err := json.Marshal(sch)
			if err != nil {
				t.Fatal(err)
			}
			// ParseSchema compiles under jsonschema/v6 with the package's
			// noExternalRefs loader: a $ref outside the document is refused.
			compiled, err := extract.ParseSchema(raw)
			if err != nil {
				t.Fatalf("Schema(%q) does not compile: %v\n%s", name, err, raw)
			}
			ex, _ := vertical.Lookup(name)
			if name == "dns" {
				vertical.SetDNSLookupForTest(t, fakeDNS{
					ips: map[string][]net.IPAddr{"example.com": {{IP: net.ParseIP("93.184.216.34")}}},
					txt: map[string][]string{"example.com": {"v=spf1 ~all"}},
				})
			}
			if name == "rdap" {
				vertical.ResetRDAPCacheForTest(t)
			}
			if name == "fec" {
				t.Setenv("MAGPIE_FEC_API_KEY", "test-key")
			}
			for _, tc := range cases {
				rec := runSchemaCase(t, ex, tc)
				doc, err := json.Marshal(rec)
				if err != nil {
					t.Fatalf("%s: marshal record: %v", tc.label, err)
				}
				if err := compiled.Validate(doc); err != nil {
					t.Errorf("%s: record does not validate against Schema(%q)\nrecord: %s\nerror:  %v", tc.label, name, doc, err)
				}
			}
			if !t.Failed() {
				t.Logf("validated %s against %d fixture record(s)", name, len(cases))
			}
		})
	}
	for name := range schemaCases {
		ex, _ := vertical.Lookup(name)
		if ex.Info.Name != name {
			t.Errorf("schemaCases has a row for %q, which is not a registered vertical — remove the stale row", name)
		}
	}
}

// TestVerticalSchema_Shape: every schema is a closed object in the 2020-12
// dialect with an empty required list (verticals omit keys rather than
// guess), is titled after the extractor's label, and declares properties.
func TestVerticalSchema_Shape(t *testing.T) {
	t.Parallel()
	for _, info := range vertical.List() {
		sch, ok := vertical.Schema(info.Name)
		if !ok {
			t.Fatalf("vertical %q has no schema", info.Name)
		}
		if got := sch["$schema"]; got != schemaDialect {
			t.Errorf("%s: $schema = %v, want %s", info.Name, got, schemaDialect)
		}
		if got := sch["type"]; got != "object" {
			t.Errorf("%s: type = %v, want object", info.Name, got)
		}
		if got := sch["additionalProperties"]; got != false {
			t.Errorf("%s: additionalProperties = %v, want false (the contract)", info.Name, got)
		}
		if b, err := json.Marshal(sch["required"]); err != nil || string(b) != "[]" {
			t.Errorf("%s: required = %s (%v), want []", info.Name, b, err)
		}
		if got := sch["title"]; got != info.Label {
			t.Errorf("%s: title = %v, want the extractor label %q", info.Name, got, info.Label)
		}
		props, _ := sch["properties"].(map[string]any)
		if len(props) == 0 {
			t.Errorf("%s: schema declares no properties", info.Name)
		}
		var names []string
		for k := range props {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, k := range names {
			if _, ok := props[k].(map[string]any); !ok {
				t.Errorf("%s: property %q is %T, want a schema object", info.Name, k, props[k])
			}
		}
	}
}

// TestVerticalSchema_Goldens: one pretty-printed golden per vertical under
// testdata/vertical/schema/ (go test -update regenerates; a diff is a
// contract change). No orphan goldens: exactly one file per vertical.
func TestVerticalSchema_Goldens(t *testing.T) {
	names := registeredNames(t)
	for _, name := range names {
		sch, ok := vertical.Schema(name)
		if !ok {
			t.Fatalf("vertical %q has no schema", name)
		}
		b, err := json.MarshalIndent(sch, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		schemaGolden(t, name, string(b)+"\n")
	}
	ents, err := os.ReadDir(filepath.Join("..", "testdata", "vertical", "schema"))
	if err != nil {
		t.Fatalf("goldens dir: %v (run with -update)", err)
	}
	if len(ents) != len(names) {
		var files []string
		for _, e := range ents {
			files = append(files, e.Name())
		}
		t.Errorf("testdata/vertical/schema has %d files (%v), want one per vertical (%d)", len(ents), files, len(names))
	}
}

func schemaGolden(t *testing.T, name, got string) {
	t.Helper()
	dir := filepath.Join("..", "testdata", "vertical", "schema")
	path := filepath.Join(dir, name+".json")
	if *update {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("golden %s missing (run with -update): %v", path, err)
	}
	if got != string(want) {
		t.Errorf("golden %s mismatch:\n--- got ---\n%s\n--- want ---\n%s", name, got, want)
	}
}

func TestVerticalSchema_Unknown(t *testing.T) {
	t.Parallel()
	if _, ok := vertical.Schema("nope"); ok {
		t.Error(`Schema("nope") = true, want false`)
	}
	if sch, ok := vertical.Schema(""); ok || sch != nil {
		t.Error(`Schema("") = true, want false`)
	}
}

// TestVerticalSchema_SelfContained: the recursive reddit comment tree is
// the one place a schema refers to itself; the ref must stay inside the
// document, and every $ref target must exist.
func TestVerticalSchema_SelfContained(t *testing.T) {
	t.Parallel()
	for _, info := range vertical.List() {
		sch, _ := vertical.Schema(info.Name)
		var refs []string
		collectRefs(sch, &refs)
		if len(refs) == 0 {
			continue
		}
		defs, _ := sch["$defs"].(map[string]any)
		for _, ref := range refs {
			name, ok := strings.CutPrefix(ref, "#/$defs/")
			if !ok {
				t.Errorf("%s: $ref %q leaves the document", info.Name, ref)
			}
			if _, ok := defs[name]; !ok {
				t.Errorf("%s: $ref %q has no matching $defs entry", info.Name, ref)
			}
		}
	}
}

// collectRefs appends every "$ref" value in a decoded schema to out.
func collectRefs(v any, out *[]string) {
	switch t := v.(type) {
	case map[string]any:
		if ref, ok := t["$ref"].(string); ok {
			*out = append(*out, ref)
		}
		for _, k := range sortedKeysOf(t) {
			collectRefs(t[k], out)
		}
	case []any:
		for _, e := range t {
			collectRefs(e, out)
		}
	}
}

func sortedKeysOf(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
