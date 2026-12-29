package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"unsafe"
)

//go:wasmimport magpie magpie_get_input
func magpieGetInput() uint64

//go:wasmimport magpie magpie_set_output
func magpieSetOutput(ptr, length uint32)

//go:wasmimport magpie magpie_config_get
func magpieConfigGet(kptr, klen uint32) uint64

var allocs [][]byte

//go:wasmexport magpie_api_version
func magpieAPIVersion() uint32 { return 10000 }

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

func getConfig(key string) string {
	kb := []byte(key)
	if len(kb) == 0 {
		return ""
	}
	return string(unpack(magpieConfigGet(uint32(uintptr(unsafe.Pointer(&kb[0]))), uint32(len(kb)))))
}

func parseList(raw string) map[string]struct{} {
	set := map[string]struct{}{}
	for _, part := range strings.Split(raw, ",") {
		if v := strings.ToLower(strings.TrimSpace(part)); v != "" {
			set[v] = struct{}{}
		}
	}
	return set
}

func matchesBlocklist(rec map[string]any, field string, blocked map[string]struct{}) bool {
	if len(blocked) == 0 {
		return false
	}
	if field != "" {
		v, ok := rec[field]
		if !ok || v == nil {
			return false
		}
		_, hit := blocked[strings.ToLower(strings.TrimSpace(fmt.Sprintf("%v", v)))]
		return hit
	}
	for _, v := range rec {
		if s, ok := v.(string); ok {
			if _, hit := blocked[strings.ToLower(strings.TrimSpace(s))]; hit {
				return true
			}
		}
	}
	return false
}

//go:wasmexport run
func run() uint32 {
	in := unpack(magpieGetInput())
	var rec map[string]any
	if err := json.Unmarshal(in, &rec); err != nil {
		return 1
	}
	field := strings.TrimSpace(getConfig("field"))
	blocked := parseList(getConfig("blocklist"))
	if matchesBlocklist(rec, field, blocked) {
		out := []byte("null")
		magpieSetOutput(uint32(uintptr(unsafe.Pointer(&out[0]))), uint32(len(out)))
		return 0
	}
	out, err := json.Marshal(rec)
	if err != nil {
		return 2
	}
	magpieSetOutput(uint32(uintptr(unsafe.Pointer(&out[0]))), uint32(len(out)))
	return 0
}

func main() {}
