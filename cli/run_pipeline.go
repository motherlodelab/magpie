package cli

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/config"
	"github.com/motherlodelab/magpie/crawl"
	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/plugin/wasm"
	"github.com/motherlodelab/magpie/recipe"
	"github.com/motherlodelab/magpie/scrape"
)

type pipelineDryRunOptions struct {
	Steps []recipe.PipelineStep `json:"steps"`
}

type pipelineState struct {
	urls    []string
	records []map[string]any
}

// resolvePipelinePaths resolves input paths (extract schema paths and
// transform wasm paths) relative to the recipe file's directory while
// leaving sink output paths relative to the current working directory.
func resolvePipelinePaths(spec *recipe.PipelineSpec, dir string) {
	if spec == nil {
		return
	}
	join := func(p string) string {
		if p == "" || p == "-" || filepath.IsAbs(p) {
			return p
		}
		return filepath.Join(dir, p)
	}
	for i := range spec.Steps {
		st := &spec.Steps[i]
		if st.Config == nil {
			continue
		}
		switch st.Type {
		case recipe.StepExtract:
			if s, ok := st.Config["schema"].(string); ok && s != "" && schemaRefIsPath(s) {
				st.Config["schema"] = join(s)
			}
		case recipe.StepTransform:
			if paths, ok := cfgStringSlice(st.Config, "wasm"); ok && len(paths) > 0 {
				resolved := make([]any, len(paths))
				for j, p := range paths {
					resolved[j] = join(p)
				}
				st.Config["wasm"] = resolved
			}
		}
	}
}

// validatePipelineRun performs pre-I/O checks on every step before opening
// the cache DB or touching the network (shared by --dry-run and real run).
func validatePipelineRun(spec *recipe.PipelineSpec) error {
	if spec == nil || len(spec.Steps) == 0 {
		return fail(2, "recipe: pipeline: steps is required (at least one)")
	}
	for _, st := range spec.Steps {
		cfg := st.Config
		switch st.Type {
		case recipe.StepSource:
			mode := cfgString(cfg, "mode")
			switch mode {
			case "map":
				if _, ok := parseHTTPURL(cfgString(cfg, "url")); !ok {
					return fail(2, "pipeline: step %q: source url must be an http(s) URL, got %q", st.ID, cfgString(cfg, "url"))
				}
			case "urls":
				urls, _ := cfgStringSlice(cfg, "urls")
				for _, u := range urls {
					if _, ok := parseHTTPURL(u); !ok {
						return fail(2, "pipeline: step %q: source urls entry must be an http(s) URL, got %q", st.ID, u)
					}
				}
			case "watch":
				if u := cfgString(cfg, "url"); u != "" {
					if _, ok := parseHTTPURL(u); !ok {
						return fail(2, "pipeline: step %q: source url must be an http(s) URL, got %q", st.ID, u)
					}
				}
				urls, _ := cfgStringSlice(cfg, "urls")
				for _, u := range urls {
					if _, ok := parseHTTPURL(u); !ok {
						return fail(2, "pipeline: step %q: source urls entry must be an http(s) URL, got %q", st.ID, u)
					}
				}
			}
		case recipe.StepFilter:
			inc, _ := cfgStringSlice(cfg, "include")
			exc, _ := cfgStringSlice(cfg, "exclude")
			for _, g := range inc {
				if _, err := compilePipelineGlob(g); err != nil {
					return fail(2, "pipeline: step %q: include glob: %v", st.ID, err)
				}
			}
			for _, g := range exc {
				if _, err := compilePipelineGlob(g); err != nil {
					return fail(2, "pipeline: step %q: exclude glob: %v", st.ID, err)
				}
			}
		case recipe.StepExtract:
			o := scrape.Options{
				Render:     cfgString(cfg, "render"),
				PageFormat: cfgString(cfg, "format"),
				Vertical:   cfgString(cfg, "vertical"),
				Provider:   cfgString(cfg, "provider"),
			}
			if err := scrape.ValidateOptions(o); err != nil {
				return err
			}
		case recipe.StepSink:
			if cfgString(cfg, "format") == "webhook" {
				target := cfgString(cfg, "url")
				if target == "" {
					target = cfgString(cfg, "out")
				}
				if _, ok := parseHTTPURL(target); !ok {
					return fail(2, "pipeline: step %q: webhook url must be an http(s) URL, got %q", st.ID, target)
				}
			}
		}
	}
	return nil
}

