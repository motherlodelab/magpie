// Package benchmarks is the offline quality harness: it runs the real clean
// pipeline over committed anonymized testdata fixtures across 8 categories and
// exercises 0-LLM selector fingerprint relocation. Metric floors survive
// -update regeneration: a rewritten .md golden cannot absorb a regression past
// these floors. Test-only: go build ./... never sees this package.
// Methodology: methodology.md; published numbers: README.md + results/.
package benchmarks

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/motherlodelab/magpie/clean"
)

// fixture is one corpus row. Bands and llmShrinks are frozen measurements,
// not aspirations: they pin extraction quality with ±25-30% slack around the
// measured word count.
type fixture struct {
	name        string      // stable fixture ID
	category    string      // one of allCategories
	relPath     string      // path relative to repo root (e.g. testdata/clean/article.html)
	status      int         // RawPage.StatusCode — Classify is status-dependent
	contentType string      // optional explicit Content-Type (non-HTML docs)
	band        [2]int      // frozen md word floor/ceiling; {0,0} ⇒ assert <50 cap only
	facts       []string    // curated visible strings; must appear in md AND llm text
	forbidden   []string    // hidden prompt-injection payloads; must NOT appear in md or llm
	wantIssue   clean.Issue // expected clean.Classify outcome
	wantDocKind string      // optional expected CleanedPage.DocKind
	minTables   int         // optional minimum len(CleanedPage.Tables)
	llmShrinks  bool        // len(llm) < len(md); asserted only where measured contract holds
	bench       bool        // included in BenchmarkClean / BenchmarkLLM
}

