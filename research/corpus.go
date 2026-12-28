package research

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/store"
)

const maxLocalFileBytes = 50 << 20

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// isLocalURL reports whether rawURL uses one of the local grounding schemes
// (file: for corpus files, magpie: for prior-crawl records). Local URLs are
// read exclusively from stored snapshots and must never reach the HTTP fetcher
// or browser.
func isLocalURL(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	return u.Scheme == "file" || u.Scheme == "magpie"
}

func fileURL(abs string) string {
	p := filepath.ToSlash(abs)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return (&url.URL{Scheme: "file", Path: p}).String()
}

// sourceLabel returns the short source name shown to the writer and in
// findings. For http(s) URLs it matches regDomain(hostOf(u)) verbatim so
// web-only runs remain byte-identical.
func sourceLabel(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err == nil {
		switch u.Scheme {
		case "file":
			if base := path.Base(u.Path); base != "" && base != "." && base != "/" {
				return "local/" + base
			}
			return "local"
		case "magpie":
			if trimmed := strings.TrimPrefix(u.Path, "/"); trimmed != "" {
				runID, _, _ := strings.Cut(trimmed, "/")
				if runID != "" {
					return "run/" + runID
				}
			}
			return "local"
		}
	}
	return regDomain(hostOf(rawURL))
}

func corpusContentType(ext string) (contentType string, isMarkdownText, supported bool) {
	switch strings.ToLower(ext) {
	case ".md", ".txt":
		return "", true, true
	case ".pdf":
		return "application/pdf", false, true
	case ".docx":
		return "application/vnd.openxmlformats-officedocument.wordprocessingml.document", false, true
	case ".xlsx":
		return "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", false, true
	case ".html", ".htm":
		return "text/html", false, true
	case ".csv":
		return "text/csv", false, true
	case ".xml":
		return "application/xml", false, true
	default:
		return "", false, false
	}
}

// ErrCorpusDisallowed marks a headless surface (MCP or REST API) refusing
// local corpus paths because MAGPIE_CORPUS_ROOT is unset or a requested path
// escapes the configured root.
var ErrCorpusDisallowed = errors.New("research: headless corpus access is disabled")

// CheckHeadlessCorpus enforces a server-side opt-in and directory containment
// gate for headless surfaces (MCP, REST API). Empty paths are always allowed.
// When non-empty, MAGPIE_CORPUS_ROOT must name an existing directory and every
// requested path must stay within it without symlink escapes.
func CheckHeadlessCorpus(paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	rootRaw := strings.TrimSpace(os.Getenv("MAGPIE_CORPUS_ROOT"))
	if rootRaw == "" {
		return fmt.Errorf("%w: set MAGPIE_CORPUS_ROOT to an allowed directory to opt in", ErrCorpusDisallowed)
	}
	absRoot, err := filepath.Abs(rootRaw)
	if err != nil {
		return fmt.Errorf("%w: invalid MAGPIE_CORPUS_ROOT: %v", ErrCorpusDisallowed, err)
	}
	realRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return fmt.Errorf("%w: invalid MAGPIE_CORPUS_ROOT: %v", ErrCorpusDisallowed, err)
	}
	rfi, err := os.Stat(realRoot)
	if err != nil || !rfi.IsDir() {
		return fmt.Errorf("%w: MAGPIE_CORPUS_ROOT must be an existing directory", ErrCorpusDisallowed)
	}
	for _, raw := range paths {
		p := strings.TrimSpace(raw)
		if p == "" {
			return fmt.Errorf("research: corpus: empty path")
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			return fmt.Errorf("%w: path outside MAGPIE_CORPUS_ROOT", ErrCorpusDisallowed)
		}
		// Check lexical containment before any filesystem stat so callers
		// cannot probe arbitrary host path existence outside MAGPIE_CORPUS_ROOT.
		if !isWithinRoot(absRoot, abs) && !isWithinRoot(realRoot, abs) {
			return fmt.Errorf("%w: path %q is outside MAGPIE_CORPUS_ROOT", ErrCorpusDisallowed, p)
		}
		lfi, err := os.Lstat(abs)
		if err != nil {
			return fmt.Errorf("research: corpus: %q: %w", p, err)
		}
		if lfi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: symlink %q is not allowed", ErrCorpusDisallowed, p)
		}
		resolved, err := filepath.EvalSymlinks(abs)
		if err != nil {
			return fmt.Errorf("research: corpus: %q: %w", p, err)
		}
		if !isWithinRoot(realRoot, resolved) {
			return fmt.Errorf("%w: path %q escapes MAGPIE_CORPUS_ROOT", ErrCorpusDisallowed, p)
		}
	}
	return nil
}