func runPipeline(ctx context.Context, spec *recipe.PipelineSpec) error {
	if err := validatePipelineRun(spec); err != nil {
		return err
	}
	cfg, db, err := openConfigDB()
	if err != nil {
		return err
	}
	defer closeDB(db)

	deps := scrapeDeps(db, cfg)
	state := &pipelineState{}
	var sinkErrs []error
	for _, st := range spec.Steps {
		if err := ctx.Err(); err != nil {
			return err
		}
		var serr error
		switch st.Type {
		case recipe.StepSource:
			serr = execPipelineSource(ctx, deps, st, state)
		case recipe.StepFilter:
			serr = execPipelineFilter(st, state)
		case recipe.StepExtract:
			serr = execPipelineExtract(ctx, deps, cfg, st, state)
		case recipe.StepTransform:
			serr = execPipelineTransform(ctx, st, state)
		case recipe.StepSink:
			serr = execPipelineSink(ctx, db, st, state)
			if serr != nil && cfgBool(st.Config, "continue_on_error") && ctx.Err() == nil {
				sinkErrs = append(sinkErrs, serr)
				serr = nil
			}
		default:
			serr = fail(2, "pipeline: step %q: unknown type %q", st.ID, st.Type)
		}
		if serr != nil {
			if len(sinkErrs) > 0 {
				return errors.Join(append(sinkErrs, serr)...)
			}
			return serr
		}
	}
	if len(sinkErrs) == 1 {
		return sinkErrs[0]
	}
	if len(sinkErrs) > 1 {
		return errors.Join(sinkErrs...)
	}
	return nil
}

func execPipelineSource(ctx context.Context, deps scrape.Deps, st recipe.PipelineStep, state *pipelineState) error {
	cfg := st.Config
	mode := cfgString(cfg, "mode")
	limit := cfgInt(cfg, "limit")
	var urls []string
	switch mode {
	case "urls":
		urls, _ = cfgStringSlice(cfg, "urls")
	case "map":
		site := cfgString(cfg, "url")
		found, _, err := crawl.ListSitemapURLs(ctx, nil, site)
		if err != nil {
			return fmt.Errorf("pipeline: step %q: %w", st.ID, err)
		}
		urls = found
	case "search":
		var queries []string
		if q := strings.TrimSpace(cfgString(cfg, "query")); q != "" {
			queries = append(queries, q)
		}
		if qs, ok := cfgStringSlice(cfg, "queries"); ok {
			queries = append(queries, qs...)
		}
		providers, _ := cfgStringSlice(cfg, "providers")
		if p := cfgString(cfg, "provider"); p != "" && len(providers) == 0 {
			providers = []string{p}
		}
		searchLimit := limit
		if searchLimit <= 0 {
			searchLimit = 10
		}
		if searchLimit > scrape.MaxSearchLimit {
			searchLimit = scrape.MaxSearchLimit
		}
		merge := cfgString(cfg, "merge")
		if merge == "" {
			merge = "rrf"
		}
		var recs []scrape.SearchRecord
		var err error
		if len(queries) == 1 && len(providers) <= 1 {
			prov := ""
			if len(providers) == 1 {
				prov = providers[0]
			}
			recs, err = scrape.Search(ctx, deps, queries[0], scrape.SearchOptions{
				Provider: prov, Limit: searchLimit,
			})
		} else {
			res, merr := scrape.SearchMulti(ctx, deps, queries, providers, scrape.SearchMultiOptions{
				Limit: searchLimit, Merge: merge,
			})
			recs, err = res.Records, merr
		}
		if err != nil {
			return err
		}
		for _, r := range recs {
			if r.URL != "" {
				urls = append(urls, r.URL)
			}
		}
	case "watch":
		if u := strings.TrimSpace(cfgString(cfg, "url")); u != "" {
			urls = append(urls, u)
		}
		if us, ok := cfgStringSlice(cfg, "urls"); ok {
			urls = append(urls, us...)
		}
	}
	if limit > 0 && len(urls) > limit {
		urls = urls[:limit]
	}
	state.urls = append(state.urls, urls...)
	return nil
}

