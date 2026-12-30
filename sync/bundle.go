package sync

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/motherlodelab/magpie/recipe"
	"github.com/motherlodelab/magpie/selector"
	"github.com/motherlodelab/magpie/store"
	"gopkg.in/yaml.v3"
)

// ManifestSchemaVersion is the portable workspace sync manifest version.
const ManifestSchemaVersion = 1

// ManifestFilename is the relative path of the manifest stored alongside bundle files.
const ManifestFilename = "manifest.json"

// MaxBundleFileBytes caps individual files read into a sync bundle (50 MiB).
const MaxBundleFileBytes = 50 << 20

const (
	maxBundleEntries    = 2000
	maxBundleTotalBytes = 256 << 20
)

// ErrInvalidBundle marks a malformed, tampered, or disallowed sync bundle.
var ErrInvalidBundle = errors.New("sync: invalid bundle")

// Manifest describes every file contained in a portable workspace bundle.
type Manifest struct {
	SchemaVersion int           `json:"schema_version"`
	PushedAt      string        `json:"pushed_at"`
	MagpieVersion string        `json:"magpie_version,omitempty"`
	Entries       []BundleEntry `json:"entries"`
}

// BundleEntry describes one allowlisted file in a workspace bundle.
type BundleEntry struct {
	RelPath   string `json:"rel_path"`
	Kind      string `json:"kind"`
	SHA256    string `json:"sha256"`
	SizeBytes int64  `json:"size_bytes"`
	ModTime   string `json:"mod_time,omitempty"`
}

// Bundle holds a validated manifest and the raw file bytes keyed by RelPath.
type Bundle struct {
	Manifest Manifest
	Files    map[string][]byte
}

// CollectOptions configures CollectWorkspace.
type CollectOptions struct {
	ConfigDir       string
	DB              *store.DB
	DatasetsDir     string
	IncludeDatasets bool
	MagpieVersion   string
}

// ApplyOptions configures ApplyBundle.
type ApplyOptions struct {
	ConfigDir       string
	DB              *store.DB
	DatasetsDir     string
	IncludeDatasets bool
	Overwrite       bool
	DryRun          bool
}

// ApplyReport summarizes the files/packs applied or previewed by ApplyBundle.
type ApplyReport struct {
	Added     []string `json:"added"`
	Updated   []string `json:"updated"`
	Unchanged []string `json:"unchanged"`
	Skipped   []string `json:"skipped"`
}

// PushReport summarizes the remote changes made (or previewed) by a backend Push.
type PushReport struct {
	Uploaded  []string `json:"uploaded"`
	Unchanged []string `json:"unchanged"`
	DryRun    bool     `json:"dry_run"`
}

