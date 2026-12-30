package cli

import (
	"context"

	"github.com/motherlodelab/magpie/scrape"

	"github.com/spf13/cobra"
)

func newBrandCmd() *cobra.Command {
	var out string
	cmd := &cobra.Command{
		Use:   "brand <url>",
		Short: "Extract brand colors, fonts, logo and favicon (zero LLM)",
		Long:  `Fetch a URL and print its brand surface as JSON. Blocked pages fail loudly, never empty.`,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runBrand(cmd.Context(), args[0], brandOptions{Out: out})
		},
	}
	cmd.Flags().StringVar(&out, "out", "", "output path (default stdout)")
	return cmd
}

type brandOptions struct {
	Out string
}

func runBrand(ctx context.Context, rawURL string, o brandOptions) error {
	cfg, db, err := openConfigDB()
	if err != nil {
		return err
	}
	defer closeDB(db)

	// Markdown-only: scrape.Options{} carries no schema, so no key is ever
	// asked for — the hint stays wired for uniformity, with no provider to name.
	res, err := scrape.BrandPage(ctx, scrapeDeps(db, cfg), rawURL)
	if err != nil {
		return keyHint(err, "")
	}
	doc, merr := marshalOut(map[string]any{
		"url": res.URL, "final_url": res.FinalURL, "title": res.Title,
		"colors": res.Colors, "fonts": res.Fonts, "logo": res.Logo, "favicon": res.Favicon,
	}, "brand")
	if merr != nil {
		return merr
	}
	return writeOut(o.Out, doc)
}
