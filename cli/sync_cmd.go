package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/motherlodelab/magpie/config"
	"github.com/motherlodelab/magpie/store"
	msync "github.com/motherlodelab/magpie/sync"

	"github.com/spf13/cobra"
)

const syncStateFilename = "sync-state.json"

type syncTargetFlags struct {
	target          string
	remote          string
	branch          string
	bucket          string
	endpoint        string
	region          string
	prefix          string
	pathStyle       bool
	includeDatasets bool
	datasetsDir     string
	dryRun          bool
	jsonOut         bool
}

type syncState struct {
	Target          string `json:"target,omitempty"`
	Remote          string `json:"remote,omitempty"`
	Branch          string `json:"branch,omitempty"`
	Bucket          string `json:"bucket,omitempty"`
	Endpoint        string `json:"endpoint,omitempty"`
	Region          string `json:"region,omitempty"`
	Prefix          string `json:"prefix,omitempty"`
	PathStyle       bool   `json:"path_style,omitempty"`
	IncludeDatasets bool   `json:"include_datasets,omitempty"`
	LastPushAt      string `json:"last_push_at,omitempty"`
	LastPullAt      string `json:"last_pull_at,omitempty"`
	LastEntryCount  int    `json:"last_entry_count,omitempty"`
}

func newSyncCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "sync",
		Short: "Sync portable workspace artifacts via BYO Git or S3/R2 storage (zero secrets)",
	}

	var pushFlags syncTargetFlags
	pushCmd := &cobra.Command{
		Use:   "push",
		Short: "Push allowlisted workspace files and selector cache to Git or S3/R2",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runSyncPush(cmd, pushFlags)
		},
	}
	bindSyncTargetFlags(pushCmd, &pushFlags)

	var pullFlags syncTargetFlags
	var onConflict string
	pullCmd := &cobra.Command{
		Use:   "pull",
		Short: "Pull and validate allowlisted workspace files from Git or S3/R2",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runSyncPull(cmd, pullFlags, onConflict)
		},
	}
	bindSyncTargetFlags(pullCmd, &pullFlags)
	pullCmd.Flags().StringVar(&onConflict, "on-conflict", store.ConflictSkip, "conflict policy: skip|overwrite")

	var statusJSON bool
	statusCmd := &cobra.Command{
		Use:   "status",
		Short: "Show local workspace sync status and last push/pull metadata",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runSyncStatus(cmd, statusJSON)
		},
	}
	statusCmd.Flags().BoolVar(&statusJSON, "json", false, "output status as JSON")

	cmd.AddCommand(pushCmd, pullCmd, statusCmd)
	return cmd
}

func bindSyncTargetFlags(cmd *cobra.Command, f *syncTargetFlags) {
	cmd.Flags().StringVar(&f.target, "target", "", "sync backend: git|s3 (required)")
	cmd.Flags().StringVar(&f.remote, "remote", "", "Git remote URL (for --target git; embedded credentials forbidden)")
	cmd.Flags().StringVar(&f.branch, "branch", "main", "Git branch (for --target git)")
	cmd.Flags().StringVar(&f.bucket, "bucket", "", "S3/R2 bucket name (for --target s3)")
	cmd.Flags().StringVar(&f.endpoint, "endpoint", "", "S3/R2 endpoint URL (for --target s3)")
	cmd.Flags().StringVar(&f.region, "region", "", "S3/R2 region (default: us-east-1, or auto for Cloudflare R2)")
	cmd.Flags().StringVar(&f.prefix, "prefix", "magpie-workspace/", "object key prefix (for --target s3)")
	cmd.Flags().BoolVar(&f.pathStyle, "path-style", false, "use path-style S3 addressing (MinIO/custom endpoints)")
	cmd.Flags().BoolVar(&f.includeDatasets, "include-datasets", false, "opt in to syncing .jsonl/.parquet/.csv datasets")
	cmd.Flags().StringVar(&f.datasetsDir, "datasets-dir", "", "explicit datasets directory (defaults to <configDir>/datasets)")
	cmd.Flags().BoolVar(&f.dryRun, "dry-run", false, "preview changes without writing locally or remotely")
	cmd.Flags().BoolVar(&f.jsonOut, "json", false, "output report as JSON")
}

func syncConfigDir() string {
	if cfgFile != "" {
		return filepath.Dir(cfgFile)
	}
	return filepath.Dir(config.DefaultConfigPath())
}

func resolveDatasetsDir(configDir, override string) string {
	if strings.TrimSpace(override) != "" {
		return strings.TrimSpace(override)
	}
	return filepath.Join(configDir, "datasets")
}

