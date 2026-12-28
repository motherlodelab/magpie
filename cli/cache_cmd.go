package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/motherlodelab/magpie/scrape"
	"github.com/motherlodelab/magpie/selector"
	"github.com/motherlodelab/magpie/store"

	"github.com/spf13/cobra"
)

func newCacheCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "cache", Short: "Inspect and manage cached selectors"}
	inspect := &cobra.Command{Use: "inspect", Short: "Show cached selectors + null rates", RunE: runCacheInspect}
	inspect.Flags().String("domain", "", "filter by domain")
	inspect.Flags().String("schema-hash", "", "filter by schema hash")
	clear := &cobra.Command{Use: "clear", Short: "Evict cached selectors", RunE: runCacheClear}
	clear.Flags().String("domain", "", "evict only this domain (default all)")
	clear.Flags().String("schema-hash", "", "evict only this schema hash")
	heal := &cobra.Command{Use: "heal", Short: "Force re-synthesis for a domain", RunE: runCacheHeal}
	heal.Flags().String("domain", "", "domain to heal (required)")
	heal.Flags().String("schema", "", "schema: file path or schema-library name (required)")
	heal.Flags().String("seed-url", "", "BFS seed URL (required)")
	heal.Flags().String("provider", "", ProviderHelp)
	heal.Flags().String("model", "", "model name")
	// MarkFlagRequired fails only for unregistered flags (programmer bug here).
	_ = heal.MarkFlagRequired("domain")   //nolint:errcheck // flags registered just above
	_ = heal.MarkFlagRequired("schema")   //nolint:errcheck // flags registered just above
	_ = heal.MarkFlagRequired("seed-url") //nolint:errcheck // flags registered just above
	cmd.AddCommand(inspect, clear, heal)
	return cmd
}

func openCacheDB() (*store.DB, error) {
	cfg, err := resolveConfig()
	if err != nil {
		return nil, err
	}
	return store.Open(cfg.CacheDB) //nolint:wrapcheck // config error already contextual
}

func runCacheInspect(cmd *cobra.Command, _ []string) error {
	domain, err := cmd.Flags().GetString("domain")
	if err != nil {
		return err
	}
	hash, err := cmd.Flags().GetString("schema-hash")
	if err != nil {
		return err
	}
	db, err := openCacheDB()
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }() //nolint:errcheck // read-only; close unactionable
	entries, err := db.ListSelectors(domain)
	if err != nil {
		return err
	}
	shown := 0
	for _, e := range entries {
		if hash != "" && e.SchemaHash != hash {
			continue
		}
		var doc selector.SelectorDoc
		if jerr := json.Unmarshal([]byte(e.FieldsJSON), &doc); jerr != nil {
			fmt.Fprintf(os.Stderr, "warning: bad doc for %s: %v\n", e.Domain, jerr)
			continue
		}
		fmt.Printf("domain=%s schema_hash=%.12s samples=%d synthesized=%s\n", e.Domain, e.SchemaHash, e.SamplesUsed, e.SynthesizedAt)
		for name, sel := range doc.Fields {
			fmt.Printf("  field=%s type=%s expr=%s null_rate=%.2f\n", name, sel.Type, sel.Expr, sel.NullRate)
		}
		if doc.Item != nil { // the list block (D11): container, item fields, their null rates
			keys := make([]string, 0, len(doc.Item.Fields))
			for k := range doc.Item.Fields {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			fmt.Printf("  item: container=%s fields=[%s]\n", doc.Item.Container, strings.Join(keys, " "))
			for _, k := range keys {
				sel := doc.Item.Fields[k]
				fmt.Printf("    item_field=%s type=%s expr=%s null_rate=%.2f\n", k, sel.Type, sel.Expr, sel.NullRate)
			}
		}
		shown++
	}
	if shown == 0 {
		fmt.Fprintln(os.Stderr, "cache: no matching selectors")
	}
	return nil
}

func runCacheClear(cmd *cobra.Command, _ []string) error {
	domain, err := cmd.Flags().GetString("domain")
	if err != nil {
		return err
	}
	hash, err := cmd.Flags().GetString("schema-hash")
	if err != nil {
		return err
	}
	db, err := openCacheDB()
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }() //nolint:errcheck // close unactionable
	if hash != "" && domain == "" {
		return fail(2, "cache clear: --schema-hash needs --domain")
	}
	n, err := db.DeleteSelectors(domain, hash)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "cache: evicted %d entr%s\n", n, plural(n))
	return nil
}

func plural(n int64) string {
	if n == 1 {
		return "y"
	}
	return "ies"
}

func runCacheHeal(cmd *cobra.Command, _ []string) error {
	domain, err := cmd.Flags().GetString("domain")
	if err != nil {
		return err
	}
	schemaPath, err := cmd.Flags().GetString("schema")
	if err != nil {
		return err
	}
	seedURL, err := cmd.Flags().GetString("seed-url")
	if err != nil {
		return err
	}
	providerFlag, err := cmd.Flags().GetString("provider")
	if err != nil {
		return err
	}
	modelFlag, err := cmd.Flags().GetString("model")
	if err != nil {
		return err
	}
	ctx := cmd.Context()

	cfg, err := resolveConfig()
	if err != nil {
		return err
	}
	sch, err := loadSchemaRef(schemaPath)
	if err != nil {
		return err
	}
	provider := cfg.ExtractProvider
	if providerFlag != "" {
		provider = providerFlag
	}
	model := cfg.Model
	if modelFlag != "" {
		model = modelFlag
	}
	key := cfg.APIKey(provider)
	if err := preflightProviderAuth(provider, key); err != nil {
		return err
	}
	if strings.EqualFold(provider, "ollama") {
		if _, err := scrape.ResolveOllamaHost(cfg.OllamaHost); err != nil {
			return err
		}
	}
	db, err := openCmdDB(cfg)
	if err != nil {
		return err
	}
	defer closeDB(db)
	runID := store.NewRunID()
	if err := db.BeginRun(runID, "cache-heal"); err != nil {
		return err
	}
	finished := false
	finishHeal := func(ok, er int, status string) {
		if finished {
			return
		}
		finished = true
		if ferr := db.FinishRun(runID, ok, er, status); ferr != nil {
			fmt.Fprintf(os.Stderr, "warning: finish run: %v\n", ferr)
		}
	}
	defer func() {
		if !finished {
			status := "error"
			if ctx.Err() != nil {
				status = "interrupted"
			}
			finishHeal(0, 0, status)
		}
	}()
	ex, err := newExtractor(provider, key, model, sch, db, runID, cfg.OllamaHost)
	if err != nil {
		return err
	}
	res, err := scrape.Heal(ctx, db, runID, scrape.HealOptions{
		Domain:    domain,
		SeedURL:   seedURL,
		Provider:  provider,
		Model:     model,
		Schema:    sch,
		Extractor: ex,
		MaxCost:   cfg.MaxCost,
	})
	if err != nil {
		return err
	}
	finishHeal(res.Samples, 0, "finished")
	fmt.Fprintf(os.Stderr, "cache: healed %s (%d fields from %d samples)\n", domain, res.Fields, res.Samples)
	return nil
}
