package wasm

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// --- minimal wasm assembler: no guest toolchain ---

func uleb(v uint32) []byte {
	var out []byte
	for {
		b := byte(v & 0x7f)
		v >>= 7
		if v == 0 {
			return append(out, b)
		}
		out = append(out, b|0x80)
	}
}

func sleb(v int64) []byte {
	var out []byte
	for {
		b := byte(v & 0x7f)
		v >>= 7
		sign := b&0x40 != 0
		if (v == 0 && !sign) || (v == -1 && sign) {
			return append(out, b)
		}
		out = append(out, b|0x80)
	}
}

func vec(parts ...[]byte) []byte {
	out := uleb(uint32(len(parts)))
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func bstr(s string) []byte {
	b := []byte(s)
	return append(uleb(uint32(len(b))), b...)
}

func sect(id byte, body []byte) []byte {
	out := []byte{id}
	return append(append(out, uleb(uint32(len(body)))...), body...)
}

const (
	i32 = 0x7f
	i64 = 0x7e
)

func functype(params, results []byte) []byte {
	out := []byte{0x60, byte(len(params))}
	out = append(out, params...)
	out = append(out, byte(len(results)))
	return append(out, results...)
}

type imp struct {
	mod, name string
	kind      byte
	sig       uint32 // func type idx (kind 0)
}

type exp struct {
	name string
	kind byte
	idx  uint32
}

type seg struct {
	off  uint32
	data []byte
}

// encodeModule assembles magic+version+type/import/function/memory/export/code/data.
func encodeModule(types [][]byte, imps []imp, ftypes []uint32, bodies [][]byte, exps []exp, memMin uint32, segs []seg) []byte {
	return encodeModuleOpts(types, imps, ftypes, bodies, exps, true, memMin, segs)
}

func encodeModuleNoMem(types [][]byte, imps []imp, ftypes []uint32, bodies [][]byte, exps []exp) []byte {
	return encodeModuleOpts(types, imps, ftypes, bodies, exps, false, 0, nil)
}

func encodeModuleOpts(types [][]byte, imps []imp, ftypes []uint32, bodies [][]byte, exps []exp, withMem bool, memMin uint32, segs []seg) []byte {
	out := []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00}
	tparts := append([][]byte{}, types...)
	out = append(out, sect(1, vec(tparts...))...)
	var iparts [][]byte
	for _, im := range imps {
		e := append(bstr(im.mod), bstr(im.name)...)
		e = append(e, im.kind)
		e = append(e, uleb(im.sig)...)
		iparts = append(iparts, e)
	}
	out = append(out, sect(2, vec(iparts...))...)
	var fparts [][]byte
	for _, ft := range ftypes {
		fparts = append(fparts, uleb(ft))
	}
	out = append(out, sect(3, vec(fparts...))...)
	if withMem {
		// one memory, min pages
		out = append(out, sect(5, vec(append([]byte{0x00}, uleb(memMin)...)))...)
	}
	var eparts [][]byte
	for _, e := range exps {
		eparts = append(eparts, append(append(bstr(e.name), e.kind), uleb(e.idx)...))
	}
	out = append(out, sect(7, vec(eparts...))...)
	var cparts [][]byte
	for _, b := range bodies {
		cparts = append(cparts, append(uleb(uint32(len(b))), b...))
	}
	out = append(out, sect(10, vec(cparts...))...)
	if len(segs) > 0 {
		var dparts [][]byte
		for _, s := range segs {
			expr := append([]byte{0x41}, sleb(int64(s.off))...)
			expr = append(expr, 0x0b)
			dparts = append(dparts, append(append([]byte{0x00}, expr...), append(uleb(uint32(len(s.data))), s.data...)...))
		}
		out = append(out, sect(11, vec(dparts...))...)
	}
	return out
}

// instr helpers
func i32c(n int32) []byte  { return append([]byte{0x41}, sleb(int64(n))...) }
func i64c(n int64) []byte  { return append([]byte{0x42}, sleb(n)...) }
func call(i uint32) []byte { return append([]byte{0x10}, uleb(i)...) }
func i32load(off uint32) []byte {
	return append(append([]byte{0x28}, uleb(2)...), uleb(off)...)
}

var (
	drop       = []byte{0x1a}
	end        = []byte{0x0b}
	none       = []byte{0x00} // empty locals vec
	oneI64Loc  = []byte{0x01, 0x01, i64}
	localTee0  = []byte{0x22, 0x00}
	localGet0  = []byte{0x20, 0x00}
	i64ShrU    = []byte{0x88}
	i32WrapI64 = []byte{0xa7}
)

