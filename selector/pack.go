package selector

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/andybalholm/cascadia"
)

// PackVersion is the portable selector-pack format version.
const PackVersion = 1

// MaxPackBytes caps the serialized size of an imported selector pack (10 MiB).
const MaxPackBytes = 10 << 20

const (
	minEngineVersion = 1
	maxEngineVersion = 4
)

// ErrInvalidPack marks a malformed, unsupported, oversized, or uncompilable
// selector pack (mapped to exit code 2).
var ErrInvalidPack = errors.New("selector: invalid pack")

// Pack is the portable JSON interchange envelope for cached selector docs.
type Pack struct {
	PackVersion   int           `json:"pack_version"`
	ExportedAt    time.Time     `json:"exported_at"`
	MagpieVersion string        `json:"magpie_version,omitempty"`
	Entries       []SelectorDoc `json:"entries"`
}

// MarshalPack encodes entries into a formatted versioned selector pack.
func MarshalPack(entries []SelectorDoc, magpieVersion string) ([]byte, error) {
	if entries == nil {
		entries = []SelectorDoc{}
	}
	pack := Pack{
		PackVersion:   PackVersion,
		ExportedAt:    time.Now().UTC(),
		MagpieVersion: magpieVersion,
		Entries:       entries,
	}
	raw, err := json.MarshalIndent(pack, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("selector: marshal pack: %w", err)
	}
	return raw, nil
}

// ValidatePack decodes and validates a portable selector pack before any
// database write occurs. Rejects empty, oversized, corrupt, unsupported-version,
// or uncompilable CSS/regex entries with an error wrapping ErrInvalidPack.
func ValidatePack(data []byte) (Pack, error) {
	if len(data) == 0 {
		return Pack{}, fmt.Errorf("%w: empty pack", ErrInvalidPack)
	}
	if len(data) > MaxPackBytes {
		return Pack{}, fmt.Errorf("%w: size %d exceeds max %d bytes", ErrInvalidPack, len(data), MaxPackBytes)
	}
	var pack Pack
	if err := json.Unmarshal(data, &pack); err != nil {
		return Pack{}, fmt.Errorf("%w: decode json: %v", ErrInvalidPack, err)
	}
	if pack.PackVersion != PackVersion {
		return Pack{}, fmt.Errorf("%w: unsupported pack_version %d (want %d)", ErrInvalidPack, pack.PackVersion, PackVersion)
	}
	for i, doc := range pack.Entries {
		if err := validatePackEntry(i, doc); err != nil {
			return Pack{}, err
		}
	}
	return pack, nil
}

func validatePackEntry(idx int, doc SelectorDoc) error {
	if strings.TrimSpace(doc.Domain) == "" {
		return fmt.Errorf("%w: entry %d: empty domain", ErrInvalidPack, idx)
	}
	if strings.TrimSpace(doc.SchemaHash) == "" {
		return fmt.Errorf("%w: entry %d (%s): empty schema_hash", ErrInvalidPack, idx, doc.Domain)
	}
	if doc.EngineVersion < minEngineVersion || doc.EngineVersion > maxEngineVersion {
		return fmt.Errorf("%w: entry %d (%s): unsupported engine_version %d (want %d..%d)",
			ErrInvalidPack, idx, doc.Domain, doc.EngineVersion, minEngineVersion, maxEngineVersion)
	}
	if err := validateFieldSelectors(idx, doc.Domain, "fields", doc.Fields); err != nil {
		return err
	}
	if doc.Item != nil {
		if err := validateItemSelector(idx, doc.Domain, "item", doc.Item); err != nil {
			return err
		}
	}
	if len(doc.Items) > 0 {
		names := make([]string, 0, len(doc.Items))
		for k := range doc.Items {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, k := range names {
			it := doc.Items[k]
			if it == nil {
				return fmt.Errorf("%w: entry %d (%s): nil items.%s", ErrInvalidPack, idx, doc.Domain, k)
			}
			if err := validateItemSelector(idx, doc.Domain, "items."+k, it); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateItemSelector(idx int, domain, section string, item *ItemSelector) error {
	if strings.TrimSpace(item.Container) == "" {
		return fmt.Errorf("%w: entry %d (%s): empty %s.container", ErrInvalidPack, idx, domain, section)
	}
	if _, err := cascadia.Compile(item.Container); err != nil {
		return fmt.Errorf("%w: entry %d (%s): invalid %s.container CSS %q: %v", ErrInvalidPack, idx, domain, section, item.Container, err)
	}
	if err := validateFieldSelectors(idx, domain, section+".fields", item.Fields); err != nil {
		return err
	}
	if len(item.SubItems) > 0 {
		names := make([]string, 0, len(item.SubItems))
		for k := range item.SubItems {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, k := range names {
			sub := item.SubItems[k]
			if sub == nil {
				return fmt.Errorf("%w: entry %d (%s): nil %s.sub_items.%s", ErrInvalidPack, idx, domain, section, k)
			}
			if err := validateItemSelector(idx, domain, section+".sub_items."+k, sub); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateFieldSelectors(idx int, domain, section string, fields map[string]FieldSelector) error {
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		sel := fields[k]
		switch sel.Type {
		case "css", "":
			if sel.Type == "css" || sel.Expr != "" {
				if strings.TrimSpace(sel.Expr) == "" {
					return fmt.Errorf("%w: entry %d (%s): %s.%s: empty CSS expr", ErrInvalidPack, idx, domain, section, k)
				}
				if _, err := cascadia.Compile(sel.Expr); err != nil {
					return fmt.Errorf("%w: entry %d (%s): %s.%s: invalid CSS %q: %v", ErrInvalidPack, idx, domain, section, k, sel.Expr, err)
				}
			}
		case "jsonld":
			if strings.TrimSpace(sel.Expr) == "" {
				return fmt.Errorf("%w: entry %d (%s): %s.%s: empty jsonld expr", ErrInvalidPack, idx, domain, section, k)
			}
		default:
			return fmt.Errorf("%w: entry %d (%s): %s.%s: unsupported selector type %q", ErrInvalidPack, idx, domain, section, k, sel.Type)
		}
		if sel.Regex != "" {
			if _, err := regexp.Compile(sel.Regex); err != nil {
				return fmt.Errorf("%w: entry %d (%s): %s.%s: invalid regex %q: %v", ErrInvalidPack, idx, domain, section, k, sel.Regex, err)
			}
		}
	}
	return nil
}
