package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/motherlodelab/magpie/core"

	"github.com/spf13/cobra"
)

func newPluginCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "plugin",
		Short: "Scaffold and manage WASM transform plugins",
	}
	var lang, dir string
	initCmd := &cobra.Command{
		Use:   "init <name>",
		Short: "Scaffold a new WASM transform plugin (go|rust|js)",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			return runPluginInit(args[0], lang, dir)
		},
	}
	initCmd.Flags().StringVar(&lang, "lang", "go", "guest language: go|rust|js")
	initCmd.Flags().StringVar(&dir, "dir", "", "output directory (default: ./<name>)")
	cmd.AddCommand(initCmd)
	return cmd
}

// resolveWASMTransforms merges config.yaml's wasm_transforms with explicit
// --wasm flags: --no-wasm suppresses config transforms while still honoring
// any explicit --wasm flags passed on the command line.
func resolveWASMTransforms(cfgPaths, flagPaths []string, noWASM bool) []string {
	var out []string
	if !noWASM {
		out = append(out, cfgPaths...)
	}
	out = append(out, flagPaths...)
	return out
}

func coreAPIVersionInt() uint32 {
	var maj, min, pat uint32
	_, _ = fmt.Sscanf(core.CoreAPIVersion, "%d.%d.%d", &maj, &min, &pat) //nolint:errcheck // CoreAPIVersion is a valid semver constant
	return maj*10000 + min*100 + pat
}

func validPluginName(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	for _, r := range name {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_'
		if !ok {
			return false
		}
	}
	return true
}