// unpackI64ToPtrLen unpacks an i64 on the stack (upper32=ptr, lower32=len)
// into two i32 values (ptr, len) using local 0 (i64).
func unpackI64ToPtrLen() [][]byte {
	return [][]byte{
		localTee0, i64c(32), i64ShrU, i32WrapI64,
		localGet0, i32WrapI64,
	}
}

func body(locals []byte, instrs ...[]byte) []byte {
	out := append([]byte{}, locals...)
	for _, in := range instrs {
		out = append(out, in...)
	}
	return append(out, end...)
}

// host import types (shared by every fixture)
var (
	tVoidI32  = functype(nil, []byte{i32})              // version/run
	tLog      = functype([]byte{i32, i32, i32}, nil)    // log
	tGetInput = functype(nil, []byte{i64})              // get_input -> packed (ptr<<32)|len
	tSetOut   = functype([]byte{i32, i32}, nil)         // set_output
	tCfgGet   = functype([]byte{i32, i32}, []byte{i64}) // config_get -> packed (ptr<<32)|len
	tEnvSizes = functype([]byte{i32, i32}, []byte{i32}) // environ_sizes_get
	tSockSend = functype([]byte{i32, i32, i32, i32, i32}, []byte{i32})
	tPathOpen = functype([]byte{i32, i32, i32, i32, i32, i64, i64, i32, i32}, []byte{i32})
)

// happyGuest echoes its input via get_input/set_output and logs once.
// ver tunes magpie_api_version (10000 = core 1.0.0).
func happyGuest(ver int32) []byte {
	types := [][]byte{tVoidI32, tLog, tGetInput, tSetOut}
	imps := []imp{
		{"magpie", "magpie_log", 0, 1},
		{"magpie", "magpie_get_input", 0, 2},
		{"magpie", "magpie_set_output", 0, 3},
	}
	instrs := [][]byte{
		i32c(1), i32c(0x2000), i32c(5), call(0), // log(1, "hello")
		call(1), // get_input() -> i64
	}
	instrs = append(instrs, unpackI64ToPtrLen()...)
	instrs = append(instrs, call(2), i32c(0)) // set_output(ptr, len); return 0
	run := body(oneI64Loc, instrs...)
	verf := body(none, i32c(ver))
	return encodeModule(types, imps, []uint32{0, 0}, [][]byte{run, verf},
		[]exp{{"magpie_api_version", 0, 4}, {"run", 0, 3}},
		1, []seg{{0x2000, []byte("hello")}})
}

func newTestRunner(t *testing.T, wasmBytes []byte) *Runner {
	t.Helper()
	r, err := NewRunner(context.Background(), wasmBytes)
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	t.Cleanup(func() { _ = r.Close(context.Background()) }) //nolint:errcheck // test teardown; failure unactionable
	return r
}

func TestWASM_Happy(t *testing.T) {
	r := newTestRunner(t, happyGuest(10000))
	in := []byte(`{"title":"Widget"}`)
	out, err := r.Transform(context.Background(), in)
	if err != nil {
		t.Fatalf("Transform: %v", err)
	}
	if string(out) != string(in) {
		t.Errorf("output = %q, want input echo %q", out, in)
	}
	logs := r.LastLogs()
	if len(logs) != 1 || logs[0].Level != 1 || logs[0].Message != "hello" {
		t.Errorf("logs = %+v, want [{1 hello}]", logs)
	}
}

func TestWASM_VersionGate(t *testing.T) {
	_, err := NewRunner(context.Background(), happyGuest(2*10000))
	if err == nil {
		t.Fatal("NewRunner(major 2) = nil, want version reject")
	}
	if !strings.Contains(err.Error(), "version") {
		t.Errorf("error %q does not mention version", err)
	}
}

func TestWASM_NotAPlugin(t *testing.T) {
	types := [][]byte{tVoidI32, tSetOut}
	imps := []imp{{"magpie", "magpie_set_output", 0, 1}}
	run := body(none, i32c(0x1000), i32c(1), call(0), i32c(0))
	mod := encodeModule(types, imps, []uint32{0}, [][]byte{run},
		[]exp{{"run", 0, 1}}, 1, []seg{{0x1000, []byte("x")}})
	_, err := NewRunner(context.Background(), mod)
	if err == nil {
		t.Fatal("NewRunner(no version export) = nil, want reject")
	}
	if !strings.Contains(err.Error(), "not a magpie plugin") {
		t.Errorf("error %q does not say not a magpie plugin", err)
	}
}

