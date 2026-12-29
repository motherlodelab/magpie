package wasm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
)

type chainStep struct {
	path   string
	runner *Runner
}

// Chain compiles an ordered sequence of .wasm transform plugins once and
// applies them sequentially to JSON records. Safe for concurrent calls.
type Chain struct {
	steps []chainStep
}

// LoadChain reads and compiles each .wasm path in order using opts. On any
// error, already-compiled runners are closed before returning.
func LoadChain(ctx context.Context, paths []string, opts Options) (*Chain, error) {
	if len(paths) == 0 {
		return &Chain{}, nil
	}
	c := &Chain{steps: make([]chainStep, 0, len(paths))}
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			_ = c.Close(context.WithoutCancel(ctx)) //nolint:errcheck // load failed; teardown unactionable
			return nil, fmt.Errorf("wasm: read %s: %w", p, err)
		}
		rn, err := NewRunnerWithOptions(ctx, raw, opts)
		if err != nil {
			_ = c.Close(context.WithoutCancel(ctx)) //nolint:errcheck // load failed; teardown unactionable
			return nil, fmt.Errorf("wasm: load %s: %w", p, err)
		}
		c.steps = append(c.steps, chainStep{path: p, runner: rn})
	}
	return c, nil
}

// TransformRecord runs rec sequentially through every plugin in the chain.
// If any plugin returns JSON null (after whitespace trimming), TransformRecord
// stops immediately and returns (nil, false, nil) so callers drop the record.
func (c *Chain) TransformRecord(ctx context.Context, rec map[string]any) (map[string]any, bool, error) {
	if c == nil || len(c.steps) == 0 {
		return rec, true, nil
	}
	cur := rec
	for _, s := range c.steps {
		in, err := json.Marshal(cur)
		if err != nil {
			return nil, false, fmt.Errorf("wasm: marshal input for %s: %w", s.path, err)
		}
		out, err := s.runner.Transform(ctx, in)
		if err != nil {
			return nil, false, fmt.Errorf("wasm: transform %s: %w", s.path, err)
		}
		trimmed := bytes.TrimSpace(out)
		if bytes.Equal(trimmed, []byte("null")) {
			return nil, false, nil
		}
		var next map[string]any
		if err := json.Unmarshal(trimmed, &next); err != nil {
			return nil, false, fmt.Errorf("wasm: decode output of %s: %w", s.path, err)
		}
		if next == nil {
			return nil, false, nil
		}
		cur = next
	}
	return cur, true, nil
}

// Close releases every compiled runner in the chain.
func (c *Chain) Close(ctx context.Context) error {
	if c == nil {
		return nil
	}
	var errs []error
	for _, s := range c.steps {
		if err := s.runner.Close(ctx); err != nil {
			errs = append(errs, fmt.Errorf("wasm: close %s: %w", s.path, err))
		}
	}
	return errors.Join(errs...)
}

// JoinChains returns a non-owning composite Chain that runs every non-nil
// input chain in order without copying or taking ownership of their runners.
// Callers remain responsible for closing the underlying constituent chains.
func JoinChains(chains ...*Chain) *Chain {
	total := 0
	for _, c := range chains {
		if c != nil {
			total += len(c.steps)
		}
	}
	if total == 0 {
		return nil
	}
	steps := make([]chainStep, 0, total)
	for _, c := range chains {
		if c != nil {
			steps = append(steps, c.steps...)
		}
	}
	return &Chain{steps: steps}
}
