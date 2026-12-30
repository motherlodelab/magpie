package wasm

import (
	"context"
	"testing"
	"time"
)

func FuzzWasmCompileAndRun(f *testing.F) {
	// Valid minimal magpie reactor guest (from host_test.go).
	f.Add(happyGuest(10000))
	// Incompatible API major version.
	f.Add(happyGuest(20000))
	// Oversize initial memory declaration exceeding DefaultMaxMemoryPages.
	f.Add(encodeModule(
		[][]byte{tVoidI32},
		nil,
		[]uint32{0},
		[][]byte{body(none, i32c(10000))},
		[]exp{{"magpie_api_version", 0, 0}},
		DefaultMaxMemoryPages+64,
		nil,
	))
	// Empty, invalid magic, truncated headers, truncated section.
	f.Add([]byte{})
	f.Add([]byte("not-a-wasm-module"))
	f.Add([]byte{0x00, 0x61, 0x73, 0x6d})
	f.Add([]byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00})
	f.Add([]byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00, 0x01, 0x10})

	f.Fuzz(func(t *testing.T, wasmBytes []byte) {
		// Cap input size so compile stays fast and memory-bounded.
		if len(wasmBytes) > 256<<10 {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()

		r, err := NewRunnerWithOptions(ctx, wasmBytes, Options{
			MaxMemoryPages: DefaultMaxMemoryPages,
			Timeout:        100 * time.Millisecond,
		})
		if err != nil {
			return
		}
		defer func() { _ = r.Close(context.Background()) }() //nolint:errcheck // fuzz teardown

		if _, err := r.Transform(ctx, []byte(`{"fuzz":true}`)); err != nil {
			return
		}
	})
}