func TestWASM_SockDeny(t *testing.T) {
	types := [][]byte{tVoidI32, tLog, tSetOut, tSockSend}
	imps := []imp{
		{"magpie", "magpie_log", 0, 1},
		{"magpie", "magpie_set_output", 0, 2},
		{"wasi_snapshot_preview1", "sock_send", 0, 3},
	}
	run := body(none,
		i32c(0x1000), i32c(1), call(1), // set_output("x") so run/0 succeeds
		i32c(99), i32c(0), i32c(0), i32c(0), i32c(0x3000), call(2), // sock_send(99,...) -> errno
		i32c(0), i32c(0), call(0), // log(errno, "", "")
		i32c(0),
	)
	ver := body(none, i32c(10000))
	mod := encodeModule(types, imps, []uint32{0, 0}, [][]byte{run, ver},
		[]exp{{"magpie_api_version", 0, 4}, {"run", 0, 3}},
		1, []seg{{0x1000, []byte("x")}})
	r := newTestRunner(t, mod)
	if _, err := r.Transform(context.Background(), []byte("{}")); err != nil {
		t.Fatalf("Transform: %v", err)
	}
	var errno uint32
	found := false
	for _, l := range r.LastLogs() {
		if l.Message == "" {
			errno, found = l.Level, true
		}
	}
	if !found {
		t.Fatalf("no errno log captured: %+v", r.LastLogs())
	}
	if errno == 0 {
		t.Error("sock_send(99) returned errno 0, want nonzero (no socket FDs preopened)")
	}
}

func TestWASM_EnvDeny(t *testing.T) {
	types := [][]byte{tVoidI32, tLog, tSetOut, tEnvSizes}
	imps := []imp{
		{"magpie", "magpie_log", 0, 1},
		{"magpie", "magpie_set_output", 0, 2},
		{"wasi_snapshot_preview1", "environ_sizes_get", 0, 3},
	}
	run := body(none,
		i32c(0x1000), i32c(1), call(1),
		i32c(0x3000), i32c(0x3004), call(2), drop, // environ_sizes_get
		i32c(0x3000), i32load(0), i32c(0), i32c(0), call(0), // log(count)
		i32c(0x3004), i32load(0), i32c(0), i32c(0), call(0), // log(size)
		i32c(0),
	)
	ver := body(none, i32c(10000))
	mod := encodeModule(types, imps, []uint32{0, 0}, [][]byte{run, ver},
		[]exp{{"magpie_api_version", 0, 4}, {"run", 0, 3}},
		1, []seg{{0x1000, []byte("x")}})
	r := newTestRunner(t, mod)
	if _, err := r.Transform(context.Background(), []byte("{}")); err != nil {
		t.Fatalf("Transform: %v", err)
	}
	var levels []uint32
	for _, l := range r.LastLogs() {
		if l.Message == "" {
			levels = append(levels, l.Level)
		}
	}
	if len(levels) != 2 || levels[0] != 0 || levels[1] != 0 {
		t.Errorf("environ (count,size) = %v, want [0 0]", levels)
	}
}

func TestWASM_FSDeny(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim.txt")
	pathBytes := []byte(victim)
	types := [][]byte{tVoidI32, tLog, tSetOut, tPathOpen}
	imps := []imp{
		{"magpie", "magpie_log", 0, 1},
		{"magpie", "magpie_set_output", 0, 2},
		{"wasi_snapshot_preview1", "path_open", 0, 3},
	}
	run := body(none,
		i32c(0x2000), i32c(1), call(1),
		i32c(3), i32c(0), i32c(0x1000), i32c(int32(len(pathBytes))),
		i32c(0), i64c(0), i64c(0), i32c(0), i32c(0x3000), call(2), // path_open -> errno
		i32c(0), i32c(0), call(0), // log(errno)
		i32c(0),
	)
	ver := body(none, i32c(10000))
	mod := encodeModule(types, imps, []uint32{0, 0}, [][]byte{run, ver},
		[]exp{{"magpie_api_version", 0, 4}, {"run", 0, 3}},
		1, []seg{{0x1000, pathBytes}, {0x2000, []byte("x")}})
	r := newTestRunner(t, mod)
	if _, err := r.Transform(context.Background(), []byte("{}")); err != nil {
		t.Fatalf("Transform: %v", err)
	}
	var errno uint32
	found := false
	for _, l := range r.LastLogs() {
		if l.Message == "" {
			errno, found = l.Level, true
		}
	}
	if !found {
		t.Fatalf("no errno log captured: %+v", r.LastLogs())
	}
	if errno == 0 {
		t.Error("path_open returned errno 0, want nonzero (zero preopens)")
	}
	if _, err := os.Stat(victim); !os.IsNotExist(err) {
		t.Errorf("victim file exists or stat odd: %v (guest must not create files)", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read temp dir: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("temp dir has %d stray files, want 0", len(entries))
	}
}

func TestWASM_CanceledCtx(t *testing.T) {
	r := newTestRunner(t, happyGuest(10000))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan error, 1)
	go func() { _, err := r.Transform(ctx, []byte("{}")); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Error("Transform(canceled ctx) = nil, want error")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Transform(canceled ctx) hung")
	}
}

