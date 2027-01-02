package selector

import (
	"sort"
	"strings"
)

const (
	// DriftWarnThreshold is the early-warning null-rate floor before auto-heal fires.
	DriftWarnThreshold = 0.15
	// DriftCriticalThreshold matches the auto-heal trigger cliff (30% null rate).
	DriftCriticalThreshold = 0.30
)

// DriftingField names one cached field whose recorded null rate meets or
// exceeds the warning or critical drift threshold.
type DriftingField struct {
	SchemaHash string  `json:"schema_hash"`
	Field      string  `json:"field"`
	NullRate   float64 `json:"null_rate"`
	Severity   string  `json:"severity"` // "warn" | "critical"
}

// DriftSummary summarizes selector null-rate drift across a domain's cached docs.
type DriftSummary struct {
	MaxNullRate    float64         `json:"max_null_rate"`
	WarningFields  []DriftingField `json:"warning_fields"`
	DriftingFields []DriftingField `json:"drifting_fields"`
}

// InspectDrift recursively walks scalar Fields, legacy Item, v4 Items, and
// nested SubItems across docs, classifying fields into warning [warnAt, critAt)
// and critical (>= critAt) buckets without double-prefixing dot-qualified keys.
func InspectDrift(docs []SelectorDoc, warnAt, critAt float64) DriftSummary {
	if warnAt <= 0 {
		warnAt = DriftWarnThreshold
	}
	if critAt <= 0 {
		critAt = DriftCriticalThreshold
	}
	if critAt < warnAt {
		critAt = warnAt
	}

	type fieldKey struct {
		schemaHash string
		field      string
	}
	seen := map[fieldKey]float64{}
	var maxRate float64

	record := func(schemaHash, name string, rate float64) {
		if rate > maxRate {
			maxRate = rate
		}
		k := fieldKey{schemaHash: schemaHash, field: name}
		if prev, ok := seen[k]; !ok || rate > prev {
			seen[k] = rate
		}
	}

	var walkItem func(schemaHash, prefix string, item *ItemSelector)
	walkItem = func(schemaHash, prefix string, item *ItemSelector) {
		if item == nil {
			return
		}
		for fk, fs := range item.Fields {
			name := qualifyDriftField(prefix, fk)
			record(schemaHash, name, fs.NullRate)
		}
		if len(item.SubItems) > 0 {
			subNames := make([]string, 0, len(item.SubItems))
			for k := range item.SubItems {
				subNames = append(subNames, k)
			}
			sort.Strings(subNames)
			for _, sk := range subNames {
				subPrefix := sk
				if prefix != "" {
					subPrefix = prefix + "." + sk
				}
				walkItem(schemaHash, subPrefix, item.SubItems[sk])
			}
		}
	}

	for _, doc := range docs {
		for fk, fs := range doc.Fields {
			record(doc.SchemaHash, fk, fs.NullRate)
		}
		if doc.Item != nil {
			walkItem(doc.SchemaHash, "", doc.Item)
		}
		if len(doc.Items) > 0 {
			itemNames := make([]string, 0, len(doc.Items))
			for k := range doc.Items {
				itemNames = append(itemNames, k)
			}
			sort.Strings(itemNames)
			for _, ik := range itemNames {
				walkItem(doc.SchemaHash, ik, doc.Items[ik])
			}
		}
	}

	warns := []DriftingField{}
	crits := []DriftingField{}
	for k, rate := range seen {
		switch {
		case rate >= critAt:
			crits = append(crits, DriftingField{
				SchemaHash: k.schemaHash,
				Field:      k.field,
				NullRate:   rate,
				Severity:   "critical",
			})
		case rate >= warnAt:
			warns = append(warns, DriftingField{
				SchemaHash: k.schemaHash,
				Field:      k.field,
				NullRate:   rate,
				Severity:   "warn",
			})
		}
	}

	sortDrifting := func(s []DriftingField) {
		sort.Slice(s, func(i, j int) bool {
			if s[i].NullRate != s[j].NullRate {
				return s[i].NullRate > s[j].NullRate
			}
			if s[i].Field != s[j].Field {
				return s[i].Field < s[j].Field
			}
			return s[i].SchemaHash < s[j].SchemaHash
		})
	}
	sortDrifting(warns)
	sortDrifting(crits)

	return DriftSummary{
		MaxNullRate:    maxRate,
		WarningFields:  warns,
		DriftingFields: crits,
	}
}

func qualifyDriftField(prefix, field string) string {
	if prefix == "" || strings.Contains(field, ".") || strings.HasPrefix(field, prefix+".") {
		return field
	}
	return prefix + "." + field
}
