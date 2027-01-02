package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/motherlodelab/magpie/config"
	"github.com/motherlodelab/magpie/scrape"

	"github.com/spf13/cobra"
)

func newSearchCmd() *cobra.Command {
	var providers []string
	var profile, merge, out string
	var limit, scrapeTop int
	cmd := &cobra.Command{
		Use:   "search <query>...",
		Short: "Search the web via BYOK/no-key SERP providers, optionally scrape the top hits",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runSearch(cmd.Context(), args, providers, profile, limit, merge, cmd.Flags().Changed("merge"), scrapeTop, out)
		},
	}
	cmd.Flags().StringArrayVar(&providers, "provider", nil, "brave|serper|serpapi|searxng|exa|duckduckgo (repeatable; default duckduckgo — zero-key)")
	cmd.Flags().StringVar(&profile, "profile", "general", "search profile: general|developer|academic")
	cmd.Flags().IntVar(&limit, "limit", 10, "max hits per query and provider (1..100)")
	cmd.Flags().StringVar(&merge, "merge", "rrf", "merge strategy: rrf|interleave")
	cmd.Flags().IntVar(&scrapeTop, "scrape-top", 0, "scrape the first N hits through the normal pipeline")
	cmd.Flags().StringVar(&out, "out", "", "output path (default stdout)")
	return cmd
}

func runSearch(ctx context.Context, queries, providers []string, profile string, limit int, merge string, mergeChanged bool, scrapeTop int, out string) error {
	if limit < 1 || limit > scrape.MaxSearchLimit {
		return fail(2, "search: --limit %d must be between 1 and %d", limit, scrape.MaxSearchLimit)
	}
	if merge != "" && merge != "rrf" && merge != "interleave" {
		return fail(2, "search: --merge %q unknown (want rrf|interleave)", merge)
	}
	if _, err := scrape.ApplySearchProfile(profile, ""); err != nil {
		return err
	}
	cfg, db, err := openConfigDB()
	if err != nil {
		return err
	}
	defer closeDB(db)

	deps := scrapeDeps(db, cfg)
	var records []scrape.SearchRecord
	if len(queries) == 1 && len(providers) <= 1 && !mergeChanged {
		provider := ""
		if len(providers) == 1 {
			provider = providers[0]
		}
		records, err = scrape.Search(ctx, deps, queries[0], scrape.SearchOptions{
			Provider: provider, Profile: profile, Limit: limit, ScrapeTop: scrapeTop,
		})
	} else {
		var res scrape.SearchMultiResult
		res, err = scrape.SearchMulti(ctx, deps, queries, providers, scrape.SearchMultiOptions{
			Profile: profile, Limit: limit, Merge: merge, ScrapeTop: scrapeTop,
		})
		records = res.Records
		for _, c := range res.Capped {
			fmt.Fprintf(os.Stderr, "note: search %s (%q) capped at %d hits (provider has no pagination)\n", c.Engine, c.Query, c.Count) //nolint:errcheck // stderr advisory
		}
	}
	if errors.Is(err, scrape.ErrMissingKey) { // QA ST9: --api-key and MAGPIE_API_KEY are LLM keys — name the engine's own
		p := missingSearchProvider(providers, cfg)
		return fmt.Errorf("%w: set %s or `magpie config set-key %s`", err, config.KeyEnvVar(p), p)
	}
	if err != nil {
		return err // exitFor owns the code mapping (missing key → 7)
	}
	f := os.Stdout
	if out != "" {
		var err error
		if f, err = os.Create(out); err != nil {
			return fmt.Errorf("search: open out: %w", err)
		}
		defer func() { _ = f.Close() }() //nolint:errcheck // file close at command end; write errors already surfaced
	}
	enc := json.NewEncoder(f)
	for _, r := range records {
		if err := enc.Encode(r); err != nil {
			return fmt.Errorf("search: encode record: %w", err)
		}
	}
	return nil
}

func missingSearchProvider(providers []string, cfg config.Config) string {
	for _, p := range providers {
		if scrape.SearchProviderNeedsKey(p) && cfg.APIKey(p) == "" {
			return p
		}
	}
	if len(providers) > 0 {
		return providers[0]
	}
	return ""
}