// CollectWorkspace gathers portable workspace artifacts using a strict
// default-deny allowlist and scans every collected file for forbidden paths
// and secret token prefixes before returning.
func CollectWorkspace(opts CollectOptions) (*Bundle, error) {
	b := &Bundle{
		Manifest: Manifest{
			SchemaVersion: ManifestSchemaVersion,
			PushedAt:      time.Now().UTC().Format(time.RFC3339),
			MagpieVersion: opts.MagpieVersion,
			Entries:       []BundleEntry{},
		},
		Files: make(map[string][]byte),
	}

	addEntry := func(relPath, kind string, data []byte, modTime time.Time) error {
		if err := ScanContentForSecrets(relPath, data); err != nil {
			return err
		}
		if err := validateEntryContent(relPath, kind, data); err != nil {
			return err
		}
		sum := sha256Hex(data)
		entry := BundleEntry{
			RelPath:   relPath,
			Kind:      kind,
			SHA256:    sum,
			SizeBytes: int64(len(data)),
		}
		if !modTime.IsZero() {
			entry.ModTime = modTime.UTC().Format(time.RFC3339)
		}
		b.Manifest.Entries = append(b.Manifest.Entries, entry)
		b.Files[relPath] = data
		return nil
	}

	if opts.ConfigDir != "" {
		// 1. projects.json (optional)
		projPath := filepath.Join(opts.ConfigDir, "projects.json")
		if data, modTime, ok, err := readBoundedRegularFile(opts.ConfigDir, projPath); err != nil {
			return nil, fmt.Errorf("sync: read projects.json: %w", err)
		} else if ok {
			if err := addEntry("projects.json", "projects", data, modTime); err != nil {
				return nil, err
			}
		}

		// 2. schemas/*.{json,yaml,yml}
		if err := collectDir(opts.ConfigDir, filepath.Join(opts.ConfigDir, "schemas"), "schemas", "schema",
			func(name string) bool {
				ext := strings.ToLower(filepath.Ext(name))
				return ext == ".json" || ext == ".yaml" || ext == ".yml"
			}, addEntry); err != nil {
			return nil, err
		}

		// 4. pipelines/*.magpie.yaml
		if err := collectDir(opts.ConfigDir, filepath.Join(opts.ConfigDir, "pipelines"), "pipelines", "pipeline",
			func(name string) bool {
				return strings.HasSuffix(strings.ToLower(name), ".magpie.yaml")
			}, addEntry); err != nil {
			return nil, err
		}
	}

	// 3. packs/selectors.json (exported from cache.db)
	if opts.DB != nil {
		rows, err := opts.DB.ExportSelectors("", "")
		if err != nil {
			return nil, fmt.Errorf("sync: export selectors: %w", err)
		}
		if len(rows) > 0 {
			docs := make([]selector.SelectorDoc, 0, len(rows))
			for _, r := range rows {
				var doc selector.SelectorDoc
				if err := json.Unmarshal([]byte(r.FieldsJSON), &doc); err != nil {
					return nil, fmt.Errorf("sync: decode cached selector %s/%s: %w", r.Domain, r.SchemaHash, err)
				}
				if doc.Domain == "" {
					doc.Domain = r.Domain
				}
				if doc.SchemaHash == "" {
					doc.SchemaHash = r.SchemaHash
				}
				if doc.EngineVersion == 0 {
					doc.EngineVersion = r.EngineVersion
				}
				if doc.SamplesUsed == 0 {
					doc.SamplesUsed = r.SamplesUsed
				}
				if doc.SynthesizedAt == "" {
					doc.SynthesizedAt = r.SynthesizedAt
				}
				docs = append(docs, doc)
			}
			raw, err := selector.MarshalPack(docs, opts.MagpieVersion)
			if err != nil {
				return nil, fmt.Errorf("sync: marshal selector pack: %w", err)
			}
			if err := addEntry("packs/selectors.json", "pack", append(raw, '\n'), time.Now().UTC()); err != nil {
				return nil, err
			}
		}
	}

	// 5. datasets/* (strictly opt-in)
	if opts.IncludeDatasets && opts.DatasetsDir != "" {
		if err := collectDir(opts.DatasetsDir, opts.DatasetsDir, "datasets", "dataset",
			func(name string) bool {
				ext := strings.ToLower(filepath.Ext(name))
				return ext == ".jsonl" || ext == ".parquet" || ext == ".csv"
			}, addEntry); err != nil {
			return nil, err
		}
	}

	sort.Slice(b.Manifest.Entries, func(i, j int) bool {
		return b.Manifest.Entries[i].RelPath < b.Manifest.Entries[j].RelPath
	})
	return b, nil
}

func collectDir(rootDir, dir, relPrefix, kind string, match func(string) bool, add func(relPath, kind string, data []byte, modTime time.Time) error) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("sync: read %s: %w", relPrefix, err)
	}
	for _, de := range entries {
		if de.IsDir() {
			continue
		}
		name := de.Name()
		if !match(name) {
			continue
		}
		relPath := relPrefix + "/" + name
		fullPath := filepath.Join(dir, name)
		data, modTime, ok, err := readBoundedRegularFile(rootDir, fullPath)
		if err != nil {
			return fmt.Errorf("sync: read %s: %w", relPath, err)
		}
		if !ok {
			continue
		}
		if err := add(relPath, kind, data, modTime); err != nil {
			return err
		}
	}
	return nil
}

