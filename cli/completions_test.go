package cli

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/mcp/clients"
	"github.com/motherlodelab/magpie/vertical"
)

func runComplete(t *testing.T, args ...string) ([]string, string) {
	t.Helper()
	root := rootCmd()
	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs(append([]string{"__complete"}, args...))
	if err := root.Execute(); err != nil {
		t.Fatalf("__complete %v failed: %v (stderr=%q)", args, err, stderr.String())
	}
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(lines) == 0 {
		t.Fatalf("__complete %v produced empty output", args)
	}
	directive := lines[len(lines)-1]
	items := lines[:len(lines)-1]
	return items, directive
}

func TestCompletions_EnumFlags(t *testing.T) {
	allProviders := extract.ProviderNames()
	allProvidersWithAuto := append(slices.Clone(allProviders), "auto")
	allVerticals := make([]string, 0, len(vertical.List()))
	for _, info := range vertical.List() {
		allVerticals = append(allVerticals, info.Name)
	}

	tests := []struct {
		name        string
		args        []string
		want        []string
		forbidItems []string
	}{
		{
			name: "search --provider",
			args: []string{"search", "--provider", ""},
			want: []string{"brave", "serper", "serpapi", "searxng", "exa", "duckduckgo"},
		},
		{
			name: "extract --provider",
			args: []string{"extract", "--provider", ""},
			want: allProvidersWithAuto,
		},
		{
			name: "summarize --provider",
			args: []string{"summarize", "--provider", ""},
			want: allProvidersWithAuto,
		},
		{
			name:        "scrape --provider",
			args:        []string{"scrape", "--provider", ""},
			want:        allProviders,
			forbidItems: []string{"auto"},
		},
		{
			name:        "crawl --provider",
			args:        []string{"crawl", "--provider", ""},
			want:        allProviders,
			forbidItems: []string{"auto"},
		},
		{
			name:        "research --provider",
			args:        []string{"research", "--provider", ""},
			want:        allProviders,
			forbidItems: []string{"auto"},
		},
		{
			name: "vertical --name",
			args: []string{"vertical", "--name", ""},
			want: allVerticals,
		},
		{
			name: "init --client",
			args: []string{"init", "--client", ""},
			want: append(clients.Names(), "generic"),
		},
		{
			name: "crawl --format",
			args: []string{"crawl", "--format", ""},
			want: []string{"jsonl", "json", "csv", "sqlite", "xlsx", "parquet"},
		},
		{
			name: "batch --format",
			args: []string{"batch", "--format", ""},
			want: []string{"jsonl", "json", "csv", "sqlite"},
		},
		{
			name: "scrape --format",
			args: []string{"scrape", "--format", ""},
			want: []string{"json", "jsonl"},
		},
		{
			name: "batch --format",
			args: []string{"batch", "--format", ""},
			want: []string{"json", "jsonl"},
		},
		{
			name: "diff --format",
			args: []string{"diff", "--format", ""},
			want: []string{"text", "json"},
		},
		{
			name: "map --format",
			args: []string{"map", "--format", ""},
			want: []string{"lines", "json"},
		},
		{
			name: "scrape --page-format",
			args: []string{"scrape", "--page-format", ""},
			want: []string{"markdown", "llm", "text", "json", "html", "raw", "screenshot", "tables"},
		},
		{
			name: "scrape --render",
			args: []string{"scrape", "--render", ""},
			want: []string{"auto", "static", "browser"},
		},
		{
			name: "crawl --render",
			args: []string{"crawl", "--render", ""},
			want: []string{"auto", "static", "browser"},
		},
		{
			name: "batch --render",
			args: []string{"batch", "--render", ""},
			want: []string{"auto", "static", "browser"},
		},
		{
			name: "watch --render",
			args: []string{"watch", "--render", ""},
			want: []string{"auto", "static", "browser"},
		},
		{
			name: "serve --transport",
			args: []string{"serve", "--transport", ""},
			want: []string{"stdio", "http"},
		},
		{
			name: "serve --compat",
			args: []string{"serve", "--compat", ""},
			want: []string{"firecrawl"},
		},
		{
			name: "archive search --kind",
			args: []string{"archive", "search", "--kind", ""},
			want: []string{"snapshot", "record", "report"},
		},
		{
			name: "webhook deliveries --status",
			args: []string{"webhook", "deliveries", "--status", ""},
			want: []string{"pending", "delivering", "delivered", "dead"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, directive := runComplete(t, tt.args...)
			if directive != ":4" {
				t.Errorf("directive = %q, want \":4\" (ShellCompDirectiveNoFileComp)", directive)
			}
			if len(tt.want) == 0 {
				t.Fatal("test fixture want list is empty")
			}
			for _, w := range tt.want {
				if !slices.Contains(got, w) {
					t.Errorf("__complete %v missing %q; got %v", tt.args, w, got)
				}
			}
			for _, f := range tt.forbidItems {
				if slices.Contains(got, f) {
					t.Errorf("__complete %v unexpectedly included %q; got %v", tt.args, f, got)
				}
			}
		})
	}
}

func TestCompletions_PrefixFiltering(t *testing.T) {
	got, directive := runComplete(t, "scrape", "--provider", "an")
	if directive != ":4" {
		t.Fatalf("directive = %q, want \":4\"", directive)
	}
	if !slices.Contains(got, "anthropic") {
		t.Errorf("got %v, want anthropic", got)
	}
	if slices.Contains(got, "openai") {
		t.Errorf("got %v, did not expect openai for prefix \"an\"", got)
	}
}
