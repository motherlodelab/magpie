package research_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/research"
	"github.com/motherlodelab/magpie/store"
)

func TestNormalized_CorpusAndFromRun(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	fileA := filepath.Join(dir, "a.md")
	fileB := filepath.Join(dir, "b.md")
	if err := os.WriteFile(fileA, []byte("# A\n\nAlpha notes."), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileB, []byte("# B\n\nBeta notes."), 0o600); err != nil {
		t.Fatal(err)
	}

	o := valid()
	in := []string{fileB, dir, fileB, fileA}
	o.Corpus = in
	o.FromRun = "  run-123  "
	n, err := o.Normalized()
	if err != nil {
		t.Fatalf("Normalized: %v", err)
	}
	if n.FromRun != "run-123" {
		t.Errorf("FromRun = %q, want %q", n.FromRun, "run-123")
	}
	wantCorpus := []string{dir, fileA, fileB}
	slices.Sort(wantCorpus)
	if !slices.Equal(n.Corpus, wantCorpus) {
		t.Errorf("Corpus = %v, want %v", n.Corpus, wantCorpus)
	}
	// Caller's slice must never be mutated.
	if !slices.Equal(in, []string{fileB, dir, fileB, fileA}) {
		t.Errorf("caller's Corpus slice mutated: %v", in)
	}
}

func TestNormalized_CorpusRejectsInvalid(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	brokenLink := filepath.Join(t.TempDir(), "broken-link")
	if err := os.Symlink(missing, brokenLink); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		path string
	}{
		{"empty path", "   "},
		{"missing path", missing},
		{"broken symlink", brokenLink},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			o := valid()
			o.Corpus = []string{tc.path}
			n, err := o.Normalized()
			if err == nil {
				t.Fatalf("Normalized(%q) = nil error, want error naming corpus", tc.path)
			}
			if !strings.Contains(err.Error(), "corpus") {
				t.Errorf("error %q does not name corpus", err)
			}
			if !reflect.DeepEqual(n, research.Options{}) {
				t.Errorf("Normalized on error = %+v, want zero Options", n)
			}
		})
	}
}

func TestCheck_FromRunValidation(t *testing.T) {
	e := newEnv(t, nil, nil, defaultScript)

	// Unknown run ID -> refused pre-I/O naming the run ID.
	jUnknown := e.job("what did the crawl find?", func(j *research.Job) {
		j.Options.FromRun = "missing-run-42"
	})
	if err := research.Check(e.deps, jUnknown); err == nil || !strings.Contains(err.Error(), "missing-run-42") {
		t.Errorf("Check(unknown FromRun) = %v, want error naming missing-run-42", err)
	}
	if _, err := research.Run(context.Background(), e.deps, jUnknown); err == nil || !strings.Contains(err.Error(), "missing-run-42") {
		t.Errorf("Run(unknown FromRun) = %v, want error naming missing-run-42", err)
	}

	// Existing run with zero records -> refused pre-I/O naming the run ID.
	if err := e.db.BeginRun("empty-crawl-9", "crawl"); err != nil {
		t.Fatal(err)
	}
	jEmpty := e.job("what did the crawl find?", func(j *research.Job) {
		j.Options.FromRun = "empty-crawl-9"
	})
	if err := research.Check(e.deps, jEmpty); err == nil || !strings.Contains(err.Error(), "empty-crawl-9") {
		t.Errorf("Check(empty FromRun) = %v, want error naming empty-crawl-9", err)
	}
	if _, err := research.Run(context.Background(), e.deps, jEmpty); err == nil || !strings.Contains(err.Error(), "empty-crawl-9") {
		t.Errorf("Run(empty FromRun) = %v, want error naming empty-crawl-9", err)
	}

	// No research run_history row was created by refused calls.
	runs, err := e.db.ListRuns(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 || runs[0].RunID != "empty-crawl-9" {
		t.Errorf("runs after refused FromRun = %+v, want only empty-crawl-9", runs)
	}

	// Existing run with records -> passes Check.
	if err := e.db.InsertRecord("empty-crawl-9", "https://seed.example/1", `{"title":"Item 1","price":10}`); err != nil {
		t.Fatal(err)
	}
	if err := research.Check(e.deps, jEmpty); err != nil {
		t.Errorf("Check(seeded FromRun) = %v, want nil", err)
	}
}

// buildTestPDF builds a minimal valid PDF programmatically (no binary blobs).
func buildTestPDF(pageTexts ...string) []byte {
	type obj struct {
		num int
		raw string
	}
	var objs []obj
	fontNum := 3 + 2*len(pageTexts)
	kids := make([]string, len(pageTexts))
	for i, text := range pageTexts {
		pn, cn := 3+2*i, 4+2*i
		kids[i] = fmt.Sprintf("%d 0 R", pn)
		stream := "BT /F1 12 Tf 72 720 Td (" + text + ") Tj ET"
		objs = append(objs,
			obj{pn, fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents %d 0 R /Resources << /Font << /F1 %d 0 R >> >> >>", cn, fontNum)},
			obj{cn, fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(stream), stream)},
		)
	}
	objs = append(objs,
		obj{1, "<< /Type /Catalog /Pages 2 0 R >>"},
		obj{2, fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), len(pageTexts))},
		obj{fontNum, "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>"},
	)
	var buf bytes.Buffer
	offsets := map[int]int{}
	buf.WriteString("%PDF-1.4\n")
	for _, o := range objs {
		offsets[o.num] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", o.num, o.raw)
	}
	xrefOff := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n0000000000 65535 f \n", fontNum+1)
	for n := 1; n <= fontNum; n++ {
		fmt.Fprintf(&buf, "%010d 00000 n \n", offsets[n])
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", fontNum+1, xrefOff)
	return buf.Bytes()
}

