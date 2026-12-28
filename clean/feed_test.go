package clean_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/clean"
)

func TestParseFeed_RSS2(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("..", "testdata", "vertical", "feed-rss.xml"))
	if err != nil {
		t.Fatal(err)
	}
	feed, err := clean.ParseFeed(data)
	if err != nil {
		t.Fatalf("ParseFeed(rss): %v", err)
	}
	if feed.Title != "Example Blog" || feed.Link != "https://blog.example/" || feed.Description != "Mostly scrapers" {
		t.Errorf("feed header = %#v", feed)
	}
	if len(feed.Items) != 4 {
		t.Fatalf("items len = %d, want 4", len(feed.Items))
	}
	first := feed.Items[0]
	if first.Title != "RSS item one" || first.Link != "https://blog.example/one" ||
		first.Published != "Mon, 14 Sep 2026 08:00:00 GMT" || first.Summary != "First RSS entry" {
		t.Errorf("first item = %#v", first)
	}

	// Extra RSS fields: guid, author, lastBuildDate, >50 items not capped by ParseFeed.
	const rich = `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0" xmlns:dc="http://purl.org/dc/elements/1.1/">
  <channel>
    <title>News</title>
    <link>https://news.example/</link>
    <lastBuildDate>Mon, 14 Sep 2026 10:00:00 GMT</lastBuildDate>
    <item>
      <guid>urn:item:1</guid>
      <title>Headline</title>
      <link>https://news.example/1</link>
      <dc:creator>Ada</dc:creator>
      <description>Summary one</description>
    </item>
  </channel>
</rss>`
	f2, err := clean.ParseFeed([]byte(rich))
	if err != nil {
		t.Fatalf("ParseFeed(rich): %v", err)
	}
	if f2.Updated != "Mon, 14 Sep 2026 10:00:00 GMT" {
		t.Errorf("Updated = %q", f2.Updated)
	}
	if len(f2.Items) != 1 || f2.Items[0].ID != "urn:item:1" || f2.Items[0].Author != "Ada" {
		t.Errorf("rich item = %#v", f2.Items)
	}
}

func TestParseFeed_Atom(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("..", "testdata", "vertical", "feed-atom.xml"))
	if err != nil {
		t.Fatal(err)
	}
	feed, err := clean.ParseFeed(data)
	if err != nil {
		t.Fatalf("ParseFeed(atom): %v", err)
	}
	if feed.Title != "Example Blog" || feed.Link != "https://blog.example/" || feed.Description != "Mostly scrapers" {
		t.Errorf("atom header = %#v", feed)
	}
	if len(feed.Items) != 3 {
		t.Fatalf("items len = %d, want 3", len(feed.Items))
	}
	if feed.Items[0].Published != "2026-09-18T08:00:00Z" {
		t.Errorf("entry0 published = %q, want updated fallback", feed.Items[0].Published)
	}
	if feed.Items[1].Published != "2026-09-17T08:00:00Z" {
		t.Errorf("entry1 published = %q, want published", feed.Items[1].Published)
	}
	if feed.Items[2].Link != "https://blog.example/third" {
		t.Errorf("entry2 link = %q, want third", feed.Items[2].Link)
	}

	// Atom author, id, feed updated.
	const richAtom = `<?xml version="1.0" encoding="utf-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <title>Releases</title>
  <updated>2026-10-01T00:00:00Z</updated>
  <link rel="alternate" href="https://rel.example/"/>
  <entry>
    <id>tag:rel.example,2026:v1</id>
    <title>v1.0</title>
    <link href="https://rel.example/v1"/>
    <author><name>Grace</name></author>
    <published>2026-10-01T00:00:00Z</published>
    <summary>First release</summary>
  </entry>
</feed>`
	f2, err := clean.ParseFeed([]byte(richAtom))
	if err != nil {
		t.Fatalf("ParseFeed(richAtom): %v", err)
	}
	if f2.Updated != "2026-10-01T00:00:00Z" || len(f2.Items) != 1 ||
		f2.Items[0].ID != "tag:rel.example,2026:v1" || f2.Items[0].Author != "Grace" {
		t.Errorf("richAtom = %#v", f2)
	}
}

func TestParseFeed_Malformed(t *testing.T) {
	t.Parallel()
	cases := map[string][]byte{
		"empty":         []byte(""),
		"html":          []byte("<html><body><p>Not a feed</p></body></html>"),
		"other-xml":     []byte(`<?xml version="1.0"?><catalog><item>x</item></catalog>`),
		"truncated-rss": []byte(`<rss><channel><title>Broken`),
		"truncated-atm": []byte(`<feed><entry><title>Broken`),
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := clean.ParseFeed(body)
			if err == nil {
				t.Fatalf("%s: ParseFeed succeeded, want error", name)
			}
			if !strings.HasPrefix(err.Error(), "clean: feed:") {
				t.Errorf("%s: err = %q, want prefix \"clean: feed:\"", name, err.Error())
			}
		})
	}
}
