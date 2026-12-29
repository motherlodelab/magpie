package main

import (
	"encoding/json"
	"regexp"
	"strings"
	"time"
	"unsafe"
)

//go:wasmimport magpie magpie_get_input
func magpieGetInput() uint64

//go:wasmimport magpie magpie_set_output
func magpieSetOutput(ptr, length uint32)

var (
	allocs      [][]byte
	reSpaces    = regexp.MustCompile(`[ \t]+`)
	rePrice     = regexp.MustCompile(`^(?:[$€£¥]|(?:USD|EUR|GBP|CAD|AUD)\s*)\s*([0-9]{1,3}(?:,[0-9]{3})*(?:\.[0-9]+)?|[0-9]+(?:\.[0-9]+)?)$`)
	dateLayouts = []string{
		time.RFC3339,
		"2006-01-02",
		"2006/01/02",
		"01/02/2006",
		"Jan 2, 2006",
		"January 2, 2006",
		"2 Jan 2006",
		"2 January 2006",
	}
)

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

func normalizeString(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return s
	}
	if !strings.Contains(s, "\n") {
		s = reSpaces.ReplaceAllString(s, " ")
	}
	for _, layout := range dateLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.Format("2006-01-02")
		}
	}
	if m := rePrice.FindStringSubmatch(s); len(m) == 2 {
		return strings.ReplaceAll(m[1], ",", "")
	}
	return s
}

func walk(v any) any {
	switch x := v.(type) {
	case string:
		return normalizeString(x)
	case map[string]any:
		for k, val := range x {
			x[k] = walk(val)
		}
		return x
	case []any:
		for i, val := range x {
			x[i] = walk(val)
		}
		return x
	default:
		return v
	}
}

//go:wasmexport run
func run() uint32 {
	var rec map[string]any
	if err := json.Unmarshal(unpack(magpieGetInput()), &rec); err != nil {
		return 1
	}
	walk(rec)
	out, err := json.Marshal(rec)
	if err != nil {
		return 2
	}
	magpieSetOutput(uint32(uintptr(unsafe.Pointer(&out[0]))), uint32(len(out)))
	return 0
}

func main() {}