func TestWASM_ConfigGet(t *testing.T) {
	types := [][]byte{tVoidI32, tCfgGet, tSetOut}
	imps := []imp{
		{"magpie", "magpie_config_get", 0, 1},
		{"magpie", "magpie_set_output", 0, 2},
	}
	instrs := [][]byte{
		i32c(0x1000), i32c(3), call(0), // config_get("key") -> i64
	}
	instrs = append(instrs, unpackI64ToPtrLen()...)
	instrs = append(instrs, call(1), i32c(0))
	run := body(oneI64Loc, instrs...)
	ver := body(none, i32c(10000))
	mod := encodeModule(types, imps, []uint32{0, 0}, [][]byte{run, ver},
		[]exp{{"magpie_api_version", 0, 3}, {"run", 0, 2}},
		1, []seg{{0x1000, []byte("key")}})
	r, err := NewRunnerWithOptions(context.Background(), mod, Options{
		Config: map[string]string{"key": "val"},
	})
	if err != nil {
		t.Fatalf("NewRunnerWithOptions: %v", err)
	}
	t.Cleanup(func() { _ = r.Close(context.Background()) }) //nolint:errcheck // test teardown; failure unactionable
	out, err := r.Transform(context.Background(), []byte("{}"))
	if err != nil {
		t.Fatalf("Transform: %v", err)
	}
	if string(out) != "val" {
		t.Errorf("output = %q, want val", out)
	}
}