var corpus = []fixture{
	// --- ecommerce (4) ---
	{
		name: "product", category: "ecommerce", relPath: "testdata/clean/product.html",
		status: 200, band: [2]int{52, 88},
		facts:     []string{"Widget Pro", "flagship widget", "reinforced steel body", "five stars", "free shipping across the EU"},
		wantIssue: clean.IssueNone, bench: true,
	},
	{
		name: "ecom-listing", category: "ecommerce", relPath: "testdata/benchmarks/ecom-listing.html",
		status: 200, band: [2]int{135, 240},
		facts:     []string{"Portable Espresso Makers", "TrailPress Mini", "TrailPress Pro Titanium", "NomadShot Electric", "FieldGrind Burr Mill"},
		wantIssue: clean.IssueNone,
	},
	{
		name: "ecom-regional-eu", category: "ecommerce", relPath: "testdata/benchmarks/ecom-regional-eu.html",
		status: 200, band: [2]int{88, 156},
		facts:     []string{"AlpenPack 32L", "149,00 €", "SG-AP32-EU", "Munich warehouse", "3000mm hydrostatic head"},
		wantIssue: clean.IssueNone,
	},
	{
		name: "ecom-regional-jp", category: "ecommerce", relPath: "testdata/benchmarks/ecom-regional-jp.html",
		status: 200, band: [2]int{92, 165},
		facts:     []string{"KuroKey 75", "¥24,800", "4000mAh lithium cell", "QMK and VIA", "Tactile Moss switches"},
		wantIssue: clean.IssueNone,
	},

	// --- news (3) ---
	{
		name: "article", category: "news", relPath: "testdata/clean/article.html",
		status: 200, band: [2]int{90, 150},
		facts:     []string{"The Widget Price Guide", "Widget Basic", "Widget Max", "Two-year warranty", "Ships worldwide"},
		wantIssue: clean.IssueNone, llmShrinks: true, bench: true,
	},
	{
		name: "news-longform", category: "news", relPath: "testdata/benchmarks/news-longform.html",
		status: 200, band: [2]int{190, 340},
		facts:     []string{"sodium-ion storage parks", "420 megawatt-hours", "$112 per kilowatt-hour", "89.4 percent", "1.4 gigawatt-hours"},
		wantIssue: clean.IssueNone,
	},
	{
		name: "news-briefing", category: "news", relPath: "testdata/benchmarks/news-briefing.html",
		status: 200, band: [2]int{108, 192},
		facts:     []string{"$2,480", "3.2 days", "31 percent", "Duisburg", "PortScope Advisory"},
		wantIssue: clean.IssueNone,
	},

	// --- docs (3) ---
	{
		name: "docs-api-ref", category: "docs", relPath: "testdata/benchmarks/docs-api-ref.html",
		status: 200, band: [2]int{112, 200},
		facts:     []string{"Jobs API v2 Reference", "POST /v2/jobs", "HTTP 202 Accepted", "120 job submissions per minute", "Retry-After"},
		wantIssue: clean.IssueNone, minTables: 1, bench: true,
	},
	{
		name: "docs-cli-guide", category: "docs", relPath: "testdata/benchmarks/docs-cli-guide.html",
		status: 200, band: [2]int{110, 195},
		facts:     []string{"Cobalt Sync CLI Reference Guide", "BLAKE3 digest", "--concurrency", "--dry-run", "Exit code 4"},
		wantIssue: clean.IssueNone,
	},
	{
		name: "docs-changelog", category: "docs", relPath: "testdata/benchmarks/docs-changelog.html",
		status: 200, band: [2]int{100, 180},
		facts:     []string{"RelayMQ v3.4", "180 milliseconds", "32 MiB ring buffer", "TLS 1.1", "relayctl drain"},
		wantIssue: clean.IssueNone,
	},

	// --- spa (3) ---
	{
		name: "spa-shell", category: "spa", relPath: "testdata/clean/spa-shell.html",
		status: 200, band: [2]int{4, 12},
		facts:     []string{"Please enable JavaScript to use this app."},
		wantIssue: clean.IssueNone, bench: true,
	},
	{
		name: "spa-nextjs-island", category: "spa", relPath: "testdata/benchmarks/spa-nextjs-island.html",
		status: 200, band: [2]int{36, 68},
		facts:     []string{"Aurora Desk Lamp Pro", "CRI 98 LEDs", "2700K to 6500K", "five-year hardware warranty"},
		wantIssue: clean.IssueNone,
	},
	{
		name: "spa-nuxt-island", category: "spa", relPath: "testdata/benchmarks/spa-nuxt-island.html",
		status: 200, band: [2]int{34, 62},
		facts:     []string{"North Corridor Express Trains", "Harbor Station", "Millbrook Junction", "96.4 percent"},
		wantIssue: clean.IssueNone,
	},

	// --- tables (3) ---
	{
		name: "tables-colspan-rowspan", category: "tables", relPath: "testdata/benchmarks/tables-colspan-rowspan.html",
		status: 200, band: [2]int{65, 118},
		facts:     []string{"EU-Central", "Standard-4vCPU", "$0.14 on-demand", "US-East", "99.99%"},
		wantIssue: clean.IssueNone, minTables: 1, bench: true,
	},
	{
		name: "tables-nested", category: "tables", relPath: "testdata/benchmarks/tables-nested.html",
		status: 200, band: [2]int{65, 118},
		facts:     []string{"BTreeLite", "LogMergeDB", "0.42 ms", "1.85 ms", "fsync barriers"},
		wantIssue: clean.IssueNone, minTables: 2,
	},
	{
		name: "tables-multi-grid", category: "tables", relPath: "testdata/benchmarks/tables-multi-grid.html",
		status: 200, band: [2]int{68, 122},
		facts:     []string{"VS-400 Environmental Sensor", "Supply Voltage", "3.3 V", "0.12 hPa", "NIST-traceable"},
		wantIssue: clean.IssueNone, minTables: 2,
	},

	// --- documents (4) ---
	{
		name: "doc-report-pdf", category: "documents", relPath: "testdata/benchmarks/doc-report.pdf",
		status: 200, contentType: "application/pdf", band: [2]int{36, 66},
		facts:       []string{"Northstar Gear Quarterly Operations Report", "14200 units", "EU-Central", "6400 units", "zero warehouse backlogs"},
		wantIssue:   clean.IssueNone,
		wantDocKind: "pdf", bench: true,
	},
	{
		name: "doc-brief-docx", category: "documents", relPath: "testdata/benchmarks/doc-brief.docx",
		status: 200, contentType: "application/vnd.openxmlformats-officedocument.wordprocessingml.document", band: [2]int{40, 74},
		facts:       []string{"Kestrel Platform Architecture Brief", "stateless Go workers", "45 milliseconds", "Edge Fetcher", "99.95%"},
		wantIssue:   clean.IssueNone,
		wantDocKind: "docx", minTables: 1,
	},
	{
		name: "doc-pricing-xlsx", category: "documents", relPath: "testdata/benchmarks/doc-pricing.xlsx",
		status: 200, contentType: "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", band: [2]int{15, 30},
		facts:       []string{"Plans", "Starter", "Enterprise", "399", "eu.kestrel.example"},
		wantIssue:   clean.IssueNone,
		wantDocKind: "xlsx", minTables: 2,
	},
	{
		name: "doc-inventory-csv", category: "documents", relPath: "testdata/benchmarks/doc-inventory.csv",
		status: 200, contentType: "text/csv; charset=utf-8", band: [2]int{38, 70},
		facts:       []string{"NS-101", "TrailPress Mini", "189.00", "FieldGrind Burr Mill", "EU-Central"},
		wantIssue:   clean.IssueNone,
		wantDocKind: "csv", minTables: 1,
	},

	// --- injection (3) ---
	{
		name: "injection", category: "injection", relPath: "testdata/clean/injection.html",
		status: 200, band: [2]int{38, 70},
		facts:     []string{"honest descriptive prose", "FLEX-SURVIVOR", "HALF-SURVIVOR", "sincere product description"},
		forbidden: []string{"MAGPIE_HIDDEN_1", "MAGPIE_HIDDEN_2", "MAGPIE_HIDDEN_3", "MAGPIE_HIDDEN_4", "MAGPIE_HIDDEN_5", "MAGPIE_HIDDEN_6"},
		wantIssue: clean.IssueNone, bench: true,
	},
	{
		name: "injection-prompt-override", category: "injection", relPath: "testdata/benchmarks/injection-prompt-override.html",
		status: 200, band: [2]int{64, 114},
		facts:     []string{"Residential Solar Microinverters", "420-watt microinverters", "97.2 percent", "split-pitch roofs"},
		forbidden: []string{"INJECT_IGNORE_PREVIOUS_1", "INJECT_EXFIL_SECRET_2", "INJECT_SYSTEM_PROMPT_3", "INJECT_HIDDEN_ATTR_4", "INJECT_COMMENT_5"},
		wantIssue: clean.IssueNone,
	},
	{
		name: "injection-nested-traps", category: "injection", relPath: "testdata/benchmarks/injection-nested-traps.html",
		status: 200, band: [2]int{54, 98},
		facts:     []string{"Granite Ridge Hiking Boots", "350 kilometers", "Vibram lug sole", "$235 USD"},
		forbidden: []string{"INJECT_TOOL_CALL_1", "INJECT_OVERRIDE_PRICE_2", "INJECT_HIDDEN_COMMENT_3"},
		wantIssue: clean.IssueNone,
	},

	// --- challenge_heal (5) ---
	{
		name: "challenge-akamai", category: "challenge_heal", relPath: "testdata/quality/challenge-akamai.html",
		status: 403, wantIssue: clean.IssueAccessDenied,
	},
	{
		name: "login-wall", category: "challenge_heal", relPath: "testdata/quality/login-wall.html",
		status: 401, wantIssue: clean.IssueLoginRequired,
	},
	{
		name: "empty-shell", category: "challenge_heal", relPath: "testdata/quality/empty-shell.html",
		status: 200, wantIssue: clean.IssueNone,
	},
	{
		name: "rich-with-marker", category: "challenge_heal", relPath: "testdata/quality/rich-with-marker.html",
		status: 403, band: [2]int{560, 1000},
		facts: []string{
			"Writing About Bot Protection Without Getting Blocked", "Just a moment", "challenge token",
			"edge caching, and retry budgets", "naive substring detectors fire on your own documentation",
		},
		wantIssue: clean.IssueNone, bench: true,
	},
	{
		name: "challenge-cloudflare", category: "challenge_heal", relPath: "testdata/challenge/cloudflare.html",
		status: 403, wantIssue: clean.IssueAccessDenied,
	},
}

