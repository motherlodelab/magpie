package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/motherlodelab/magpie/config"
	"github.com/motherlodelab/magpie/embed"
	"github.com/motherlodelab/magpie/scrape"
	"github.com/motherlodelab/magpie/store"

	"github.com/spf13/cobra"
)

type archiveHitOut struct {
	Kind       string  `json:"kind"`
	URL        string  `json:"url"`
	RunID      string  `json:"run_id"`
	CheckedAt  string  `json:"checked_at"`
	Title      string  `json:"title"`
	Snippet    string  `json:"snippet"`
	Rank       float64 `json:"rank"`
	Score      float64 `json:"score,omitempty"`
	Similarity float64 `json:"similarity,omitempty"`
}

func newArchiveCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "archive",
		Short: "Search and manage the local full-text archive index",
	}

	var kind, runID string
	var limit int
	var asJSON, semantic, hybrid bool
	searchCmd := &cobra.Command{
		Use:   "search <query>",
		Short: "Full-text or hybrid semantic search over stored snapshots, crawl records, and research reports",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runArchiveSearch(cmd, strings.Join(args, " "), kind, runID, limit, asJSON, semantic, hybrid)
		},
	}
	searchCmd.Flags().StringVar(&kind, "kind", "", "filter by document kind: snapshot|record|report")
	searchCmd.Flags().StringVar(&runID, "run", "", "filter by run_id")
	searchCmd.Flags().IntVar(&limit, "limit", 25, "max hits to return (default 25, cap 100)")
	searchCmd.Flags().BoolVar(&asJSON, "json", false, "output one JSON object per hit (NDJSON)")
	searchCmd.Flags().BoolVar(&semantic, "semantic", false, "search using dense embedding cosine similarity")
	searchCmd.Flags().BoolVar(&hybrid, "hybrid", false, "fuse FTS5 BM25 and dense embedding similarity via RRF")

	var idxProvider, idxModel, idxBaseURL string
	var idxLimit int
	var idxJSON bool
	indexCmd := &cobra.Command{
		Use:   "index",
		Short: "Compute and store dense embeddings for local archive documents",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runArchiveIndex(cmd, idxProvider, idxModel, idxBaseURL, idxLimit, idxJSON)
		},
	}
	indexCmd.Flags().StringVar(&idxProvider, "provider", "", "embedding provider: ollama|openai|openrouter (default: configured embed_provider or local ollama)")
	indexCmd.Flags().StringVar(&idxModel, "model", "", "embedding model override")
	indexCmd.Flags().StringVar(&idxBaseURL, "base-url", "", "OpenAI-compatible embedding base URL override")
	indexCmd.Flags().IntVar(&idxLimit, "limit", 0, "max documents to embed in this run (0 = all pending)")
	indexCmd.Flags().BoolVar(&idxJSON, "json", false, "output indexing stats as JSON")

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

	cmd.AddCommand(searchCmd, indexCmd, reindexCmd, statsCmd)
	return cmd
}

func resolveEmbedProvider(cfg config.Config, providerOverride, modelOverride, baseURLOverride string) (embed.Provider, error) {
	provider := strings.ToLower(strings.TrimSpace(providerOverride))
	if provider == "" {
		provider = strings.ToLower(strings.TrimSpace(cfg.EmbedProvider))
	}
	model := strings.TrimSpace(modelOverride)
	if model == "" {
		model = strings.TrimSpace(cfg.EmbedModel)
	}
	baseURL := strings.TrimSpace(baseURLOverride)
	if baseURL == "" {
		baseURL = strings.TrimSpace(cfg.EmbedBaseURL)
	}
	if provider == "" && baseURL == "" {
		provider = "ollama"
	}
	if provider == "ollama" && baseURL == "" {
		u, err := scrape.EffectiveOllamaURL(cfg.OllamaHost)
		if err != nil {
			return nil, err
		}
		baseURL = u
	}
	apiKey := ""
	if provider != "" {
		apiKey = cfg.APIKey(provider)
	}
	p, err := embed.NewProvider(provider, model, baseURL, apiKey)
	if err != nil {
		if errors.Is(err, embed.ErrInvalidProvider) {
			return nil, fail(2, "archive: %v", err)
		}
		return nil, err
	}
	return p, nil
}