func validateTargetFlags(f syncTargetFlags) error {
	switch strings.ToLower(strings.TrimSpace(f.target)) {
	case "git":
		if strings.TrimSpace(f.remote) == "" {
			return fail(2, "sync: --remote is required for --target git")
		}
		return msync.ValidateGitRemote(f.remote)
	case "s3":
		if strings.TrimSpace(f.bucket) == "" {
			return fail(2, "sync: --bucket is required for --target s3")
		}
		return nil
	case "":
		return fail(2, "sync: --target is required (git|s3)")
	default:
		return fail(2, "sync: invalid --target %q (must be git|s3)", f.target)
	}
}

func buildS3Backend(f syncTargetFlags) (*msync.S3Backend, error) {
	ak, sk := msync.ResolveS3Credentials("", "")
	return msync.NewS3Backend(msync.S3Config{
		Endpoint:  f.endpoint,
		Region:    f.region,
		Bucket:    f.bucket,
		Prefix:    f.prefix,
		AccessKey: ak,
		SecretKey: sk,
		PathStyle: f.pathStyle,
	})
}

func buildGitBackend(f syncTargetFlags) (*msync.GitBackend, error) {
	return msync.NewGitBackend(msync.GitConfig{
		Remote: f.remote,
		Branch: f.branch,
	})
}

func runSyncPush(cmd *cobra.Command, f syncTargetFlags) error {
	if err := validateTargetFlags(f); err != nil {
		return err
	}
	cfg, err := resolveConfig()
	if err != nil {
		return err
	}
	db, err := openCmdDB(cfg)
	if err != nil {
		return err
	}
	defer closeDB(db)

	configDir := syncConfigDir()
	bundle, err := msync.CollectWorkspace(msync.CollectOptions{
		ConfigDir:       configDir,
		DB:              db,
		DatasetsDir:     resolveDatasetsDir(configDir, f.datasetsDir),
		IncludeDatasets: f.includeDatasets,
		MagpieVersion:   Version,
	})
	if err != nil {
		return err
	}

	var rep msync.PushReport
	switch strings.ToLower(strings.TrimSpace(f.target)) {
	case "s3":
		backend, err := buildS3Backend(f)
		if err != nil {
			return err
		}
		rep, err = backend.Push(cmd.Context(), bundle, f.dryRun)
		if err != nil {
			return err
		}
	case "git":
		backend, err := buildGitBackend(f)
		if err != nil {
			return err
		}
		rep, err = backend.Push(cmd.Context(), bundle, f.dryRun)
		if err != nil {
			return err
		}
	}

	if !f.dryRun {
		st := loadSyncState(configDir)
		st.applyTarget(f)
		st.LastPushAt = time.Now().UTC().Format(time.RFC3339)
		st.LastEntryCount = len(bundle.Manifest.Entries)
		if err := saveSyncState(configDir, st); err != nil {
			return err
		}
	}

	if f.jsonOut {
		return writeCmdJSON(cmd, rep)
	}
	prefix := "sync push"
	if f.dryRun {
		prefix = "sync push (dry-run)"
	}
	_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s: target=%s uploaded=%d unchanged=%d\n",
		prefix, strings.ToLower(f.target), len(rep.Uploaded), len(rep.Unchanged))
	return err
}

func runSyncPull(cmd *cobra.Command, f syncTargetFlags, onConflict string) error {
	if onConflict != store.ConflictSkip && onConflict != store.ConflictOverwrite {
		return fail(2, "sync pull: --on-conflict %q must be skip|overwrite", onConflict)
	}
	if err := validateTargetFlags(f); err != nil {
		return err
	}
	cfg, err := resolveConfig()
	if err != nil {
		return err
	}
	db, err := openCmdDB(cfg)
	if err != nil {
		return err
	}
	defer closeDB(db)

	var bundle *msync.Bundle
	switch strings.ToLower(strings.TrimSpace(f.target)) {
	case "s3":
		backend, err := buildS3Backend(f)
		if err != nil {
			return err
		}
		bundle, err = backend.Pull(cmd.Context())
		if err != nil {
			return err
		}
	case "git":
		backend, err := buildGitBackend(f)
		if err != nil {
			return err
		}
		bundle, err = backend.Pull(cmd.Context())
		if err != nil {
			return err
		}
	}

	configDir := syncConfigDir()
	rep, err := msync.ApplyBundle(bundle, msync.ApplyOptions{
		ConfigDir:       configDir,
		DB:              db,
		DatasetsDir:     resolveDatasetsDir(configDir, f.datasetsDir),
		IncludeDatasets: f.includeDatasets,
		Overwrite:       onConflict == store.ConflictOverwrite,
		DryRun:          f.dryRun,
	})
	if err != nil {
		return err
	}

	if !f.dryRun {
		st := loadSyncState(configDir)
		st.applyTarget(f)
		st.LastPullAt = time.Now().UTC().Format(time.RFC3339)
		st.LastEntryCount = len(bundle.Manifest.Entries)
		if err := saveSyncState(configDir, st); err != nil {
			return err
		}
	}

	if f.jsonOut {
		return writeCmdJSON(cmd, rep)
	}
	prefix := "sync pull"
	if f.dryRun {
		prefix = "sync pull (dry-run)"
	}
	_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s: target=%s added=%d updated=%d unchanged=%d skipped=%d\n",
		prefix, strings.ToLower(f.target), len(rep.Added), len(rep.Updated), len(rep.Unchanged), len(rep.Skipped))
	return err
}

