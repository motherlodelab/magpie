package cli

import (
	"reflect"
	"strings"
	"testing"
	"unicode"

	"github.com/motherlodelab/magpie/api"
)

func snakeCase(name string) string {
	var b strings.Builder
	runes := []rune(name)
	for i, r := range runes {
		if unicode.IsUpper(r) {
			if i > 0 && (unicode.IsLower(runes[i-1]) || (i+1 < len(runes) && unicode.IsLower(runes[i+1]))) {
				b.WriteByte('_')
			}
			b.WriteRune(unicode.ToLower(r))
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// batchOptionsNotOnRequest is the written decision list for the CLI batch
// flags the API does not carry.
var batchOptionsNotOnRequest = map[string]string{
	"File":           "the recipe is the file: urls ride inline",
	"Format":         "the API always answers JSON",
	"Out":            "results are the response body",
	"WASMTransforms": "WASM plugin paths are operator-local (CLI --wasm / config.yaml); HTTP API does not accept filesystem paths",
	"NoWASM":         "CLI-only override for config.yaml wasm_transforms",
}

var batchOptionsRenamed = map[string]string{"AsProfile": "as", "CDP": "cdp_url", "Schema": "schema"}

// TestBatchRequest_CoversBatchOptions: every batchOptions field is an
// api.BatchRequest key or a listed exclusion (plan amendment A4).
func TestBatchRequest_CoversBatchOptions(t *testing.T) {
	t.Parallel()
	req := map[string]bool{}
	rt := reflect.TypeFor[api.BatchRequest]()
	for i := 0; i < rt.NumField(); i++ {
		f := rt.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		req[strings.ToLower(name)] = true
	}
	ot := reflect.TypeFor[batchOptions]()
	for i := 0; i < ot.NumField(); i++ {
		f := ot.Field(i)
		key, renamed := batchOptionsRenamed[f.Name]
		if !renamed {
			key = snakeCase(f.Name)
		}
		if req[key] {
			continue
		}
		if _, listed := batchOptionsNotOnRequest[f.Name]; !listed {
			t.Errorf("batchOptions.%s has no api.BatchRequest key %q and is not excluded — map it or list it", f.Name, key)
		}
	}
	// Vacuity guard: the renamed entries really are the request's keys.
	for _, k := range []string{"as", "cdp_url", "schema", "schema_name", "vertical", "provider", "model"} {
		if !req[k] {
			t.Errorf("api.BatchRequest lacks %q (D-B parity)", k)
		}
	}
}
