package main

import (
	"encoding/json"
	"html"
	"regexp"
	"strings"
	"unsafe"
)

//go:wasmimport magpie magpie_get_input
func magpieGetInput() uint64

//go:wasmimport magpie magpie_set_output
func magpieSetOutput(ptr, length uint32)

var (
	allocs     [][]byte
	reListItem = regexp.MustCompile(`(?is)<li\b[^>]*>(.*?)</li>`)
	reHTMLTag  = regexp.MustCompile(`<[^>]+>`)
	reBullet   = regexp.MustCompile(`^\s*[-*•]\s+`)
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

func stripTags(s string) string {
	s = reHTMLTag.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	return strings.TrimSpace(s)
}

func transformString(s string) any {
	if matches := reListItem.FindAllStringSubmatch(s, -1); len(matches) > 0 {
		items := make([]string, 0, len(matches))
		for _, m := range matches {
			if txt := stripTags(m[1]); txt != "" {
				items = append(items, txt)
			}
		}
		return items
	}
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) >= 2 {
		allBullets := true
		items := make([]string, 0, len(lines))
		for _, ln := range lines {
			if strings.TrimSpace(ln) == "" {
				continue
			}
			if !reBullet.MatchString(ln) {
				allBullets = false
				break
			}
			items = append(items, stripTags(reBullet.ReplaceAllString(ln, "")))
		}
		if allBullets && len(items) > 0 {
			return items
		}
	}
	return stripTags(s)
}

func walk(v any) any {
	switch x := v.(type) {
	case string:
		return transformString(x)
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