func TestNewRunnerWithOptions(t *testing.T) {
	if DefaultMaxMemoryPages < 128 {
		t.Errorf("DefaultMaxMemoryPages = %d, want >= 128", DefaultMaxMemoryPages)
	}
	types := [][]byte{tVoidI32, tCfgGet, tSetOut}
	imps := []imp{
		{"magpie", "magpie_config_get", 0, 1},
		{"magpie", "magpie_set_output", 0, 2},
	}
	instrs := [][]byte{
		i32c(0x1000), i32c(3), call(0), // config_get("env") -> i64
	}
	instrs = append(instrs, unpackI64ToPtrLen()...)
	instrs = append(instrs, call(1), i32c(0))
	run := body(oneI64Loc, instrs...)
	ver := body(none, i32c(10000))
	mod := encodeModule(types, imps, []uint32{0, 0}, [][]byte{run, ver},
		[]exp{{"magpie_api_version", 0, 3}, {"run", 0, 2}},
		1, []seg{{0x1000, []byte("env")}})

	cfg := map[string]string{"env": "prod"}
	r, err := NewRunnerWithOptions(context.Background(), mod, Options{
		Config:         cfg,
		MaxMemoryPages: 128,
		Timeout:        5 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewRunnerWithOptions: %v", err)
	}
	t.Cleanup(func() { _ = r.Close(context.Background()) }) //nolint:errcheck // test teardown

	// Mutating caller's config map after construction must not affect Runner.
	cfg["env"] = "mutated"

	out, err := r.Transform(context.Background(), []byte("{}"))
	if err != nil {
		t.Fatalf("Transform: %v", err)
	}
	if string(out) != "prod" {
		t.Errorf("output = %q, want prod", out)
	}
}

func TestWASM_GoStdlibReactor(t *testing.T) {
	dir := t.TempDir()
	goMod := "module testguest\n\ngo 1.24\n"
	mainGo := `package main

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
func magpieAPIVersion() uint32 {
	return 10000
}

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
	ptr := uint32(v >> 32)
	length := uint32(v)
	if ptr == 0 || length == 0 {
		return nil
	}
	return unsafe.Slice((*byte)(unsafe.Pointer(uintptr(ptr))), length)
}

func getConfig(key string) string {
	kb := []byte(key)
	if len(kb) == 0 {
		return ""
	}
	v := magpieConfigGet(uint32(uintptr(unsafe.Pointer(&kb[0]))), uint32(len(kb)))
	return string(unpack(v))
}

//go:wasmexport run
func run() uint32 {
	in := unpack(magpieGetInput())
	var rec map[string]any
	if err := json.Unmarshal(in, &rec); err != nil {
		return 1
	}
	if tag := getConfig("tag"); tag != "" {
		rec["tag"] = tag
	}
	msg := []byte("reactor-ok")
	magpieLog(1, uint32(uintptr(unsafe.Pointer(&msg[0]))), uint32(len(msg)))
	out, err := json.Marshal(rec)
	if err != nil {
		return 2
	}
	magpieSetOutput(uint32(uintptr(unsafe.Pointer(&out[0]))), uint32(len(out)))
	return 0
}

func main() {}
`
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(goMod), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(mainGo), 0o600); err != nil {
		t.Fatal(err)
	}
	wasmPath := filepath.Join(dir, "guest.wasm")
	cmd := exec.Command("go", "build", "-buildmode=c-shared", "-o", wasmPath, ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("compile wasip1 guest: %v\n%s", err, out)
	}
	wasmBytes, err := os.ReadFile(wasmPath)
	if err != nil {
		t.Fatal(err)
	}
	r, err := NewRunnerWithOptions(context.Background(), wasmBytes, Options{
		Config: map[string]string{"tag": "v1"},
	})
	if err != nil {
		t.Fatalf("NewRunnerWithOptions: %v", err)
	}
	t.Cleanup(func() { _ = r.Close(context.Background()) }) //nolint:errcheck // test teardown

	out, err := r.Transform(context.Background(), []byte(`{"name":"magpie"}`))
	if err != nil {
		t.Fatalf("Transform: %v", err)
	}
	if !strings.Contains(string(out), `"tag":"v1"`) || !strings.Contains(string(out), `"name":"magpie"`) {
		t.Errorf("Transform output = %q, want name=magpie and tag=v1", out)
	}
	logs := r.LastLogs()
	if len(logs) != 1 || logs[0].Message != "reactor-ok" {
		t.Errorf("logs = %+v, want [{1 reactor-ok}]", logs)
	}
}

func TestWASM_NoMemoryNoPanic(t *testing.T) {
	types := [][]byte{tVoidI32, tLog, tSetOut, tCfgGet, tGetInput}
	imps := []imp{
		{"magpie", "magpie_log", 0, 1},
		{"magpie", "magpie_set_output", 0, 2},
		{"magpie", "magpie_config_get", 0, 3},
		{"magpie", "magpie_get_input", 0, 4},
	}
	run := body(none,
		i32c(1), i32c(0), i32c(5), call(0), // magpie_log(1, 0, 5)
		i32c(0), i32c(3), call(2), drop, // magpie_config_get(0, 3)
		call(3), drop, // magpie_get_input()
		i32c(0), i32c(4), call(1), // magpie_set_output(0, 4)
		i32c(0),
	)
	ver := body(none, i32c(10000))
	mod := encodeModuleNoMem(types, imps, []uint32{0, 0}, [][]byte{run, ver},
		[]exp{{"magpie_api_version", 0, 5}, {"run", 0, 4}})
	r, err := NewRunnerWithOptions(context.Background(), mod, Options{
		Config: map[string]string{"": "secret"},
	})
	if err != nil {
		t.Fatalf("NewRunnerWithOptions: %v", err)
	}
	t.Cleanup(func() { _ = r.Close(context.Background()) }) //nolint:errcheck // test teardown

	// Must not panic when guest defines/exports no memory. Because set_output
	// had non-zero length with nil memory, it must also reject the output.
	_, err = r.Transform(context.Background(), []byte(`{}`))
	if err == nil {
		t.Fatal("Transform = nil, want error for missing output after nil-memory set_output")
	}
	if !strings.Contains(err.Error(), "without set_output") {
		t.Fatalf("Transform error = %v, want missing-output error (not panic/trap)", err)
	}
}

