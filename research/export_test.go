package research

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/csv"
	"encoding/xml"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/time/rate"

	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/scrape"
	"github.com/motherlodelab/magpie/store"
)

// JudgeOf exposes the unexported judge rule to the black-box tests.
var JudgeOf = Options.judge

// SetLimits lifts read/search pacing for tests (package vars; tests that
// call it stay serial).
func SetLimits(rps float64, burst int) { limitRPS, limitBurst = rps, burst }

// The verifier's pure functions, for the black-box tables.
var (
	NormText   = normText
	QuoteFound = func(markdown, quote string) bool { return quoteIn(normText(markdown), quote) }
	InRange    = inRange
	RegDomain  = regDomain
	Backends   = backends
)

// AdmitFinish exposes the judge's admission (write-now doesn't refuse it).
var AdmitFinish = (*Budget).admitFinish

// Schemas exposes the structured-call schemas by task name.
var Schemas = map[string]*extract.Schema{"plan": planSchema, "extract": extractSchema, "judge": judgeSchema, "replan": replanSchema, "outline": outlineSchema, "matrix": matrixSchema}

// Pivot and Stance mirror the unexported pivot/stance for TestSettle.
type (
	Pivot struct {
		ID, Claim, Domain, Status, Note string
		Evidence                        []Stance
	}
	Stance struct {
		Verdict, Domain string
		IDs             []string
	}
)

// Settle runs the two-domain rule on a mirrored pivot.
func Settle(p Pivot) (status, note string) {
	in := pivot{id: p.ID, claim: p.Claim, domain: p.Domain, status: p.Status, note: p.Note}
	for _, s := range p.Evidence {
		in.evidence = append(in.evidence, stance{verdict: s.Verdict, domain: s.Domain, ids: s.IDs})
	}
	return settle(in)
}

// SessionGap exposes the authenticated-read floor (TestRoute compares rates).
func SessionGap() time.Duration { return sessionGap }

// Route runs prepare, then one read's routing decision for rawURL — the
// hook, robots, the bucket — and reports the limit its bucket ended with.
// The black-box tests can't reach r.lim; this is the one window.
func Route(ctx context.Context, d scrape.Deps, j Job, rawURL string) (key string, authed bool, issue, detail string, limit rate.Limit, err error) {
	r, err := prepare(d, j, strings.TrimSpace(j.Question))
	if err != nil {
		return "", false, "", "", 0, err
	}
	rt := r.route(ctx, rawURL)
	return rt.key, rt.authed, rt.issue, rt.detail, r.lim.Limit(rt.key), nil
}

// exportFixture is a representative completed research run fixture so
// md, csv, and bib goldens prove exact identity across the core move.
func exportFixture(t *testing.T) (store.ResearchRun, []Fact) {
	t.Helper()
	pinA := time.Date(2026, 10, 5, 8, 0, 0, 123456789, time.UTC)
	pinB := time.Date(2026, 10, 5, 8, 1, 0, 0, time.UTC)
	finished := time.Date(2026, 10, 5, 9, 0, 0, 0, time.UTC)
	facts := []Fact{
		{
			FactID: "f1", Claim: "Water boils near 70 °C on Everest.",
			Quote: "Water boils at about 70 degrees Celsius on the summit of Mount Everest",
			URL:   "https://a.example/everest", CheckedAt: pinA, ContentHash: "hashA", Status: "verified",
		},
		{
			FactID: "f2", Claim: "The survey quotes a speaker.",
			Quote: `A second line says "boiling", then stops`,
			URL:   "https://a.example/everest", CheckedAt: pinA, ContentHash: "hashA", Status: "verified",
		},
		{
			FactID: "f3", Claim: "Pressure cookers reach about 120 °C.",
			Quote: "raise the boiling point to about 120 degrees Celsius",
			URL:   "https://b.example/cooker", CheckedAt: pinB, ContentHash: "hashB", Status: "verified",
		},
	}
	md, _, dropped := Resolve("Alpha [f2]. Beta [f1, f3].", facts)
	if len(dropped) > 0 {
		t.Fatalf("Resolve dropped %v", dropped)
	}
	rr := store.ResearchRun{
		RunID:      "rexport1",
		Question:   "What is the boiling point of water at altitude?",
		Status:     "done",
		Report:     md,
		FinishedAt: finished,
	}
	return rr, facts
}

