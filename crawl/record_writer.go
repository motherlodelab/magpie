package crawl

import (
	"sync"

	"github.com/motherlodelab/magpie/core"
	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/store"
)

// RecordWriter is the record sink batch (and other surfaces) stream
// through: one {url, extracted} per line/row in every crawl format, over
// the same writer machinery — so csv/sqlite framing, the json array
// streaming and the formula defusing have exactly one home. Safe for
// concurrent use (batch's workers call it from their goroutines); the
// underlying crawl writer stays single-goroutine by design.
type RecordWriter struct {
	mu sync.Mutex
	w  *writer
}

// NewRecordWriter opens a writer over outPath ("" = stdout; otherwise the
// lazy --out contract: created on the first record, never before).
func NewRecordWriter(outPath, format string, sch *extract.Schema, db *store.DB, runID string) (*RecordWriter, error) {
	w, err := newWriter(outPath, format, sch, db, runID, false)
	if err != nil {
		return nil, err
	}
	return &RecordWriter{w: w}, nil
}

// Write emits one record under url. The envelopes it wrote are returned
// for callers that tee them (nil on error).
func (rw *RecordWriter) Write(url string, rec map[string]any) ([]map[string]any, error) {
	rw.mu.Lock()
	defer rw.mu.Unlock()
	return rw.w.write(core.PageResult{Task: core.FetchTask{URL: url}, Record: rec})
}

// Count is the records written so far.
func (rw *RecordWriter) Count() int {
	rw.mu.Lock()
	defer rw.mu.Unlock()
	return rw.w.count()
}

// Close flushes and closes (the lazy file only if a record was written).
func (rw *RecordWriter) Close() error {
	rw.mu.Lock()
	defer rw.mu.Unlock()
	return rw.w.close()
}
