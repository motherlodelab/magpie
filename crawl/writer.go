package crawl

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/motherlodelab/magpie/core"
	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/store"
)

// writer serializes PageResults. jsonl streams; json buffers the full array
// (ponytail: a 100k-page --format json crawl holds all records in RAM —
// ceiling = large crawls must use jsonl).
type writer struct {
	format string
	corpus bool
	out    io.Writer // os.Stdout, or a *lazyOut for --out
	enc    *json.Encoder
	csvW   *csv.Writer
	cols   []string
	header bool
	buf    []any
	db     *store.DB
	runID  string
	n      int
}

// lazyOut is --out: created on the first write, never before. A run that
// ends without a record leaves a pre-existing file untouched and creates
// nothing (robots aborts, no-catalog, transport failures used to wipe it).
// The path is still validated at construction — parent directory present
// and writable (probed by creating and removing a temp file), an existing
// regular-file target writable — so a bad --out fails before the first
// page fetch, exactly as the eager os.Create did. Non-regular targets
// (/dev/null from MCP, FIFOs) are not probed; the first write owns them.
type lazyOut struct {
	path string
	f    *os.File
}

func newLazyOut(path string) (*lazyOut, error) {
	fi, err := os.Stat(path)
	switch {
	case err == nil && fi.IsDir():
		return nil, fmt.Errorf("crawl: create out: open %s: is a directory", path)
	case err == nil:
		// Writable now, without truncating: a read-only target fails here,
		// before the first page fetch, not on the first record. Regular
		// files only — opening a FIFO blocks until a reader attaches.
		if fi.Mode().IsRegular() {
			f, oerr := os.OpenFile(path, os.O_WRONLY, 0)
			if oerr != nil {
				return nil, fmt.Errorf("crawl: create out: %w", oerr)
			}
			_ = f.Close() //nolint:errcheck // probe only; nothing was written
		}
	case errors.Is(err, fs.ErrNotExist):
		dir := filepath.Dir(path)
		di, derr := os.Stat(dir)
		switch {
		case derr != nil:
			return nil, fmt.Errorf("crawl: create out: %w", derr)
		case !di.IsDir():
			return nil, fmt.Errorf("crawl: create out: %s: not a directory", dir)
		}
		// Prove the directory is writable now (mode bits are not enough:
		// ACLs, root, Windows) — the first record is too late to find out.
		tf, terr := os.CreateTemp(dir, ".magpie-out-*")
		if terr != nil {
			return nil, fmt.Errorf("crawl: create out: %w", terr)
		}
		_ = tf.Close()           //nolint:errcheck // probe only; nothing was written
		_ = os.Remove(tf.Name()) //nolint:errcheck // probe only
	default:
		return nil, fmt.Errorf("crawl: create out: %w", err)
	}
	return &lazyOut{path: path}, nil
}

func (l *lazyOut) Write(p []byte) (int, error) {
	if l.f == nil {
		f, err := os.Create(l.path)
		if err != nil {
			return 0, err
		}
		l.f = f
	}
	return l.f.Write(p)
}

// close is a no-op when nothing was written: no file was created.
func (l *lazyOut) close() error {
	if l.f == nil {
		return nil
	}
	return l.f.Close()
}

func newWriter(outPath, format string, sch *extract.Schema, db *store.DB, runID string, corpus bool) (*writer, error) {
	w := &writer{format: format, db: db, runID: runID, corpus: corpus}
	if outPath == "" {
		w.out = os.Stdout
	} else {
		lo, err := newLazyOut(outPath)
		if err != nil {
			return nil, err
		}
		w.out = lo
	}
	switch format {
	case "jsonl", "json":
		w.enc = json.NewEncoder(w.out)
	case "csv":
		w.cols = csvColumns(sch)
		w.csvW = csv.NewWriter(w.out)
	case "sqlite":
		if err := db.ExecRaw(`CREATE TABLE IF NOT EXISTS records(run_id TEXT NOT NULL, url TEXT NOT NULL, record_json TEXT NOT NULL, ts TEXT NOT NULL)`); err != nil {
			w.closeQuiet()
			return nil, err
		}
	default:
		w.closeQuiet()
		return nil, fmt.Errorf("crawl: format %q must be jsonl|json|csv|sqlite", format)
	}
	return w, nil
}

// csvCell defuses spreadsheet formulas in scraped text (QA C7): a leading
// = + - @ TAB CR gets a ' prefix, unless the cell is a plain number
// ("-5.00" stays a number).
func csvCell(s string) string {
	if s == "" || !strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return s
	}
	if _, err := strconv.ParseFloat(s, 64); err == nil {
		return s
	}
	return "'" + s
}

