package clean

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
)

// Heading-aware RAG chunking over cleaned markdown (F-20, H1-T08a). Zero
// dependencies: ATX headings split the document into sections, each
// section becomes one chunk or — past the token budget — several that
// share a tail overlap. Sections are never merged: a chunk's heading_path
// is exactly its own section's.

// DefaultChunkTokens is the per-chunk budget when ChunkOptions.MaxTokens
// is unset — the chars/4 estimate capTokens uses, so "512 tokens" means
// the same thing everywhere in the package.
const DefaultChunkTokens = 512

// ChunkOptions configures Chunk. URL and Title are joined onto every chunk
// by the caller (from CleanedPage — an in-markdown H1 is never the title).
type ChunkOptions struct {
	MaxTokens int // per chunk (chars/4); ≤ 0 → DefaultChunkTokens
	Overlap   int // tokens the next chunk re-includes from this one's tail; ≤ 0 → none
	URL       string
	Title     string
}

// Chunk is one RAG-ready record — the jsonl envelope --chunk emits.
type Chunk struct {
	URL         string   `json:"url"`
	Title       string   `json:"title"`
	HeadingPath []string `json:"heading_path"`
	ChunkIndex  int      `json:"chunk_index"`
	Content     string   `json:"content"`
	Tokens      int      `json:"tokens"`
	Hash        string   `json:"hash"`
}

// atxHeading matches an ATX heading line: 1–6 '#', a space, text, optional
// closing hashes. Fenced code blocks are excluded by splitSections.
var atxHeading = regexp.MustCompile(`^(#{1,6})\s+(.+?)\s*#*\s*$`)

// CountTokens is the repo's chars-as-tokens estimate (capTokens' unit):
// one token ≈ four characters. ponytail: no tokenizer — ±20% on prose.
func CountTokens(s string) int { return len(s) / 4 }

type section struct {
	path    []string
	heading string // the heading line ("" for the preamble before any heading)
	body    string
}

// splitSections cuts md at ATX headings, tracking the heading path by
// level: a level-L heading replaces path[L-1] and drops everything deeper.
func splitSections(md string) []section {
	var out []section
	var path []string
	var cur *section
	flush := func() {
		if cur != nil && strings.TrimSpace(cur.body) != "" {
			out = append(out, *cur)
		}
	}
	fenced := false
	for _, line := range strings.Split(md, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
			fenced = !fenced
		} else if m := atxHeading.FindStringSubmatch(line); !fenced && m != nil {
			flush()
			level, title := len(m[1]), m[2]
			if level-1 < len(path) {
				path = path[:level-1]
			}
			path = append(path, title)
			cur = &section{path: append([]string{}, path...), heading: line}
			continue
		}
		if cur == nil {
			cur = &section{path: []string{}}
		}
		cur.body += line + "\n"
	}
	flush()
	return out
}

// splitToFit breaks text into pieces of at most max tokens on word
// boundaries; past the first, each piece starts with the previous piece's
// tail of at least overlap tokens (one word of granularity). A single word
// longer than the budget is a chunk of its own — the documented ceiling.
func splitToFit(text string, max, overlap int) []string {
	if CountTokens(text) <= max {
		return []string{text}
	}
	words := strings.Fields(text)
	var out []string
	for start := 0; start < len(words); {
		end, size := start, 0
		for end < len(words) && (size == 0 || size+1+len(words[end]) <= max*4) {
			size += len(words[end])
			if end > start {
				size++
			}
			end++
		}
		out = append(out, strings.Join(words[start:end], " "))
		if end == len(words) {
			break
		}
		// The overlap: walk back from the end until ≥ overlap tokens, but
		// never the whole chunk (that would loop forever).
		next := end
		if overlap > 0 {
			// Joined length (n words = their chars + n−1 spaces), so the
			// tail is at least overlap tokens once the loop exits.
			acc := 0
			for next > start+1 {
				next--
				acc += len(words[next])
				if next < end-1 {
					acc++
				}
				if acc >= overlap*4 {
					break
				}
			}
		}
		start = next
	}
	return out
}

// ChunkMarkdown splits markdown into RAG records. Pure: the same input yields the
// same chunks and hashes on every call.
func ChunkMarkdown(md string, o ChunkOptions) []Chunk {
	max := o.MaxTokens
	if max <= 0 {
		max = DefaultChunkTokens
	}
	var out []Chunk
	for _, s := range splitSections(md) {
		content := strings.TrimSpace(s.heading + "\n" + s.body)
		for _, part := range splitToFit(content, max, o.Overlap) {
			sum := sha256.Sum256([]byte(part))
			out = append(out, Chunk{
				URL: o.URL, Title: o.Title, HeadingPath: s.path, ChunkIndex: len(out),
				Content: part, Tokens: CountTokens(part), Hash: hex.EncodeToString(sum[:]),
			})
		}
	}
	return out
}
