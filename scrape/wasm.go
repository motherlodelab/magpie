package scrape

import (
	"context"

	"github.com/motherlodelab/magpie/plugin/wasm"
)

func loadWASMChain(ctx context.Context, paths []string) (*wasm.Chain, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	return wasm.LoadChain(ctx, paths, wasm.Options{})
}

func applyWASMTransforms(ctx context.Context, chain *wasm.Chain, res *Result) error {
	if chain == nil {
		return nil
	}
	if len(res.Records) > 0 {
		kept := make([]map[string]any, 0, len(res.Records))
		for _, item := range res.Records {
			out, keep, err := chain.TransformRecord(ctx, item)
			if err != nil {
				return err
			}
			if keep {
				kept = append(kept, out)
			}
		}
		res.Records = kept
		return nil
	}
	if res.Record != nil {
		out, keep, err := chain.TransformRecord(ctx, res.Record)
		if err != nil {
			return err
		}
		if !keep {
			res.Record = nil
		} else {
			res.Record = out
		}
	}
	return nil
}
