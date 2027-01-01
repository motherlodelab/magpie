package cli

import (
	"strings"

	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/mcp/clients"
	"github.com/motherlodelab/magpie/vertical"

	"github.com/spf13/cobra"
)

// registerCompletions attaches dynamic shell completions to known enum flags
// by walking root's subcommands centrally so command files stay untouched.
func registerCompletions(root *cobra.Command) {
	pageFormats := completeValues("markdown", "llm", "text", "json", "html", "raw", "screenshot", "tables", "links", "highlights")
	renders := completeValues("auto", "static", "browser")
	llmProviders := completeDynamic(extract.ProviderNames)
	llmProvidersWithAuto := completeDynamic(func() []string {
		return append(extract.ProviderNames(), "auto")
	})

	registerFlagCompletion(root, "log-format", completeValues("text", "json"))

	for _, cmd := range root.Commands() {
		registerFlagCompletion(cmd, "page-format", pageFormats)
		registerFlagCompletion(cmd, "render", renders)

		switch cmd.Name() {
		case "search":
			registerFlagCompletion(cmd, "provider", completeValues("brave", "serper", "serpapi", "searxng", "exa", "duckduckgo"))
			registerFlagCompletion(cmd, "merge", completeValues("rrf", "interleave"))
		case "extract", "summarize":
			registerFlagCompletion(cmd, "provider", llmProvidersWithAuto)
		case "scrape":
			registerFlagCompletion(cmd, "provider", llmProviders)
			registerFlagCompletion(cmd, "format", completeValues("json", "jsonl"))
		case "crawl":
			registerFlagCompletion(cmd, "provider", llmProviders)
			registerFlagCompletion(cmd, "format", completeValues("jsonl", "json", "csv", "sqlite", "xlsx", "parquet"))
		case "research":
			registerFlagCompletion(cmd, "provider", llmProviders)
			registerFlagCompletion(cmd, "export", completeValues("md", "csv", "bib", "ris", "docx", "pdf"))
		case "batch":
			registerFlagCompletion(cmd, "format", completeValues("jsonl", "json", "csv", "sqlite"))
		case "shopify":
			registerFlagCompletion(cmd, "format", completeValues("jsonl", "json"))
		case "diff":
			registerFlagCompletion(cmd, "format", completeValues("text", "json"))
		case "map":
			registerFlagCompletion(cmd, "format", completeValues("lines", "json"))
		case "vertical":
			registerFlagCompletion(cmd, "name", completeDynamic(verticalNames))
		case "schema":
			// <vertical> completes from the command's ValidArgs; --from
			// lives on the `new` subcommand.
			for _, sub := range cmd.Commands() {
				registerFlagCompletion(sub, "from", completeDynamic(verticalNames))
			}
		case "init":
			registerFlagCompletion(cmd, "client", completeDynamic(initClientNames))
		case "serve":
			registerFlagCompletion(cmd, "transport", completeValues("stdio", "http"))
			registerFlagCompletion(cmd, "compat", completeValues("firecrawl"))
		case "archive":
			for _, sub := range cmd.Commands() {
				registerFlagCompletion(sub, "kind", completeValues("snapshot", "record", "report"))
			}
		case "webhook":
			for _, sub := range cmd.Commands() {
				registerFlagCompletion(sub, "status", completeValues("pending", "delivering", "delivered", "dead"))
			}
		case "cache", "pack":
			for _, sub := range cmd.Commands() {
				registerFlagCompletion(sub, "on-conflict", completeValues("skip", "overwrite"))
			}
		case "plugin":
			for _, sub := range cmd.Commands() {
				registerFlagCompletion(sub, "lang", completeValues("go", "rust", "js"))
			}
		case "sync":
			for _, sub := range cmd.Commands() {
				registerFlagCompletion(sub, "target", completeValues("git", "s3"))
				registerFlagCompletion(sub, "on-conflict", completeValues("skip", "overwrite"))
			}
		}
	}
}

// initClientNames returns the valid --client values for `magpie init`.
func initClientNames() []string {
	return append(clients.Names(), "generic")
}

func verticalNames() []string {
	infos := vertical.List()
	out := make([]string, len(infos))
	for i, info := range infos {
		out[i] = info.Name
	}
	return out
}

func completeValues(values ...string) func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
	return func(_ *cobra.Command, _ []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		return filterPrefix(values, toComplete), cobra.ShellCompDirectiveNoFileComp
	}
}

func completeDynamic(fn func() []string) func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
	return func(_ *cobra.Command, _ []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		return filterPrefix(fn(), toComplete), cobra.ShellCompDirectiveNoFileComp
	}
}

func filterPrefix(values []string, prefix string) []string {
	if prefix == "" {
		return values
	}
	out := make([]string, 0, len(values))
	for _, v := range values {
		if strings.HasPrefix(v, prefix) {
			out = append(out, v)
		}
	}
	return out
}

func registerFlagCompletion(cmd *cobra.Command, flag string, fn func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective)) {
	if cmd.Flags().Lookup(flag) == nil && cmd.PersistentFlags().Lookup(flag) == nil {
		return
	}
	_ = cmd.RegisterFlagCompletionFunc(flag, fn) //nolint:errcheck // flag presence verified on the line above
}
