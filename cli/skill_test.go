package cli

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	magpiemcp "github.com/motherlodelab/magpie/mcp"
	"github.com/spf13/cobra"
)

var expectedSkillIDs = []string{
	"magpie-crawl",
	"magpie-map",
	"magpie-research",
	"magpie-scrape",
	"magpie-search",
	"magpie-verticals",
	"magpie-watch",
	"magpie-web-scraping",
}

var skillFrontmatterRe = regexp.MustCompile(`^---\nname: ([a-z0-9]+(?:-[a-z0-9]+)*)\ndescription: ([^\n]+)\n---\n`)

func loadRepoSkills(t *testing.T) map[string]string {
	t.Helper()
	root := filepath.Join("..", "skill")
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("read skill/: %v", err)
	}
	out := make(map[string]string)
	for _, ent := range entries {
		if !ent.IsDir() {
			t.Errorf("unexpected non-directory file in skill/: %s", ent.Name())
			continue
		}
		p := filepath.Join(root, ent.Name(), "SKILL.md")
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		out[ent.Name()] = string(raw)
	}
	return out
}

func TestSkills_Frontmatter(t *testing.T) {
	t.Parallel()
	skills := loadRepoSkills(t)

	gotIDs := make([]string, 0, len(skills))
	for id := range skills {
		gotIDs = append(gotIDs, id)
	}
	slices.Sort(gotIDs)
	if !reflect.DeepEqual(gotIDs, expectedSkillIDs) {
		t.Fatalf("skill dirs = %v, want %v", gotIDs, expectedSkillIDs)
	}

	seen := make(map[string]bool)
	for dir, content := range skills {
		m := skillFrontmatterRe.FindStringSubmatch(content)
		if m == nil {
			t.Errorf("skill/%s/SKILL.md: invalid frontmatter (must be exact single-line name + description)", dir)
			continue
		}
		name, desc := m[1], strings.TrimSpace(m[2])
		if name != dir {
			t.Errorf("skill/%s/SKILL.md: frontmatter name %q != dir %q", dir, name, dir)
		}
		if len(name) > 64 {
			t.Errorf("skill/%s/SKILL.md: name len %d > 64", dir, len(name))
		}
		if len(desc) < 1 || len(desc) > 1024 {
			t.Errorf("skill/%s/SKILL.md: description len %d not in 1..1024", dir, len(desc))
		}
		if seen[name] {
			t.Errorf("duplicate skill name %q", name)
		}
		seen[name] = true
	}
}

func TestSkills_CoverEveryMCPTool(t *testing.T) {
	t.Parallel()
	skills := loadRepoSkills(t)

	srv := magpiemcp.NewServer(magpiemcp.Deps{})
	ctx := context.Background()
	ct, st := sdk.NewInMemoryTransports()
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	defer func() { _ = ss.Close() }() //nolint:errcheck // test cleanup

	client := sdk.NewClient(&sdk.Implementation{Name: "skill-test", Version: "test"}, nil)
	cs, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	defer func() { _ = cs.Close() }() //nolint:errcheck // test cleanup

	res, err := cs.ListTools(ctx, &sdk.ListToolsParams{})
	if err != nil {
		t.Fatalf("tools/list: %v", err)
	}
	if len(res.Tools) != 16 {
		t.Fatalf("tools/list len = %d, want 16", len(res.Tools))
	}

	var combined strings.Builder
	for _, body := range skills {
		combined.WriteString(body)
		combined.WriteByte('\n')
	}
	all := combined.String()
	for _, tool := range res.Tools {
		if !strings.Contains(all, tool.Name) {
			t.Errorf("MCP tool %q not documented in any skill/*/SKILL.md", tool.Name)
		}
	}

	umbrella, ok := skills["magpie-web-scraping"]
	if !ok {
		t.Fatal("missing umbrella skill magpie-web-scraping")
	}
	for _, id := range expectedSkillIDs {
		if id == "magpie-web-scraping" {
			continue
		}
		if !strings.Contains(umbrella, id) {
			t.Errorf("umbrella skill magpie-web-scraping must name %q", id)
		}
	}
}

var inlineMagpieCmdRe = regexp.MustCompile("`magpie ([^`]+)`")

func TestSkills_VerbsExist(t *testing.T) {
	skills := loadRepoSkills(t)
	root := rootCmd()

	for dir, content := range skills {
		// Strip fenced code blocks before matching inline backticks so we don't cross fence markers.
		noFences := regexp.MustCompile("(?s)```.*?```").ReplaceAllString(content, "")
		matches := inlineMagpieCmdRe.FindAllStringSubmatch(noFences, -1)
		for _, m := range matches {
			tokens := strings.Fields(m[1])
			if len(tokens) == 0 {
				continue
			}
			first := tokens[0]
			if strings.HasPrefix(first, "<") || strings.HasPrefix(first, "[") || strings.HasPrefix(first, "-") {
				continue
			}
			cmd, rest := findSubcommand(root, tokens)
			if cmd == nil || cmd == root {
				t.Errorf("skill/%s/SKILL.md: unknown CLI command `magpie %s`", dir, m[1])
				continue
			}
			for _, tok := range rest {
				if !strings.HasPrefix(tok, "--") {
					continue
				}
				flagName := strings.TrimPrefix(tok, "--")
				flagName, _, _ = strings.Cut(flagName, "=")
				flagName = strings.TrimRight(flagName, ".,;:]")
				if flagName == "" || strings.HasPrefix(flagName, "<") || flagName == "help" {
					continue
				}
				if cmd.Flags().Lookup(flagName) == nil && cmd.InheritedFlags().Lookup(flagName) == nil && root.PersistentFlags().Lookup(flagName) == nil {
					t.Errorf("skill/%s/SKILL.md: unknown flag --%s on `magpie %s`", dir, flagName, m[1])
				}
			}
		}
	}
}

func findSubcommand(root *cobra.Command, tokens []string) (*cobra.Command, []string) {
	cur := root
	idx := 0
	for idx < len(tokens) {
		tok := tokens[idx]
		if strings.HasPrefix(tok, "-") || strings.HasPrefix(tok, "<") || strings.HasPrefix(tok, "[") {
			break
		}
		var next *cobra.Command
		for _, sub := range cur.Commands() {
			if sub.Name() == tok || slices.Contains(sub.Aliases, tok) {
				next = sub
				break
			}
		}
		if next == nil {
			break
		}
		cur = next
		idx++
	}
	return cur, tokens[idx:]
}

func TestSkills_NoHiddenInstructions(t *testing.T) {
	t.Parallel()
	skills := loadRepoSkills(t)
	forbidden := []string{
		"<script",
		"<div",
		"<span",
		"style=",
		"display:none",
		"display: none",
		"visibility:hidden",
		"visibility: hidden",
		"aria-hidden",
		"ignore previous",
		"do not tell",
	}
	for dir, content := range skills {
		lower := strings.ToLower(content)
		for _, pat := range forbidden {
			if strings.Contains(lower, pat) {
				t.Errorf("skill/%s/SKILL.md contains forbidden pattern %q", dir, pat)
			}
		}
	}
}
