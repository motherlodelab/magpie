package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"github.com/motherlodelab/magpie/config"
	"github.com/motherlodelab/magpie/registry"

	"github.com/spf13/cobra"
)

func newRecipeCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "recipe",
		Short: "Search and install community recipes and pipelines from the registry",
	}

	var searchRegistry string
	var searchJSON bool
	searchCmd := &cobra.Command{
		Use:   "search [query]",
		Short: "Search recipes and pipelines in the community registry",
		Args:  cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runRecipeSearch(cmd, strings.Join(args, " "), searchRegistry, searchJSON)
		},
	}
	searchCmd.Flags().StringVar(&searchRegistry, "registry", "", "override registry index URL (https://)")
	searchCmd.Flags().BoolVar(&searchJSON, "json", false, "output results as JSON")

	var installRegistry, outPath string
	var force, dryRun, installJSON bool
	installCmd := &cobra.Command{
		Use:   "install <slug>",
		Short: "Download, verify SHA256, validate, and save a community recipe",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runRecipeInstall(cmd, args[0], installRegistry, outPath, force, dryRun, installJSON)
		},
	}
	installCmd.Flags().StringVar(&installRegistry, "registry", "", "override registry index URL (https://)")
	installCmd.Flags().StringVar(&outPath, "out", "", "destination file path (default: <configDir>/pipelines/<slug>.magpie.yaml)")
	installCmd.Flags().BoolVar(&force, "force", false, "overwrite an existing destination file")
	installCmd.Flags().BoolVar(&dryRun, "dry-run", false, "download and verify without writing any file")
	installCmd.Flags().BoolVar(&installJSON, "json", false, "output install summary as JSON")

	cmd.AddCommand(searchCmd, installCmd)
	return cmd
}

func runRecipeSearch(cmd *cobra.Command, query, registryURL string, asJSON bool) error {
	client, err := newRegistryClient(registryURL)
	if err != nil {
		return err
	}
	idx, err := client.FetchIndex(cmd.Context())
	if err != nil {
		return fmt.Errorf("recipe search: %w", err)
	}
	matches := registry.SearchRecipes(idx, query)
	if matches == nil {
		matches = []registry.RecipeEntry{}
	}
	out := cmd.OutOrStdout()
	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(matches); err != nil {
			return fmt.Errorf("recipe search: encode json: %w", err)
		}
		return nil
	}
	if len(matches) == 0 {
		if _, err := fmt.Fprintln(cmd.ErrOrStderr(), "recipe: no matching recipes"); err != nil {
			return fmt.Errorf("recipe search: write stderr: %w", err)
		}
		return nil
	}
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "SLUG\tKIND\tLICENSE\tTAGS\tTITLE") //nolint:errcheck // tabwriter reports write errors on Flush
	for _, r := range matches {
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", r.Slug, r.Kind, r.License, strings.Join(r.Tags, ","), r.Title) //nolint:errcheck // checked on Flush
	}
	if err := tw.Flush(); err != nil {
		return fmt.Errorf("recipe search: write output: %w", err)
	}
	return nil
}

type recipeInstallResult struct {
	ID     string `json:"id"`
	Slug   string `json:"slug"`
	Kind   string `json:"kind"`
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Bytes  int    `json:"bytes"`
	DryRun bool   `json:"dry_run"`
}

func runRecipeInstall(cmd *cobra.Command, slug, registryURL, outPath string, force, dryRun, asJSON bool) error {
	client, err := newRegistryClient(registryURL)
	if err != nil {
		return err
	}
	idx, err := client.FetchIndex(cmd.Context())
	if err != nil {
		return fmt.Errorf("recipe install: %w", err)
	}
	entry, err := registry.FindRecipe(idx, slug)
	if err != nil {
		return fmt.Errorf("recipe install: %w", err)
	}

	dest := strings.TrimSpace(outPath)
	if dest == "" {
		if !validRecipeSlug(entry.Slug) {
			return fmt.Errorf("recipe install: %w: unsafe slug %q", registry.ErrInvalidIndex, entry.Slug)
		}
		baseDir := config.PipelinesDir()
		if cfgFile != "" {
			baseDir = filepath.Join(filepath.Dir(cfgFile), "pipelines")
		}
		dest = filepath.Join(baseDir, entry.Slug+".magpie.yaml")
	}

	rec, raw, err := client.FetchAndVerifyRecipe(cmd.Context(), idx, entry)
	if err != nil {
		return fmt.Errorf("recipe install: %w", err)
	}

	if !force {
		if _, err := os.Stat(dest); err == nil {
			return fail(2, "recipe install: %s already exists (pass --force to overwrite)", dest)
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("recipe install: stat %s: %w", dest, err)
		}
	}

	if !dryRun {
		if err := writeRecipeAtomic(dest, raw); err != nil {
			return fmt.Errorf("recipe install: write %s: %w", dest, err)
		}
	}

	out := cmd.OutOrStdout()
	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(recipeInstallResult{
			ID:     entry.ID,
			Slug:   entry.Slug,
			Kind:   string(rec.Kind),
			Path:   dest,
			SHA256: entry.SHA256,
			Bytes:  len(raw),
			DryRun: dryRun,
		}); err != nil {
			return fmt.Errorf("recipe install: encode json: %w", err)
		}
		return nil
	}

	if dryRun {
		if _, err := fmt.Fprintf(out, "recipe (dry-run): %s -> %s (%d bytes)\n", entry.Slug, dest, len(raw)); err != nil {
			return fmt.Errorf("recipe install: write output: %w", err)
		}
		return nil
	}
	if _, err := fmt.Fprintf(out, "recipe: installed %s to %s (%d bytes)\n", entry.Slug, dest, len(raw)); err != nil {
		return fmt.Errorf("recipe install: write output: %w", err)
	}
	return nil
}

func validRecipeSlug(s string) bool {
	if s == "" || strings.HasPrefix(s, ".") {
		return false
	}
	for _, r := range s {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.'
		if !ok {
			return false
		}
	}
	return true
}

func writeRecipeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".recipe-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() { _ = os.Remove(tmp) }() //nolint:errcheck // no-op after rename
	_, werr := f.Write(data)
	if err := errors.Join(werr, f.Chmod(0o600), f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
