// Package wasm sandboxes untrusted .wasm transforms in wazero behind a
// hand-audited 4-function host surface.
//
// ABI contract (guests are built against this, not against Go source):
//
//	host module "magpie" exports:
//	  magpie_log(level:i32, ptr:i32, len:i32)
//	  magpie_get_input() -> i64 = (uint64(ptr)<<32 | uint64(len)), 0 on empty/error
//	    allocates guest memory via magpie_alloc (if exported) or host bump-alloc
//	  magpie_set_output(ptr:i32, len:i32)
//	    host reads guest memory and stores the output
//	  magpie_config_get(kptr:i32, klen:i32) -> i64 = (uint64(ptr)<<32 | uint64(len))
//	    whitelisted keys only; miss returns 0
//	guest exports:
//	  _initialize() (optional; WASI reactor start, e.g. Go -buildmode=c-shared)
//	  magpie_api_version() -> i32 = major*10000+minor*100+patch
//	  magpie_alloc(size:i32) -> i32 (optional; host calls it for get_input/config_get)
//	  run() -> i32 (0 = ok, else error)
//
// Return values use a single packed i64 so standard Go (GOOS=wasip1
// GOARCH=wasm go build -buildmode=c-shared), TinyGo, and Rust guests all
// work without multi-value wasmimport support.
package wasm

import (
	"context"
	"fmt"
	"io"
	"maps"
	"math"
	"reflect"
	"sync"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
)

// Defaults: 128 pages = 8 MiB addressable per instance, 10s per call.
const (
	// CoreAPIVersion is the expected guest ABI semver major/minor/patch.
	// Kept in sync with core.CoreAPIVersion (verified by core/wasm_version_test.go)
	// so plugin/wasm remains a strict leaf package with zero magpie imports.
	CoreAPIVersion        = "1.0.0"
	DefaultMaxMemoryPages = 128
	DefaultTimeout        = 10 * time.Second
	// maxHostAlloc caps host-side allocation per call (4 MiB). It is an
	// independent floor below the runtime page limit: both are always active.
	maxHostAlloc  = 4 << 20
	maxLogEntries = 256
	maxLogBytes   = 64 << 10
)

// Options configures a Runner's sandbox bounds and read-only guest config.
type Options struct {
	Config         map[string]string
	MaxMemoryPages uint32
	Timeout        time.Duration
}

// Runner compiles a guest once and instantiates it fresh per Transform
// (spec §7 isolation). Compile once (shared, safe for concurrent
// instantiation); fresh instance per call.
type Runner struct {
	compiled wazero.CompiledModule
	runtime  wazero.Runtime
	config   map[string]string
	maxPages uint32
	timeout  time.Duration
	mu       sync.Mutex // serializes per-call host-module state
	lastLogs []LogEntry
}

// LogEntry is one guest magpie_log call.
type LogEntry struct {
	Level   uint32
	Message string
}

// NewRunner compiles wasmBytes with default sandbox limits and enforces the
// version gate: the guest must export magpie_api_version ("not a magpie
// plugin" otherwise) and its major must match CoreAPIVersion.
func NewRunner(ctx context.Context, wasmBytes []byte) (*Runner, error) {
	return NewRunnerWithOptions(ctx, wasmBytes, Options{})
}

// NewRunnerWithOptions compiles wasmBytes with explicit sandbox and config
// options, enforcing the magpie_api_version gate.
func NewRunnerWithOptions(ctx context.Context, wasmBytes []byte, opts Options) (*Runner, error) {
	return newRunnerWithConfig(ctx, wasmBytes, opts.Config, opts.MaxMemoryPages, opts.Timeout)
}

func newRunnerWithConfig(ctx context.Context, wasmBytes []byte, config map[string]string, maxPages uint32, timeout time.Duration) (*Runner, error) {
	if maxPages == 0 {
		maxPages = DefaultMaxMemoryPages
	}
	if timeout == 0 {
		timeout = DefaultTimeout
	}
	// Both bounds active: the runtime page limit plus the allocator cap
	// in writeGuest (an independent floor when guests grow memory themselves).
	// WithCloseOnContextDone enables loop-backedge cancellation so spinning
	// guests terminate promptly on timeout or context cancellation.
	r := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfig().
		WithMemoryLimitPages(maxPages).
		WithCloseOnContextDone(true))
	// WASI is link-only: instantiate with no dir preopens, empty env, and
	// stdout/stderr discarded. Go wasip1/TinyGo/Rust guests import
	// wasi_snapshot_preview1 unconditionally, so refusing WASI would brick
	// the guest ecosystem; with zero preopened FDs the filesystem and
	// sockets stay unreachable (path_open/sock_send return nonzero errno).
	wasi_snapshot_preview1.MustInstantiate(ctx, r)
	compiled, err := r.CompileModule(ctx, wasmBytes)
	if err != nil {
		_ = r.Close(context.WithoutCancel(ctx)) //nolint:errcheck // compile failed; teardown unactionable
		return nil, fmt.Errorf("wasm: compile: %w", err)
	}
	rn := &Runner{compiled: compiled, runtime: r, config: maps.Clone(config), maxPages: maxPages, timeout: timeout}
	ver, err := rn.apiVersion(ctx)
	if err != nil {
		_ = r.Close(context.WithoutCancel(ctx)) //nolint:errcheck // gate failed; teardown unactionable
		return nil, err
	}
	if ver/10000 != coreMajor() {
		_ = r.Close(context.WithoutCancel(ctx)) //nolint:errcheck // gate failed; teardown unactionable
		return nil, fmt.Errorf("wasm: api version %d incompatible with core %s (major mismatch)", ver, CoreAPIVersion)
	}
	return rn, nil
}

