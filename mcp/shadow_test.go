package mcp

// The In structs with a hand-written UnmarshalJSON decode through a
// shadow struct in coerce.go (so flex errors name the param). A field
// declared on an In without its shadow entry is silently dropped: review
// of PR #78 found Browser and Headers on ScrapeIn and PathPrefix,
// Include, Exclude and Browser on CrawlIn — all advertised in the tools'
// input schemas, all wired in the handlers, all never decoded. This test
// makes that class of bug fail by field name.

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

var shadowIns = []struct {
	name string
	zero func() any // a fresh *XIn
}{
	{"ScrapeIn", func() any { return &ScrapeIn{} }},
	{"CrawlIn", func() any { return &CrawlIn{} }},
	{"ExtractIn", func() any { return &ExtractIn{} }},
	{"BatchIn", func() any { return &BatchIn{} }},
	{"SummarizeIn", func() any { return &SummarizeIn{} }},
	{"ResearchIn", func() any { return &ResearchIn{} }},
	{"ArchiveSearchIn", func() any { return &ArchiveSearchIn{} }},
	{"SearchIn", func() any { return &SearchIn{} }},
}

// sampleFor returns a non-zero value of typ, keyed by the field name so
// a swap between two fields of the same type is detected too.
func sampleFor(t *testing.T, typ reflect.Type, field string) reflect.Value {
	t.Helper()
	switch typ {
	case reflect.TypeFor[string]():
		return reflect.ValueOf("v-" + field)
	case reflect.TypeFor[FlexMap]():
		return reflect.ValueOf(FlexMap{"k": "v-" + field})
	case reflect.TypeFor[*FlexBool]():
		b := FlexBool(true)
		return reflect.ValueOf(&b)
	case reflect.TypeFor[FlexBool]():
		return reflect.ValueOf(FlexBool(true))
	case reflect.TypeFor[FlexInt]():
		return reflect.ValueOf(FlexInt(7))
	case reflect.TypeFor[float64]():
		return reflect.ValueOf(1.25)
	case reflect.TypeFor[StringList]():
		return reflect.ValueOf(StringList{"a-" + field, "b"})
	}
	t.Fatalf("%s: no sample for field type %s — extend sampleFor", field, typ)
	return reflect.Value{}
}

func TestIn_ShadowDecodesEveryField(t *testing.T) {
	t.Parallel()
	for _, si := range shadowIns {
		si := si
		t.Run(si.name, func(t *testing.T) {
			t.Parallel()
			typ := reflect.TypeOf(si.zero()).Elem()
			full := reflect.New(typ)
			type field struct {
				index int
				name  string
				tag   string
			}
			var fields []field
			for i := 0; i < typ.NumField(); i++ {
				f := typ.Field(i)
				if !f.IsExported() {
					continue
				}
				tag, _, _ := strings.Cut(f.Tag.Get("json"), ",")
				if tag == "-" {
					continue
				}
				if tag == "" {
					t.Fatalf("%s.%s has no json name; the shadow keys on it", si.name, f.Name)
				}
				full.Elem().Field(i).Set(sampleFor(t, f.Type, f.Name))
				fields = append(fields, field{i, f.Name, tag})
			}
			raw, err := json.Marshal(full.Interface())
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			// Every field must actually be on the wire, or the round trip
			// below proves nothing for it.
			var wire map[string]json.RawMessage
			if err := json.Unmarshal(raw, &wire); err != nil {
				t.Fatalf("wire: %v", err)
			}
			for _, f := range fields {
				if _, ok := wire[f.tag]; !ok {
					t.Fatalf("%s.%s (json %q) never reached the wire; the sample must be non-zero", si.name, f.name, f.tag)
				}
			}
			got := si.zero()
			if err := json.Unmarshal(raw, got); err != nil {
				t.Fatalf("decode through the shadow: %v", err)
			}
			gotV := reflect.ValueOf(got).Elem()
			for _, f := range fields {
				want, have := full.Elem().Field(f.index).Interface(), gotV.Field(f.index).Interface()
				if !reflect.DeepEqual(want, have) {
					t.Errorf("%s.%s (json %q) was dropped by the hand-written shadow decoder: got %#v, want %#v — add it to the %s shadow in coerce.go", si.name, f.name, f.tag, have, want, si.name)
				}
			}
		})
	}
}
