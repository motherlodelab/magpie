package crawl

// --format parquet (H1-T08b, gate H1-G3: parquet-go direct). The column
// types come from the JSON schema the records were validated against —
// the authoritative source — as OPTIONAL leaves so null round-trip; a
// column the schema leaves untyped is a string (stringified). Nested
// values are refused like csv's: flat schemas only.

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"

	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/selector"
	"github.com/parquet-go/parquet-go"
)

var (
	errNested         = errors.New("nested value (flat schemas only)")
	errNotConvertible = errors.New("value does not fit the column type")
)

type parquetKind uint8

const (
	pString parquetKind = iota
	pInt64
	pDouble
	pBool
	pJSON
)

// parquetSchema derives the parquet schema and the per-column kinds from
// the JSON schema's property types, in csvColumns order.
func parquetSchema(sch *extract.Schema) (*parquet.Schema, []parquetKind) {
	cols := csvColumns(sch)
	props := map[string]any{}
	if obj, ok := sch.Raw.(map[string]any); ok {
		props, _ = obj["properties"].(map[string]any)
		if name, isList := selector.ListProperty(sch); isList { // item columns take their types from items.properties
			props, _ = obj["properties"].(map[string]any)[name].(map[string]any)["items"].(map[string]any)["properties"].(map[string]any) //nolint:forcetypeassert // shape proven by ListProperty
		}
	}
	group := parquet.Group{}
	kinds := make([]parquetKind, len(cols))
	for i, c := range cols {
		var node parquet.Node
		kinds[i], node = parquetLeaf(props[c])
		group[c] = parquet.Optional(node)
	}
	return parquet.NewSchema("record", group), kinds
}

// parquetLeaf maps one JSON-schema property to a parquet leaf. A type
// union takes its first non-null member.
func parquetLeaf(prop any) (parquetKind, parquet.Node) {
	typ := ""
	if m, ok := prop.(map[string]any); ok {
		switch t := m["type"].(type) {
		case string:
			typ = t
		case []any:
			for _, u := range t {
				if s, ok := u.(string); ok && s != "null" {
					typ = s
					break
				}
			}
		}
	}
	switch typ {
	case "integer":
		return pInt64, parquet.Leaf(parquet.Int64Type)
	case "number":
		return pDouble, parquet.Leaf(parquet.DoubleType)
	case "boolean":
		return pBool, parquet.Leaf(parquet.BooleanType)
	case "array":
		return pJSON, parquet.String()
	default:
		return pString, parquet.String()
	}
}

// parquetRow converts one record to a parquet row under the column kinds.
// A missing or nil value is a NULL at definition level 0.
func parquetRow(rec map[string]any, cols []string, kinds []parquetKind) (parquet.Row, error) {
	row := make(parquet.Row, len(cols))
	for i, c := range cols {
		v, ok := rec[c]
		if !ok || v == nil {
			row[i] = parquet.NullValue().Level(0, 0, i)
			continue
		}
		val, err := parquetValue(v, kinds[i])
		if err != nil {
			return nil, fmt.Errorf("crawl: parquet: field %q: %w", c, err)
		}
		row[i] = val.Level(0, 1, i)
	}
	return row, nil
}

func parquetValue(v any, k parquetKind) (parquet.Value, error) {
	if k == pJSON {
		raw, err := json.Marshal(v)
		if err != nil {
			return parquet.Value{}, err
		}
		return parquet.ValueOf(string(raw)), nil
	}
	switch v.(type) {
	case map[string]any, []any:
		return parquet.Value{}, errNested
	}
	switch k {
	case pBool:
		if b, ok := v.(bool); ok {
			return parquet.BooleanValue(b), nil
		}
	case pInt64:
		switch n := v.(type) {
		case int:
			return parquet.Int64Value(int64(n)), nil
		case int64:
			return parquet.Int64Value(n), nil
		case float64:
			if n == math.Trunc(n) {
				return parquet.Int64Value(int64(n)), nil
			}
		case json.Number:
			if i, err := n.Int64(); err == nil {
				return parquet.Int64Value(i), nil
			}
		}
	case pDouble:
		switch n := v.(type) {
		case float64:
			return parquet.DoubleValue(n), nil
		case int:
			return parquet.DoubleValue(float64(n)), nil
		case int64:
			return parquet.DoubleValue(float64(n)), nil
		case json.Number:
			if f, err := n.Float64(); err == nil {
				return parquet.DoubleValue(f), nil
			}
		}
	default: // pString: anything scalar stringifies (numbers via %v, "19.99" stays)
		if s, ok := v.(string); ok {
			return parquet.ValueOf(s), nil
		}
		if s, ok := v.(json.Number); ok {
			return parquet.ValueOf(s.String()), nil
		}
		return parquet.ValueOf(fmt.Sprintf("%v", v)), nil
	}
	return parquet.Value{}, fmt.Errorf("%w, got %T", errNotConvertible, v)
}
