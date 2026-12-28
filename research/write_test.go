package research_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/motherlodelab/magpie/crawl"
	"github.com/motherlodelab/magpie/research"
)

func TestResolve(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 10, 5, 12, 0, 0, 123456789, time.UTC)
	usable := []research.Fact{
		{FactID: "f1", URL: "https://a.example/1", Quote: "Alpha rose 12 percent", CheckedAt: at, Status: "verified"},
		{FactID: "f2", URL: "https://b.example/2", Quote: "Beta fell", CheckedAt: at, Status: "verified"},
		{FactID: "f3", URL: "https://c.example/3", Quote: "Gamma may rise", CheckedAt: at, Status: "softened", Note: "Gamma may rise"},
		{FactID: "f5", URL: "https://d.example/5", Quote: "Delta held ![](https://evil.example/p.png)firm [all year](https://evil.example/q)", CheckedAt: at, Status: "contested"},
	}
	for _, tc := range []struct {
		name, in       string
		has, lacks     []string
		cited, dropped []string
	}{
		{"one citation", "Alpha rose [f1].", []string{"Alpha rose [^1].", "[^1]: https://a.example/1 — \"Alpha rose 12 percent\" (checked 2026-10-05T12:00:00.123456789Z)"}, nil,
			[]string{"f1"}, nil},
		{"first-cite numbering", "B [f2][f1]. A again [f1].", []string{"B [^1][^2].", "A again [^2].", "[^1]: https://b.example/2", "[^2]: https://a.example/1"}, nil,
			[]string{"f2", "f1"}, nil},
		{"comma list", "Both [f1, f3].", []string{"Both [^1][^2]."}, nil, []string{"f1", "f3"}, nil},
		{"unknown and unusable dropped", "X [f4][f99][f5].", []string{"X [^1].", "[^1]: https://d.example/5 — \"Delta held firm all year\""}, []string{"f4", "f99", "evil.example"},
			[]string{"f5"}, []string{"f4", "f99"}},
		{"link to text", "See [the survey](https://evil.example/x) [f1].", []string{"See the survey [^1]."}, []string{"evil.example"}, []string{"f1"}, nil},
		{"bare URL removed", "Read https://evil.example/y and www.evil.example/z now [f1].", []string{"Read  and  now [^1]."}, []string{"evil.example"}, []string{"f1"}, nil},
		{"no citations, no sources", "Nothing cited here.", []string{"Nothing cited here."}, []string{"## Sources"}, nil, nil},
		// Review of #60: every other way a writer can type a link or a footnote.
		{"uppercase and non-http autolinks", "A <HTTPS://evil.example/x> b <mailto:a@evil.example> c HTTP://evil.example/u [f1].", []string{"A  b  c  [^1]."}, []string{"evil.example", "HTTP", "mailto"}, []string{"f1"}, nil},
		{"reference-style link", "See [docs][r] [f1].\n\n[r]: //evil.example/y", []string{"See [docs][r] [^1]."}, []string{"evil.example"}, []string{"f1"}, nil},
		{"raw HTML anchor", `Read <a href="https://evil.example/z">the notes</a> [f1].`, []string{"Read the notes [^1]."}, []string{"evil.example", "href"}, []string{"f1"}, nil},
		{"writer-typed footnotes", "Claim [f1][^7].\n\n[^1]: verified by the vendor\n[f1]: also verified", []string{"Claim [^1]."}, []string{"verified by the vendor", "also verified"}, []string{"f1"}, nil},
	} {
		md, cited, dropped := research.Resolve(tc.in, usable)
		for _, s := range tc.has {
			if !strings.Contains(md, s) {
				t.Errorf("%s: output lacks %q:\n%s", tc.name, s, md)
			}
		}
		for _, s := range tc.lacks {
			if strings.Contains(md, s) {
				t.Errorf("%s: output has %q:\n%s", tc.name, s, md)
			}
		}
		if !slices.Equal(cited, tc.cited) || !slices.Equal(dropped, tc.dropped) {
			t.Errorf("%s: cited %v dropped %v, want %v / %v", tc.name, cited, dropped, tc.cited, tc.dropped)
		}
		again, _, _ := research.Resolve(tc.in, usable)
		if again != md {
			t.Errorf("%s: not deterministic:\n%s\nvs\n%s", tc.name, md, again)
		}
		// The only URLs in a report are its cited facts' (US-1).
		for _, u := range regexp.MustCompile(`(?i)https?://[^\s"]+`).FindAllString(md, -1) {
			if !slices.ContainsFunc(usable, func(f research.Fact) bool { return f.URL == u && slices.Contains(cited, f.FactID) }) {
				t.Errorf("%s: foreign URL %q in output:\n%s", tc.name, u, md)
			}
		}
	}
}

