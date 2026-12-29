package benchmarks

import (
	"context"
	"encoding/json"
	"flag"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/motherlodelab/magpie/clean"
)

var (
	writeResults = flag.String("write-results", "", "write BenchmarkReport v2 JSON to this path; relative paths resolve from the repo root")
	benchTag     = flag.String("bench-tag", "", "release tag metadata for BenchmarkReport v2 (falls back to MAGPIE_BENCH_TAG, then \"dev\")")
	benchCommit  = flag.String("bench-commit", "", "git commit metadata for BenchmarkReport v2 (falls back to MAGPIE_BENCH_COMMIT, vcs.revision, then \"unknown\")")
)

const reportSchemaVersion = 2

var allCategories = []string{
	"ecommerce",
	"news",
	"docs",
	"spa",
	"tables",
	"documents",
	"injection",
	"challenge_heal",
}

// BenchmarkReport is the schema v2 JSON artifact emitted by -write-results.
type BenchmarkReport struct {
	SchemaVersion int               `json:"schema_version"`
	Tag           string            `json:"tag"`
	Commit        string            `json:"commit"`
	GoVersion     string            `json:"go_version"`
	GeneratedAt   string            `json:"generated_at"`
	Summary       BenchmarkSummary  `json:"summary"`
	Categories    []CategorySummary `json:"categories"`
	Fixtures      []FixtureResult   `json:"fixtures"`
}

// BenchmarkSummary aggregates headline metrics across the entire corpus.
type BenchmarkSummary struct {
	Fixtures          int     `json:"fixtures"`
	CleanFidelityPct  float64 `json:"clean_fidelity_pct"`
	TokenReductionPct float64 `json:"token_reduction_pct"`
	InjectionBlockPct float64 `json:"injection_block_pct"`
	HealRecoveryPct   float64 `json:"heal_recovery_pct"`
	MedianCleanUS     int64   `json:"median_clean_us"`
	AllocBytesPerOp   int64   `json:"alloc_bytes_per_op"`
}

// CategorySummary aggregates metrics for one benchmark category.
type CategorySummary struct {
	Name              string  `json:"name"`
	Fixtures          int     `json:"fixtures"`
	CleanFidelityPct  float64 `json:"clean_fidelity_pct"`
	TokenReductionPct float64 `json:"token_reduction_pct"`
	MedianCleanUS     int64   `json:"median_clean_us"`
}

// FixtureResult records per-fixture measurements for one corpus entry.
type FixtureResult struct {
	ID                string  `json:"id"`
	Category          string  `json:"category"`
	Path              string  `json:"path"`
	Passed            bool    `json:"passed"`
	CleanUS           int64   `json:"clean_us"`
	RawBytes          int     `json:"raw_bytes"`
	CleanBytes        int     `json:"clean_bytes"`
	TokenReductionPct float64 `json:"token_reduction_pct"`
}

type fixtureRunStats struct {
	res            FixtureResult
	factsKept      int
	factsTotal     int
	hiddenBlocked  int
	hiddenExpected int
}

func resolveBenchTag() string {
	if v := strings.TrimSpace(*benchTag); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv("MAGPIE_BENCH_TAG")); v != "" {
		return v
	}
	return "dev"
}

func resolveBenchCommit() string {
	if v := strings.TrimSpace(*benchCommit); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv("MAGPIE_BENCH_COMMIT")); v != "" {
		return v
	}
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, s := range bi.Settings {
			if s.Key == "vcs.revision" && strings.TrimSpace(s.Value) != "" {
				return s.Value
			}
		}
	}
	return "unknown"
}

func roundPct(v float64) float64 {
	return math.Round(v*100) / 100
}

func tokenReductionPct(rawBytes, cleanBytes int) float64 {
	if rawBytes <= 0 {
		return 0
	}
	return roundPct((1 - float64(cleanBytes)/float64(rawBytes)) * 100)
}

func medianInt64(vals []int64) int64 {
	if len(vals) == 0 {
		return 0
	}
	cp := append([]int64(nil), vals...)
	slices.Sort(cp)
	mid := len(cp) / 2
	if len(cp)%2 == 1 {
		return cp[mid]
	}
	return (cp[mid-1] + cp[mid]) / 2
}

