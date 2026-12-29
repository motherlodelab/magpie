package wasm

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func i32load8u(off uint32) []byte {
	return append(append([]byte{0x2d}, uleb(0)...), uleb(off)...)
}

func i32store8(off uint32) []byte {
	return append(append([]byte{0x3a}, uleb(0)...), uleb(off)...)
}

// replaceAtGuest returns a guest module that reads input via magpie_get_input,
// checks whether the byte at offset off equals expect (if expect != 0),
// writes repl to offset off (or '!' on mismatch), and calls magpie_set_output.
func replaceAtGuest(off uint32, expect, repl byte) []byte {
	types := [][]byte{tVoidI32, tGetInput, tSetOut}
	imps := []imp{
		{"magpie", "magpie_get_input", 0, 1},
		{"magpie", "magpie_set_output", 0, 2},
	}
	// locals: 0=i64(packed), 1=i32(ptr), 2=i32(len)
	locals := []byte{0x02, 0x01, i64, 0x02, i32}
	var instrs [][]byte
	instrs = append(instrs,
		call(0),
		localTee0, i64c(32), i64ShrU, i32WrapI64, []byte{0x21, 0x01}, // local.set 1 (ptr)
		localGet0, i32WrapI64, []byte{0x21, 0x02}, // local.set 2 (len)
	)
	if expect != 0 {
		// if mem[ptr+off] == expect { mem[ptr+off] = repl } else { mem[ptr+off] = '!' }
		instrs = append(instrs,
			[]byte{0x20, 0x01}, i32load8u(off), i32c(int32(expect)), []byte{0x46}, // i32.eq
			[]byte{0x04, 0x40}, // if (void)
			[]byte{0x20, 0x01}, i32c(int32(repl)), i32store8(off),
			[]byte{0x05}, // else
			[]byte{0x20, 0x01}, i32c('!'), i32store8(off),
			[]byte{0x0b}, // end
		)
	} else {
		instrs = append(instrs,
			[]byte{0x20, 0x01}, i32c(int32(repl)), i32store8(off),
		)
	}
	instrs = append(instrs,
		[]byte{0x20, 0x01}, []byte{0x20, 0x02}, call(1), // set_output(ptr, len)
		i32c(0),
	)
	run := body(locals, instrs...)
	ver := body(none, i32c(10000))
	return encodeModule(types, imps, []uint32{0, 0}, [][]byte{run, ver},
		[]exp{{"magpie_api_version", 0, 3}, {"run", 0, 2}},
		1, nil)
}

// constOutputGuest outputs fixed bytes verbatim via magpie_set_output.
func constOutputGuest(out string) []byte {
	types := [][]byte{tVoidI32, tSetOut}
	imps := []imp{{"magpie", "magpie_set_output", 0, 1}}
	run := body(none, i32c(0x1000), i32c(int32(len(out))), call(0), i32c(0))
	ver := body(none, i32c(10000))
	return encodeModule(types, imps, []uint32{0, 0}, [][]byte{run, ver},
		[]exp{{"magpie_api_version", 0, 2}, {"run", 0, 1}},
		1, []seg{{0x1000, []byte(out)}})
}

// failGuest returns nonzero exit code from run() to prove short-circuiting.
func failGuest() []byte {
	types := [][]byte{tVoidI32}
	run := body(none, i32c(7))
	ver := body(none, i32c(10000))
	return encodeModule(types, nil, []uint32{0, 0}, [][]byte{run, ver},
		[]exp{{"magpie_api_version", 0, 1}, {"run", 0, 0}},
		1, nil)
}

func writeWASMFile(t *testing.T, dir, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestChain_OrderAndDropNull(t *testing.T) {
	dir := t.TempDir()
	// Input marshals as {"s":"0"} -> offset 6 is '0'.
	// Step 1 requires '0' -> 'A'; step 2 requires 'A' -> 'B'. Non-commutative order proof.
	p1 := writeWASMFile(t, dir, "step1.wasm", replaceAtGuest(6, '0', 'A'))
	p2 := writeWASMFile(t, dir, "step2.wasm", replaceAtGuest(6, 'A', 'B'))

	ctx := context.Background()
	chain, err := LoadChain(ctx, []string{p1, p2}, Options{})
	if err != nil {
		t.Fatalf("LoadChain: %v", err)
	}
	t.Cleanup(func() { _ = chain.Close(ctx) }) //nolint:errcheck // test teardown

	out, keep, err := chain.TransformRecord(ctx, map[string]any{"s": "0"})
	if err != nil {
		t.Fatalf("TransformRecord: %v", err)
	}
	if !keep {
		t.Fatal("TransformRecord dropped non-null record")
	}
	if out["s"] != "B" {
		t.Errorf("out[s] = %v, want B (proving step1 ran before step2)", out["s"])
	}

	// Drop convention: trimmed "null" short-circuits before subsequent plugins.
	pDrop := writeWASMFile(t, dir, "drop.wasm", constOutputGuest("  null \n"))
	pFail := writeWASMFile(t, dir, "fail.wasm", failGuest())
	dropChain, err := LoadChain(ctx, []string{p1, pDrop, pFail}, Options{})
	if err != nil {
		t.Fatalf("LoadChain(drop): %v", err)
	}
	t.Cleanup(func() { _ = dropChain.Close(ctx) }) //nolint:errcheck // test teardown

	got, keep, err := dropChain.TransformRecord(ctx, map[string]any{"s": "0"})
	if err != nil {
		t.Fatalf("TransformRecord(drop): %v", err)
	}
	if keep || got != nil {
		t.Errorf("TransformRecord(drop) = (%v, %v), want (nil, false)", got, keep)
	}

	// Empty chain passes through untouched.
	empty, err := LoadChain(ctx, nil, Options{})
	if err != nil {
		t.Fatalf("LoadChain(nil): %v", err)
	}
	t.Cleanup(func() { _ = empty.Close(ctx) }) //nolint:errcheck // test teardown
	rec := map[string]any{"k": "v"}
	pass, keep, err := empty.TransformRecord(ctx, rec)
	if err != nil || !keep || pass["k"] != "v" {
		t.Errorf("empty chain = (%v, %v, %v), want ({k:v}, true, nil)", pass, keep, err)
	}
}

func TestChain_ConcurrentRace(t *testing.T) {
	dir := t.TempDir()
	pEcho := writeWASMFile(t, dir, "echo.wasm", happyGuest(10000))
	pStep := writeWASMFile(t, dir, "step.wasm", replaceAtGuest(6, 0, 'Z'))

	ctx := context.Background()
	chain, err := LoadChain(ctx, []string{pEcho, pStep}, Options{})
	if err != nil {
		t.Fatalf("LoadChain: %v", err)
	}
	t.Cleanup(func() { _ = chain.Close(ctx) }) //nolint:errcheck // test teardown

	const workers = 16
	const iters = 10
	var wg sync.WaitGroup
	errCh := make(chan error, workers*iters)
	for w := range workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := range iters {
				rec := map[string]any{"a": "X", "worker": id, "iter": j}
				out, keep, err := chain.TransformRecord(ctx, rec)
				if err != nil {
					errCh <- err
					return
				}
				if !keep || out["a"] != "Z" || int(out["worker"].(float64)) != id || int(out["iter"].(float64)) != j {
					t.Errorf("worker %d iter %d: unexpected output %+v (keep=%v)", id, j, out, keep)
					return
				}
			}
		}(w)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent TransformRecord error: %v", err)
	}
}