func isWithinRoot(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// ingestLocal ingests all configured Corpus paths and FromRun records into
// snapshots + run_snapshots + archive_docs before planning begins.
func (r *run) ingestLocal(ctx context.Context) error {
	seen := map[string]bool{}
	for _, root := range r.o.Corpus {
		if err := ctx.Err(); err != nil {
			return err
		}
		fi, err := os.Lstat(root)
		if err != nil {
			r.unreadableLocal = append(r.unreadableLocal, root)
			continue
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			r.unreadableLocal = append(r.unreadableLocal, root)
			continue
		}
		if fi.Mode().IsRegular() {
			if err := r.ingestCorpusFile(ctx, root, seen); err != nil {
				return err
			}
			continue
		}
		if err := filepath.WalkDir(root, func(p string, d fs.DirEntry, werr error) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if werr != nil {
				r.unreadableLocal = append(r.unreadableLocal, p)
				return nil
			}
			if d.Type()&os.ModeSymlink != 0 {
				return nil // non-symlinking walk
			}
			if d.IsDir() {
				return nil
			}
			if !d.Type().IsRegular() {
				return nil
			}
			return r.ingestCorpusFile(ctx, p, seen)
		}); err != nil {
			return err
		}
	}

	if r.o.FromRun != "" {
		if err := r.ingestFromRun(ctx, r.o.FromRun); err != nil {
			return err
		}
	}
	return nil
}

func (r *run) ingestCorpusFile(ctx context.Context, filePath string, seen map[string]bool) error {
	if seen[filePath] {
		return nil
	}
	seen[filePath] = true

	ct, isText, supported := corpusContentType(filepath.Ext(filePath))
	if !supported {
		r.unreadableLocal = append(r.unreadableLocal, filePath)
		return nil
	}
	data, err := readBoundedFile(filePath, maxLocalFileBytes)
	if err != nil {
		r.unreadableLocal = append(r.unreadableLocal, filePath)
		return nil
	}

	u := fileURL(filePath)
	var md, title string
	if isText {
		md = strings.TrimSpace(string(bytes.TrimPrefix(data, utf8BOM)))
		title = strings.TrimSuffix(filepath.Base(filePath), filepath.Ext(filePath))
	} else {
		cleaned, cerr := clean.Clean(ctx, clean.RawPage{
			HTML:        data,
			URL:         u,
			FinalURL:    u,
			ContentType: ct,
		})
		if cerr != nil {
			r.unreadableLocal = append(r.unreadableLocal, filePath)
			return nil
		}
		md = strings.TrimSpace(cleaned.Markdown)
		title = cleaned.Title
	}
	if md == "" {
		r.unreadableLocal = append(r.unreadableLocal, filePath)
		return nil
	}
	pin, err := r.d.DB.RecordRunSnapshot(r.id, u, md)
	if err != nil {
		return err
	}
	r.recordLocalDoc(u, pin, title)
	return nil
}

func readBoundedFile(path string, maxBytes int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }() //nolint:errcheck // read-only; close error unactionable
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("file exceeds %d bytes", maxBytes)
	}
	return data, nil
}