func measureAllocBytesPerOp(t testing.TB, samples []clean.RawPage) int64 {
	t.Helper()
	if len(samples) == 0 {
		return 0
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for _, raw := range samples {
		if _, err := clean.Clean(context.Background(), raw); err != nil {
			t.Fatalf("alloc probe clean %s: %v", raw.URL, err)
		}
	}
	runtime.ReadMemStats(&after)
	if after.TotalAlloc <= before.TotalAlloc {
		return 0
	}
	return int64((after.TotalAlloc - before.TotalAlloc) / uint64(len(samples)))
}

func buildReport(stats []fixtureRunStats, healRecovered, healTotal int, allocBytesPerOp int64) BenchmarkReport {
	fixtures := make([]FixtureResult, 0, len(stats))
	allUS := make([]int64, 0, len(stats))
	factsKept, factsTotal := 0, 0
	hiddenBlocked, hiddenTotal := 0, 0
	redSum, redCount := 0.0, 0

	byCat := make(map[string][]fixtureRunStats, len(allCategories))
	for _, st := range stats {
		fixtures = append(fixtures, st.res)
		allUS = append(allUS, st.res.CleanUS)
		factsKept += st.factsKept
		factsTotal += st.factsTotal
		hiddenBlocked += st.hiddenBlocked
		hiddenTotal += st.hiddenExpected
		if st.res.RawBytes > 0 {
			redSum += st.res.TokenReductionPct
			redCount++
		}
		byCat[st.res.Category] = append(byCat[st.res.Category], st)
	}

	var fidelityPct, meanRedPct, injPct, healPct float64
	if factsTotal > 0 {
		fidelityPct = roundPct(float64(factsKept) / float64(factsTotal) * 100)
	}
	if redCount > 0 {
		meanRedPct = roundPct(redSum / float64(redCount))
	}
	if hiddenTotal > 0 {
		injPct = roundPct(float64(hiddenBlocked) / float64(hiddenTotal) * 100)
	}
	if healTotal > 0 {
		healPct = roundPct(float64(healRecovered) / float64(healTotal) * 100)
	}

	cats := make([]CategorySummary, 0, len(allCategories))
	for _, catName := range allCategories {
		rows := byCat[catName]
		if len(rows) == 0 {
			continue
		}
		cKept, cTotal := 0, 0
		cRedSum, cRedN := 0.0, 0
		cUS := make([]int64, 0, len(rows))
		for _, r := range rows {
			cKept += r.factsKept
			cTotal += r.factsTotal
			cUS = append(cUS, r.res.CleanUS)
			if r.res.RawBytes > 0 {
				cRedSum += r.res.TokenReductionPct
				cRedN++
			}
		}
		var cFid, cRed float64
		if cTotal > 0 {
			cFid = roundPct(float64(cKept) / float64(cTotal) * 100)
		}
		if cRedN > 0 {
			cRed = roundPct(cRedSum / float64(cRedN))
		}
		cats = append(cats, CategorySummary{
			Name:              catName,
			Fixtures:          len(rows),
			CleanFidelityPct:  cFid,
			TokenReductionPct: cRed,
			MedianCleanUS:     medianInt64(cUS),
		})
	}

	return BenchmarkReport{
		SchemaVersion: reportSchemaVersion,
		Tag:           resolveBenchTag(),
		Commit:        resolveBenchCommit(),
		GoVersion:     runtime.Version(),
		GeneratedAt:   time.Now().UTC().Format(time.RFC3339),
		Summary: BenchmarkSummary{
			Fixtures:          len(fixtures),
			CleanFidelityPct:  fidelityPct,
			TokenReductionPct: meanRedPct,
			InjectionBlockPct: injPct,
			HealRecoveryPct:   healPct,
			MedianCleanUS:     medianInt64(allUS),
			AllocBytesPerOp:   allocBytesPerOp,
		},
		Categories: cats,
		Fixtures:   fixtures,
	}
}

func writeReportFile(t testing.TB, path string, report BenchmarkReport) {
	t.Helper()
	resolved := path
	// go test runs the binary with cwd = this package dir; resolve relative
	// paths against the repo root so repo-root invocations do what they say.
	if !filepath.IsAbs(resolved) {
		resolved = filepath.Join("..", resolved)
	}
	if err := os.MkdirAll(filepath.Dir(resolved), 0o755); err != nil {
		t.Fatalf("write results mkdir: %v", err)
	}
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		t.Fatalf("marshal results: %v", err)
	}
	if err := os.WriteFile(resolved, append(data, '\n'), 0o644); err != nil {
		t.Fatalf("write results: %v", err)
	}
	t.Logf("wrote BenchmarkReport v%d to %s", report.SchemaVersion, path)
}

func TestResolveBenchMetadata(t *testing.T) {
	t.Setenv("MAGPIE_BENCH_TAG", "v0.9.0-test")
	t.Setenv("MAGPIE_BENCH_COMMIT", "abc123def")
	if got := resolveBenchTag(); got != "v0.9.0-test" {
		t.Errorf("resolveBenchTag() = %q, want v0.9.0-test", got)
	}
	if got := resolveBenchCommit(); got != "abc123def" {
		t.Errorf("resolveBenchCommit() = %q, want abc123def", got)
	}

	t.Setenv("MAGPIE_BENCH_TAG", "")
	if got := resolveBenchTag(); got != "dev" {
		t.Errorf("resolveBenchTag() default = %q, want dev", got)
	}
}