func runSyncStatus(cmd *cobra.Command, jsonOut bool) error {
	cfg, err := resolveConfig()
	if err != nil {
		return err
	}
	db, err := openCmdDB(cfg)
	if err != nil {
		return err
	}
	defer closeDB(db)

	configDir := syncConfigDir()
	st := loadSyncState(configDir)
	bundle, err := msync.CollectWorkspace(msync.CollectOptions{
		ConfigDir:       configDir,
		DB:              db,
		DatasetsDir:     resolveDatasetsDir(configDir, ""),
		IncludeDatasets: st.IncludeDatasets,
		MagpieVersion:   Version,
	})
	if err != nil {
		return err
	}

	type statusOut struct {
		Target           string `json:"target"`
		Remote           string `json:"remote,omitempty"`
		Bucket           string `json:"bucket,omitempty"`
		Endpoint         string `json:"endpoint,omitempty"`
		Region           string `json:"region,omitempty"`
		Prefix           string `json:"prefix,omitempty"`
		LastPushAt       string `json:"last_push_at,omitempty"`
		LastPullAt       string `json:"last_pull_at,omitempty"`
		LocalEntries     int    `json:"local_entries"`
		S3CredentialsSet bool   `json:"s3_credentials_set"`
	}
	out := statusOut{
		Target:           st.Target,
		Remote:           st.Remote,
		Bucket:           st.Bucket,
		Endpoint:         st.Endpoint,
		Region:           st.Region,
		Prefix:           st.Prefix,
		LastPushAt:       st.LastPushAt,
		LastPullAt:       st.LastPullAt,
		LocalEntries:     len(bundle.Manifest.Entries),
		S3CredentialsSet: msync.HasS3Credentials(),
	}
	if jsonOut {
		return writeCmdJSON(cmd, out)
	}
	target := out.Target
	if target == "" {
		target = "(unconfigured)"
	}
	_, err = fmt.Fprintf(cmd.OutOrStdout(), "sync status: target=%s local_entries=%d last_push=%s last_pull=%s s3_creds=%v\n",
		target, out.LocalEntries, emptyDash(out.LastPushAt), emptyDash(out.LastPullAt), out.S3CredentialsSet)
	return err
}

func (s *syncState) applyTarget(f syncTargetFlags) {
	s.Target = strings.ToLower(strings.TrimSpace(f.target))
	s.Remote = strings.TrimSpace(f.remote)
	s.Branch = strings.TrimSpace(f.branch)
	s.Bucket = strings.TrimSpace(f.bucket)
	s.Endpoint = strings.TrimSpace(f.endpoint)
	s.Region = strings.TrimSpace(f.region)
	s.Prefix = strings.TrimSpace(f.prefix)
	s.PathStyle = f.pathStyle
	s.IncludeDatasets = f.includeDatasets
}

func loadSyncState(configDir string) syncState {
	var st syncState
	raw, err := os.ReadFile(filepath.Join(configDir, syncStateFilename))
	if err != nil {
		return st
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return syncState{}
	}
	return st
}

func saveSyncState(configDir string, st syncState) error {
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		return fmt.Errorf("sync: create config dir: %w", err)
	}
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("sync: marshal sync state: %w", err)
	}
	f, err := os.CreateTemp(configDir, ".sync-state-*.tmp")
	if err != nil {
		return fmt.Errorf("sync: create sync state temp file: %w", err)
	}
	tmp := f.Name()
	defer func() { _ = os.Remove(tmp) }() //nolint:errcheck // no-op after rename
	_, werr := f.Write(append(raw, '\n'))
	if err := errors.Join(werr, f.Chmod(0o600), f.Sync(), f.Close()); err != nil {
		return fmt.Errorf("sync: write sync state: %w", err)
	}
	p := filepath.Join(configDir, syncStateFilename)
	if err := os.Rename(tmp, p); err != nil {
		return fmt.Errorf("sync: rename sync state: %w", err)
	}
	return nil
}

func writeCmdJSON(cmd *cobra.Command, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("sync: marshal json: %w", err)
	}
	_, err = cmd.OutOrStdout().Write(append(raw, '\n'))
	return err
}

func emptyDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