func runPluginInit(name, lang, dir string) error {
	if !validPluginName(name) {
		return fail(2, "plugin init: invalid name %q (use letters, digits, '-' or '_')", name)
	}
	lang = strings.ToLower(strings.TrimSpace(lang))
	if lang == "" {
		lang = "go"
	}
	var files map[string]string
	ver := coreAPIVersionInt()
	switch lang {
	case "go":
		files = goPluginScaffold(name, ver)
	case "rust":
		files = rustPluginScaffold(name, ver)
	case "js":
		files = jsPluginScaffold(name, ver)
	default:
		return fail(2, "plugin init: --lang %q must be go|rust|js", lang)
	}
	target := dir
	if target == "" {
		target = name
	}
	if entries, err := os.ReadDir(target); err == nil && len(entries) > 0 {
		return fail(2, "plugin init: target directory %s is not empty", target)
	}
	for rel, content := range files {
		full := filepath.Join(target, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return fmt.Errorf("plugin init: mkdir %s: %w", filepath.Dir(full), err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			return fmt.Errorf("plugin init: write %s: %w", full, err)
		}
	}
	fmt.Printf("scaffolded %s WASM plugin %q in %s\n", lang, name, target)
	return nil
}

func goPluginScaffold(name string, apiVer uint32) map[string]string {
	goMod := fmt.Sprintf("module %s\n\ngo 1.24\n", name)
	mainGo := fmt.Sprintf(`package main

import (
	"encoding/json"
	"unsafe"
)

//go:wasmimport magpie magpie_log
func magpieLog(level, ptr, length uint32)

//go:wasmimport magpie magpie_get_input
func magpieGetInput() uint64

//go:wasmimport magpie magpie_set_output
func magpieSetOutput(ptr, length uint32)

//go:wasmimport magpie magpie_config_get
func magpieConfigGet(kptr, klen uint32) uint64

var allocs [][]byte

//go:wasmexport magpie_api_version
func magpieAPIVersion() uint32 { return %d }

//go:wasmexport magpie_alloc
func magpieAlloc(size uint32) uint32 {
	if size == 0 {
		return 0
	}
	b := make([]byte, size)
	allocs = append(allocs, b)
	return uint32(uintptr(unsafe.Pointer(&b[0])))
}

func unpack(v uint64) []byte {
	ptr, length := uint32(v>>32), uint32(v)
	if ptr == 0 || length == 0 {
		return nil
	}
	return unsafe.Slice((*byte)(unsafe.Pointer(uintptr(ptr))), length)
}

//go:wasmexport run
func run() uint32 {
	var rec map[string]any
	if err := json.Unmarshal(unpack(magpieGetInput()), &rec); err != nil {
		return 1
	}
	// Transform rec in place, or output []byte("null") to drop the record.
	out, err := json.Marshal(rec)
	if err != nil {
		return 2
	}
	magpieSetOutput(uint32(uintptr(unsafe.Pointer(&out[0]))), uint32(len(out)))
	return 0
}

func main() {}
`, apiVer)
	readme := fmt.Sprintf(`# %s (Magpie WASM Transform — Go)

Implements the Magpie single-i64 WASI reactor ABI (`+"`magpie_api_version`"+` = %d).

## Build

Requires Go 1.24+ (no TinyGo required):

`+"```sh"+`
GOOS=wasip1 GOARCH=wasm go build -buildmode=c-shared -o %s.wasm .
`+"```"+`

## Run

`+"```sh"+`
magpie scrape https://example.com --schema product.yaml --wasm ./%s.wasm
magpie crawl https://example.com --schema product.yaml --wasm ./%s.wasm
`+"```"+`
`, name, apiVer, name, name, name)
	return map[string]string{
		"go.mod":    goMod,
		"main.go":   mainGo,
		"README.md": readme,
	}
}

func rustPluginScaffold(name string, apiVer uint32) map[string]string {
	crate := strings.ReplaceAll(name, "-", "_")
	cargo := fmt.Sprintf(`[package]
name = %q
version = "0.1.0"
edition = "2021"

[lib]
crate-type = ["cdylib"]
`, crate)
	libRS := fmt.Sprintf(`use std::alloc::{alloc, Layout};
use std::slice;

#[link(wasm_import_module = "magpie")]
extern "C" {
    fn magpie_log(level: u32, ptr: u32, len: u32);
    fn magpie_get_input() -> u64;
    fn magpie_set_output(ptr: u32, len: u32);
    fn magpie_config_get(kptr: u32, klen: u32) -> u64;
}

#[no_mangle]
pub extern "C" fn magpie_api_version() -> u32 {
    %d
}

#[no_mangle]
pub extern "C" fn magpie_alloc(size: u32) -> u32 {
    if size == 0 {
        return 0;
    }
    let layout = Layout::from_size_align(size as usize, 1).unwrap();
    unsafe { alloc(layout) as u32 }
}

fn unpack(v: u64) -> &'static [u8] {
    let ptr = (v >> 32) as usize;
    let len = (v & 0xffff_ffff) as usize;
    if ptr == 0 || len == 0 {
        return &[];
    }
    unsafe { slice::from_raw_parts(ptr as *const u8, len) }
}

#[no_mangle]
pub extern "C" fn run() -> u32 {
    let input = unpack(unsafe { magpie_get_input() });
    // Transform input JSON bytes here, or output b"null" to drop the record.
    let _ = (magpie_log, magpie_config_get);
    unsafe {
        magpie_set_output(input.as_ptr() as u32, input.len() as u32);
    }
    0
}
`, apiVer)
	readme := fmt.Sprintf(`# %s (Magpie WASM Transform — Rust)

Implements the Magpie single-i64 WASI reactor ABI (`+"`magpie_api_version`"+` = %d).

## Build

`+"```sh"+`
rustup target add wasm32-wasip1
cargo build --target wasm32-wasip1 --release
`+"```"+`

## Run

`+"```sh"+`
magpie crawl https://example.com --schema product.yaml --wasm target/wasm32-wasip1/release/%s.wasm
`+"```"+`
`, name, apiVer, crate)
	return map[string]string{
		"Cargo.toml": cargo,
		"src/lib.rs": libRS,
		"README.md":  readme,
	}
}

func jsPluginScaffold(name string, apiVer uint32) map[string]string {
	pkgJSON := fmt.Sprintf(`{
  "name": %q,
  "version": "0.1.0",
  "private": true,
  "scripts": {
    "build": "asc assembly/index.ts --outFile %s.wasm --optimize --runtime stub"
  },
  "devDependencies": {
    "assemblyscript": "^0.27.0"
  }
}
`, name, name)
	indexTS := fmt.Sprintf(`// Magpie WASM transform (AssemblyScript — single-i64 host ABI).

@external("magpie", "magpie_log")
declare function magpie_log(level: u32, ptr: u32, len: u32): void;

@external("magpie", "magpie_get_input")
declare function magpie_get_input(): u64;

@external("magpie", "magpie_set_output")
declare function magpie_set_output(ptr: u32, len: u32): void;

@external("magpie", "magpie_config_get")
declare function magpie_config_get(kptr: u32, klen: u32): u64;

export function magpie_api_version(): u32 {
  return %d;
}

export function magpie_alloc(size: u32): u32 {
  if (size == 0) {
    return 0;
  }
  return <u32>heap.alloc(<usize>size);
}

export function run(): i32 {
  const packed: u64 = magpie_get_input();
  const ptr: u32 = <u32>(packed >> 32);
  const len: u32 = <u32>(packed & 0xffffffff);
  if (ptr == 0 || len == 0) {
    return 1;
  }
  // Transform the UTF-8 JSON bytes at [ptr, ptr+len) here, or pass the UTF-8
  // bytes for "null" to magpie_set_output to drop the record.
  magpie_set_output(ptr, len);
  return 0;
}
`, apiVer)
	readme := fmt.Sprintf(`# %s (Magpie WASM Transform — AssemblyScript)

Implements the Magpie single-i64 host ABI (`+"`magpie_api_version`"+` = %d).

## Host ABI

Imports from module `+"`magpie`"+`:
- `+"`magpie_log(level: u32, ptr: u32, len: u32)`"+`
- `+"`magpie_get_input() -> u64`"+` (upper 32 bits = ptr, lower 32 bits = len)
- `+"`magpie_set_output(ptr: u32, len: u32)`"+`
- `+"`magpie_config_get(kptr: u32, klen: u32) -> u64`"+`

Exports:
- `+"`magpie_api_version() -> u32`"+` (%d)
- `+"`magpie_alloc(size: u32) -> u32`"+`
- `+"`run() -> i32`"+` (0 = ok; return JSON `+"`null`"+` via `+"`magpie_set_output`"+` to drop)

## Build

Requires Node.js 18+ and AssemblyScript (`+"`asc`"+`):

`+"```sh"+`
npm install
npm run build
`+"```"+`

## Run

`+"```sh"+`
magpie scrape https://example.com --schema product.yaml --wasm ./%s.wasm
magpie crawl https://example.com --schema product.yaml --wasm ./%s.wasm
`+"```"+`
`, name, apiVer, apiVer, name, name)
	return map[string]string{
		"package.json":      pkgJSON,
		"assembly/index.ts": indexTS,
		"README.md":         readme,
	}
}
