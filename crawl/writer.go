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

	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/core"
	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/selector"
	"github.com/motherlodelab/magpie/store"
	"github.com/motherlodelab/magpie/xlsx"
	"github.com/parquet-go/parquet-go"
)

// writer serializes PageResults. Every format streams: jsonl per line;
// json as '[' on the first record, ',' between records, ']' at close —
// O(1) RAM, byte-identical to the array a buffered encoder produced;
// csv per row (csv.Writer's own flush at close); sqlite per insert.
type writer struct {
	format   string
	corpus   bool
	out      io.Writer // os.Stdout, or a *lazyOut for --out
	enc      *json.Encoder
	csvW     *csv.Writer
	cols     []string
	jsonCols map[string]bool
	header   bool
	// started: json wrote its '[' (the first record); close() then owes
	// the matching ']' — or "[]" for an empty run.
	started bool
	// chunk (corpus + --chunk): each page's markdown fans out into RAG
	// records instead of one {url,title,depth,markdown} line.
	chunk *clean.ChunkOptions
	// xlsx and parquet: one sheet / one file over w.out, columns in
	// csvColumns order (built at construction from the schema).
	xw      *xlsx.Writer
	pq      *parquet.GenericWriter[any]
	pqCols  []string
	pqKinds []parquetKind
	db      *store.DB
	runID   string
	n       int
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
	var out io.Writer = os.Stdout
	if outPath != "" {
		lo, err := newLazyOut(outPath)
		if err != nil {
			return nil, err
		}
		out = lo
	}
	return newWriterTo(out, format, sch, db, runID, corpus)
}

