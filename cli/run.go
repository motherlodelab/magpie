package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/motherlodelab/magpie/recipe"
	"github.com/motherlodelab/magpie/scrape"

	"github.com/spf13/cobra"
)

// maxRecipeBytes caps a recipe file: a run description is a few KB; a
// document past 1 MiB is the wrong file.
const maxRecipeBytes = 1 << 20

func newRunCmd() *cobra.Command {
	var vars []string
	var dryRun bool
	cmd := &cobra.Command{
		Use:   "run <recipe.yaml>",
		Short: "Run a recipe file: one saved scrape|crawl|batch|watch|research|pipeline run",
		Long: `Run a recipe — a .magpie.yaml file naming one command (kind: scrape|
crawl|batch|watch|research|pipeline) and one snake_case key per flag — exactly as
its flags would. Values may reference variables (${NAME}, ${NAME:-default})
filled from --var overrides over the file's vars defaults. Every rule the
command enforces runs before anything is fetched or created, with the
command's own exit codes. Input paths (schema, seeds_file) resolve against
the recipe file's directory; output (out) against the current directory.
A research recipe never prompts for its plan (--yes is implied).

--dry-run validates the recipe the way the run would and prints
{"kind","vars","options"} as JSON — no fetch, no cache DB.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runRecipe(cmd.Context(), args[0], vars, dryRun)
		},
	}
	cmd.Flags().StringArrayVar(&vars, "var", nil, "override a recipe variable: NAME=value (repeatable)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "validate the recipe and print {kind, vars, options} as JSON; no fetch, no cache DB")
	cmd.ValidArgsFunction = func(_ *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
		return []string{"yaml", "yml"}, cobra.ShellCompDirectiveFilterFileExt
	}
	return cmd
}

// runRecipe reads, parses, substitutes, validates and resolves a recipe,
// then hands it to the kind's existing run* — nothing downstream is
// re-mapped, so pipeline exit codes (robots 5, cost 6, key 7, quality 8)
// are the run*'s own. Recipe faults are usage errors (exit 2, "recipe: "
// prefix). --dry-run stops after every validateXxx: the same checks, no
// cache DB, no fetch.
func runRecipe(ctx context.Context, path string, varFlags []string, dryRun bool) error {
	overrides, err := parseVarFlags(varFlags)
	if err != nil {
		return err
	}
	data, err := readRecipeFile(path)
	if err != nil {
		return err
	}
	r, err := scrape.ParseAndValidateRecipe(data, overrides)
	if err != nil {
		return fail(2, "%v", err)
	}
	resolveRecipePaths(r, filepath.Dir(path))
	if dryRun {
		return dryRunRecipe(r)
	}
	switch r.Kind {
	case recipe.KindScrape:
		return runScrape(ctx, r.Scrape.URL, toScrapeOptions(r.Scrape))
	case recipe.KindCrawl:
		return runCrawl(ctx, r.Crawl.URL, toCrawlOptions(r.Crawl))
	case recipe.KindBatch:
		return runBatch(ctx, r.Batch.URLs, toBatchOptions(r.Batch))
	case recipe.KindWatch:
		return runWatch(ctx, r.Watch.URL, toWatchOptions(r.Watch))
	case recipe.KindResearch:
		return runResearch(ctx, r.Research.Question, toResearchOptions(r.Research))
	case recipe.KindPipeline:
		return runPipeline(ctx, r.Pipeline)
	}
	return fail(2, "recipe: kind %q", r.Kind) // unreachable: Parse refuses unknown kinds
}

// dryRunRecipe runs every pre-I/O check the real run would (each validateXxx
// resolves the config and reads local inputs only) and prints the mapped
// options. A failed check returns the pipeline's own error, verbatim — the
// same stderr line and exit code the run would print.
func dryRunRecipe(r *recipe.Recipe) error {
	var opts any
	var verr error
	switch r.Kind {
	case recipe.KindScrape:
		o := toScrapeOptions(r.Scrape)
		_, verr = validateScrape(o)
		opts = o
	case recipe.KindCrawl:
		o := toCrawlOptions(r.Crawl)
		_, verr = validateCrawl(o)
		opts = o
	case recipe.KindBatch:
		o := toBatchOptions(r.Batch)
		_, verr = validateBatch(r.Batch.URLs, o)
		opts = o
	case recipe.KindWatch:
		o := toWatchOptions(r.Watch)
		_, _, verr = validateWatch(o)
		opts = o
	case recipe.KindResearch:
		o := toResearchOptions(r.Research)
		_, verr = validateResearch(r.Research.Question, o)
		opts = o
	case recipe.KindPipeline:
		verr = validatePipelineRun(r.Pipeline)
		opts = pipelineDryRunOptions{Steps: r.Pipeline.Steps}
	}
	if verr != nil {
		return verr
	}
	doc, err := marshalOut(scrape.RecipeDryRunOut{Kind: string(r.Kind), Vars: r.ResolvedVars(), Options: opts}, "run")
	if err != nil {
		return err
	}
	fmt.Println(doc)
	return nil
}

// parseVarFlags turns --var NAME=value flags into the override map; a
// value without "=" or without a name is a usage error naming the flag.
func parseVarFlags(flags []string) (map[string]string, error) {
	if len(flags) == 0 {
		return nil, nil
	}
	vars := make(map[string]string, len(flags))
	for _, f := range flags {
		name, value, ok := strings.Cut(f, "=")
		if !ok || name == "" {
			return nil, fail(2, "run: --var %s must be NAME=value", f)
		}
		vars[name] = value
	}
	return vars, nil
}

// readRecipeFile reads at most maxRecipeBytes; missing, unreadable and
// oversized files are usage errors.
func readRecipeFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fail(2, "run: open recipe %s: %v", path, err)
	}
	defer func() { _ = f.Close() }() //nolint:errcheck // read-only; close error unactionable
	raw, err := io.ReadAll(io.LimitReader(f, maxRecipeBytes+1))
	if err != nil {
		return nil, fail(2, "run: read recipe %s: %v", path, err)
	}
	if len(raw) > maxRecipeBytes {
		return nil, fail(2, "run: recipe %s exceeds %d bytes", path, maxRecipeBytes)
	}
	return raw, nil
}

// resolveRecipePaths applies the recipe path convention: input keys — a
// path-like schema (schemaRefIsPath), the seeds file — resolve against the
// recipe file's directory (the Makefile rule), so a recipe runs from any
// cwd; the output key `out` stays against the cwd (the compiler rule). A
// library-name schema is never joined.
func resolveRecipePaths(r *recipe.Recipe, dir string) {
	join := func(p string) string {
		if p == "" || p == "-" || filepath.IsAbs(p) {
			return p
		}
		return filepath.Join(dir, p)
	}
	schema := func(p string) string {
		if schemaRefIsPath(p) {
			return join(p)
		}
		return p
	}
	switch {
	case r.Scrape != nil:
		r.Scrape.Schema = schema(r.Scrape.Schema)
	case r.Crawl != nil:
		r.Crawl.Schema, r.Crawl.SeedsFile = schema(r.Crawl.Schema), join(r.Crawl.SeedsFile)
	case r.Batch != nil:
		r.Batch.Schema = schema(r.Batch.Schema)
	case r.Pipeline != nil:
		resolvePipelinePaths(r.Pipeline, dir)
	}
}

// toXxxOptions map a spec onto the command's options struct, one field per
// key. A key the recipe leaves out gets the CLI flag's default where that
// default is not the zero value — pinned against the flag definitions by
// TestRecipe_DefaultsMatchFlags.
func toScrapeOptions(s *recipe.ScrapeSpec) scrapeOptions {
	so := scrape.RecipeToScrapeOptions(s)
	return scrapeOptions{
		Schema: s.Schema, Render: so.Render, Provider: so.Provider, Model: so.Model,
		Out: s.Out, Format: s.Format, NoCache: !so.UseCache,
		PageFormat: so.PageFormat, Include: so.Scope.Include, Exclude: so.Scope.Exclude,
		OnlyMainContent: so.Scope.OnlyMainContent, HeaderProfile: so.Profile, Cookies: so.Cookies,
		Browser: so.Browser, Vertical: so.Vertical, Viewport: so.Viewport,
		Actions: so.Actions, Lang: so.Lang, Headers: so.Headers,
		CaptureXHR: so.CaptureXHR, CDP: so.CDP, SuggestAPI: so.SuggestAPI,
		BlockAssets: so.BlockAssets, BlockTrackers: so.BlockTrackers, FullPage: so.FullPage,
	}
}

func toCrawlOptions(s *recipe.CrawlSpec) crawlCLIOptions {
	co := scrape.RecipeToCrawlOptions(s)
	return crawlCLIOptions{
		Schema: s.Schema, Format: co.Format, Out: co.Out, SeedsFile: s.SeedsFile,
		MaxPages: co.MaxPages, MaxDepth: co.MaxDepth, Concurrency: co.FetchWorkers,
		SameHost: co.SameHost, Rate: co.Rate, IgnoreRobots: co.IgnoreRobots,
		Provider: co.Provider, Model: co.Model, ExporterCmd: s.ExporterCmd, Corpus: co.Corpus,
		PathPrefix: co.PathPrefix, Include: co.Include, Exclude: co.Exclude,
		AllowSubdomains: co.AllowSubdomains, NoSitemap: co.NoSitemap, SitemapOnly: co.SitemapOnly, AutoThrottle: co.AutoThrottle,
		Browser: co.Browser, Lang: co.Lang, Chunk: co.Chunk, ChunkTokens: co.ChunkTokens, ChunkOverlap: co.ChunkOverlap,
		Vertical: co.Vertical, Cookies: co.Cookies, Headers: co.Headers, AsProfile: s.As, CDP: co.CDP, Render: co.Render,
		BlockAssets: co.BlockAssets, BlockTrackers: co.BlockTrackers, Actions: co.Actions,
	}
}

func toBatchOptions(s *recipe.BatchSpec) batchOptions {
	bo := scrape.RecipeToBatchOptions(s)
	format := s.Format
	if format == "" {
		format = "jsonl"
	}
	return batchOptions{
		Format: format, Concurrency: bo.Concurrency, Out: s.Out,
		Render: bo.Render, Profile: bo.Profile, Cookies: bo.Cookies, Browser: bo.Browser, Lang: bo.Lang,
		Include: bo.Scope.Include, Exclude: bo.Scope.Exclude, OnlyMainContent: bo.Scope.OnlyMainContent,
		Schema: s.Schema, Vertical: bo.Vertical, Headers: bo.Headers, AsProfile: s.As, CDP: bo.CDP,
		Provider: bo.Provider, Model: bo.Model,
	}
}

func toWatchOptions(s *recipe.WatchSpec) watchOptions {
	return watchOptions{Every: s.Every, Webhook: s.Webhook, Once: s.Once, Render: s.Render, Lang: s.Lang, JQ: s.JQ, JSONDiff: s.JSONDiff}
}

// toResearchOptions implies --yes: a recipe never prompts for its plan.
func toResearchOptions(s *recipe.ResearchSpec) researchOptions {
	o := researchOptions{
		Effort: s.Effort, Provider: s.Provider, Model: s.Model, JudgeProvider: s.JudgeProvider, JudgeModel: s.JudgeModel,
		From: s.From, To: s.To, Allow: s.AllowDomain, Deny: s.DenyDomain, Prefer: s.PreferDomain, Search: s.SearchProvider,
		Yes: true, JSON: s.JSON,
	}
	if o.Effort == "" {
		o.Effort = "standard"
	}
	return o
}