// ValidateBundle verifies manifest schema version, allowlist conformance,
// SHA256 digests, secret-guard checks, and content validity for every entry.
func ValidateBundle(b *Bundle) error {
	if b == nil {
		return fmt.Errorf("%w: nil bundle", ErrInvalidBundle)
	}
	if b.Manifest.SchemaVersion != ManifestSchemaVersion {
		return fmt.Errorf("%w: unsupported schema_version %d (want %d)", ErrInvalidBundle, b.Manifest.SchemaVersion, ManifestSchemaVersion)
	}
	if len(b.Manifest.Entries) > maxBundleEntries {
		return fmt.Errorf("%w: bundle has %d entries (max %d)", ErrInvalidBundle, len(b.Manifest.Entries), maxBundleEntries)
	}
	seen := make(map[string]bool, len(b.Manifest.Entries))
	var totalBytes int64
	for _, e := range b.Manifest.Entries {
		if seen[e.RelPath] {
			return fmt.Errorf("%w: duplicate entry %q", ErrInvalidBundle, e.RelPath)
		}
		seen[e.RelPath] = true

		if IsForbiddenPath(e.RelPath) {
			return fmt.Errorf("%w: forbidden path %q", ErrSecretRefused, e.RelPath)
		}
		kind, ok := classifyAllowedPath(e.RelPath)
		if !ok {
			return fmt.Errorf("%w: path %q is not in the sync allowlist", ErrInvalidBundle, e.RelPath)
		}
		data, exists := b.Files[e.RelPath]
		if !exists {
			return fmt.Errorf("%w: missing file payload for %q", ErrInvalidBundle, e.RelPath)
		}
		if int64(len(data)) > MaxBundleFileBytes {
			return fmt.Errorf("%w: %q exceeds max size %d bytes", ErrInvalidBundle, e.RelPath, MaxBundleFileBytes)
		}
		totalBytes += int64(len(data))
		if totalBytes > maxBundleTotalBytes {
			return fmt.Errorf("%w: bundle exceeds max total size %d bytes", ErrInvalidBundle, maxBundleTotalBytes)
		}
		if e.SizeBytes > 0 && int64(len(data)) != e.SizeBytes {
			return fmt.Errorf("%w: %q size mismatch (got %d, manifest %d)", ErrInvalidBundle, e.RelPath, len(data), e.SizeBytes)
		}
		gotHash := sha256Hex(data)
		wantHash := strings.ToLower(strings.TrimSpace(e.SHA256))
		if len(wantHash) != 64 || subtle.ConstantTimeCompare([]byte(gotHash), []byte(wantHash)) != 1 {
			return fmt.Errorf("%w: %q sha256 mismatch", ErrInvalidBundle, e.RelPath)
		}
		if err := ScanContentForSecrets(e.RelPath, data); err != nil {
			return err
		}
		if err := validateEntryContent(e.RelPath, kind, data); err != nil {
			return err
		}
	}
	for relPath := range b.Files {
		if !seen[relPath] {
			return fmt.Errorf("%w: unlisted file payload %q", ErrInvalidBundle, relPath)
		}
	}
	return nil
}