func execPipelineFilter(st recipe.PipelineStep, state *pipelineState) error {
	cfg := st.Config
	incRaw, _ := cfgStringSlice(cfg, "include")
	excRaw, _ := cfgStringSlice(cfg, "exclude")
	dedupe := cfgBool(cfg, "dedupe")
	maxItems := cfgInt(cfg, "max_items")

	type compiledGlob struct {
		pathOnly bool
		re       *regexp.Regexp
	}
	compile := func(patterns []string) ([]compiledGlob, error) {
		out := make([]compiledGlob, 0, len(patterns))
		for _, p := range patterns {
			re, err := compilePipelineGlob(p)
			if err != nil {
				return nil, err
			}
			out = append(out, compiledGlob{pathOnly: strings.HasPrefix(p, "/"), re: re})
		}
		return out, nil
	}
	inc, err := compile(incRaw)
	if err != nil {
		return fail(2, "pipeline: step %q: include glob: %v", st.ID, err)
	}
	exc, err := compile(excRaw)
	if err != nil {
		return fail(2, "pipeline: step %q: exclude glob: %v", st.ID, err)
	}
	matches := func(raw string, globs []compiledGlob) bool {
		u, perr := url.Parse(raw)
		urlPath := raw
		if perr == nil {
			urlPath = u.EscapedPath()
			if urlPath == "" {
				urlPath = "/"
			}
		}
		for _, g := range globs {
			if g.pathOnly {
				if g.re.MatchString(urlPath) {
					return true
				}
			} else if g.re.MatchString(raw) {
				return true
			}
		}
		return false
	}

	seen := map[string]bool{}
	filtered := make([]string, 0, len(state.urls))
	for _, raw := range state.urls {
		if dedupe {
			if seen[raw] {
				continue
			}
			seen[raw] = true
		}
		if len(inc) > 0 && !matches(raw, inc) {
			continue
		}
		if len(exc) > 0 && matches(raw, exc) {
			continue
		}
		filtered = append(filtered, raw)
		if maxItems > 0 && len(filtered) >= maxItems {
			break
		}
	}
	state.urls = filtered
	return nil
}