// csvColumns = schema required[] then remaining sorted (deterministic).
func csvColumns(sch *extract.Schema) []string {
	obj, ok := sch.Raw.(map[string]any)
	if !ok {
		return nil
	}
	props, _ := obj["properties"].(map[string]any)
	var required []string
	if req, ok := obj["required"].([]any); ok {
		for _, r := range req {
			if s, ok := r.(string); ok {
				required = append(required, s)
			}
		}
	}
	rest := []string{}
	inReq := map[string]bool{}
	for _, r := range required {
		inReq[r] = true
	}
	for name := range props {
		if !inReq[name] {
			rest = append(rest, name)
		}
	}
	sort.Strings(rest)
	return append(required, rest...)
}

// record is the single home for the JSON envelope: the writer encodes
// exactly this, and the sink hands the same object to OnRecord (exporter
// tee), so the two streams can never drift apart in shape. Corpus mode
// emits {url,title,depth,markdown}; extracted mode {url,extracted}.
func (w *writer) record(r core.PageResult) map[string]any {
	if w.corpus {
		return map[string]any{"url": r.Task.URL, "title": r.Title, "depth": r.Task.Depth, "markdown": r.Text}
	}
	return map[string]any{"url": r.Task.URL, "extracted": r.Record}
}

func (w *writer) write(r core.PageResult) error {
	url := r.Task.URL
	switch w.format {
	case "jsonl":
		if err := w.enc.Encode(w.record(r)); err != nil {
			return fmt.Errorf("crawl: jsonl encode: %w", err)
		}
		w.n++
		return nil
	case "json":
		w.buf = append(w.buf, w.record(r))
		w.n++
		return nil
	case "csv":
		if !w.header {
			if err := w.csvW.Write(w.cols); err != nil {
				return fmt.Errorf("crawl: csv header: %w", err)
			}
			w.header = true
		}
		row := make([]string, len(w.cols))
		for i, c := range w.cols {
			v, ok := r.Record[c]
			if !ok || v == nil {
				continue
			}
			switch t := v.(type) {
			case string:
				row[i] = csvCell(t)
			case float64, float32, int, int64, bool:
				row[i] = fmt.Sprintf("%v", t)
			default:
				// Covers json.Number and any decoded scalar the switch
				// missed without rejecting nested maps/slices below.
				if _, isMap := v.(map[string]any); isMap {
					return fmt.Errorf("crawl: csv: nested value in field %q (flat schemas only)", c)
				}
				if _, isSlice := v.([]any); isSlice {
					return fmt.Errorf("crawl: csv: nested value in field %q (flat schemas only)", c)
				}
				row[i] = strings.TrimSpace(fmt.Sprintf("%v", t))
			}
		}
		if err := w.csvW.Write(row); err != nil {
			return fmt.Errorf("crawl: csv write: %w", err)
		}
		w.n++
		return nil
	case "sqlite":
		raw, err := json.Marshal(r.Record)
		if err != nil {
			return fmt.Errorf("crawl: marshal record: %w", err)
		}
		if err := w.db.InsertRecord(w.runID, url, string(raw)); err != nil {
			return err
		}
		w.n++
		return nil
	}
	return fmt.Errorf("crawl: unknown format %q", w.format)
}

func (w *writer) close() error {
	var err error
	switch w.format {
	case "jsonl":
		// streamed; nothing to flush
	case "json":
		buf := w.buf
		if buf == nil {
			buf = []any{}
		}
		if err = w.enc.Encode(buf); err != nil {
			err = fmt.Errorf("crawl: json encode: %w", err)
		}
	case "csv":
		w.csvW.Flush()
		if err = w.csvW.Error(); err != nil {
			err = fmt.Errorf("crawl: csv write: %w", err)
		}
	}
	if cerr := w.closeFile(); cerr != nil && err == nil {
		err = cerr
	}
	return err
}

func (w *writer) count() int {
	if w.format == "json" {
		return len(w.buf)
	}
	return w.n
}

func (w *writer) closeQuiet() {
	_ = w.closeFile() //nolint:errcheck // error-path cleanup; close error unactionable
}

// closeFile closes a *lazyOut (stdout is never closed here).
func (w *writer) closeFile() error {
	if lo, ok := w.out.(*lazyOut); ok {
		return lo.close()
	}
	return nil
}