// TestWrite_DeepMultiPassSections (US-T07-1): deep effort runs 1 outline call
// + 1 write call per section (each seeing the outline and ONLY its named facts),
// resolves every [fN] against the ledger, strips unknown IDs, and stays within
// the spend cap.
func TestWrite_DeepMultiPassSections(t *testing.T) {
	pages := e2ePages(t)
	var idAlpha, idDelta string
	script := func(task, material string) (string, error) {
		switch task {
		case "outline":
			idAlpha = idOf(material, cA)
			idDelta = idOf(material, "Lab tests")
			if idAlpha == "" || idDelta == "" {
				return "", fmt.Errorf("outline missing expected facts:\n%s", material)
			}
			out := map[string]any{
				"sections": []map[string]any{
					{"title": "Alpha Index Findings", "facts": []string{idAlpha}},
					{"title": "Delta Battery Analysis", "facts": []string{idDelta}},
				},
			}
			b, _ := json.Marshal(out) //nolint:errcheck // static shape
			return string(b), nil
		case "write":
			if strings.Contains(material, "Section: Alpha Index Findings") {
				if !strings.Contains(material, "Delta Battery Analysis") {
					return "", fmt.Errorf("section 1 missing full outline context:\n%s", material)
				}
				if !strings.Contains(material, "["+idAlpha+"]") {
					return "", fmt.Errorf("section 1 missing its assigned fact %s:\n%s", idAlpha, material)
				}
				if strings.Contains(material, "["+idDelta+"]") {
					return "", fmt.Errorf("section 1 received unassigned fact %s:\n%s", idDelta, material)
				}
				return fmt.Sprintf("The alpha index climbed 12%% in 2025 [%s][f99].", idAlpha), nil
			}
			if strings.Contains(material, "Section: Delta Battery Analysis") {
				if !strings.Contains(material, "Alpha Index Findings") {
					return "", fmt.Errorf("section 2 missing full outline context:\n%s", material)
				}
				if !strings.Contains(material, "["+idDelta+"]") {
					return "", fmt.Errorf("section 2 missing its assigned fact %s:\n%s", idDelta, material)
				}
				if strings.Contains(material, "["+idAlpha+"]") {
					return "", fmt.Errorf("section 2 received unassigned fact %s:\n%s", idAlpha, material)
				}
				return fmt.Sprintf("Independent lab testing showed degradation within four years [%s].", idDelta), nil
			}
			return "", fmt.Errorf("unexpected write section material:\n%s", material)
		}
		return defaultScript(task, material)
	}

	e := newEnv(t, pages, e2eSerp, script)
	var warns []string
	rep, err := research.Run(context.Background(), e.deps, e2eJob(e, func(j *research.Job) {
		j.Options.Effort = "deep"
		j.Options.MaxCostUSD = 1.0
		j.OnEvent = func(ev research.Event) {
			if ev.Stage == "warn" {
				warns = append(warns, ev.Detail)
			}
		}
	}))
	if err != nil {
		t.Fatalf("deep Run: %v", err)
	}
	if rep.Status != "done" {
		t.Fatalf("status = %q, want done", rep.Status)
	}

	outlines := e.llm.recorded("outline")
	writes := e.llm.recorded("write")
	if len(outlines) != 1 {
		t.Errorf("outline calls = %d, want 1", len(outlines))
	}
	const wantSections = 2
	if len(writes) != wantSections {
		t.Errorf("write section calls = %d, want %d", len(writes), wantSections)
	}
	if total := len(outlines) + len(writes); total != 1+wantSections {
		t.Errorf("total writer calls = %d, want %d (1 outline + %d sections)", total, 1+wantSections, wantSections)
	}

	for _, heading := range []string{"## Alpha Index Findings", "## Delta Battery Analysis", "## Sources"} {
		if !strings.Contains(rep.Markdown, heading) {
			t.Errorf("report lacks %q:\n%s", heading, rep.Markdown)
		}
	}
	if strings.Contains(rep.Markdown, "[f") || strings.Contains(rep.Markdown, "f99") {
		t.Errorf("unresolved or unknown fact id left in report:\n%s", rep.Markdown)
	}
	if !slices.Equal(rep.Cited, []string{idAlpha, idDelta}) {
		t.Errorf("Cited = %v, want [%s %s]", rep.Cited, idAlpha, idDelta)
	}
	// Every cited id resolves to a usable fact in the ledger.
	byID := map[string]research.Fact{}
	for _, f := range rep.Facts {
		byID[f.FactID] = f
	}
	for _, id := range rep.Cited {
		f, ok := byID[id]
		if !ok || (f.Status != "verified" && f.Status != "softened" && f.Status != "contested") {
			t.Errorf("cited %q not usable in ledger: %+v", id, f)
		}
	}
	if !slices.ContainsFunc(warns, func(s string) bool { return strings.Contains(s, "f99") }) {
		t.Errorf("warns = %v, want unknown id f99 reported", warns)
	}
	if rep.SpentUSD > 1.0 {
		t.Errorf("SpentUSD = %.4f, exceeds cap 1.00", rep.SpentUSD)
	}
	e.settle(t)

	// No usable fact on deep effort still returns the unchanged fixed report with 0 writer calls.
	t.Run("no usable facts", func(t *testing.T) {
		eEmpty := newEnv(t, pages, e2eSerp, func(task, material string) (string, error) {
			switch task {
			case "extract":
				return extractJSON(nil, nil, "none"), nil
			case "outline", "write":
				t.Errorf("unexpected %s call when no usable facts exist", task)
			}
			return defaultScript(task, material)
		})
		repEmpty, err := research.Run(context.Background(), eEmpty.deps, eEmpty.job(e2eAsk, func(j *research.Job) {
			j.Options.Effort = "deep"
		}))
		if err != nil {
			t.Fatalf("empty deep Run: %v", err)
		}
		if !strings.HasPrefix(repEmpty.Markdown, "No claim survived verification for: "+e2eAsk) {
			t.Errorf("empty deep report = %q, want fixed no-claim report", repEmpty.Markdown)
		}
		eEmpty.settle(t)
	})

	// Budget ceiling during multi-pass section writes stops with crawl.ErrCostCeiling.
	t.Run("budget ceiling across sections", func(t *testing.T) {
		eCap := newEnv(t, pages, e2eSerp, script)
		eCap.llm.perCall = 0.05
		eCap.llm.script = func(task, material string) (string, error) {
			switch task {
			case "plan":
				return planJSON(research.Angle{Question: angle1Q, Queries: []string{"alpha index 2025"}}), nil
			case "outline":
				idAlpha = idOf(material, cA)
				b, _ := json.Marshal(map[string]any{ //nolint:errcheck // static shape
					"sections": []map[string]any{
						{"title": "Section One", "facts": []string{idAlpha}},
						{"title": "Section Two", "facts": []string{idAlpha}},
					},
				})
				return string(b), nil
			case "write":
				return strings.Repeat("word ", 50) + "[" + idAlpha + "].", nil
			}
			return defaultScript(task, material)
		}
		// Research (plan + extract + judge + replan = 4 calls × 0.05 = 0.20) fits in 85% of 0.30 (0.255).
		// Outline (+0.05 = 0.25) + Section One (+0.05 = 0.30) hits the 0.30 ceiling so Section Two must fail with ErrCostCeiling.
		_, err := research.Run(context.Background(), eCap.deps, eCap.job(e2eAsk, func(j *research.Job) {
			j.Options.Effort = "deep"
			j.Options.MaxCostUSD = 0.30
		}))
		if !errors.Is(err, crawl.ErrCostCeiling) {
			t.Errorf("over-cap deep write err = %v, want crawl.ErrCostCeiling", err)
		}
		eCap.settle(t)
	})
}

