package crawl

import (
	"context"

	"github.com/motherlodelab/magpie/core"
	"github.com/motherlodelab/magpie/plugin/wasm"
)

func loadCrawlWASM(ctx context.Context, paths []string) (*wasm.Chain, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	return wasm.LoadChain(ctx, paths, wasm.Options{})
}

func (c *crawlContext) extractAndTransform(ctx context.Context, cl core.Cleaned) (core.PageResult, error) {
	res, err := c.extractPage(ctx, cl)
	if err != nil || res.Err != nil || c.wasmChain == nil {
		return res, err
	}
	return c.applyWASM(ctx, res), nil
}

func (c *crawlContext) applyWASM(ctx context.Context, res core.PageResult) core.PageResult {
	if c.opts.Corpus {
		rec := map[string]any{
			"url":      res.Task.URL,
			"title":    res.Title,
			"depth":    res.Task.Depth,
			"markdown": res.Text,
		}
		out, keep, err := c.wasmChain.TransformRecord(ctx, rec)
		if err != nil {
			res.Err = err
			return res
		}
		if !keep {
			res.Dropped = true
			return res
		}
		if title, ok := out["title"].(string); ok {
			res.Title = title
		}
		if md, ok := out["markdown"].(string); ok {
			res.Text = md
		}
		return res
	}
	if len(res.Records) > 0 {
		kept := make([]map[string]any, 0, len(res.Records))
		for _, item := range res.Records {
			out, keep, err := c.wasmChain.TransformRecord(ctx, item)
			if err != nil {
				res.Err = err
				return res
			}
			if keep {
				kept = append(kept, out)
			}
		}
		res.Records = kept
		if len(kept) == 0 {
			res.Record = nil
			res.Dropped = true
		}
		return res
	}
	if res.Record != nil {
		out, keep, err := c.wasmChain.TransformRecord(ctx, res.Record)
		if err != nil {
			res.Err = err
			return res
		}
		if !keep {
			res.Record = nil
			res.Dropped = true
			return res
		}
		res.Record = out
	}
	return res
}
