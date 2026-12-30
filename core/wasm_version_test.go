package core_test

import (
	"testing"

	"github.com/motherlodelab/magpie/core"
	"github.com/motherlodelab/magpie/plugin/wasm"
)

func TestWasmCoreAPIVersionSync(t *testing.T) {
	t.Parallel()
	if wasm.CoreAPIVersion != core.CoreAPIVersion {
		t.Fatalf("wasm.CoreAPIVersion = %q, want core.CoreAPIVersion = %q", wasm.CoreAPIVersion, core.CoreAPIVersion)
	}
}