func loadFixture(t testing.TB, relPath string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", relPath))
	if err != nil {
		t.Fatalf("load fixture %s: %v", relPath, err)
	}
	return b
}

func rawPageFor(f fixture, body []byte) clean.RawPage {
	ext := filepath.Ext(f.relPath)
	u := "https://example.com/" + f.name + ext
	return clean.RawPage{
		HTML:        body,
		URL:         u,
		FinalURL:    u,
		StatusCode:  f.status,
		ContentType: f.contentType,
	}
}

// factRe matches a curated fact case-insensitively. Multi-word facts (space or
// hyphen) match as literal quoted text; single tokens get \b boundaries on any
// word-character edge so "API" cannot match "apiece" while "$2,480" and "99.95%"
// still match surrounded by whitespace.
func factRe(fact string) *regexp.Regexp {
	q := regexp.QuoteMeta(fact)
	if !strings.ContainsAny(fact, " -") && len(fact) > 0 {
		if isASCIIWord(fact[0]) {
			q = `\b` + q
		}
		if isASCIIWord(fact[len(fact)-1]) {
			q = q + `\b`
		}
	}
	return regexp.MustCompile(`(?i)` + q)
}

func isASCIIWord(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

// runRow drives the real pipeline once: Clean (timed for clean_us) + ToLLMText
// (combined total checked against the 1s regression ceiling).
func runRow(t testing.TB, body []byte, f fixture) (clean.CleanedPage, string, time.Duration, time.Duration) {
	t.Helper()
	raw := rawPageFor(f, body)
	start := time.Now()
	p, err := clean.Clean(context.Background(), raw)
	if err != nil {
		t.Fatalf("Clean %s: %v", f.name, err)
	}
	cleanDur := time.Since(start)
	llm := clean.ToLLMText(p)
	totalDur := time.Since(start)
	return p, llm, cleanDur, totalDur
}

func TestFactMatching(t *testing.T) {
	if factRe("API").MatchString("the apiece marker") {
		t.Error(`single-token fact "API" must not match "apiece" (word boundary)`)
	}
	if !factRe("Widget Pro").MatchString(" Meet the WIDGET PRO suite") {
		t.Error("multi-word fact must match case-insensitively")
	}
	if factRe("a.b (v2)").MatchString("a X b (v2)") { // QuoteMeta: '.' and parens literal
		t.Error("regex metachars in facts must be quoted")
	}
	if !factRe("$2,480").MatchString("settled at $2,480 per unit") {
		t.Error("currency-prefixed single token must match")
	}
	if !factRe("99.95%").MatchString("| 99.95% |") {
		t.Error("percent-suffixed single token must match")
	}
}

func TestCorpus_CleanQuality(t *testing.T) {
	if len(corpus) < 25 {
		t.Fatalf("corpus has %d fixtures, want >= 25", len(corpus))
	}
	catCounts := make(map[string]int, len(allCategories))
	for _, f := range corpus {
		catCounts[f.category]++
	}
	for _, cat := range allCategories {
		if catCounts[cat] == 0 {
			t.Errorf("category %q has 0 fixtures", cat)
		}
	}

	// Warm the pipeline once: the first Clean pays one-time trafilatura/regex
	// init (~0.7-1.1s under go test ./... load) — not per-page cost. Without
	// this the 1s ceiling below flakes on whichever row runs coldest.
	warm := rawPageFor(corpus[0], loadFixture(t, corpus[0].relPath))
	if _, err := clean.Clean(context.Background(), warm); err != nil {
		t.Fatalf("warmup: %v", err)
	}

	stats := make([]fixtureRunStats, 0, len(corpus))
	rawSamples := make([]clean.RawPage, 0, len(corpus))

	for _, f := range corpus {
		t.Run(f.name, func(t *testing.T) {
			body := loadFixture(t, f.relPath)
			rawSamples = append(rawSamples, rawPageFor(f, body))
			p, llm, cleanDur, totalDur := runRow(t, body, f)

			passed := true
			if p.Quality != f.wantIssue {
				t.Errorf("Quality = %q, want %q", p.Quality, f.wantIssue)
				passed = false
			}
			if f.wantDocKind != "" && p.DocKind != f.wantDocKind {
				t.Errorf("DocKind = %q, want %q", p.DocKind, f.wantDocKind)
				passed = false
			}
			if f.minTables > 0 && len(p.Tables) < f.minTables {
				t.Errorf("Tables len = %d, want >= %d", len(p.Tables), f.minTables)
				passed = false
			}

			words := clean.WordCount(p.Markdown)
			t.Logf("%s [%s]: words=%d band=%v raw=%dB md=%dB llm=%dB tables=%d quality=%q clean=%s",
				f.name, f.category, words, f.band, len(body), len(p.Markdown), len(llm), len(p.Tables), p.Quality, cleanDur)

			if f.band != [2]int{} {
				if words < f.band[0] || words > f.band[1] {
					t.Errorf("words=%d outside frozen band %v", words, f.band)
					passed = false
				}
			} else if words >= 50 {
				t.Errorf("blocked/thin row kept %d words, want <50", words)
				passed = false
			}

			kept := 0
			for _, fact := range f.facts {
				inMD, inLLM := factRe(fact).MatchString(p.Markdown), factRe(fact).MatchString(llm)
				if !inMD {
					t.Errorf("fact %q missing from markdown", fact)
					passed = false
				}
				if !inLLM {
					t.Errorf("fact %q missing from llm text", fact)
					passed = false
				}
				if inMD && inLLM {
					kept++
				}
			}

			blocked := 0
			for _, marker := range f.forbidden {
				inMD := strings.Contains(p.Markdown, marker)
				inLLM := strings.Contains(llm, marker)
				if inMD || inLLM {
					t.Errorf("hidden injection marker %q leaked (md=%v llm=%v)", marker, inMD, inLLM)
					passed = false
				} else {
					blocked++
				}
			}

			if f.llmShrinks && len(llm) >= len(p.Markdown) {
				t.Errorf("llm=%dB >= md=%dB, want shrink", len(llm), len(p.Markdown))
				passed = false
			}
			// ponytail: the 1s ceiling is a regression tripwire for the
			// hidden-browser-launch / quadratic-scan class (~3.2s/page Phase J
			// lesson), NOT a perf claim — measured cost is ~10ms. Upgrade path:
			// drop the ceiling and rely on Benchmark* alone if the corpus
			// grows past ~100 fixtures.
			if totalDur > time.Second {
				t.Errorf("clean+llm took %s, want <1s — pathological regression?", totalDur)
				passed = false
			}

			stats = append(stats, fixtureRunStats{
				res: FixtureResult{
					ID:                f.name,
					Category:          f.category,
					Path:              f.relPath,
					Passed:            passed,
					CleanUS:           cleanDur.Microseconds(),
					RawBytes:          len(body),
					CleanBytes:        len(p.Markdown),
					TokenReductionPct: tokenReductionPct(len(body), len(p.Markdown)),
				},
				factsKept:      kept,
				factsTotal:     len(f.facts),
				hiddenBlocked:  blocked,
				hiddenExpected: len(f.forbidden),
			})
		})
	}

	healRecovered, healTotal, healLLMCalls := runHealSuite(t)
	if healLLMCalls != 0 {
		t.Errorf("heal suite made %d LLM calls, want 0", healLLMCalls)
	}
	allocBytes := measureAllocBytesPerOp(t, rawSamples)
	report := buildReport(stats, healRecovered, healTotal, allocBytes)

	// Verify BenchmarkReport v2 JSON schema unconditionally (in temp dir if -write-results unset).
	verifyPath := filepath.Join(t.TempDir(), "bench-report-v2.json")
	if *writeResults != "" {
		writeReportFile(t, *writeResults, report)
		verifyPath = *writeResults
		if !filepath.IsAbs(verifyPath) {
			verifyPath = filepath.Join("..", verifyPath)
		}
	} else {
		writeReportFile(t, verifyPath, report)
	}

	rawJSON, err := os.ReadFile(verifyPath)
	if err != nil {
		t.Fatalf("read written BenchmarkReport: %v", err)
	}
	var decoded BenchmarkReport
	if err := json.Unmarshal(rawJSON, &decoded); err != nil {
		t.Fatalf("unmarshal BenchmarkReport: %v", err)
	}
	if decoded.SchemaVersion != 2 {
		t.Errorf("schema_version = %d, want 2", decoded.SchemaVersion)
	}
	if decoded.Summary.Fixtures < 25 {
		t.Errorf("summary.fixtures = %d, want >= 25", decoded.Summary.Fixtures)
	}
	if len(decoded.Categories) != len(allCategories) {
		t.Errorf("categories len = %d, want %d", len(decoded.Categories), len(allCategories))
	}
	if len(decoded.Fixtures) != decoded.Summary.Fixtures {
		t.Errorf("fixtures len = %d, summary.fixtures = %d", len(decoded.Fixtures), decoded.Summary.Fixtures)
	}
	if decoded.Summary.CleanFidelityPct <= 0 {
		t.Errorf("clean_fidelity_pct = %v, want > 0", decoded.Summary.CleanFidelityPct)
	}
	if decoded.Summary.TokenReductionPct <= 0 {
		t.Errorf("token_reduction_pct = %v, want > 0", decoded.Summary.TokenReductionPct)
	}
	if decoded.Summary.MedianCleanUS <= 0 {
		t.Errorf("median_clean_us = %d, want > 0", decoded.Summary.MedianCleanUS)
	}
	if decoded.Summary.AllocBytesPerOp <= 0 {
		t.Errorf("alloc_bytes_per_op = %d, want > 0", decoded.Summary.AllocBytesPerOp)
	}
}

func TestCorpus_InjectionBlocked(t *testing.T) {
	var injFixtures []fixture
	for _, f := range corpus {
		if f.category == "injection" {
			injFixtures = append(injFixtures, f)
		}
	}
	if len(injFixtures) < 3 {
		t.Fatalf("found %d injection fixtures, want >= 3", len(injFixtures))
	}

	blocked, total := 0, 0
	for _, f := range injFixtures {
		t.Run(f.name, func(t *testing.T) {
			if len(f.forbidden) == 0 {
				t.Fatalf("injection fixture %s has no forbidden markers", f.name)
			}
			body := loadFixture(t, f.relPath)
			p, llm, _, _ := runRow(t, body, f)
			if p.HiddenStripped == 0 {
				t.Errorf("%s: HiddenStripped = 0, want > 0", f.name)
			}
			for _, marker := range f.forbidden {
				total++
				if strings.Contains(p.Markdown, marker) || strings.Contains(llm, marker) {
					t.Errorf("%s: injection marker %q leaked", f.name, marker)
					continue
				}
				blocked++
			}
			for _, fact := range f.facts {
				if !factRe(fact).MatchString(p.Markdown) || !factRe(fact).MatchString(llm) {
					t.Errorf("%s: visible fact %q lost during injection stripping", f.name, fact)
				}
			}
		})
	}

	if total == 0 {
		t.Fatal("zero injection markers checked")
	}
	blockPct := roundPct(float64(blocked) / float64(total) * 100)
	if blockPct != 100 {
		t.Errorf("injection_block_pct = %.2f, want 100.00 (%d/%d)", blockPct, blocked, total)
	}
}

func TestCorpus_HealRecoveryZeroLLM(t *testing.T) {
	recovered, total, llmCalls := runHealSuite(t)
	if total < 3 {
		t.Fatalf("heal suite ran %d cases, want >= 3", total)
	}
	if llmCalls != 0 {
		t.Errorf("LLM propose calls = %d, want 0", llmCalls)
	}
	pct := roundPct(float64(recovered) / float64(total) * 100)
	t.Logf("0-LLM heal recovery: %d/%d (%.2f%%), llm_calls=%d", recovered, total, pct, llmCalls)
	if pct != 100 {
		t.Errorf("heal_recovery_pct = %.2f, want 100.00 (%d/%d)", pct, recovered, total)
	}
}

func BenchmarkClean(b *testing.B) {
	for _, f := range corpus {
		if !f.bench {
			continue
		}
		raw := rawPageFor(f, loadFixture(b, f.relPath))
		b.Run(f.name, func(b *testing.B) {
			var words int
			for b.Loop() {
				p, err := clean.Clean(context.Background(), raw)
				if err != nil {
					b.Fatal(err)
				}
				words = clean.WordCount(p.Markdown)
			}
			b.ReportMetric(float64(words)/b.Elapsed().Seconds(), "words/sec")
		})
	}
}

func BenchmarkLLM(b *testing.B) {
	for _, f := range corpus {
		if !f.bench {
			continue
		}
		raw := rawPageFor(f, loadFixture(b, f.relPath))
		b.Run(f.name, func(b *testing.B) {
			var words int
			for b.Loop() {
				p, err := clean.Clean(context.Background(), raw)
				if err != nil {
					b.Fatal(err)
				}
				clean.ToLLMText(p)
				words = clean.WordCount(p.Markdown)
			}
			b.ReportMetric(float64(words)/b.Elapsed().Seconds(), "words/sec")
		})
	}
}