func TestExport_MD(t *testing.T) {
	t.Parallel()
	rr, facts := exportFixture(t)
	got, ct, err := ExportReport(context.Background(), rr, facts, "md")
	if err != nil {
		t.Fatalf("ExportReport md: %v", err)
	}
	if !strings.HasPrefix(ct, "text/markdown") {
		t.Errorf("contentType = %q, want text/markdown...", ct)
	}
	want := fmt.Sprintf("# %s\n\n_magpie research · %s · %s_\n\n%s",
		rr.Question, rr.RunID, rr.FinishedAt.Format(time.DateOnly), rr.Report)
	if string(got) != want {
		t.Errorf("md =\n%s\nwant\n%s", got, want)
	}
}

func TestExport_CSV(t *testing.T) {
	t.Parallel()
	rr, facts := exportFixture(t)
	got, ct, err := ExportReport(context.Background(), rr, facts, "csv")
	if err != nil {
		t.Fatalf("ExportReport csv: %v", err)
	}
	if !strings.HasPrefix(ct, "text/csv") {
		t.Errorf("contentType = %q, want text/csv...", ct)
	}
	at := func(f Fact) string { return f.CheckedAt.UTC().Format(time.RFC3339Nano) }
	f1, f2, f3 := facts[0], facts[1], facts[2]
	want := "footnote,url,quote,checked_at,content_hash\n" +
		"1,https://a.example/everest,\"A second line says \"\"boiling\"\", then stops\"," + at(f2) + "," + f2.ContentHash + "\n" +
		"2,https://a.example/everest," + f1.Quote + "," + at(f1) + "," + f1.ContentHash + "\n" +
		"3,https://b.example/cooker," + f3.Quote + "," + at(f3) + "," + f3.ContentHash + "\n"
	if string(got) != want {
		t.Errorf("csv =\n%s\nwant\n%s", got, want)
	}

	// Formula-defusal parity with desktop TestResearchCSV_Formula (R8).
	t0 := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
	ff := []Fact{
		{FactID: "f1", URL: "https://a.example/x", Quote: "@SUM(A1:A9)", CheckedAt: t0, ContentHash: "h1", Status: "verified"},
		{FactID: "f2", URL: "https://a.example/y", Quote: "-5", CheckedAt: t0, ContentHash: "h2", Status: "verified"},
	}
	md, _, _ := Resolve("A [f1]. B [f2].", ff)
	formulaCSV, _, err := ExportReport(context.Background(), store.ResearchRun{
		RunID: "rf", Question: "Formula?", Status: "done", Report: md, FinishedAt: t0,
	}, ff, "csv")
	if err != nil {
		t.Fatalf("formula csv: %v", err)
	}
	recs, err := csv.NewReader(bytes.NewReader(formulaCSV)).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	wantRecs := [][]string{
		{"footnote", "url", "quote", "checked_at", "content_hash"},
		{"1", "https://a.example/x", "'@SUM(A1:A9)", "2026-10-09T12:00:00Z", "h1"},
		{"2", "https://a.example/y", "-5", "2026-10-09T12:00:00Z", "h2"},
	}
	if !slices.EqualFunc(recs, wantRecs, slices.Equal[[]string]) {
		t.Errorf("formula csv = %q, want %q", recs, wantRecs)
	}
}

func TestExport_Bib(t *testing.T) {
	t.Parallel()
	rr, facts := exportFixture(t)
	got, ct, err := ExportReport(context.Background(), rr, facts, "bib")
	if err != nil {
		t.Fatalf("ExportReport bib: %v", err)
	}
	if !strings.HasPrefix(ct, "application/x-bibtex") {
		t.Errorf("contentType = %q, want application/x-bibtex...", ct)
	}
	entry := func(k int, f Fact, host string) string {
		day := f.CheckedAt.UTC().Format(time.DateOnly)
		return fmt.Sprintf("@misc{magpie-rexport1-%d,\n  title = {%s},\n  url = {%s},\n  howpublished = {\\url{%s}},\n  urldate = {%s},\n  note = {Accessed %s; magpie snapshot %s}\n}\n",
			k, host, f.URL, f.URL, day, day, f.ContentHash)
	}
	want := entry(1, facts[1], "a.example") + "\n" + entry(2, facts[2], "b.example")
	if string(got) != want {
		t.Errorf("bib =\n%s\nwant\n%s", got, want)
	}
}