func coreMajor() uint32 {
	var maj uint32
	_, _ = fmt.Sscanf(CoreAPIVersion, "%d.", &maj) //nolint:errcheck // CoreAPIVersion is a const; unparsable means gate rejects loudly below
	return maj
}

func moduleConfig() wazero.ModuleConfig {
	return wazero.NewModuleConfig().
		WithName("").
		WithStartFunctions("_initialize").
		WithStdin(emptyReader{}).
		WithStdout(io.Discard).
		WithStderr(io.Discard)
}

// Close releases the runtime and compiled module.
func (r *Runner) Close(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.runtime.Close(ctx) //nolint:wrapcheck // teardown passthrough
}

// callState holds one Transform's host-side state. The host module is
// instantiated per call with closures over it, so concurrent Transforms
// never share memory views (serialized by mu at instantiate time).
type callState struct {
	input    []byte
	output   []byte
	hasOut   bool
	logs     []LogEntry
	logBytes int
	config   map[string]string
	alloc    uint32 // allocated bytes this call (independent floor)
	next     uint32 // next free guest address for host bump writes
	inAlloc  bool   // re-entrancy guard around guest magpie_alloc
}

// Transform runs the guest's run() against input and returns what the guest
// stored via magpie_set_output. run returning 0 without set_output is a
// guest bug and errors loudly.
func (r *Runner) Transform(ctx context.Context, input []byte) ([]byte, error) {
	// Fail fast on an already-dead context: without this, a microsecond
	// guest can run to success before the runtime notices cancellation,
	// making canceled-context behavior a coin flip.
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("wasm: transform: %w", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	st := &callState{input: input, config: r.config}
	host, err := r.instantiateHost(ctx, st)
	if err != nil {
		return nil, err
	}
	defer func() { _ = host.Close(context.WithoutCancel(ctx)) }() //nolint:errcheck // per-call teardown; failure unactionable

	callCtx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()

	mod, err := r.runtime.InstantiateModule(callCtx, r.compiled, moduleConfig())
	if err != nil {
		return nil, fmt.Errorf("wasm: instantiate: %w", err)
	}
	defer func() { _ = mod.Close(context.WithoutCancel(ctx)) }() //nolint:errcheck // per-call teardown

	runFn := mod.ExportedFunction("run")
	if runFn == nil {
		return nil, fmt.Errorf("wasm: not a magpie plugin (missing run export)")
	}
	results, err := runFn.Call(callCtx)
	if err != nil {
		return nil, fmt.Errorf("wasm: run: %w", err)
	}
	code := uint32(0)
	if len(results) > 0 {
		code = uint32(results[0])
	}
	if code != 0 {
		return nil, fmt.Errorf("wasm: run returned %d", code)
	}
	if !st.hasOut {
		return nil, fmt.Errorf("wasm: run returned 0 without set_output")
	}
	r.lastLogs = append([]LogEntry(nil), st.logs...)
	return st.output, nil
}

// LastLogs returns the guest log lines captured by the most recent
// Transform (test observability; production discards them).
func (r *Runner) LastLogs() []LogEntry {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]LogEntry(nil), r.lastLogs...)
}

func (r *Runner) apiVersion(ctx context.Context) (uint32, error) {
	initCtx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()

	st := &callState{}
	host, err := r.instantiateHost(initCtx, st)
	if err != nil {
		return 0, err
	}
	defer func() { _ = host.Close(context.WithoutCancel(ctx)) }() //nolint:errcheck // gate teardown
	mod, err := r.runtime.InstantiateModule(initCtx, r.compiled, moduleConfig())
	if err != nil {
		// Missing host/WASI imports surface here as instantiation failure.
		return 0, fmt.Errorf("wasm: not a magpie plugin: %w", err)
	}
	defer func() { _ = mod.Close(context.WithoutCancel(ctx)) }() //nolint:errcheck // gate teardown
	fn := mod.ExportedFunction("magpie_api_version")
	if fn == nil {
		return 0, fmt.Errorf("wasm: not a magpie plugin (missing magpie_api_version export)")
	}
	results, err := fn.Call(initCtx)
	if err != nil {
		return 0, fmt.Errorf("wasm: api version: %w", err)
	}
	if len(results) == 0 {
		return 0, fmt.Errorf("wasm: not a magpie plugin (api version returned nothing)")
	}
	return uint32(results[0]), nil
}

