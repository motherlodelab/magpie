package recipe

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func FuzzRecipeParseAndValidate(f *testing.F) {
	if raw, err := os.ReadFile(filepath.Join("..", "examples", "recipes", "entity-dossier.magpie.yaml")); err == nil {
		f.Add(raw)
	}

	seeds := []string{
		"version: 1\nkind: scrape\nurl: https://example.com\n",
		"version: 1\nkind: crawl\nurl: https://example.com\nmax_pages: 10\n",
		"version: 1\nkind: batch\nurls:\n  - https://example.com/a\n",
		"version: 1\nkind: watch\nurl: https://example.com\nevery: 5m\n",
		"version: 1\nkind: research\nquestion: What is magpie?\n",
		"version: 1\nkind: scrape\nvars:\n  host: example.com\nurl: https://${host}/${path:-index.html}\n",
		"version: 1\nkind: pipeline\nsteps:\n  - id: s1\n    type: source\n    config:\n      mode: urls\n      urls: [https://example.com]\n  - id: s2\n    type: sink\n    config:\n      format: jsonl\n",
		"",
		"---",
		"just a scalar",
		"- a\n- b\n",
		":\n\t[malformed",
		"version: 99\nkind: scrape\nurl: https://example.com\n",
		"version: 1\nkind: unknown\nurl: https://example.com\n",
		"version: 1\nkind: scrape\nurl: https://example.com\nurl: https://dup.example.com\n",
		"version: 1\nkind: scrape\nurl: ${}\n",
		"version: 1\nkind: scrape\nurl: ${123BAD}\n",
		"version: 1\nkind: scrape\nurl: ${A:-${B}}\n",
		"version: 1\nkind: scrape\nurl: ${UNCLOSED\n",
		"version: 1\nkind: scrape\nurl: ${MISSING}\n",
		"version: 1\nkind: crawl\nurl: https://example.com\nseeds_file: seeds.txt\n",
		"version: 1\nkind: pipeline\nsteps: []\n",
		"version: 1\nkind: pipeline\nsteps:\n  - id: a\n    type: bogus\n",
		"version: 1\nkind: pipeline\nsteps:\n  - id: a\n    type: source\n  - id: a\n    type: sink\n",
		strings.Repeat("[", 64) + strings.Repeat("]", 64),
	}
	for _, s := range seeds {
		f.Add([]byte(s))
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		// Cap input size so YAML decoding stays fast and memory-bounded.
		if len(data) > 128<<10 {
			return
		}
		r, err := Parse(data)
		if err != nil {
			return
		}
		if err := r.Substitute(nil); err != nil {
			return
		}
		if r.ResolvedVars() == nil {
			t.Fatal("ResolvedVars returned nil after Substitute")
		}
		if err := r.Validate(); err != nil {
			return
		}
	})
}
