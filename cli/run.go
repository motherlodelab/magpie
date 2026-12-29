package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/motherlodelab/magpie/clean"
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
	r, err := recipe.Parse(data)
	if err != nil {
		return fail(2, "%v", err)
	}
	if err := r.Substitute(overrides); err != nil {
		return fail(2, "%v", err)
	}
	if err := r.Validate(); err != nil {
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
	doc, err := marshalOut(dryRunOut{Kind: string(r.Kind), Vars: r.ResolvedVars(), Options: opts}, "run")
	if err != nil {
		return err
	}
	fmt.Println(doc)
	return nil
}

type dryRunOut struct {
	Kind    string            `json:"kind"`
	Vars    map[string]string `json:"vars"`
	Options any               `json:"options"`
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
	return scrapeOptions{
		Schema: s.Schema, Render: s.Render, Provider: s.Provider, Model: s.Model,
		Out: s.Out, Format: s.Format, NoCache: s.NoCache,
		PageFormat: s.PageFormat, Include: s.Include, Exclude: s.Exclude,
		OnlyMainContent: s.OnlyMainContent, HeaderProfile: s.HeaderProfile, Cookies: s.Cookies,
		Browser: s.Browser, Vertical: s.Vertical, Viewport: s.Viewport,
		Actions: s.Actions, Lang: s.Lang, Headers: s.Headers,
		CaptureXHR: s.CaptureXHR, CDP: s.CDP, SuggestAPI: s.SuggestAPI,
		BlockAssets: s.BlockAssets, FullPage: s.FullPage,
	}
}

func toCrawlOptions(s *recipe.CrawlSpec) crawlCLIOptions {
	o := crawlCLIOptions{
		Schema: s.Schema, Format: s.Format, Out: s.Out, SeedsFile: s.SeedsFile,
		MaxPages: s.MaxPages, MaxDepth: s.MaxDepth, Concurrency: s.Concurrency,
		SameHost: s.SameHost == nil || *s.SameHost, Rate: s.Rate, IgnoreRobots: s.IgnoreRobots,
		Provider: s.Provider, Model: s.Model, ExporterCmd: s.ExporterCmd, Corpus: s.Corpus,
		PathPrefix: s.PathPrefix, Include: s.Include, Exclude: s.Exclude,
		AllowSubdomains: s.AllowSubdomains, NoSitemap: s.NoSitemap, SitemapOnly: s.SitemapOnly, AutoThrottle: s.AutoThrottle,
		Browser: s.Browser, Lang: s.Lang, Chunk: s.Chunk, ChunkTokens: s.ChunkTokens, ChunkOverlap: s.ChunkOverlap,
		Vertical: s.Vertical, Cookies: s.Cookies, Headers: s.Headers, AsProfile: s.As, CDP: s.CDP, Render: s.Render, Actions: s.Actions,
	}
	if o.Format == "" {
		o.Format = "jsonl"
	}
	if o.MaxPages == 0 {
		o.MaxPages = 100
	}
	if o.MaxDepth == 0 {
		o.MaxDepth = 3
	}
	if o.Concurrency == 0 {
		o.Concurrency = 8
	}
	if o.Rate == 0 {
		o.Rate = 1
	}
	if o.ChunkTokens == 0 {
		o.ChunkTokens = clean.DefaultChunkTokens
	}
	return o
}

func toBatchOptions(s *recipe.BatchSpec) batchOptions {
	o := batchOptions{
		Format: s.Format, Concurrency: s.Concurrency, Out: s.Out,
		Render: s.Render, Profile: s.Profile, Cookies: s.Cookies, Browser: s.Browser, Lang: s.Lang,
		Include: s.Include, Exclude: s.Exclude, OnlyMainContent: s.OnlyMainContent,
		Schema: s.Schema, Vertical: s.Vertical, Headers: s.Headers, AsProfile: s.As, CDP: s.CDP,
		Provider: s.Provider, Model: s.Model,
	}
	if o.Format == "" {
		o.Format = "jsonl"
	}
	if o.Concurrency == 0 {
		o.Concurrency = scrape.DefaultBatchConcurrency
	}
	return o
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
