package clean

import (
	"fmt"
	"strings"
	"testing"
)

func chunkWords(t *testing.T, c Chunk) []string {
	t.Helper()
	return strings.Fields(c.Content)
}

func TestChunk_HeadingPath(t *testing.T) {
	t.Parallel()
	md := "# H1\n\nintro under h1\n\n## H2\n\ntext under h2\n\n### H3\n\ndeep text\n\n## H2′\n\nsibling text\n"
	chunks := ChunkMarkdown(md, ChunkOptions{URL: "https://x/", Title: "Doc", MaxTokens: 512})
	want := [][]string{
		{"H1"},
		{"H1", "H2"},
		{"H1", "H2", "H3"},
		{"H1", "H2′"}, // a sibling resets depth only below its own level
	}
	if len(chunks) != len(want) {
		t.Fatalf("got %d chunks, want %d: %+v", len(chunks), len(want), chunks)
	}
	for i, p := range want {
		if strings.Join(chunks[i].HeadingPath, "/") != strings.Join(p, "/") {
			t.Errorf("chunk %d heading_path = %v, want %v", i, chunks[i].HeadingPath, p)
		}
	}
	for i, c := range chunks {
		if c.ChunkIndex != i {
			t.Errorf("chunk %d index = %d", i, c.ChunkIndex)
		}
	}
}

func TestChunk_TokensAndOverlap(t *testing.T) {
	t.Parallel()
	// 900 tokens = 3600 chars: 720 four-letter words joined = 3599 chars;
	// 300 tokens = 1200 chars → exactly 3 chunks of 240 words. (No heading
	// here — its two words would tip the third chunk over.)
	// Distinct 4-char words (w000…w719): identical words would make every
	// suffix match every prefix and defeat the overlap check below.
	words := make([]string, 720)
	for i := range words {
		words[i] = fmt.Sprintf("w%03d", i)
	}
	md := strings.Join(words, " ")
	chunks := ChunkMarkdown(md, ChunkOptions{MaxTokens: 300})
	if len(chunks) != 3 {
		t.Fatalf("got %d chunks, want 3 (900 tokens at --chunk-tokens 300)", len(chunks))
	}
	for i, c := range chunks {
		if c.ChunkIndex != i {
			t.Errorf("chunk_index = %d, want %d", c.ChunkIndex, i)
		}
		if c.Tokens > 300 {
			t.Errorf("chunk %d tokens = %d, want ≤ 300", i, c.Tokens)
		}
		if c.Tokens != len(c.Content)/4 {
			t.Errorf("chunk %d tokens = %d but content is %d chars (tokens must be the chars/4 count)", i, c.Tokens, len(c.Content))
		}
	}

	// Overlap 50 tokens (≈200 chars): consecutive chunks share a tail of
	// ≥ 50 tokens — up to one word over, since cuts land on word boundaries.
	chunks = ChunkMarkdown(md, ChunkOptions{MaxTokens: 300, Overlap: 50})
	shared := func(a, b Chunk) int {
		aw, bw := chunkWords(t, a), chunkWords(t, b)
		best := 0
		for n := 1; n <= len(aw) && n <= len(bw); n++ {
			if strings.Join(aw[len(aw)-n:], " ") == strings.Join(bw[:n], " ") {
				best = n
			}
		}
		if best == 0 {
			return 0
		}
		return len(strings.Join(aw[len(aw)-best:], " ")) / 4
	}
	for i := 0; i+1 < len(chunks); i++ {
		if n := shared(chunks[i], chunks[i+1]); n < 50 || n > 51 {
			t.Errorf("chunks %d/%d share %d tokens, want 50..51 (word-boundary granularity)", i, i+1, n)
		}
	}
}

func TestChunk_NoHeadings(t *testing.T) {
	t.Parallel()
	chunks := ChunkMarkdown("just a paragraph\n\nand another\n", ChunkOptions{URL: "https://x/", Title: "From CleanedPage"})
	if len(chunks) != 1 {
		t.Fatalf("got %d chunks, want 1", len(chunks))
	}
	c := chunks[0]
	if len(c.HeadingPath) != 0 {
		t.Errorf("heading_path = %v, want empty", c.HeadingPath)
	}
	if c.Title != "From CleanedPage" {
		t.Errorf("title = %q, want the CleanedPage title (an in-markdown H1 is never the title)", c.Title)
	}
	if c.URL != "https://x/" {
		t.Errorf("url = %q", c.URL)
	}
}

func TestChunk_HashStable(t *testing.T) {
	t.Parallel()
	md := "# A\n\nsame words here\n"
	a := ChunkMarkdown(md, ChunkOptions{})
	b := ChunkMarkdown(md, ChunkOptions{})
	if a[0].Hash != b[0].Hash {
		t.Errorf("hash differs across runs: %s vs %s", a[0].Hash, b[0].Hash)
	}
	c := ChunkMarkdown("# A\n\nsame words here!\n", ChunkOptions{})
	if c[0].Hash == a[0].Hash {
		t.Error("a one-char edit did not change the hash")
	}
}

func TestChunk_FieldsComplete(t *testing.T) {
	t.Parallel()
	chunks := ChunkMarkdown("# H\n\nbody words\n\n## Sub\n\nmore body\n", ChunkOptions{URL: "u", Title: "t", MaxTokens: 128})
	if len(chunks) == 0 {
		t.Fatal("no chunks")
	}
	for i, c := range chunks {
		if c.URL == "" || c.Title == "" || c.Content == "" || c.Hash == "" {
			t.Errorf("chunk %d missing a field: %+v", i, c)
		}
		if c.HeadingPath == nil {
			t.Errorf("chunk %d heading_path is nil, want an empty array on the wire", i)
		}
		if c.Tokens != len(c.Content)/4 {
			t.Errorf("chunk %d tokens = %d, want len(content)/4 = %d", i, c.Tokens, len(c.Content)/4)
		}
	}
	// Empty bodies under a heading are not chunks of their own.
	chunks = ChunkMarkdown("# Only heading\n\n## Another heading\n", ChunkOptions{})
	if len(chunks) != 0 {
		t.Errorf("heading-only document produced %d chunks, want 0", len(chunks))
	}
}
