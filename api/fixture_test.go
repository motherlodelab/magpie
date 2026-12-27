package api

// The hermetic fixture site every api test points at: a JSON-LD product
// page, robots.txt, a sitemap, a robots-blocked path, a bot-challenge
// path, a slow path (timeout), and a two-page list (crawl tests). Request
// counts are observable; nothing leaves the loopback.

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// manyLeaves is the /many tree's width: more than a subscriber's buffer.
const manyLeaves = 300

type fixture struct {
	*httptest.Server
	hits    atomic.Int32
	blocked atomic.Int32
	// gate holds /crawl/p2 until released (close it): the 202-before-page-2
	// and status-walk proofs. nil = never gated.
	gate chan struct{}
}

func pageHTML(title string) string {
	return `<!doctype html><html><head><title>` + title + `</title>` +
		`<script type="application/ld+json">{"@context":"https://schema.org","@type":"Product","name":"` + title + `","offers":{"@type":"Offer","price":"12.99","priceCurrency":"USD"}}</script>` +
		`</head><body><h1>` + title + `</h1><p>` +
		`Plenty of honest descriptive prose keeps the static renderer in charge without any browser escalation at all. ` +
		`A second paragraph of harmless filler text pushes visible length safely past the two-hundred character threshold, ` +
		`and a third one keeps the quality gate happy under the cleaner's word count.` +
		`</p></body></html>`
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	return newGatedFixture(t, false)
}

// newGatedFixture gates /crawl/p2 until f.gate is closed (via f.release).
func newGatedFixture(t *testing.T, gated bool) *fixture {
	t.Helper()
	f := &fixture{}
	if gated {
		f.gate = make(chan struct{})
		t.Cleanup(f.release)
	}
	mux := http.NewServeMux()
	serve := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			f.hits.Add(1)
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(body)) //nolint:errcheck // fixture
		}
	}
	mux.HandleFunc("/", serve(pageHTML("Widget - Buy")))
	mux.HandleFunc("/page1", serve(pageHTML("Page One")))
	mux.HandleFunc("/page2", serve(pageHTML("Page Two")))
	mux.HandleFunc("/page3", serve(pageHTML("Page Three")))
	// A two-page list: /list links to /list?page=2 which has no next link.
	mux.HandleFunc("/list", func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		if r.URL.Query().Get("page") == "2" {
			_, _ = w.Write([]byte(pageHTML("List 2"))) //nolint:errcheck // fixture
			return
		}
		list := `<!doctype html><html><head><title>List 1</title></head><body><ul><li><a href="/item/a">a</a></li><li><a href="/item/b">b</a></li></ul>` +
			`<a class="next" href="/list?page=2">next</a><p>` + prose + `</p></body></html>`
		_, _ = w.Write([]byte(list)) //nolint:errcheck // fixture
	})
	mux.HandleFunc("/item/a", serve(pageHTML("Item A")))
	mux.HandleFunc("/item/b", serve(pageHTML("Item B")))
	// A crawl tree: /crawl links to p1..p3; p2 can be held back.
	mux.HandleFunc("/crawl", func(w http.ResponseWriter, _ *http.Request) {
		f.hits.Add(1)
		tree := `<!doctype html><html><head><title>Crawl</title></head><body>` +
			`<a href="/crawl/p1">1</a> <a href="/crawl/p2">2</a> <a href="/crawl/p3">3</a><p>` + prose + `</p></body></html>`
		_, _ = w.Write([]byte(tree)) //nolint:errcheck // fixture
	})
	for _, n := range []string{"p1", "p2", "p3"} {
		mux.HandleFunc("/crawl/"+n, func(w http.ResponseWriter, r *http.Request) {
			f.hits.Add(1)
			if r.URL.Path == "/crawl/p2" && f.gate != nil {
				<-f.gate
			}
			_, _ = w.Write([]byte(pageHTML("Crawl " + n))) //nolint:errcheck // fixture
		})
	}
	// A wide tree for buffer-overflow proofs: /many links to 300 leaf pages
	// (one progress + one record frame each — more than a subscriber's 256).
	mux.HandleFunc("/many", func(w http.ResponseWriter, _ *http.Request) {
		f.hits.Add(1)
		var b strings.Builder
		b.WriteString(`<!doctype html><html><head><title>Many</title></head><body>`)
		for i := 0; i < manyLeaves; i++ {
			fmt.Fprintf(&b, `<a href="/many/%d">%d</a>`, i, i)
		}
		b.WriteString(`<p>` + prose + `</p></body></html>`)
		_, _ = w.Write([]byte(b.String())) //nolint:errcheck // fixture
	})
	mux.HandleFunc("/many/", func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		_, _ = w.Write([]byte(pageHTML("Leaf " + r.URL.Path))) //nolint:errcheck // fixture
	})
	mux.HandleFunc("/robots.txt", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("User-agent: *\nDisallow: /blocked\nAllow: /\nSitemap: " + f.URL + "/sitemap.xml\n")) //nolint:errcheck // fixture
	})
	mux.HandleFunc("/sitemap.xml", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		xml := `<?xml version="1.0"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">` +
			`<url><loc>` + f.URL + `/page1</loc></url><url><loc>` + f.URL + `/page2</loc></url><url><loc>` + f.URL + `/page3</loc></url></urlset>`
		_, _ = w.Write([]byte(xml)) //nolint:errcheck // fixture
	})
	mux.HandleFunc("/blocked", func(w http.ResponseWriter, _ *http.Request) {
		f.blocked.Add(1)
		_, _ = w.Write([]byte(pageHTML("Blocked"))) //nolint:errcheck // fixture
	})
	mux.HandleFunc("/challenge", func(w http.ResponseWriter, _ *http.Request) {
		f.hits.Add(1)
		w.Header().Set("cf-mitigated", "challenge")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte("<html><body>Just a moment...</body></html>")) //nolint:errcheck // fixture
	})
	mux.HandleFunc("/slow", func(w http.ResponseWriter, _ *http.Request) {
		f.hits.Add(1)
		time.Sleep(600 * time.Millisecond)
		_, _ = w.Write([]byte(pageHTML("Slow"))) //nolint:errcheck // fixture
	})
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	return f
}

// release lets a gated /crawl/p2 through (idempotent).
func (f *fixture) release() {
	if f.gate != nil {
		select {
		case <-f.gate:
		default:
			close(f.gate)
		}
	}
}

const prose = `Plenty of honest descriptive prose keeps the static renderer in charge without any browser escalation at all, and a second paragraph of harmless filler text pushes visible length safely past the two-hundred character threshold.`
