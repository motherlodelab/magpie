package cli

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/motherlodelab/magpie/store"

	"github.com/spf13/cobra"
)

type archiveHitOut struct {
	Kind      string  `json:"kind"`
	URL       string  `json:"url"`
	RunID     string  `json:"run_id"`
	CheckedAt string  `json:"checked_at"`
	Title     string  `json:"title"`
	Snippet   string  `json:"snippet"`
	Rank      float64 `json:"rank"`
}

func newArchiveCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "archive",
		Short: "Search and manage the local full-text archive index",
	}

	var kind, runID string
	var limit int
	var asJSON bool
	searchCmd := &cobra.Command{
		Use:   "search <query>",
		Short: "Full-text search stored snapshots, crawl records, and research reports",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runArchiveSearch(cmd, strings.Join(args, " "), kind, runID, limit, asJSON)
		},
	}
	searchCmd.Flags().StringVar(&kind, "kind", "", "filter by document kind: snapshot|record|report")
	searchCmd.Flags().StringVar(&runID, "run", "", "filter by run_id")
	searchCmd.Flags().IntVar(&limit, "limit", 25, "max hits to return (default 25, cap 100)")
	searchCmd.Flags().BoolVar(&asJSON, "json", false, "output one JSON object per hit (NDJSON)")

	var full bool
	reindexCmd := &cobra.Command{
		Use:   "reindex",
		Short: "Backfill or rebuild the local FTS5 archive index",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runArchiveReindex(cmd, full)
		},
	}
	reindexCmd.Flags().BoolVar(&full, "full", false, "rebuild the entire archive index from scratch")

	statsCmd := &cobra.Command{
		Use:   "stats",
		Short: "Show archive index document counts and DB size",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runArchiveStats(cmd)
		},
	}

	cmd.AddCommand(searchCmd, reindexCmd, statsCmd)
	return cmd
}

func runArchiveSearch(cmd *cobra.Command, q, kind, runID string, limit int, asJSON bool) error {
	switch kind {
	case "", "snapshot", "record", "report":
	default:
		return fail(2, "archive search: invalid --kind %q (want snapshot|record|report)", kind)
	}
	if limit < 0 {
		return fail(2, "archive search: --limit must be >= 0 (got %d)", limit)
	}
	cfg, err := resolveConfig()
	if err != nil {
		return err
	}
	db, err := openCmdDB(cfg)
	if err != nil {
		return err
	}
	defer closeDB(db)

	hits, err := db.SearchArchive(q, store.ArchiveQuery{
		Kind:  kind,
		RunID: runID,
		Limit: limit,
	})
	if err != nil {
		return err
	}

	out := cmd.OutOrStdout()
	if asJSON {
		enc := json.NewEncoder(out)
		for _, h := range hits {
			row := archiveHitOut{
				Kind:      h.Kind,
				URL:       h.URL,
				RunID:     h.RunID,
				CheckedAt: h.CheckedAt,
				Title:     h.Title,
				Snippet:   h.Snippet,
				Rank:      h.Rank,
			}
			if err := enc.Encode(row); err != nil {
				return fmt.Errorf("archive search: encode output: %w", err)
			}
		}
		return nil
	}

	if len(hits) == 0 {
		if _, err := fmt.Fprintln(cmd.ErrOrStderr(), "archive: no matches"); err != nil {
			return fmt.Errorf("archive search: write stderr: %w", err)
		}
		return nil
	}
	for _, h := range hits {
		loc := h.URL
		if loc == "" {
			loc = h.RunID
		}
		if _, err := fmt.Fprintf(out, "[%s] %s (%s)\n  %s\n", h.Kind, h.Title, loc, h.Snippet); err != nil {
			return fmt.Errorf("archive search: write output: %w", err)
		}
	}
	return nil
}

func runArchiveReindex(cmd *cobra.Command, full bool) error {
	cfg, err := resolveConfig()
	if err != nil {
		return err
	}
	db, err := openCmdDB(cfg)
	if err != nil {
		return err
	}
	defer closeDB(db)

	if full {
		if err := db.ResetArchive(); err != nil {
			return err
		}
	}

	out := cmd.OutOrStdout()
	ctx := cmd.Context()
	total := 0
	for {
		n, err := db.BackfillArchive(ctx, 2000)
		if err != nil {
			return err
		}
		total += n
		if n > 0 {
			st, serr := db.ArchiveStats()
			if serr != nil {
				return serr
			}
			if _, err := fmt.Fprintf(out, "indexed %d documents (%d pending)\n", total, st.Pending); err != nil {
				return fmt.Errorf("archive reindex: write output: %w", err)
			}
		}
		if n == 0 {
			break
		}
	}
	st, err := db.ArchiveStats()
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "archive: %d documents indexed (%d pending)\n", st.Indexed, st.Pending); err != nil {
		return fmt.Errorf("archive reindex: write output: %w", err)
	}
	return nil
}

func runArchiveStats(cmd *cobra.Command) error {
	cfg, err := resolveConfig()
	if err != nil {
		return err
	}
	db, err := openCmdDB(cfg)
	if err != nil {
		return err
	}
	defer closeDB(db)

	st, err := db.ArchiveStats()
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(cmd.OutOrStdout(), "docs indexed: %d\npending: %d\ndb bytes: %d\n", st.Indexed, st.Pending, st.DBBytes); err != nil {
		return fmt.Errorf("archive stats: write output: %w", err)
	}
	return nil
}