// ApplyBundle validates b completely before writing anything, then applies
// allowlisted files atomically (0600) and imports selector packs into opts.DB.
// When opts.DryRun is true, exact Added/Updated/Unchanged/Skipped lists are
// computed with zero disk or database writes.
func ApplyBundle(b *Bundle, opts ApplyOptions) (ApplyReport, error) {
	var rep ApplyReport
	if err := ValidateBundle(b); err != nil {
		return rep, err
	}

	type fileAction struct {
		relPath  string
		destPath string
		data     []byte
		kind     string // "add" | "update" | "unchanged" | "skip"
	}
	type packAction struct {
		relPath string
		rows    []store.SelectorEntry
		kind    string // "add" | "update" | "unchanged" | "skip"
	}

	var fileActions []fileAction
	var packActions []packAction

	// Preflight every entry and resolve destination safety before any write.
	for _, e := range b.Manifest.Entries {
		kind, _ := classifyAllowedPath(e.RelPath)
		data := b.Files[e.RelPath]

		switch kind {
		case "pack":
			if opts.DB == nil {
				packActions = append(packActions, packAction{relPath: e.RelPath, kind: "skip"})
				continue
			}
			pack, err := selector.ValidatePack(data)
			if err != nil {
				return rep, fmt.Errorf("sync: validate pack %q: %w", e.RelPath, err)
			}
			rows, err := packToStoreEntries(pack)
			if err != nil {
				return rep, err
			}
			actionKind, err := classifyPackApply(opts.DB, rows, opts.Overwrite)
			if err != nil {
				return rep, err
			}
			packActions = append(packActions, packAction{relPath: e.RelPath, rows: rows, kind: actionKind})

		case "dataset":
			if !opts.IncludeDatasets || opts.DatasetsDir == "" {
				fileActions = append(fileActions, fileAction{relPath: e.RelPath, kind: "skip"})
				continue
			}
			base := path.Base(e.RelPath)
			destPath, err := safeTargetPath(opts.DatasetsDir, base)
			if err != nil {
				return rep, err
			}
			actionKind, err := classifyFileApply(destPath, data, opts.Overwrite)
			if err != nil {
				return rep, err
			}
			fileActions = append(fileActions, fileAction{
				relPath:  e.RelPath,
				destPath: destPath,
				data:     data,
				kind:     actionKind,
			})

		default:
			if opts.ConfigDir == "" {
				return rep, fmt.Errorf("%w: ConfigDir is required to apply %q", ErrInvalidBundle, e.RelPath)
			}
			destPath, err := safeTargetPath(opts.ConfigDir, filepath.FromSlash(e.RelPath))
			if err != nil {
				return rep, err
			}
			actionKind, err := classifyFileApply(destPath, data, opts.Overwrite)
			if err != nil {
				return rep, err
			}
			fileActions = append(fileActions, fileAction{
				relPath:  e.RelPath,
				destPath: destPath,
				data:     data,
				kind:     actionKind,
			})
		}
	}

	record := func(kind, relPath string) {
		switch kind {
		case "add":
			rep.Added = append(rep.Added, relPath)
		case "update":
			rep.Updated = append(rep.Updated, relPath)
		case "unchanged":
			rep.Unchanged = append(rep.Unchanged, relPath)
		case "skip":
			rep.Skipped = append(rep.Skipped, relPath)
		}
	}

	for _, fa := range fileActions {
		record(fa.kind, fa.relPath)
		if opts.DryRun || (fa.kind != "add" && fa.kind != "update") {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(fa.destPath), 0o700); err != nil {
			return rep, fmt.Errorf("sync: mkdir for %s: %w", fa.relPath, err)
		}
		if err := writeFileAtomic(fa.destPath, fa.data, 0o600); err != nil {
			return rep, fmt.Errorf("sync: write %s: %w", fa.relPath, err)
		}
	}

	conflictPolicy := store.ConflictSkip
	if opts.Overwrite {
		conflictPolicy = store.ConflictOverwrite
	}
	for _, pa := range packActions {
		record(pa.kind, pa.relPath)
		if opts.DryRun || (pa.kind != "add" && pa.kind != "update") {
			continue
		}
		if _, err := opts.DB.ImportSelectors(pa.rows, conflictPolicy, false); err != nil {
			return rep, fmt.Errorf("sync: import %s: %w", pa.relPath, err)
		}
	}

	slices.Sort(rep.Added)
	slices.Sort(rep.Updated)
	slices.Sort(rep.Unchanged)
	slices.Sort(rep.Skipped)
	return rep, nil
}

