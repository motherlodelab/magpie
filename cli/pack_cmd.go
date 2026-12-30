package cli

import (
	"encoding/json"
	"fmt"
	"strings"
	"text/tabwriter"

	"github.com/motherlodelab/magpie/registry"
	"github.com/motherlodelab/magpie/store"

	"github.com/spf13/cobra"
)

// registryAllowInsecureHTTP is a test-only hook for hermetic httptest servers.
// Production builds never flip it, so HTTPS is always enforced.
var registryAllowInsecureHTTP bool

func newRegistryClient(flagURL string) (*registry.Client, error) {
	url := strings.TrimSpace(flagURL)
	if url == "" {
		cfg, err := resolveConfig()
		if err != nil {
			return nil, err
		}
		url = strings.TrimSpace(cfg.RegistryURL)
	}
	c := registry.NewClient(url)
	c.AllowInsecureHTTP = registryAllowInsecureHTTP
	return c, nil
}

func newPackCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "pack",
		Short: "Search and install community selector packs from the registry",
	}

	var searchRegistry string
	var searchJSON bool
	searchCmd := &cobra.Command{
		Use:   "search [query]",
		Short: "Search selector packs in the community registry",
		Args:  cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runPackSearch(cmd, strings.Join(args, " "), searchRegistry, searchJSON)
		},
	}
	searchCmd.Flags().StringVar(&searchRegistry, "registry", "", "override registry index URL (https://)")
	searchCmd.Flags().BoolVar(&searchJSON, "json", false, "output results as JSON")

	var installRegistry, onConflict string
	var dryRun, installJSON bool
	installCmd := &cobra.Command{
		Use:   "install <domain-or-id>",
		Short: "Download, verify SHA256, validate, and import a selector pack",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runPackInstall(cmd, args[0], installRegistry, onConflict, dryRun, installJSON)
		},
	}
	installCmd.Flags().StringVar(&installRegistry, "registry", "", "override registry index URL (https://)")
	installCmd.Flags().StringVar(&onConflict, "on-conflict", store.ConflictSkip, "conflict policy: skip|overwrite")
	installCmd.Flags().BoolVar(&dryRun, "dry-run", false, "download, verify, and report counts without writing to cache DB")
	installCmd.Flags().BoolVar(&installJSON, "json", false, "output install summary as JSON")

	cmd.AddCommand(searchCmd, installCmd)
	return cmd
}

func runPackSearch(cmd *cobra.Command, query, registryURL string, asJSON bool) error {
	client, err := newRegistryClient(registryURL)
	if err != nil {
		return err
	}
	idx, err := client.FetchIndex(cmd.Context())
	if err != nil {
		return fmt.Errorf("pack search: %w", err)
	}
	matches := registry.SearchPacks(idx, query)
	if matches == nil {
		matches = []registry.PackEntry{}
	}
	out := cmd.OutOrStdout()
	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(matches); err != nil {
			return fmt.Errorf("pack search: encode json: %w", err)
		}
		return nil
	}
	if len(matches) == 0 {
		if _, err := fmt.Fprintln(cmd.ErrOrStderr(), "pack: no matching packs"); err != nil {
			return fmt.Errorf("pack search: write stderr: %w", err)
		}
		return nil
	}
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "ID\tDOMAIN\tLICENSE\tTAGS\tTITLE") //nolint:errcheck // tabwriter reports write errors on Flush
	for _, p := range matches {
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", p.ID, p.Domain, p.License, strings.Join(p.Tags, ","), p.Title) //nolint:errcheck // checked on Flush
	}
	if err := tw.Flush(); err != nil {
		return fmt.Errorf("pack search: write output: %w", err)
	}
	return nil
}

type packInstallResult struct {
	ID          string `json:"id"`
	Domain      string `json:"domain"`
	SHA256      string `json:"sha256"`
	DryRun      bool   `json:"dry_run"`
	Imported    int    `json:"imported"`
	Skipped     int    `json:"skipped"`
	Overwritten int    `json:"overwritten"`
}

func runPackInstall(cmd *cobra.Command, target, registryURL, onConflict string, dryRun, asJSON bool) error {
	if onConflict != store.ConflictSkip && onConflict != store.ConflictOverwrite {
		return fail(2, "pack install: --on-conflict %q must be skip|overwrite", onConflict)
	}
	client, err := newRegistryClient(registryURL)
	if err != nil {
		return err
	}
	idx, err := client.FetchIndex(cmd.Context())
	if err != nil {
		return fmt.Errorf("pack install: %w", err)
	}
	entry, err := registry.FindPack(idx, target)
	if err != nil {
		return fmt.Errorf("pack install: %w", err)
	}
	pack, _, err := client.FetchAndVerifyPack(cmd.Context(), idx, entry)
	if err != nil {
		return fmt.Errorf("pack install: %w", err)
	}

	rows := make([]store.SelectorEntry, 0, len(pack.Entries))
	for _, doc := range pack.Entries {
		raw, merr := json.Marshal(doc)
		if merr != nil {
			return fmt.Errorf("pack install: marshal %s/%s: %w", doc.Domain, doc.SchemaHash, merr)
		}
		rows = append(rows, store.SelectorEntry{
			Domain:        doc.Domain,
			SchemaHash:    doc.SchemaHash,
			FieldsJSON:    string(raw),
			SamplesUsed:   doc.SamplesUsed,
			EngineVersion: doc.EngineVersion,
			SynthesizedAt: doc.SynthesizedAt,
		})
	}

	db, err := openCacheDB()
	if err != nil {
		return err
	}
	defer closeDB(db)

	report, err := db.ImportSelectors(rows, onConflict, dryRun)
	if err != nil {
		return fmt.Errorf("pack install: %w", err)
	}

	out := cmd.OutOrStdout()
	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(packInstallResult{
			ID:          entry.ID,
			Domain:      entry.Domain,
			SHA256:      entry.SHA256,
			DryRun:      dryRun,
			Imported:    report.Imported,
			Skipped:     report.Skipped,
			Overwritten: report.Overwritten,
		}); err != nil {
			return fmt.Errorf("pack install: encode json: %w", err)
		}
		return nil
	}

	prefix := "pack"
	if dryRun {
		prefix = "pack (dry-run)"
	}
	if _, err := fmt.Fprintf(out, "%s: %s imported=%d skipped=%d overwritten=%d\n",
		prefix, entry.ID, report.Imported, report.Skipped, report.Overwritten); err != nil {
		return fmt.Errorf("pack install: write output: %w", err)
	}
	return nil
}