func TestWASM_ReentrantAlloc(t *testing.T) {
	tI32I32 := functype([]byte{i32}, []byte{i32})
	types := [][]byte{tVoidI32, tGetInput, tSetOut, tI32I32}
	imps := []imp{
		{"magpie", "magpie_get_input", 0, 1},
		{"magpie", "magpie_set_output", 0, 2},
	}
	// func 2: run() -> i32
	run := body(none,
		call(0), drop, // magpie_get_input() -> triggers magpie_alloc
		i32c(0x2000), i32c(2), call(1), // set_output("{}")
		i32c(0),
	)
	// func 3: magpie_api_version() -> i32
	ver := body(none, i32c(10000))
	// func 4: magpie_alloc(size: i32) -> i32 — hostile: re-enters magpie_get_input!
	alloc := body(none,
		call(0), drop, // re-entrant magpie_get_input()
		i32c(0x1000),
	)
	mod := encodeModule(types, imps, []uint32{0, 0, 3}, [][]byte{run, ver, alloc},
		[]exp{{"run", 0, 2}, {"magpie_api_version", 0, 3}, {"magpie_alloc", 0, 4}},
		1, []seg{{0x2000, []byte("{}")}})
	r := newTestRunner(t, mod)
	out, err := r.Transform(context.Background(), []byte(`{"a":1}`))
	if err != nil {
		t.Fatalf("Transform: %v", err)
	}
	if string(out) != "{}" {
		t.Errorf("output = %q, want {}", out)
	}
}

func TestWASM_SpinningRunTimesOut(t *testing.T) {
	types := [][]byte{tVoidI32}
	// infinite loop: loop (void); br 0; end; i32.const 0
	run := body(none, []byte{0x03, 0x40, 0x0c, 0x00, 0x0b}, i32c(0))
	ver := body(none, i32c(10000))
	mod := encodeModule(types, nil, []uint32{0, 0}, [][]byte{run, ver},
		[]exp{{"run", 0, 0}, {"magpie_api_version", 0, 1}}, 1, nil)
	r, err := NewRunnerWithOptions(context.Background(), mod, Options{
		Timeout: 100 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewRunnerWithOptions: %v", err)
	}
	t.Cleanup(func() { _ = r.Close(context.Background()) }) //nolint:errcheck // test teardown

	start := time.Now()
	_, err = r.Transform(context.Background(), []byte(`{}`))
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("Transform(spinning run) = nil, want timeout error")
	}
	if elapsed > 2*time.Second {
		t.Errorf("spinning run took %v, want prompt timeout near 100ms", elapsed)
	}
}

func TestWASM_SpinningInitializeTimesOut(t *testing.T) {
	tVoidVoid := functype(nil, nil)
	types := [][]byte{tVoidI32, tVoidVoid}
	run := body(none, i32c(0))
	ver := body(none, i32c(10000))
	// _initialize() spins forever
	initFn := body(none, []byte{0x03, 0x40, 0x0c, 0x00, 0x0b})
	mod := encodeModule(types, nil, []uint32{0, 0, 1}, [][]byte{run, ver, initFn},
		[]exp{{"run", 0, 0}, {"magpie_api_version", 0, 1}, {"_initialize", 0, 2}}, 1, nil)

	start := time.Now()
	_, err := NewRunnerWithOptions(context.Background(), mod, Options{
		Timeout: 100 * time.Millisecond,
	})
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("NewRunnerWithOptions(spinning _initialize) = nil, want timeout error")
	}
	if elapsed > 2*time.Second {
		t.Errorf("spinning _initialize took %v, want prompt timeout near 100ms", elapsed)
	}
}

