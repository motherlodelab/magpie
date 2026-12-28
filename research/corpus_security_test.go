package research_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/research"
	"github.com/motherlodelab/magpie/store"
)

func TestCheckHeadlessCorpus_GateAndContainment(t *testing.T) {
	allowed := t.TempDir()
	outside := t.TempDir()

	insideFile := filepath.Join(allowed, "notes.md")
	if err := os.WriteFile(insideFile, []byte("# Notes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(outside, "secret.md")
	if err := os.WriteFile(outsideFile, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkInside := filepath.Join(allowed, "escape.md")
	if err := os.Symlink(outsideFile, linkInside); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}

	// Empty corpus is always allowed without MAGPIE_CORPUS_ROOT.
	t.Setenv("MAGPIE_CORPUS_ROOT", "")
	if err := research.CheckHeadlessCorpus(nil); err != nil {
		t.Fatalf("empty corpus errored: %v", err)
	}

	// Non-empty corpus refused when MAGPIE_CORPUS_ROOT is unset.
	err := research.CheckHeadlessCorpus([]string{insideFile})
	if !errors.Is(err, research.ErrCorpusDisallowed) {
		t.Fatalf("unset root err = %v, want ErrCorpusDisallowed", err)
	}

	// Outside path refused without leaking existence (both existing & missing outside paths fail with ErrCorpusDisallowed).
	t.Setenv("MAGPIE_CORPUS_ROOT", allowed)
	for _, p := range []string{outsideFile, filepath.Join(outside, "does-not-exist.md"), filepath.Join(allowed, "..", filepath.Base(outside), "secret.md")} {
		err := research.CheckHeadlessCorpus([]string{p})
		if !errors.Is(err, research.ErrCorpusDisallowed) {
			t.Errorf("outside path %q err = %v, want ErrCorpusDisallowed", p, err)
		}
		if strings.Contains(err.Error(), "no such file") {
			t.Errorf("outside path %q leaked filesystem existence: %v", p, err)
		}
	}

	// Symlink inside root pointing outside is refused.
	if err := research.CheckHeadlessCorpus([]string{linkInside}); !errors.Is(err, research.ErrCorpusDisallowed) {
		t.Errorf("symlink escape err = %v, want ErrCorpusDisallowed", err)
	}

	// Regular file and root dir inside MAGPIE_CORPUS_ROOT are accepted.
	if err := research.CheckHeadlessCorpus([]string{allowed, insideFile}); err != nil {
		t.Errorf("valid paths inside root failed: %v", err)
	}
}

func TestOptionsNormalized_RejectsSymlinkCorpusRoot(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	realFile := filepath.Join(dir, "real.md")
	if err := os.WriteFile(realFile, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.md")
	if err := os.Symlink(realFile, link); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	_, err := (research.Options{Corpus: []string{link}}).Normalized()
	if err == nil {
		t.Fatal("Normalized accepted symlink corpus root, want error")
	}
}

func TestStore_ResearchMatrixRoundTrip(t *testing.T) {
	t.Parallel()
	db, err := store.Open(filepath.Join(t.TempDir(), "cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cerr := db.Close(); cerr != nil {
			t.Errorf("close db: %v", cerr)
		}
	})

	const runID = "res-mat-1"
	if err := db.BeginRun(runID, "research"); err != nil {
		t.Fatal(err)
	}
	if err := db.PutResearchRun(store.ResearchRun{
		RunID: runID, Question: "Compare A vs B", Plan: `{"brief":"x"}`, Options: `{}`,
	}); err != nil {
		t.Fatal(err)
	}
	mat := research.Matrix{
		Columns: []string{"Price"},
		Rows: []research.MatrixRow{{
			Option: "A",
			Cells:  map[string]research.MatrixCell{"Price": {Text: "$10", Facts: []string{"f1"}}},
		}},
	}
	raw, err := json.Marshal(mat)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetResearchMatrix(runID, string(raw)); err != nil {
		t.Fatalf("SetResearchMatrix: %v", err)
	}
	if err := db.FinishResearchRun(runID, "done", "# Report\n"); err != nil {
		t.Fatal(err)
	}
	got, err := db.GetResearchRun(runID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Matrix != string(raw) {
		t.Errorf("GetResearchRun.Matrix = %q, want %q", got.Matrix, string(raw))
	}
}