func (r *run) ingestFromRun(ctx context.Context, fromRun string) error {
	urlCounts := map[string]int{}
	for offset := 0; ; {
		if err := ctx.Err(); err != nil {
			return err
		}
		recs, err := r.d.DB.ListRecords(fromRun, offset, store.MaxRecordPage)
		if err != nil {
			return fmt.Errorf("research: from_run %q: %w", fromRun, err)
		}
		if len(recs) == 0 {
			break
		}
		for _, rec := range recs {
			urlCounts[rec.URL]++
			u := fmt.Sprintf("magpie://run/%s/%s", fromRun, rec.URL)
			if n := urlCounts[rec.URL]; n > 1 {
				u = fmt.Sprintf("%s#record-%d", u, n)
			}
			title, md := renderRecordMarkdown(rec)
			if strings.TrimSpace(md) == "" {
				continue
			}
			pin, err := r.d.DB.RecordRunSnapshot(r.id, u, md)
			if err != nil {
				return err
			}
			r.recordLocalDoc(u, pin, title)
		}
		if len(recs) < store.MaxRecordPage {
			break
		}
		offset += len(recs)
	}
	return nil
}

// renderRecordMarkdown renders one stored crawl record into deterministic
// key/value markdown (or title + markdown body for corpus-mode records).
func renderRecordMarkdown(rec store.Record) (title, md string) {
	title = rec.URL
	var obj map[string]any
	if err := json.Unmarshal([]byte(rec.RecordJSON), &obj); err != nil || len(obj) == 0 {
		raw := strings.TrimSpace(rec.RecordJSON)
		if raw == "" {
			return title, ""
		}
		return title, fmt.Sprintf("# %s\n\n%s\n", title, raw)
	}

	if t, ok := obj["title"].(string); ok && strings.TrimSpace(t) != "" {
		title = strings.TrimSpace(t)
	} else if n, ok := obj["name"].(string); ok && strings.TrimSpace(n) != "" {
		title = strings.TrimSpace(n)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n", title)
	if rec.URL != "" {
		fmt.Fprintf(&b, "\n- **source_url**: %s\n", rec.URL)
	}

	var corpusMD string
	keys := make([]string, 0, len(obj))
	for k := range obj {
		if k == "markdown" {
			if s, ok := obj[k].(string); ok && strings.TrimSpace(s) != "" {
				corpusMD = strings.TrimSpace(s)
				continue
			}
		}
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		val := formatRecordValue(obj[k])
		if val == "" {
			continue
		}
		fmt.Fprintf(&b, "- **%s**: %s\n", k, val)
	}
	if corpusMD != "" {
		b.WriteByte('\n')
		b.WriteString(corpusMD)
		b.WriteByte('\n')
	}
	return title, b.String()
}

func formatRecordValue(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(x)
	case bool, float64:
		return fmt.Sprintf("%v", x)
	default:
		b, err := json.Marshal(x)
		if err != nil {
			return fmt.Sprintf("%v", x)
		}
		return string(b)
	}
}

func (r *run) recordLocalDoc(u string, pin time.Time, title string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.localCount++
	r.localPins[u] = pin
	r.localTitles[u] = title
}

func (r *run) localMeta(u string) (pin time.Time, pinned bool, title string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	pin, pinned = r.localPins[u]
	title = r.localTitles[u]
	return pin, pinned, title
}

