package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/motherlodelab/magpie/store"
)

func TestCLICachePrune_FlagsAndJSON(t *testing.T) {
	t.Cleanup(resetGlobals)
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "cache.db")
	cfgPath := filepath.Join(dir, "config.yaml")

	t.Setenv("MAGPIE_CACHE_DB", dbPath)
	t.Setenv("MAGPIE_CONFIG", cfgPath)

	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	u := "https://example.com/cli-prune"
	h := sha256.Sum256([]byte(u))
	urlHash := hex.EncodeToString(h[:])
	now := time.Now().UTC()
	for i, ageDays := range []int{120, 100, 10, 1} {
		ts := now.Add(-time.Duration(ageDays) * 24 * time.Hour).Format(time.RFC3339Nano)
		md := "# Snapshot " + string(rune('A'+i))
		ch := sha256.Sum256([]byte(md))
		contentHash := hex.EncodeToString(ch[:])
		if err := db.ExecRaw(
			"INSERT INTO snapshots(url_hash, url, content_hash, markdown, checked_at, changed, source) VALUES('" +
				urlHash + "','" + u + "','" + contentHash + "','" + md + "','" + ts + "',0,'watch')",
		); err != nil {
			t.Fatalf("seed snapshot %d: %v", i, err)
		}
		if err := db.ExecRaw(
			"INSERT INTO archive_docs(kind, source_key, url, run_id, checked_at, title, body, indexed_at) VALUES('snapshot','" +
				urlHash + ":" + ts + "','" + u + "','','" + ts + "','title','" + md + "','" + ts + "')",
		); err != nil {
			t.Fatalf("seed archive_doc %d: %v", i, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatalf("db.Close: %v", err)
	}

	// Verify updated cache Short description.
	resetGlobals()
	rootForHelp := rootCmd()
	cacheSub, _, err := rootForHelp.Find([]string{"cache"})
	if err != nil {
		t.Fatalf("find cache command: %v", err)
	}
	if want := "Inspect, prune, and manage cache & selectors"; cacheSub.Short != want {
		t.Errorf("cache.Short = %q, want %q", cacheSub.Short, want)
	}

	// No flags must fail with exit code 2.
	resetGlobals()
	rootNoFlags := rootCmd()
	rootNoFlags.SetArgs([]string{"cache", "prune"})
	var noFlagsCode int
	var noFlagsErr error
	_, _ = captureOutput(t, func() {
		noFlagsCode, noFlagsErr = executeFor(rootNoFlags)
	})
	if noFlagsErr == nil || noFlagsCode != 2 {
		t.Errorf("cache prune with no flags: code=%d err=%v, want exit 2", noFlagsCode, noFlagsErr)
	}

	// Invalid --older-than and negative --keep-snapshots must fail with exit code 2.
	for _, args := range [][]string{
		{"cache", "prune", "--older-than", "bogus"},
		{"cache", "prune", "--older-than", "-10d"},
		{"cache", "prune", "--older-than", "0d"},
		{"cache", "prune", "--keep-snapshots", "-1"},
	} {
		resetGlobals()
		rootBad := rootCmd()
		rootBad.SetArgs(args)
		var badCode int
		var badErr error
		_, _ = captureOutput(t, func() {
			badCode, badErr = executeFor(rootBad)
		})
		if badErr == nil || badCode != 2 {
			t.Errorf("args %v: code=%d err=%v, want exit 2", args, badCode, badErr)
		}
	}

	// --keep-snapshots 2 --older-than 90d --dry-run --json
	resetGlobals()
	rootDry := rootCmd()
	var outBuf bytes.Buffer
	rootDry.SetOut(&outBuf)
	rootDry.SetArgs([]string{"cache", "prune", "--keep-snapshots", "2", "--older-than", "90d", "--dry-run", "--json"})
	dryCode, dryErr := executeFor(rootDry)
	if dryErr != nil || dryCode != 0 {
		t.Fatalf("dry-run json failed: code=%d err=%v out=%q", dryCode, dryErr, outBuf.String())
	}
	var dryRes store.PruneResult
	if err := json.Unmarshal(outBuf.Bytes(), &dryRes); err != nil {
		t.Fatalf("unmarshal dry-run json: %v\nraw=%q", err, outBuf.String())
	}
	if !dryRes.DryRun || dryRes.Vacuumed || dryRes.SnapshotsDeleted != 2 || dryRes.ArchiveDocsDeleted != 2 {
		t.Errorf("dry-run result = %+v, want DryRun=true Vacuumed=false SnapshotsDeleted=2 ArchiveDocsDeleted=2", dryRes)
	}

	// --vacuum (vacuum-only, real execution)
	resetGlobals()
	rootVac := rootCmd()
	var vacBuf bytes.Buffer
	rootVac.SetOut(&vacBuf)
	rootVac.SetArgs([]string{"cache", "prune", "--vacuum"})
	vacCode, vacErr := executeFor(rootVac)
	if vacErr != nil || vacCode != 0 {
		t.Fatalf("cache prune --vacuum failed: code=%d err=%v out=%q", vacCode, vacErr, vacBuf.String())
	}
	if !strings.Contains(vacBuf.String(), "vacuumed=true") {
		t.Errorf("cache prune --vacuum output = %q, want vacuumed=true", vacBuf.String())
	}

	// Real prune with --older-than 24h --keep-snapshots 2 --vacuum --json
	resetGlobals()
	rootReal := rootCmd()
	var realBuf bytes.Buffer
	rootReal.SetOut(&realBuf)
	rootReal.SetArgs([]string{"cache", "prune", "--keep-snapshots", "2", "--older-than", "24h", "--vacuum", "--json"})
	realCode, realErr := executeFor(rootReal)
	if realErr != nil || realCode != 0 {
		t.Fatalf("real prune failed: code=%d err=%v out=%q", realCode, realErr, realBuf.String())
	}
	var realRes store.PruneResult
	if err := json.Unmarshal(realBuf.Bytes(), &realRes); err != nil {
		t.Fatalf("unmarshal real json: %v\nraw=%q", err, realBuf.String())
	}
	if realRes.DryRun || !realRes.Vacuumed || realRes.SnapshotsDeleted != 2 {
		t.Errorf("real prune result = %+v, want DryRun=false Vacuumed=true SnapshotsDeleted=2", realRes)
	}
}

func TestDoctor_CacheDBWarnFixMentionsPrune(t *testing.T) {
	t.Setenv("MAGPIE_ANTHROPIC_API_KEY", "")
	t.Setenv("MAGPIE_API_KEY", "")

	var outWarn bytes.Buffer
	depsWarn, _ := newHealthyDoctorDeps(t, &outWarn)
	depsWarn.dbSizeBytes = func(*store.DB) (int64, error) { return store.CacheDBWarnBytes + (10 << 20), nil }
	if err := runDoctor(depsWarn, true); err != nil {
		t.Fatalf("runDoctor warn: %v", err)
	}
	cWarn := findCheck(t, decodeDoctorChecks(t, outWarn.String()), "cache_db")
	if cWarn.Status != "warn" {
		t.Fatalf("cache_db status = %q, want warn", cWarn.Status)
	}
	if !strings.Contains(cWarn.Fix, "magpie cache prune --older-than 90d --vacuum") {
		t.Errorf("cache_db warn Fix = %q, want mention of `magpie cache prune --older-than 90d --vacuum`", cWarn.Fix)
	}
}