func execPipelineExtract(ctx context.Context, deps scrape.Deps, cfg config.Config, st recipe.PipelineStep, state *pipelineState) error {
	scfg := st.Config
	format := cfgString(scfg, "format")
	if format == "" {
		format = "markdown"
	}
	render := cfgString(scfg, "render")
	if render == "" {
		render = cfg.Render
	}
	provider := cfgString(scfg, "provider")
	if provider == "" {
		provider = cfg.ExtractProvider
	}
	model := cfgString(scfg, "model")
	if model == "" {
		model = cfg.Model
	}
	verticalName := cfgString(scfg, "vertical")
	schemaRef := cfgString(scfg, "schema")
	chunkTokens := cfgInt(scfg, "chunk_tokens")
	chunkOverlap := cfgInt(scfg, "chunk_overlap")
	summarize := cfgBool(scfg, "summarize")
	maxSentences := cfgInt(scfg, "max_sentences")
	if maxSentences <= 0 {
		maxSentences = 3
	}
	noCache := cfgBool(scfg, "no_cache")
	incSel, _ := cfgStringSlice(scfg, "include")
	excSel, _ := cfgStringSlice(scfg, "exclude")
	onlyMain := cfgBool(scfg, "only_main_content")
	mergeAs := strings.TrimSpace(cfgString(scfg, "merge_as"))
	urlField := strings.TrimSpace(cfgString(scfg, "url_field"))
	continueOnError := cfgBool(scfg, "continue_on_error")
	scalarTarget, hasTarget, skipTarget := recipe.SkipEmptyTarget(scfg)
	if skipTarget {
		return nil
	}

	var sch *extract.Schema
	if schemaRef != "" {
		var err error
		sch, err = loadSchemaRef(schemaRef)
		if err != nil {
			return err
		}
	}

	type extractTarget struct {
		rawURL    string
		recordIdx int
	}
	var targets []extractTarget
	switch {
	case hasTarget:
		targets = []extractTarget{{rawURL: scalarTarget, recordIdx: -1}}
	case urlField != "":
		for i, rec := range state.records {
			if u := recipe.RecordURLField(rec, urlField); u != "" {
				targets = append(targets, extractTarget{rawURL: u, recordIdx: i})
			}
		}
	default:
		for _, u := range state.urls {
			targets = append(targets, extractTarget{rawURL: u, recordIdx: -1})
		}
	}

	mergeValue := func(t extractTarget, val any) {
		opts := recipe.MergeOptions{
			MergeAs:   mergeAs,
			TargetURL: t.rawURL,
		}
		switch {
		case hasTarget:
			opts.Target = scalarTarget
		case urlField != "":
			opts.URLField = urlField
			opts.RecordIdx = t.recordIdx
		}
		state.records = recipe.MergeRecord(state.records, opts, val)
	}

	records := make([]map[string]any, 0, len(targets))
	for _, tgt := range targets {
		rawURL := tgt.rawURL
		if summarize {
			res, err := scrape.Summarize(ctx, deps, rawURL, scrape.SummarizeOptions{
				MaxSentences: maxSentences,
				Provider:     provider,
				Model:        model,
				MaxCost:      cfg.MaxCost,
			})
			if err != nil {
				if continueOnError && ctx.Err() == nil {
					if mergeAs != "" {
						mergeValue(tgt, map[string]any{"error": err.Error()})
					} else {
						records = append(records, map[string]any{"url": rawURL, "error": err.Error()})
					}
					continue
				}
				return keyHint(err, provider)
			}
			tagRunProject(deps.DB, res.RunID)
			u := res.FinalURL
			if u == "" {
				u = rawURL
			}
			if mergeAs != "" {
				mergeValue(tgt, map[string]any{"title": res.Title, "summary": res.Summary})
				continue
			}
			records = append(records, map[string]any{
				"url":     u,
				"title":   res.Title,
				"summary": res.Summary,
			})
			continue
		}

		res, err := scrape.Run(ctx, deps, rawURL, scrape.Options{
			Schema:     sch,
			Render:     render,
			Provider:   provider,
			Model:      model,
			OllamaHost: cfg.OllamaHost,
			MaxCost:    cfg.MaxCost,
			UseCache:   !noCache,
			PageFormat: format,
			Scope:      clean.Scope{Include: incSel, Exclude: excSel, OnlyMainContent: onlyMain},
			Vertical:   verticalName,
		})
		if err != nil {
			if continueOnError && ctx.Err() == nil {
				if mergeAs != "" {
					mergeValue(tgt, map[string]any{"error": err.Error()})
				} else {
					records = append(records, map[string]any{"url": rawURL, "error": err.Error()})
				}
				continue
			}
			return keyHint(err, provider)
		}
		tagRunProject(deps.DB, res.RunID)
		if mergeAs != "" {
			var extracted any
			switch {
			case res.Record != nil:
				extracted = maps.Clone(res.Record)
			case len(res.Records) > 0:
				extracted = res.Records
			default:
				extracted = map[string]any{"title": res.Title, "markdown": res.Markdown}
			}
			mergeValue(tgt, extracted)
			continue
		}
		u := res.FinalURL
		if u == "" {
			u = rawURL
		}
		switch {
		case chunkTokens > 0:
			for _, ch := range clean.ChunkMarkdown(res.Markdown, clean.ChunkOptions{
				MaxTokens: chunkTokens,
				Overlap:   chunkOverlap,
				URL:       u,
				Title:     res.Title,
			}) {
				records = append(records, map[string]any{
					"url":          ch.URL,
					"title":        ch.Title,
					"heading_path": ch.HeadingPath,
					"chunk_index":  ch.ChunkIndex,
					"content":      ch.Content,
					"tokens":       ch.Tokens,
					"hash":         ch.Hash,
				})
			}
		case len(res.Records) > 0:
			for _, item := range res.Records {
				rec := maps.Clone(item)
				if _, has := rec["url"]; !has {
					rec["url"] = u
				}
				records = append(records, rec)
			}
		case res.Record != nil:
			rec := maps.Clone(res.Record)
			if _, has := rec["url"]; !has {
				rec["url"] = u
			}
			if _, has := rec["title"]; !has && res.Title != "" {
				rec["title"] = res.Title
			}
			records = append(records, rec)
		default:
			rec := map[string]any{
				"url":   u,
				"title": res.Title,
			}
			switch format {
			case "text":
				rec["text"] = res.Rendered
			case "html", "raw":
				rec["html"] = res.Rendered
			case "llm":
				rec["markdown"] = res.Rendered
			default:
				rec["markdown"] = res.Markdown
			}
			records = append(records, rec)
		}
	}
	if mergeAs == "" {
		state.records = records
	}
	return nil
}

func execPipelineTransform(ctx context.Context, st recipe.PipelineStep, state *pipelineState) error {
	paths, _ := cfgStringSlice(st.Config, "wasm")
	if len(paths) == 0 {
		return nil
	}
	chain, err := wasm.LoadChain(ctx, paths, wasm.Options{})
	if err != nil {
		return fmt.Errorf("pipeline: step %q: %w", st.ID, err)
	}
	defer func() { _ = chain.Close(context.WithoutCancel(ctx)) }() //nolint:errcheck // teardown after transform

	nextRecords := make([]map[string]any, 0, len(state.records))
	for i, rec := range state.records {
		out, keep, err := chain.TransformRecord(ctx, rec)
		if err != nil {
			return fmt.Errorf("pipeline: step %q: record %d: %w", st.ID, i, err)
		}
		if !keep {
			continue
		}
		nextRecords = append(nextRecords, out)
	}
	state.records = nextRecords
	return nil
}