// searchLocal retrieves ranked local snapshot URLs for q using the run's
// FTS5 archive index. Costs zero tool calls and zero network requests.
func (r *run) searchLocal(q string) []string {
	hits, err := r.d.DB.SearchArchive(q, store.ArchiveQuery{
		Kind:  "snapshot",
		RunID: r.id,
		Limit: hitsPerSearch,
	})
	if err != nil && !errors.Is(err, store.ErrEmptyArchiveQuery) {
		r.warn("local archive search: %v", err)
		return nil
	}
	urls := filterLocalHits(hits)
	if len(urls) >= readsPerSearch {
		return urls
	}
	// Implicit AND in FTS5 can miss multi-word queries whose terms span local
	// and web sources; append term-level RRF matches via the same SearchArchive
	// seam while keeping exact full-query matches ranked first.
	terms := queryTerms(q)
	if len(terms) <= 1 {
		return urls
	}
	seen := make(map[string]bool, len(urls))
	for _, u := range urls {
		seen[u] = true
	}
	type acc struct {
		score float64
		best  int
	}
	byURL := map[string]*acc{}
	for _, term := range terms {
		th, terr := r.d.DB.SearchArchive(term, store.ArchiveQuery{
			Kind:  "snapshot",
			RunID: r.id,
			Limit: hitsPerSearch,
		})
		if terr != nil {
			continue
		}
		for i, u := range filterLocalHits(th) {
			if seen[u] {
				continue
			}
			rank := i + 1
			a := byURL[u]
			if a == nil {
				a = &acc{best: rank}
				byURL[u] = a
			}
			a.score += 1.0 / float64(60+rank)
			a.best = min(a.best, rank)
		}
	}
	type ranked struct {
		u     string
		score float64
		best  int
	}
	rs := make([]ranked, 0, len(byURL))
	for u, a := range byURL {
		rs = append(rs, ranked{u: u, score: a.score, best: a.best})
	}
	slices.SortFunc(rs, func(x, y ranked) int {
		return cmp.Or(cmp.Compare(y.score, x.score), cmp.Compare(x.best, y.best), strings.Compare(x.u, y.u))
	})
	for _, item := range rs {
		if len(urls) >= hitsPerSearch {
			break
		}
		urls = append(urls, item.u)
	}
	return urls
}

func filterLocalHits(hits []store.ArchiveHit) []string {
	seen := map[string]bool{}
	var out []string
	for _, h := range hits {
		if !isLocalURL(h.URL) || seen[h.URL] {
			continue
		}
		seen[h.URL] = true
		out = append(out, h.URL)
	}
	return out
}

func queryTerms(q string) []string {
	seen := map[string]bool{}
	var out []string
	for _, f := range strings.Fields(strings.ToLower(q)) {
		t := strings.Trim(f, `.,;:!?"'()[]`)
		if utf8.RuneCountInString(t) < 2 || seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, t)
	}
	return out
}

// pickLocal selects up to readsPerSearch unvisited local URLs for q and marks
// them visited.
func (r *run) pickLocal(q string) []string {
	ranked := r.searchLocal(q)
	if len(ranked) == 0 {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, u := range ranked {
		if len(out) == readsPerSearch {
			break
		}
		if !r.visited[u] {
			r.visited[u] = true
			out = append(out, u)
		}
	}
	return out
}

// readLocal reads a local file:// or magpie:// snapshot directly from SQLite
// without ever invoking the HTTP fetcher, browser, robots checker, or tool
// budget. Quotes are verified against the stored snapshot identically to web
// reads.
func (r *run) readLocal(ctx context.Context, a Angle, u, target string) (int, []task, error) {
	if err := r.syncControl(); err != nil {
		return 0, nil, err
	}
	pin, pinned, title := r.localMeta(u)
	var snap store.Snapshot
	var ok bool
	var err error
	if pinned {
		snap, ok, err = r.d.DB.SnapshotAt(u, pin)
	} else {
		snap, ok, err = r.d.DB.LatestSnapshot(u)
	}
	if err != nil {
		return 0, nil, err
	}
	if !ok || strings.TrimSpace(snap.Markdown) == "" {
		return 0, nil, nil
	}
	if _, err := r.d.DB.Enqueue(r.id, []string{u}, 0); err != nil {
		return 0, nil, err
	}
	r.emit(Event{Stage: "read", URL: u})
	n, front, err := r.extractPage(ctx, a, u, title, snap.Markdown, snap.CheckedAt, target, false)
	if err != nil {
		return 0, nil, err
	}
	return n, front, r.d.DB.MarkDone(r.id, store.URLHash(u))
}

func appendUnreadableLocal(md string, paths []string) string {
	if len(paths) == 0 {
		return md
	}
	var b strings.Builder
	b.WriteString(strings.TrimRight(md, " \n"))
	b.WriteString("\n\n## Unreadable local files\n\n")
	for _, p := range paths {
		fmt.Fprintf(&b, "- %s\n", p)
	}
	return b.String()
}