func TestExport_RIS(t *testing.T) {
	t.Parallel()
	rr, facts := exportFixture(t)
	got, ct, err := ExportReport(context.Background(), rr, facts, "ris")
	if err != nil {
		t.Fatalf("ExportReport ris: %v", err)
	}
	if !strings.HasPrefix(ct, "application/x-research-info-systems") {
		t.Errorf("contentType = %q, want application/x-research-info-systems...", ct)
	}
	text := string(got)
	if strings.Contains(text, "@techreport") {
		t.Errorf("ris contains @techreport:\n%s", text)
	}
	// Two distinct cited URLs (a.example/everest cited twice -> 1 block; b.example/cooker -> 1 block).
	if n := strings.Count(text, "TY  - "); n != 2 {
		t.Fatalf("TY blocks = %d, want 2:\n%s", n, text)
	}
	if n := strings.Count(text, "ER  - "); n != 2 {
		t.Fatalf("ER blocks = %d, want 2:\n%s", n, text)
	}
	for _, want := range []string{
		"TI  - a.example",
		"UR  - https://a.example/everest",
		"TI  - b.example",
		"UR  - https://b.example/cooker",
		"PY  - 2026",
		"DA  - 2026/10/05/",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("ris lacks %q:\n%s", want, text)
		}
	}
	// No empty required tags (e.g. "TI  - \n" or "UR  - \n").
	for _, line := range strings.Split(text, "\n") {
		if line == "" || strings.HasPrefix(line, "ER  - ") {
			continue
		}
		if len(line) >= 6 && line[2:6] == "  - " && strings.TrimSpace(line[6:]) == "" {
			t.Errorf("empty RIS tag line: %q", line)
		}
	}
}

func TestExport_DOCX(t *testing.T) {
	t.Parallel()
	rr, facts := exportFixture(t)
	// Include heading, paragraph, list, GFM table, and footnotes.
	richBody := "## Executive Summary\n\nWater boils lower at altitude [f1].\n\n- Everest summit: 70 °C [f1]\n- Pressure cooker: 120 °C [f3]\n\n| Place | Boiling Point |\n| --- | --- |\n| Everest | 70 °C [f1] |\n| Cooker | 120 °C [f3] |\n"
	md, _, _ := Resolve(richBody, facts)
	rr.Report = md

	got, ct, err := ExportReport(context.Background(), rr, facts, "docx")
	if err != nil {
		t.Fatalf("ExportReport docx: %v", err)
	}
	if ct != "application/vnd.openxmlformats-officedocument.wordprocessingml.document" {
		t.Errorf("contentType = %q", ct)
	}
	zr, err := zip.NewReader(bytes.NewReader(got), int64(len(got)))
	if err != nil {
		t.Fatalf("open docx zip: %v", err)
	}
	entries := map[string]string{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open %s: %v", f.Name, err)
		}
		b, err := io.ReadAll(rc)
		_ = rc.Close() //nolint:errcheck // test read
		if err != nil {
			t.Fatalf("read %s: %v", f.Name, err)
		}
		entries[f.Name] = string(b)
	}
	for _, part := range []string{"[Content_Types].xml", "_rels/.rels", "word/document.xml"} {
		if _, ok := entries[part]; !ok {
			t.Fatalf("docx missing part %q (has %v)", part, entries)
		}
	}
	docXML := entries["word/document.xml"]
	// Verify document.xml is well-formed XML.
	dec := xml.NewDecoder(strings.NewReader(docXML))
	for {
		if _, err := dec.Token(); err != nil {
			if err == io.EOF {
				break
			}
			t.Fatalf("word/document.xml invalid XML: %v\n%s", err, docXML)
		}
	}
	for _, want := range []string{
		`w:val="Heading1"`,
		`w:val="Heading2"`,
		"<w:tbl>",
		"Executive Summary",
		"Everest",
		"https://a.example/everest",
	} {
		if !strings.Contains(docXML, want) {
			t.Errorf("word/document.xml lacks %q:\n%s", want, docXML)
		}
	}
}

func TestExport_UnknownFormat(t *testing.T) {
	t.Parallel()
	rr, facts := exportFixture(t)
	_, _, err := ExportReport(context.Background(), rr, facts, "rtf")
	if err == nil {
		t.Fatal("ExportReport rtf succeeded, want error")
	}
	msg := err.Error()
	for _, want := range []string{"rtf", "md", "csv", "bib", "ris", "docx", "pdf"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q lacks %q", msg, want)
		}
	}
}