func runArchiveIndex(cmd *cobra.Command, provider, model, baseURL string, limit int, asJSON bool) error {
	if limit < 0 {
		return fail(2, "archive index: --limit must be >= 0 (got %d)", limit)
	}
	cfg, err := resolveConfig()
	if err != nil {
		return err
	}
	p, err := resolveEmbedProvider(cfg, provider, model, baseURL)
	if err != nil {
		return err
	}
	db, err := openCmdDB(cfg)
	if err != nil {
		return err
	}
	defer closeDB(db)

	stats, err := db.IndexArchiveEmbeddings(cmd.Context(), p, store.EmbedIndexOptions{
		Limit: limit,
	})
	if err != nil {
		return err
	}

	out := cmd.OutOrStdout()
	if asJSON {
		if err := json.NewEncoder(out).Encode(stats); err != nil {
			return fmt.Errorf("archive index: encode output: %w", err)
		}
		return nil
	}
	if _, err := fmt.Fprintf(out, "archive index (%s): %d indexed, %d skipped, %d chunks (%d pending)\n",
		stats.Model, stats.Indexed, stats.Skipped, stats.Chunks, stats.Pending); err != nil {
		return fmt.Errorf("archive index: write output: %w", err)
	}
	return nil
}

func runArchiveSearch(cmd *cobra.Command, q, kind, runID string, limit int, asJSON, semantic, hybrid bool) error {
	switch kind {
	case "", "snapshot", "record", "report":
	default:
		return fail(2, "archive search: invalid --kind %q (want snapshot|record|report)", kind)
	}
	if limit < 0 {
		return fail(2, "archive search: --limit must be >= 0 (got %d)", limit)
	}
	if semantic && hybrid {
		return fail(2, "archive search: --semantic and --hybrid are mutually exclusive")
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

	aq := store.ArchiveQuery{
		Kind:  kind,
		RunID: runID,
		Limit: limit,
	}

	var hits []store.ArchiveHit
	if semantic || hybrid {
		if strings.TrimSpace(q) == "" {
			return store.ErrEmptyArchiveQuery
		}
		p, perr := resolveEmbedProvider(cfg, "", "", "")
		if perr != nil {
			return perr
		}
		vecs, eerr := p.Embed(cmd.Context(), []string{q})
		if eerr != nil {
			return eerr
		}
		if len(vecs) == 0 {
			return fmt.Errorf("archive search: embedding provider returned no vector")
		}
		if semantic {
			hits, err = db.SearchArchiveSemantic(cmd.Context(), vecs[0], p.Model(), aq)
		} else {
			hits, err = db.SearchArchiveHybrid(cmd.Context(), q, vecs[0], p.Model(), aq)
		}
	} else {
		hits, err = db.SearchArchive(q, aq)
	}
	if err != nil {
		return err
	}

	out := cmd.OutOrStdout()
	if asJSON {
		enc := json.NewEncoder(out)
		for _, h := range hits {
			row := archiveHitOut{
				Kind:       h.Kind,
				URL:        h.URL,
				RunID:      h.RunID,
				CheckedAt:  h.CheckedAt,
				Title:      h.Title,
				Snippet:    h.Snippet,
				Rank:       h.Rank,
				Score:      h.Score,
				Similarity: h.Similarity,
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
		if h.Similarity > 0 {
			if _, err := fmt.Fprintf(out, "[%s] %s (%s) [%.0f%% match]\n  %s\n", h.Kind, h.Title, loc, h.Similarity*100, h.Snippet); err != nil {
				return fmt.Errorf("archive search: write output: %w", err)
			}
			continue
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