func buildTestZipBytes(t *testing.T, entries map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	return buf.Bytes()
}

func buildTestDOCX(t *testing.T, heading, para string) []byte {
	t.Helper()
	docXML := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
  <w:body>
    <w:p><w:pPr><w:pStyle w:val="Heading1"/></w:pPr><w:r><w:t>%s</w:t></w:r></w:p>
    <w:p><w:r><w:t>%s</w:t></w:r></w:p>
  </w:body>
</w:document>`, heading, para)
	return buildTestZipBytes(t, map[string]string{"word/document.xml": docXML})
}

func TestResearch_CorpusLocalAndWeb(t *testing.T) {
	dir := t.TempDir()
	const (
		pdfQuote  = "Local PDF study measured a 19 percent efficiency gain in 2025"
		md1Quote  = "Internal field notes recorded battery runtime of 14 hours in cold tests"
		docxQuote = "Memo confirms Q4 unit shipments reached 85000 devices globally"
		webQuote  = "The alpha index rose 12 percent in 2025"
	)

	pdfPath := filepath.Join(dir, "annual-brief.pdf")
	md1Path := filepath.Join(dir, "notes-one.md")
	md2Path := filepath.Join(dir, "notes-two.md")
	docxPath := filepath.Join(dir, "memo.docx")
	zipPath := filepath.Join(dir, "archive.zip")

	if err := os.WriteFile(pdfPath, buildTestPDF(pdfQuote+" across pilot sites."), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(md1Path, []byte("# Field Notes\n\n"+md1Quote+" during December.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(md2Path, []byte("# Appendix\n\nSupplementary calibration methodology for sensor logs.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(docxPath, buildTestDOCX(t, "Q4 Memo", docxQuote+" according to logistics."), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(zipPath, buildTestZipBytes(t, map[string]string{"readme.txt": "not an office doc"}), 0o600); err != nil {
		t.Fatal(err)
	}

	pages := map[string]page{
		uAlpha: {200, pad(t, "Alpha report", webQuote+" across all surveyed regions, the annual report found.")},
	}
	serp := map[string][]string{
		"efficiency battery shipments alpha": {uAlpha},
		"cold battery runtime":               nil,
	}

	script := func(task, material string) (string, error) {
		switch task {
		case "plan":
			return planJSON(
				research.Angle{Question: "What do local files and web reports show?", Queries: []string{"efficiency battery shipments alpha", "cold battery runtime"}},
			), nil
		case "extract":
			src := sourceOf(material)
			switch {
			case strings.HasSuffix(src, "/annual-brief.pdf"):
				return extractJSON([]xfact{{Claim: "Local PDF study measured a 19% efficiency gain in 2025.", Quote: pdfQuote, Confidence: 0.9}}, nil, "none"), nil
			case strings.HasSuffix(src, "/notes-one.md"):
				return extractJSON([]xfact{{Claim: "Internal notes recorded 14-hour battery runtime in cold tests.", Quote: md1Quote, Confidence: 0.9}}, nil, "none"), nil
			case strings.HasSuffix(src, "/memo.docx"):
				return extractJSON([]xfact{{Claim: "Q4 unit shipments reached 85000 devices globally.", Quote: docxQuote, Confidence: 0.9}}, nil, "none"), nil
			case src == uAlpha:
				return extractJSON([]xfact{{Claim: cA, Quote: webQuote, Confidence: 0.9}}, nil, "none"), nil
			}
			return extractJSON(nil, nil, "none"), nil
		case "judge":
			return judgeJSON(material, func(string) (string, string) { return "supported", "" }), nil
		case "replan":
			return replanDone, nil
		case "write":
			var ids []string
			for _, sub := range []string{"19% efficiency", "14-hour battery", "85000 devices", "rose 12%"} {
				if id := idOf(material, sub); id != "" {
					ids = append(ids, "["+id+"]")
				}
			}
			return "Combined findings from local corpus and web " + strings.Join(ids, "") + ".", nil
		}
		return "", fmt.Errorf("unexpected task %q", task)
	}

	e := newEnv(t, pages, serp, script)
	rep, err := research.Run(context.Background(), e.deps, e.job("Combine local corpus and web findings", func(j *research.Job) {
		j.Options.Effort = "quick"
		j.Options.Corpus = []string{dir}
	}))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if rep.Status != "done" {
		t.Fatalf("status = %q, want done", rep.Status)
	}
	if rep.Plan.Local != 4 {
		t.Errorf("Plan.Local = %d, want 4 (pdf + 2 md + docx)", rep.Plan.Local)
	}
	if !slices.Contains(rep.UnreadableLocal, zipPath) {
		t.Errorf("UnreadableLocal = %v, want %q listed", rep.UnreadableLocal, zipPath)
	}
	if !strings.Contains(rep.Markdown, "Unreadable local files") || !strings.Contains(rep.Markdown, zipPath) {
		t.Errorf("Markdown missing Unreadable local files note for %q:\n%s", zipPath, rep.Markdown)
	}

	var localCited, webCited int
	for _, id := range rep.Cited {
		for _, f := range rep.Facts {
			if f.FactID != id {
				continue
			}
			if f.Status != "verified" {
				t.Errorf("cited fact %s (%s) status = %q, want verified", f.FactID, f.URL, f.Status)
			}
			switch {
			case strings.HasPrefix(f.URL, "file://"):
				localCited++
			case f.URL == uAlpha:
				webCited++
			}
		}
	}
	if localCited < 1 {
		t.Errorf("localCited = %d, want >= 1 (facts: %+v, cited: %v)", localCited, rep.Facts, rep.Cited)
	}
	if webCited < 1 {
		t.Errorf("webCited = %d, want >= 1 (facts: %+v, cited: %v)", webCited, rep.Facts, rep.Cited)
	}
	if !strings.Contains(rep.Markdown, "file://") || !strings.Contains(rep.Markdown, uAlpha) {
		t.Errorf("Markdown footnotes must include both file:// and %s:\n%s", uAlpha, rep.Markdown)
	}

	// Second run ingesting the same corpus directory on the same DB must not collide.
	rep2, err := research.Run(context.Background(), e.deps, e.job("Second run over same corpus", func(j *research.Job) {
		j.Options.Effort = "quick"
		j.Options.Corpus = []string{dir}
	}))
	if err != nil {
		t.Fatalf("second Run on same corpus: %v", err)
	}
	if rep2.Status != "done" || rep2.Plan.Local != 4 {
		t.Errorf("second run status=%q local=%d, want done / 4", rep2.Status, rep2.Plan.Local)
	}
	e.settle(t)
}

func TestResearch_FromRunRecords(t *testing.T) {
	const priorRun = "crawl-prior-7"
	serp := map[string][]string{"cobalt pricing catalog": nil}
	script := func(task, material string) (string, error) {
		switch task {
		case "plan":
			return planJSON(research.Angle{Question: "What did the prior crawl record?", Queries: []string{"cobalt pricing catalog"}}), nil
		case "extract":
			src := sourceOf(material)
			if strings.HasPrefix(src, "magpie://run/"+priorRun+"/") && strings.Contains(material, "Cobalt Sensor Pro ships with dual telemetry channels") {
				return extractJSON([]xfact{{
					Claim:      "Cobalt Sensor Pro ships with dual telemetry channels.",
					Quote:      "Cobalt Sensor Pro ships with dual telemetry channels",
					Confidence: 0.9,
				}}, nil, "none"), nil
			}
			return extractJSON(nil, nil, "none"), nil
		case "judge":
			return judgeJSON(material, func(string) (string, string) { return "supported", "" }), nil
		case "replan":
			return replanDone, nil
		case "write":
			if id := idOf(material, "dual telemetry"); id != "" {
				return "Prior crawl found that Cobalt Sensor Pro ships with dual telemetry channels [" + id + "].", nil
			}
			return "No findings.", nil
		}
		return "", fmt.Errorf("unexpected task %q", task)
	}

	e := newEnv(t, nil, serp, script)
	if err := e.db.BeginRun(priorRun, "crawl"); err != nil {
		t.Fatal(err)
	}
	seedRecs := []struct {
		url string
		rec string
	}{
		{"https://catalog.example/cobalt-1", `{"name":"Cobalt Sensor Pro","summary":"Cobalt Sensor Pro ships with dual telemetry channels","price":249}`},
		{"https://catalog.example/cobalt-2", `{"name":"Cobalt Mini","summary":"Cobalt Mini is compact for indoor pricing telemetry","price":99}`},
		{"https://catalog.example/cobalt-3", `{"url":"https://catalog.example/cobalt-3","title":"Cobalt Catalog Notes","depth":1,"markdown":"Cobalt pricing catalog updated for Q4 regional tiers."}`},
	}
	for _, sr := range seedRecs {
		if err := e.db.InsertRecord(priorRun, sr.url, sr.rec); err != nil {
			t.Fatal(err)
		}
	}

	rep, err := research.Run(context.Background(), e.deps, e.job("Summarize cobalt pricing catalog", func(j *research.Job) {
		j.Options.Effort = "quick"
		j.Options.FromRun = priorRun
	}))
	if err != nil {
		t.Fatalf("Run(--from-run): %v", err)
	}
	if rep.Status != "done" {
		t.Fatalf("status = %q, want done", rep.Status)
	}
	if rep.Plan.Local != 3 {
		t.Errorf("Plan.Local = %d, want 3 seeded records", rep.Plan.Local)
	}

	// Verify all 3 docs are stored in archive under magpie://run/<priorRun>/...
	hits, err := e.db.SearchArchive("cobalt", store.ArchiveQuery{Kind: "snapshot", RunID: rep.RunID})
	if err != nil {
		t.Fatalf("SearchArchive: %v", err)
	}
	if len(hits) != 3 {
		t.Errorf("indexed magpie:// snapshots = %d (%+v), want 3", len(hits), hits)
	}
	for _, h := range hits {
		if !strings.HasPrefix(h.URL, "magpie://run/"+priorRun+"/") {
			t.Errorf("snapshot URL = %q, want prefix magpie://run/%s/", h.URL, priorRun)
		}
	}

	// Verify at least one magpie://run/... fact was verified and cited.
	citedMagpie := false
	for _, id := range rep.Cited {
		for _, f := range rep.Facts {
			if f.FactID == id && strings.HasPrefix(f.URL, "magpie://run/"+priorRun+"/") && f.Status == "verified" {
				citedMagpie = true
			}
		}
	}
	if !citedMagpie {
		t.Errorf("expected a verified cited fact from magpie://run/%s/; cited=%v facts=%+v", priorRun, rep.Cited, rep.Facts)
	}
	if !strings.Contains(rep.Markdown, "magpie://run/"+priorRun+"/") {
		t.Errorf("Markdown missing magpie://run/%s/ footnote:\n%s", priorRun, rep.Markdown)
	}
	e.settle(t)
}

func TestResearch_LocalReadsMakeNoRequests(t *testing.T) {
	dir := t.TempDir()
	const (
		localQuote = "Local memorandum verified zero network egress for corpus reads"
		priorQuote = "Prior crawl record confirmed local archive snapshot grounding"
		webQuote   = "Web benchmark measured latency across distributed nodes"
	)
	if err := os.WriteFile(filepath.Join(dir, "memo.md"), []byte("# Local Memo\n\n"+localQuote+".\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var httpLog []string
	var fetchLog []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		httpLog = append(httpLog, r.URL.String())
		mu.Unlock()
		switch r.URL.Path {
		case "/search":
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"results":[{"title":"Web","url":"https://web.example/bench","content":""}]}`) //nolint:errcheck // test server
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	webPages := map[string]page{
		"https://web.example/bench": {200, pad(t, "Web Bench", webQuote+" during Q4.")},
	}
	innerCorpus := &corpus{pages: webPages, hits: map[string]int{}, reqs: map[string]fetch.FetchRequest{}}
	countingFetcher := fetcherFunc(func(ctx context.Context, req fetch.FetchRequest) (*fetch.FetchResponse, error) {
		mu.Lock()
		fetchLog = append(fetchLog, req.URL)
		mu.Unlock()
		return innerCorpus.Fetch(ctx, req)
	})

	script := func(task, material string) (string, error) {
		switch task {
		case "plan":
			return planJSON(research.Angle{Question: "Verify local grounding", Queries: []string{"local archive benchmark"}}), nil
		case "extract":
			src := sourceOf(material)
			switch {
			case strings.HasPrefix(src, "file://"):
				return extractJSON([]xfact{{Claim: "Local memo verified zero network egress.", Quote: localQuote, Confidence: 0.9}}, nil, "none"), nil
			case strings.HasPrefix(src, "magpie://"):
				return extractJSON([]xfact{{Claim: "Prior crawl confirmed local archive grounding.", Quote: priorQuote, Confidence: 0.9}}, nil, "none"), nil
			case src == "https://web.example/bench":
				return extractJSON([]xfact{{Claim: "Web benchmark measured latency.", Quote: webQuote, Confidence: 0.9}}, nil, "none"), nil
			}
			return extractJSON(nil, nil, "none"), nil
		case "judge":
			return judgeJSON(material, func(string) (string, string) { return "supported", "" }), nil
		case "replan":
			return replanDone, nil
		case "write":
			var ids []string
			for _, sub := range []string{"zero network egress", "local archive grounding", "measured latency"} {
				if id := idOf(material, sub); id != "" {
					ids = append(ids, "["+id+"]")
				}
			}
			return "Verified " + strings.Join(ids, "") + ".", nil
		}
		return "", fmt.Errorf("unexpected task %q", task)
	}

	e := newEnv(t, nil, nil, script)
	t.Setenv("MAGPIE_SEARXNG_URL", srv.URL)
	e.deps.Fetcher = countingFetcher

	const priorRun = "prior-net-guard"
	if err := e.db.BeginRun(priorRun, "crawl"); err != nil {
		t.Fatal(err)
	}
	if err := e.db.InsertRecord(priorRun, "https://prior.example/doc", `{"note":"`+priorQuote+`"}`); err != nil {
		t.Fatal(err)
	}

	rep, err := research.Run(context.Background(), e.deps, e.job("Check zero network for local reads", func(j *research.Job) {
		j.Options.Effort = "quick"
		j.Options.Corpus = []string{dir}
		j.Options.FromRun = priorRun
	}))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if rep.Status != "done" {
		t.Fatalf("status = %q, want done", rep.Status)
	}

	mu.Lock()
	defer mu.Unlock()
	// Vacuity guard: web search was called >= 1 time.
	if len(httpLog) < 1 {
		t.Fatalf("httpLog = %v, want >= 1 web search request (vacuity guard)", httpLog)
	}
	// Zero requests for file: or magpie: URLs at either the HTTP server or the Fetcher.
	for _, u := range append(slices.Clone(httpLog), fetchLog...) {
		if strings.HasPrefix(u, "file:") || strings.HasPrefix(u, "magpie:") || strings.Contains(u, "file://") || strings.Contains(u, "magpie://") {
			t.Errorf("local URL reached network/fetcher: %q", u)
		}
	}
	// Vacuity guard: both file:// and magpie:// facts were actually read and verified.
	var sawFile, sawMagpie bool
	for _, f := range rep.Facts {
		if f.Status == "verified" && strings.HasPrefix(f.URL, "file://") {
			sawFile = true
		}
		if f.Status == "verified" && strings.HasPrefix(f.URL, "magpie://") {
			sawMagpie = true
		}
	}
	if !sawFile || !sawMagpie {
		t.Errorf("vacuity guard failed: sawFile=%v sawMagpie=%v (facts: %+v)", sawFile, sawMagpie, rep.Facts)
	}
}