func classifyAllowedPath(relPath string) (string, bool) {
	if IsForbiddenPath(relPath) {
		return "", false
	}
	if relPath == "projects.json" {
		return "projects", true
	}
	dir, base := path.Split(relPath)
	if base == "" || strings.Contains(base, "/") {
		return "", false
	}
	low := strings.ToLower(base)
	switch dir {
	case "schemas/":
		ext := path.Ext(low)
		if ext == ".json" || ext == ".yaml" || ext == ".yml" {
			return "schema", true
		}
	case "packs/":
		if path.Ext(low) == ".json" {
			return "pack", true
		}
	case "pipelines/":
		if strings.HasSuffix(low, ".magpie.yaml") {
			return "pipeline", true
		}
	case "datasets/":
		ext := path.Ext(low)
		if ext == ".jsonl" || ext == ".parquet" || ext == ".csv" {
			return "dataset", true
		}
	}
	return "", false
}

func validateEntryContent(relPath, kind string, data []byte) error {
	switch kind {
	case "projects":
		if !json.Valid(data) {
			return fmt.Errorf("%w: %s is not valid JSON", ErrInvalidBundle, relPath)
		}
	case "schema":
		ext := strings.ToLower(path.Ext(relPath))
		if ext == ".json" {
			if !json.Valid(data) {
				return fmt.Errorf("%w: %s is not valid JSON", ErrInvalidBundle, relPath)
			}
		} else {
			var v any
			if err := yaml.Unmarshal(data, &v); err != nil {
				return fmt.Errorf("%w: %s is not valid YAML: %v", ErrInvalidBundle, relPath, err)
			}
		}
	case "pack":
		if _, err := selector.ValidatePack(data); err != nil {
			return fmt.Errorf("%w: %s: %v", ErrInvalidBundle, relPath, err)
		}
	case "pipeline":
		r, err := recipe.Parse(data)
		if err != nil {
			return fmt.Errorf("%w: %s: %v", ErrInvalidBundle, relPath, err)
		}
		if err := r.Substitute(nil); err != nil {
			return fmt.Errorf("%w: %s: %v", ErrInvalidBundle, relPath, err)
		}
		if err := r.Validate(); err != nil {
			return fmt.Errorf("%w: %s: %v", ErrInvalidBundle, relPath, err)
		}
	case "dataset":
		// Raw dataset payload; already scanned for secrets & size bounded.
	default:
		return fmt.Errorf("%w: unknown kind %q for %s", ErrInvalidBundle, kind, relPath)
	}
	return nil
}

func packToStoreEntries(pack selector.Pack) ([]store.SelectorEntry, error) {
	rows := make([]store.SelectorEntry, 0, len(pack.Entries))
	for _, doc := range pack.Entries {
		raw, err := json.Marshal(doc)
		if err != nil {
			return nil, fmt.Errorf("sync: marshal selector %s/%s: %w", doc.Domain, doc.SchemaHash, err)
		}
		rows = append(rows, store.SelectorEntry{
			Domain:        doc.Domain,
			SchemaHash:    doc.SchemaHash,
			FieldsJSON:    string(raw),
			SamplesUsed:   doc.SamplesUsed,
			EngineVersion: doc.EngineVersion,
			SynthesizedAt: doc.SynthesizedAt,
		})
	}
	return rows, nil
}

func classifyPackApply(db *store.DB, incoming []store.SelectorEntry, overwrite bool) (string, error) {
	existingRows, err := db.ExportSelectors("", "")
	if err != nil {
		return "", fmt.Errorf("sync: inspect local selectors: %w", err)
	}
	existing := make(map[[2]string]string, len(existingRows))
	for _, r := range existingRows {
		existing[[2]string{r.Domain, r.SchemaHash}] = normalizeSelectorJSON(r.FieldsJSON)
	}

	var hasNew, hasDiff, hasExisting bool
	for _, row := range incoming {
		key := [2]string{row.Domain, row.SchemaHash}
		prev, ok := existing[key]
		if !ok {
			hasNew = true
			continue
		}
		hasExisting = true
		if prev != normalizeSelectorJSON(row.FieldsJSON) {
			hasDiff = true
		}
	}
	if len(incoming) == 0 {
		return "unchanged", nil
	}
	if hasNew && !hasExisting {
		return "add", nil
	}
	if hasNew || (hasDiff && overwrite) {
		return "update", nil
	}
	if hasDiff && !overwrite {
		return "skip", nil
	}
	return "unchanged", nil
}