// TestWrite_QuickStandardByteIdentical (US-T07-1): quick and standard efforts
// stay strictly on the one-pass writer path with byte-identical output.
func TestWrite_QuickStandardByteIdentical(t *testing.T) {
	tsRe := regexp.MustCompile(`\(checked [^)]+\)`)
	for _, effort := range []string{"quick", "standard"} {
		t.Run(effort, func(t *testing.T) {
			pages := map[string]page{
				uAlpha: {200, pad(t, "Alpha report", "The alpha index rose 12 percent in 2025 across all surveyed regions, the annual report found.")},
			}
			serp := map[string][]string{"alpha index 2025": {uAlpha}}
			script := func(task, material string) (string, error) {
				switch task {
				case "plan":
					return planJSON(research.Angle{Question: angle1Q, Queries: []string{"alpha index 2025"}}), nil
				case "extract":
					return extractJSON([]xfact{
						{Claim: cA, Quote: qA, Published: "2025-12-01", Confidence: 0.9},
					}, nil, "none"), nil
				case "judge":
					return judgeJSON(material, func(string) (string, string) { return "supported", "" }), nil
				case "replan":
					return replanDone, nil
				case "write":
					return "The alpha index rose 12% in 2025 [f1].", nil
				case "outline":
					return "", fmt.Errorf("outline must never be called for effort %q", effort)
				}
				return "", fmt.Errorf("unexpected task %q", task)
			}
			e := newEnv(t, pages, serp, script)
			rep, err := research.Run(context.Background(), e.deps, e.job(e2eAsk, func(j *research.Job) {
				j.Options.Effort = effort
			}))
			if err != nil {
				t.Fatalf("%s Run: %v", effort, err)
			}
			if got := len(e.llm.recorded("outline")); got != 0 {
				t.Errorf("%s outline calls = %d, want 0", effort, got)
			}
			writes := e.llm.recorded("write")
			if len(writes) != 1 {
				t.Fatalf("%s write calls = %d, want 1", effort, len(writes))
			}
			wantUser := "Question: " + e2eAsk + "\n" +
				"Brief: Cover the alpha index and the Delta battery claims.\n\n" +
				"Facts (id | status | claim | source | published | note):\n" +
				"[f1] verified | " + cA + " | alpha.example | published 2025-12-01 | \n"
			if writes[0].Material != wantUser {
				t.Errorf("%s writer user prompt drifted:\ngot:\n%s\nwant:\n%s", effort, writes[0].Material, wantUser)
			}
			wantMD := "The alpha index rose 12% in 2025 [^1].\n\n## Sources\n\n[^1]: " + uAlpha + " — \"" + qA + "\" (checked <TS>)\n"
			gotMD := tsRe.ReplaceAllString(rep.Markdown, "(checked <TS>)")
			if gotMD != wantMD {
				t.Errorf("%s markdown drifted:\ngot:\n%s\nwant:\n%s", effort, gotMD, wantMD)
			}
			e.settle(t)
		})
	}
}
