package recipe

import (
	"errors"
	"strings"
)

// Validate checks the shape rules that live on the recipe side alone: the
// required keys of each kind, and crawl's url-or-seeds_file (the CLI
// enforces that one in its cobra Args validator, which a recipe never
// passes through). Every other rule — corpus/format/chunk, batch's csv
// rule, the watch floor, research.Normalized — belongs to the cli's
// validateXxx helpers, which both `magpie run` and the flag path call, so
// no rule is written twice.
func (r *Recipe) Validate() error {
	if r.Scrape == nil && r.Crawl == nil && r.Batch == nil && r.Watch == nil && r.Research == nil && r.Pipeline == nil {
		if r.Kind != KindPipeline || r.root != nil {
			return errors.New("recipe: substitute before validate")
		}
	}
	switch r.Kind {
	case KindScrape:
		if strings.TrimSpace(r.Scrape.URL) == "" {
			return errors.New("recipe: scrape: url is required")
		}
	case KindCrawl:
		c := r.Crawl
		switch {
		case strings.TrimSpace(c.URL) != "" && c.SeedsFile != "":
			return errors.New("recipe: crawl: url and seeds_file are mutually exclusive (seeds_file takes no url)")
		case strings.TrimSpace(c.URL) == "" && c.SeedsFile == "":
			return errors.New("recipe: crawl: url or seeds_file is required")
		}
	case KindBatch:
		if len(r.Batch.URLs) == 0 {
			return errors.New("recipe: batch: urls is required (at least one)")
		}
	case KindWatch:
		if strings.TrimSpace(r.Watch.URL) == "" {
			return errors.New("recipe: watch: url is required")
		}
		if r.Watch.Every == "" {
			return errors.New("recipe: watch: every is required (e.g. 5m)")
		}
	case KindResearch:
		if strings.TrimSpace(r.Research.Question) == "" {
			return errors.New("recipe: research: question is required")
		}
	case KindPipeline:
		steps := r.Steps
		if r.Pipeline != nil {
			steps = r.Pipeline.Steps
		}
		return validatePipeline(steps)
	}
	return nil
}