func normalizeSelectorJSON(raw string) string {
	var doc selector.SelectorDoc
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		return strings.TrimSpace(raw)
	}
	b, err := json.Marshal(doc)
	if err != nil {
		return strings.TrimSpace(raw)
	}
	return string(b)
}

func classifyFileApply(destPath string, incoming []byte, overwrite bool) (string, error) {
	existing, err := os.ReadFile(destPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "add", nil
		}
		return "", fmt.Errorf("sync: read existing %s: %w", destPath, err)
	}
	if sha256Hex(existing) == sha256Hex(incoming) {
		return "unchanged", nil
	}
	if overwrite {
		return "update", nil
	}
	return "skip", nil
}

func readBoundedRegularFile(rootDir, fullPath string) ([]byte, time.Time, bool, error) {
	fi, err := os.Lstat(fullPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, time.Time{}, false, nil
		}
		return nil, time.Time{}, false, err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		if err := verifyPathInsideRoot(rootDir, fullPath); err != nil {
			return nil, time.Time{}, false, err
		}
		fi, err = os.Stat(fullPath)
		if err != nil {
			return nil, time.Time{}, false, err
		}
	}
	if !fi.Mode().IsRegular() {
		return nil, time.Time{}, false, nil
	}
	if fi.Size() > MaxBundleFileBytes {
		return nil, time.Time{}, false, fmt.Errorf("%w: file %s exceeds %d bytes", ErrInvalidBundle, fullPath, MaxBundleFileBytes)
	}
	data, err := os.ReadFile(fullPath)
	if err != nil {
		return nil, time.Time{}, false, err
	}
	return data, fi.ModTime(), true, nil
}

func safeTargetPath(rootDir, relOSPath string) (string, error) {
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return "", fmt.Errorf("%w: resolve root: %v", ErrInvalidBundle, err)
	}
	joined := filepath.Join(absRoot, relOSPath)
	rel, err := filepath.Rel(absRoot, joined)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("%w: target path %q escapes root", ErrInvalidBundle, relOSPath)
	}
	// If any existing ancestor or the target itself is a symlink, verify it stays inside absRoot.
	resolvedRoot := absRoot
	if rr, err := filepath.EvalSymlinks(absRoot); err == nil {
		resolvedRoot = rr
	}
	check := joined
	for {
		if fi, err := os.Lstat(check); err == nil {
			if fi.Mode()&os.ModeSymlink != 0 {
				if err := verifyPathInsideRoot(resolvedRoot, check); err != nil {
					return "", err
				}
			}
			if rr, err := filepath.EvalSymlinks(check); err == nil {
				if !isWithinRoot(resolvedRoot, rr) {
					return "", fmt.Errorf("%w: target path %q escapes root via symlink", ErrInvalidBundle, relOSPath)
				}
			}
			break
		}
		parent := filepath.Dir(check)
		if parent == check {
			break
		}
		check = parent
	}
	return joined, nil
}

func verifyPathInsideRoot(rootDir, target string) error {
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return fmt.Errorf("%w: resolve root: %v", ErrInvalidBundle, err)
	}
	if rr, err := filepath.EvalSymlinks(absRoot); err == nil {
		absRoot = rr
	}
	resolved, err := filepath.EvalSymlinks(target)
	if err != nil {
		return fmt.Errorf("%w: resolve symlink %s: %v", ErrInvalidBundle, target, err)
	}
	if !isWithinRoot(absRoot, resolved) {
		return fmt.Errorf("%w: symlink %s escapes workspace root", ErrInvalidBundle, target)
	}
	return nil
}

func isWithinRoot(root, candidate string) bool {
	rel, err := filepath.Rel(root, candidate)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func writeFileAtomic(dest string, data []byte, perm os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(dest), filepath.Base(dest)+".*.tmp")
	if err != nil {
		return err
	}
	tmpName := f.Name()
	defer func() { _ = os.Remove(tmpName) }() //nolint:errcheck // no-op after rename
	_, err = f.Write(data)
	if err = errors.Join(err, f.Chmod(perm), f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(tmpName, dest)
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