func TestWASM_LogCaps(t *testing.T) {
	oneI32Loc := []byte{0x01, 0x01, i32}
	makeLogFlood := func(count int32, msg []byte) []byte {
		types := [][]byte{tVoidI32, tLog, tSetOut}
		imps := []imp{
			{"magpie", "magpie_log", 0, 1},
			{"magpie", "magpie_set_output", 0, 2},
		}
		run := body(oneI32Loc,
			i32c(count), []byte{0x21, 0x00}, // local.set 0
			[]byte{0x03, 0x40}, // loop
			i32c(1), i32c(0x1000), i32c(int32(len(msg))), call(0),
			[]byte{0x20, 0x00}, i32c(1), []byte{0x6b}, []byte{0x22, 0x00}, // local 0 -= 1
			[]byte{0x0d, 0x00}, // br_if 0
			[]byte{0x0b},       // end loop
			i32c(0x4000), i32c(2), call(1),
			i32c(0),
		)
		ver := body(none, i32c(10000))
		return encodeModule(types, imps, []uint32{0, 0}, [][]byte{run, ver},
			[]exp{{"run", 0, 2}, {"magpie_api_version", 0, 3}},
			1, []seg{{0x1000, msg}, {0x4000, []byte("{}")}})
	}

	t.Run("entry cap 256", func(t *testing.T) {
		r := newTestRunner(t, makeLogFlood(400, []byte("hi")))
		if _, err := r.Transform(context.Background(), []byte(`{}`)); err != nil {
			t.Fatalf("Transform: %v", err)
		}
		if got := len(r.LastLogs()); got != 256 {
			t.Errorf("log entries = %d, want capped at 256", got)
		}
	})

	t.Run("byte cap 64 KiB", func(t *testing.T) {
		chunk := []byte(strings.Repeat("a", 4096))
		r := newTestRunner(t, makeLogFlood(40, chunk))
		if _, err := r.Transform(context.Background(), []byte(`{}`)); err != nil {
			t.Fatalf("Transform: %v", err)
		}
		total := 0
		for _, l := range r.LastLogs() {
			total += len(l.Message)
		}
		const wantMaxBytes = 64 << 10
		if total > wantMaxBytes {
			t.Errorf("total logged bytes = %d, want <= %d", total, wantMaxBytes)
		}
		if total != wantMaxBytes {
			t.Errorf("total logged bytes = %d, want exact cap %d", total, wantMaxBytes)
		}
	})
}

func TestWASM_SetOutputOOBRejected(t *testing.T) {
	types := [][]byte{tVoidI32, tSetOut}
	imps := []imp{{"magpie", "magpie_set_output", 0, 1}}
	run := body(none,
		i32c(0x7fff0000), i32c(16), call(0), // OOB read
		i32c(0),
	)
	ver := body(none, i32c(10000))
	mod := encodeModule(types, imps, []uint32{0, 0}, [][]byte{run, ver},
		[]exp{{"run", 0, 1}, {"magpie_api_version", 0, 2}}, 1, nil)
	r := newTestRunner(t, mod)
	_, err := r.Transform(context.Background(), []byte(`{}`))
	if err == nil {
		t.Fatal("Transform(OOB set_output) = nil, want error")
	}
}

func TestWASM_HostCleanupOnCanceledCtx(t *testing.T) {
	// A spinning guest canceled by caller ctx must still clean up the "magpie"
	// host module so subsequent Transform calls on a fresh ctx work cleanly.
	types := [][]byte{tVoidI32, tGetInput, tSetOut}
	imps := []imp{
		{"magpie", "magpie_get_input", 0, 1},
		{"magpie", "magpie_set_output", 0, 2},
	}
	// If input starts with 'S' (0x53), spin forever; else echo input.
	// Use happyGuest for a simpler test: cancel ctx mid-run on spinning guest,
	// or check that after a timeout Transform, a second Transform doesn't fail
	// with "module[magpie] has already been instantiated".
	spin := body(none, []byte{0x03, 0x40, 0x0c, 0x00, 0x0b}, i32c(0))
	ver := body(none, i32c(10000))
	mod := encodeModule(types, imps, []uint32{0, 0}, [][]byte{spin, ver},
		[]exp{{"run", 0, 2}, {"magpie_api_version", 0, 3}}, 1, nil)
	r, err := NewRunnerWithOptions(context.Background(), mod, Options{Timeout: 50 * time.Millisecond})
	if err != nil {
		t.Fatalf("NewRunnerWithOptions: %v", err)
	}
	t.Cleanup(func() { _ = r.Close(context.Background()) }) //nolint:errcheck // test teardown

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, err1 := r.Transform(ctx, []byte(`{}`))
	if err1 == nil {
		t.Fatal("first Transform = nil, want timeout error")
	}
	// Second Transform must NOT fail with "already been instantiated" on "magpie".
	_, err2 := r.Transform(context.Background(), []byte(`{}`))
	if err2 == nil {
		t.Fatal("second Transform = nil, want timeout error")
	}
	if strings.Contains(err2.Error(), "already been instantiated") {
		t.Errorf("second Transform failed due to leaked host module: %v", err2)
	}
}