type fetcherFunc func(context.Context, fetch.FetchRequest) (*fetch.FetchResponse, error)

func (f fetcherFunc) Fetch(ctx context.Context, req fetch.FetchRequest) (*fetch.FetchResponse, error) {
	return f(ctx, req)
}

func TestResearch_WebOnlyJSONUnchanged(t *testing.T) {
	pages := e2ePages(t)
	e := newEnv(t, pages, e2eSerp, defaultScript)
	rep, err := research.Run(context.Background(), e.deps, e2eJob(e, nil))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{`"unreadable_local"`, `"local":`} {
		if strings.Contains(string(raw), forbidden) {
			t.Errorf("web-only Report JSON contains %s:\n%s", forbidden, raw)
		}
	}
	rr, err := e.db.GetResearchRun(rep.RunID)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{`"corpus"`, `"from_run"`} {
		if strings.Contains(rr.Options, forbidden) {
			t.Errorf("web-only stored Options JSON contains %s:\n%s", forbidden, rr.Options)
		}
	}
	e.settle(t)
}

func TestResearch_CorpusExtensionsBrokenAndSymlinks(t *testing.T) {
	dir := t.TempDir()
	outsideDir := t.TempDir()
	outsideSecret := filepath.Join(outsideDir, "secret.md")
	if err := os.WriteFile(outsideSecret, []byte("# Secret\n\nOutside symlinked secret phrase never ingested.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideSecret, filepath.Join(dir, "link.md")); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, "plain.txt"), []byte("Plain text note about aurora telemetry readings.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "page.html"), pad(t, "Aurora Page", "HTML article describing aurora telemetry readings in detail."), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "metrics.csv"), []byte("region,aurora_score\nnorth,98\nsouth,87\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "data.xml"), []byte(`<?xml version="1.0"?><report><title>Aurora XML</title><note>XML aurora telemetry verified</note></report>`), 0o600); err != nil {
		t.Fatal(err)
	}
	badPDF := filepath.Join(dir, "corrupt.pdf")
	if err := os.WriteFile(badPDF, []byte("%PDF-1.4\nthis is truncated garbage"), 0o600); err != nil {
		t.Fatal(err)
	}

	script := func(task, material string) (string, error) {
		switch task {
		case "plan":
			return planJSON(research.Angle{Question: "Check aurora telemetry", Queries: []string{"aurora"}}), nil
		case "extract":
			return extractJSON(nil, nil, "none"), nil
		case "replan":
			return replanDone, nil
		}
		return "", fmt.Errorf("unexpected task %q", task)
	}

	e := newEnv(t, nil, map[string][]string{"aurora": nil}, script)
	rep, err := research.Run(context.Background(), e.deps, e.job("Check aurora telemetry", func(j *research.Job) {
		j.Options.Effort = "quick"
		j.Options.Corpus = []string{dir}
	}))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if rep.Plan.Local != 4 {
		t.Errorf("Plan.Local = %d, want 4 (txt + html + csv + xml; symlink skipped, corrupt pdf unreadable)", rep.Plan.Local)
	}
	if !slices.Contains(rep.UnreadableLocal, badPDF) {
		t.Errorf("UnreadableLocal = %v, want corrupt PDF %q", rep.UnreadableLocal, badPDF)
	}
	// Symlinked file outside corpus dir must never be ingested into archive.
	hits, err := e.db.SearchArchive("symlinked", store.ArchiveQuery{Kind: "snapshot", RunID: rep.RunID})
	if err != nil {
		t.Fatalf("SearchArchive: %v", err)
	}
	if len(hits) != 0 {
		t.Errorf("symlinked outside file was ingested: %+v", hits)
	}
	e.settle(t)
}