func (r *Runner) instantiateHost(ctx context.Context, st *callState) (api.Module, error) {
	b := r.runtime.NewHostModuleBuilder("magpie")
	b.NewFunctionBuilder().
		WithFunc(func(_ context.Context, mod api.Module, level, ptr, length uint32) {
			if len(st.logs) >= maxLogEntries || st.logBytes >= maxLogBytes {
				return
			}
			remaining := maxLogBytes - st.logBytes
			readLen := length
			if uint64(readLen) > uint64(remaining) {
				readLen = uint32(remaining)
			}
			msg := readGuest(mod, ptr, readLen)
			st.logBytes += len(msg)
			st.logs = append(st.logs, LogEntry{Level: level, Message: string(msg)})
		}).
		Export("magpie_log")
	b.NewFunctionBuilder().
		WithFunc(func(ctx context.Context, mod api.Module) uint64 {
			return writeGuestPacked(ctx, mod, st, st.input)
		}).
		Export("magpie_get_input")
	b.NewFunctionBuilder().
		WithFunc(func(_ context.Context, mod api.Module, ptr, length uint32) {
			buf := readGuest(mod, ptr, length)
			if length > 0 && buf == nil {
				return
			}
			st.output, st.hasOut = buf, true
		}).
		Export("magpie_set_output")
	b.NewFunctionBuilder().
		WithFunc(func(ctx context.Context, mod api.Module, kptr, klen uint32) uint64 {
			key := readGuest(mod, kptr, klen)
			if klen > 0 && key == nil {
				return 0
			}
			val, ok := st.config[string(key)]
			if !ok {
				return 0
			}
			return writeGuestPacked(ctx, mod, st, []byte(val))
		}).
		Export("magpie_config_get")
	return b.Instantiate(ctx)
}

func packPtrLen(ptr, length uint32) uint64 {
	return uint64(ptr)<<32 | uint64(length)
}

// guestMemory returns mod's linear memory or nil if the guest defines none.
// wazero's (*ModuleInstance).Memory returns a typed-nil *MemoryInstance
// wrapped in api.Memory when a module has no memory section, which defeats
// a plain mem == nil check.
func guestMemory(mod api.Module) api.Memory {
	if mod == nil {
		return nil
	}
	mem := mod.Memory()
	if mem == nil {
		return nil
	}
	if v := reflect.ValueOf(mem); v.Kind() == reflect.Pointer && v.IsNil() {
		return nil
	}
	return mem
}

// readGuest copies [ptr,ptr+len) out of guest memory (nil on OOB or missing
// memory — a hostile guest must never panic the host).
func readGuest(mod api.Module, ptr, length uint32) []byte {
	if length == 0 {
		return []byte{}
	}
	mem := guestMemory(mod)
	if mem == nil {
		return nil
	}
	buf, ok := mem.Read(ptr, length)
	if !ok {
		return nil
	}
	return append([]byte(nil), buf...)
}

// writeGuestPacked allocates len(data) bytes in guest memory (via the
// guest's magpie_alloc export when present, else host bump allocation),
// copies data in, and returns (uint64(ptr)<<32 | uint64(len)), or 0 on
// empty input / cap / OOM / re-entrancy.
func writeGuestPacked(ctx context.Context, mod api.Module, st *callState, data []byte) uint64 {
	if st.inAlloc || len(data) == 0 || len(data) > maxHostAlloc {
		return 0
	}
	n := uint32(len(data))
	if st.alloc > maxHostAlloc-n {
		return 0
	}
	mem := guestMemory(mod)
	if mem == nil {
		return 0
	}
	if allocFn := mod.ExportedFunction("magpie_alloc"); allocFn != nil {
		st.alloc += n
		st.inAlloc = true
		defer func() { st.inAlloc = false }()
		res, err := allocFn.Call(ctx, uint64(n))
		if err != nil || len(res) == 0 {
			return 0
		}
		ptr := uint32(res[0])
		if ptr == 0 || !mem.Write(ptr, data) {
			return 0
		}
		return packPtrLen(ptr, n)
	}
	size := mem.Size()
	if st.next == 0 {
		st.next = size // first host write starts past current memory
	}
	if n > math.MaxUint32-st.next {
		return 0
	}
	end := st.next + n
	for end > mem.Size() {
		if _, ok := mem.Grow(1); !ok {
			return 0
		}
	}
	if !mem.Write(st.next, data) {
		return 0
	}
	addr := st.next
	st.next = end
	st.alloc += n
	return packPtrLen(addr, n)
}

type emptyReader struct{}

func (emptyReader) Read([]byte) (int, error) { return 0, io.EOF }
