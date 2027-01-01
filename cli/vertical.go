package cli

import (
	"fmt"
	"io"

	"github.com/motherlodelab/magpie/vertical"

	"github.com/spf13/cobra"
)

func newVerticalCmd() *cobra.Command {
	var list bool
	var md bool
	var name string
	cmd := &cobra.Command{
		Use:   "vertical [--list] [<url> --name]",
		Short: "Zero-LLM typed extraction (list extractors or scrape one URL)",
		Long: `magpie vertical --list (or magpie vertical list) prints all registered extractors.
Pass --md to emit an agent-readable Markdown catalog.
magpie vertical <url> --name <extractor> extracts with zero LLM calls.
Omit --name for strict auto-dispatch.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if list || (len(args) == 1 && args[0] == "list") {
				return runVerticalList(cmd.OutOrStdout(), md)
			}
			if len(args) != 1 {
				return fail(2, "vertical: one URL is required (or --list)")
			}
			name := name
			if name == "" {
				name = "auto"
			}
			// Explicit/auto vertical rides the shared scrape flow: unknown
			// names fail pre-I/O, mismatches exit 2, hits print the record.
			return runScrape(cmd.Context(), args[0], scrapeOptions{Vertical: name})
		},
	}
	cmd.Flags().BoolVar(&list, "list", false, "list all registered extractors")
	cmd.Flags().BoolVar(&md, "md", false, "emit agent-readable Markdown catalog (with --list or list)")
	cmd.Flags().StringVar(&name, "name", "", "extractor name (default auto)")
	return cmd
}

func runVerticalList(w io.Writer, asMarkdown bool) error {
	if asMarkdown {
		_, err := io.WriteString(w, vertical.CatalogMarkdown())
		return err
	}
	doc, err := marshalOut(map[string]any{"extractors": vertical.List()}, "vertical")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, doc)
	return err
}