// newWriterTo is newWriter over an explicit sink (a pipe, a buffer, a
// file the caller owns) — the batch streaming facade builds on it.
func newWriterTo(out io.Writer, format string, sch *extract.Schema, db *store.DB, runID string, corpus bool) (*writer, error) {
	w := &writer{format: format, db: db, runID: runID, corpus: corpus, out: out}
	switch format {
	case "jsonl":
		w.enc = json.NewEncoder(w.out)
	case "json":
		// Framed by write/close with json.Marshal per record — see write.
	case "csv":
		w.cols = csvColumns(sch)
		w.jsonCols = jsonColumns(sch)
		w.csvW = csv.NewWriter(w.out)
	case "sqlite":
		// The records table exists from store.Open (the DDL moved there with
		// ListRecords/CountRecords); rows go in through db.InsertRecord.
	case "xlsx":
		w.cols = csvColumns(sch)
		xw, err := xlsx.New(w.out, w.cols)
		if err != nil {
			w.closeQuiet()
			return nil, err
		}
		w.xw = xw
	case "parquet":
		var schema *parquet.Schema
		schema, w.pqKinds = parquetSchema(sch)
		w.pqCols = csvColumns(sch)
		w.pq = parquet.NewGenericWriter[any](w.out, schema)
	default:
		w.closeQuiet()
		return nil, fmt.Errorf("crawl: format %q must be jsonl|json|csv|sqlite|xlsx|parquet", format)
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
// A list schema's columns are its ITEM fields (item required[] first, then
// sorted): rows are items, so the "flat schemas only" rule applies per item
// and the array itself never reaches the csv writer.
func csvColumns(sch *extract.Schema) []string {
	if name, ok := selector.ListProperty(sch); ok {
		item := sch.Raw.(map[string]any)["properties"].(map[string]any)[name].(map[string]any)["items"].(map[string]any) //nolint:forcetypeassert // shape proven by ListProperty
		return columnsOf(item)
	}
	return columnsOf(rootOf(sch))
}

// jsonColumns returns the set of column names whose schema property has
// type "array" (multi-array top-level columns or nested sub-array columns),
// which tabular sinks serialize as JSON strings instead of rejecting.
func jsonColumns(sch *extract.Schema) map[string]bool {
	if sch == nil {
		return nil
	}
	obj := rootOf(sch)
	if name, ok := selector.ListProperty(sch); ok {
		obj = obj["properties"].(map[string]any)[name].(map[string]any)["items"].(map[string]any) //nolint:forcetypeassert // shape proven by ListProperty
	}
	props, _ := obj["properties"].(map[string]any)
	out := map[string]bool{}
	for k, p := range props {
		if m, ok := p.(map[string]any); ok && m["type"] == "array" {
			out[k] = true
		}
	}
	return out
}

func rootOf(sch *extract.Schema) map[string]any {
	obj, _ := sch.Raw.(map[string]any)
	return obj
}

func columnsOf(obj map[string]any) []string {
	if obj == nil {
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
		m := map[string]any{"url": r.Task.URL, "title": r.Title, "depth": r.Task.Depth, "markdown": r.Text}
		if len(r.Tables) > 0 {
			m["tables"] = r.Tables
		}
		return m
	}
	return map[string]any{"url": r.Task.URL, "extracted": r.Record}
}

// write serializes one page and returns the envelopes it wrote — one for
// a record, N for a chunked corpus page — so the sink hands OnRecord (the
// exporter tee) exactly what --out received, never a re-derived shape.
func (w *writer) write(r core.PageResult) ([]map[string]any, error) {
	url := r.Task.URL
	switch w.format {
	case "jsonl":
		if w.chunk != nil {
			opts := *w.chunk
			opts.URL, opts.Title = r.Task.URL, r.Title
			var out []map[string]any
			for _, ch := range clean.ChunkMarkdown(r.Text, opts) {
				// The struct is the one envelope definition; the map is its
				// decoded form for OnRecord.
				raw, err := json.Marshal(ch)
				if err != nil {
					return out, fmt.Errorf("crawl: chunk encode: %w", err)
				}
				if _, err := w.out.Write(append(raw, '\n')); err != nil {
					return out, fmt.Errorf("crawl: jsonl write: %w", err)
				}
				var rec map[string]any
				if err := json.Unmarshal(raw, &rec); err != nil {
					return out, fmt.Errorf("crawl: chunk decode: %w", err)
				}
				out = append(out, rec)
				w.n++
			}
			return out, nil
		}
		rec := w.record(r)
		if err := w.enc.Encode(rec); err != nil {
			return nil, fmt.Errorf("crawl: jsonl encode: %w", err)
		}
		w.n++
		return []map[string]any{rec}, nil
	case "json":
		// Stream the array: '[' before the first record, ',' before each
		// later one, ']' at close. One record in RAM at a time; the bytes
		// are exactly what encoding the whole array at once produced.
		sep := ","
		if !w.started {
			sep, w.started = "[", true
		}
		if _, err := io.WriteString(w.out, sep); err != nil {
			return nil, fmt.Errorf("crawl: json write: %w", err)
		}
		rec := w.record(r)
		raw, err := json.Marshal(rec)
		if err != nil {
			return nil, fmt.Errorf("crawl: json encode: %w", err)
		}
		if _, err := w.out.Write(raw); err != nil {
			return nil, fmt.Errorf("crawl: json write: %w", err)
		}
		w.n++
		return []map[string]any{rec}, nil
	case "csv":
		if !w.header {
			if err := w.csvW.Write(w.cols); err != nil {
				return nil, fmt.Errorf("crawl: csv header: %w", err)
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
				if w.jsonCols[c] {
					raw, merr := json.Marshal(v)
					if merr != nil {
						return nil, fmt.Errorf("crawl: csv: marshal field %q: %w", c, merr)
					}
					row[i] = csvCell(string(raw))
					continue
				}
				// Covers json.Number and any decoded scalar the switch
				// missed without rejecting nested maps/slices below.
				if _, isMap := v.(map[string]any); isMap {
					return nil, fmt.Errorf("crawl: csv: nested value in field %q (flat schemas only)", c)
				}
				if _, isSlice := v.([]any); isSlice {
					return nil, fmt.Errorf("crawl: csv: nested value in field %q (flat schemas only)", c)
				}
				row[i] = strings.TrimSpace(fmt.Sprintf("%v", t))
			}
		}
		if err := w.csvW.Write(row); err != nil {
			return nil, fmt.Errorf("crawl: csv write: %w", err)
		}
		w.n++
		return []map[string]any{w.record(r)}, nil
	case "sqlite":
		raw, err := json.Marshal(r.Record)
		if err != nil {
			return nil, fmt.Errorf("crawl: marshal record: %w", err)
		}
		if err := w.db.InsertRecord(w.runID, url, string(raw)); err != nil {
			return nil, err
		}
		w.n++
		return []map[string]any{w.record(r)}, nil
	case "xlsx":
		cells, err := flatCells(r.Record, w.cols)
		if err != nil {
			return nil, err
		}
		if err := w.xw.Write(cells); err != nil {
			return nil, fmt.Errorf("crawl: xlsx write: %w", err)
		}
		w.n++
		return []map[string]any{w.record(r)}, nil
	case "parquet":
		row, err := parquetRow(r.Record, w.pqCols, w.pqKinds)
		if err != nil {
			return nil, err
		}
		if _, err := w.pq.WriteRows([]parquet.Row{row}); err != nil {
			return nil, fmt.Errorf("crawl: parquet write: %w", err)
		}
		w.n++
		return []map[string]any{w.record(r)}, nil
	}
	return nil, fmt.Errorf("crawl: unknown format %q", w.format)
}

// flatCells projects a record onto the column order as typed cells for
// the xlsx writer (nil = empty cell); nested values are refused with the
// csv writer's message — flat schemas only, every row format alike.
func flatCells(rec map[string]any, cols []string) ([]any, error) {
	cells := make([]any, len(cols))
	for i, c := range cols {
		v, ok := rec[c]
		if !ok {
			continue
		}
		switch v.(type) {
		case map[string]any, []any:
			return nil, fmt.Errorf("crawl: xlsx: nested value in field %q (flat schemas only)", c)
		}
		cells[i] = v
	}
	return cells, nil
}

func (w *writer) close() error {
	var err error
	switch w.format {
	case "jsonl":
		// streamed; nothing to flush
	case "json":
		end := "]\n"
		if !w.started {
			end = "[]\n" // an empty run is still a valid (empty) array for json consumers
		}
		if _, werr := io.WriteString(w.out, end); werr != nil {
			err = fmt.Errorf("crawl: json write: %w", werr)
		}
	case "csv":
		w.csvW.Flush()
		if err = w.csvW.Error(); err != nil {
			err = fmt.Errorf("crawl: csv write: %w", err)
		}
	case "xlsx":
		if err = w.xw.Close(); err != nil {
			err = fmt.Errorf("crawl: xlsx close: %w", err)
		}
	case "parquet":
		// The footer lands only when a record was written: an empty run
		// writes nothing (the row formats' rule), so --out stays uncreated.
		if w.n > 0 {
			if err = w.pq.Close(); err != nil {
				err = fmt.Errorf("crawl: parquet close: %w", err)
			}
		}
	}
	if cerr := w.closeFile(); cerr != nil && err == nil {
		err = cerr
	}
	return err
}

// count is w.n for every format (records written, not pages).
func (w *writer) count() int { return w.n }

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
