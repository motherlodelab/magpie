package crawl

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// TestWriter_JSONStreams — RED-first for the --format json buffering bug:
// record 1 must be readable off the pipe BEFORE the writer's second write,
// so a 100k-page crawl never holds the array in RAM. Today nothing reaches
// the pipe until close() (the whole array is buffered) — the reader below
// then times out.
func TestWriter_JSONStreams(t *testing.T) {
	pr, pw := io.Pipe()
	defer pr.Close() //nolint:errcheck // test teardown
	defer pw.Close() //nolint:errcheck // unblocks a stuck reader on failure
	w, err := newWriterTo(pw, "json", mustTestSchema(t), nil, "run", false)
	if err != nil {
		t.Fatal(err)
	}
	type first struct {
		rec map[string]any
		err error
	}
	got := make(chan first, 1)
	tail := make(chan []byte, 16)
	go func() { // one reader for the whole pipe: the first record, then everything else
		dec := json.NewDecoder(pr)
		if _, err := dec.Token(); err != nil { // the opening '['
			got <- first{err: err}
			return
		}
		var rec map[string]any
		if err := dec.Decode(&rec); err != nil {
			got <- first{err: err}
			return
		}
		got <- first{rec: rec}
		rest, _ := io.ReadAll(dec.Buffered()) //nolint:errcheck // bytes the decoder buffered past record 1
		more, err := io.ReadAll(pr)
		if err != nil {
			tail <- rest
			return
		}
		tail <- append(rest, more...)
	}()
	// write(1) blocks on the pipe until the reader takes it — the proof of
	// streaming. The writer is sink-owned (one goroutine in production);
	// write(2) waits for write(1) to RETURN, not merely for the reader to
	// see the record, or the two would race on w.n.
	written := make(chan error, 1)
	go func() { _, err := w.write(outTestRecord(1)); written <- err }()
	select {
	case f := <-got:
		if f.err != nil {
			t.Fatalf("reader: %v", f.err)
		}
		if ex, _ := f.rec["extracted"].(map[string]any); ex["title"] != "t1" {
			t.Fatalf("first record = %v, want extracted.title t1", f.rec)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("record 1 never arrived before the second write: --format json buffers the whole array")
	}
	if err := <-written; err != nil {
		t.Fatal(err)
	}
	if _, err := w.write(outTestRecord(2)); err != nil {
		t.Fatal(err)
	}
	if err := w.close(); err != nil {
		t.Fatal(err)
	}
	_ = pw.Close() //nolint:errcheck // EOF for the reader — w.close does not own the pipe
	// The tail: ",{…t2…}]\n" then EOF.
	rest := <-tail
	if !bytes.HasPrefix(rest, []byte(",")) || !bytes.Contains(rest, []byte(`"t2"`)) || !bytes.HasSuffix(rest, []byte("]\n")) {
		t.Errorf("tail = %q, want ,{t2}]\\n", rest)
	}
}

// TestWriter_JSONBytesIdentical: the streamed bytes are exactly today's
// buffered shape — json.Marshal of the array plus one newline — so no
// consumer (jq, Desktop, goldens) sees a difference.
func TestWriter_JSONBytesIdentical(t *testing.T) {
	recs := make([]map[string]any, 50)
	pr, pw := io.Pipe()
	w, err := newWriterTo(pw, "json", mustTestSchema(t), nil, "run", false)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	done := make(chan error, 1)
	go func() { _, err := io.Copy(&buf, pr); done <- err }()
	for i := range recs {
		r := outTestRecord(i)
		recs[i] = map[string]any{"url": r.Task.URL, "extracted": r.Record}
		if _, err := w.write(r); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.close(); err != nil {
		t.Fatal(err)
	}
	_ = pw.Close() //nolint:errcheck // EOF for the copier
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	want, err := json.Marshal(recs)
	if err != nil {
		t.Fatal(err)
	}
	want = append(want, '\n')
	if !bytes.Equal(buf.Bytes(), want) {
		t.Errorf("streamed json differs from the buffered shape:\n got %s\nwant %s", buf.Bytes()[:60], want[:60])
	}
	var parsed []map[string]any
	if err := json.Unmarshal(buf.Bytes(), &parsed); err != nil || !reflect.DeepEqual(parsed, recs) {
		t.Errorf("parse-back mismatch: %v", err)
	}
	if w.count() != 50 {
		t.Errorf("count = %d, want 50", w.count())
	}
}

// TestWriter_CountsAllFormats: Records == n for every format through w.n
// (json used to special-case len(buf)).
func TestWriter_CountsAllFormats(t *testing.T) {
	for _, format := range []string{"jsonl", "json", "csv"} {
		w, err := newWriterTo(io.Discard, format, mustTestSchema(t), nil, "run", false)
		if err != nil {
			t.Fatalf("%s: %v", format, err)
		}
		for i := 0; i < 50; i++ {
			if _, err := w.write(outTestRecord(i)); err != nil {
				t.Fatalf("%s: %v", format, err)
			}
		}
		if err := w.close(); err != nil {
			t.Fatalf("%s: %v", format, err)
		}
		if w.count() != 50 {
			t.Errorf("%s: count = %d, want 50", format, w.count())
		}
	}
	db := openCrawlDB(t)
	w, err := newWriterTo(io.Discard, "sqlite", mustTestSchema(t), db, "run", false)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50; i++ {
		if _, err := w.write(outTestRecord(i)); err != nil {
			t.Fatal(err)
		}
	}
	if w.count() != 50 {
		t.Errorf("sqlite: count = %d, want 50", w.count())
	}
}

// TestWriter_50kFlatMemory: the volume half of US-4 — 50k pre-built records
// to --format json in a temp file, all parse, wall ≤ 5 s. The O(1) proof
// is the streaming framing above; this is the scale evidence.
func TestWriter_50kFlatMemory(t *testing.T) {
	out := filepath.Join(t.TempDir(), "big.json")
	w, err := newWriter(out, "json", mustTestSchema(t), nil, "run", false)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	const n = 50_000
	for i := 0; i < n; i++ {
		if _, err := w.write(outTestRecord(i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.close(); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("50k json records took %v, want ≤ 5 s", elapsed)
	}
	f, err := os.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }() //nolint:errcheck // read-only
	dec := json.NewDecoder(f)
	if _, err := dec.Token(); err != nil { // '['
		t.Fatal(err)
	}
	count := 0
	for dec.More() {
		var rec map[string]any
		if err := dec.Decode(&rec); err != nil {
			t.Fatalf("record %d: %v", count, err)
		}
		count++
	}
	if count != n || w.count() != n {
		t.Errorf("parsed %d records, writer counted %d, want %d", count, w.count(), n)
	}
}

// TestWriter_ZeroRecords pins the empty-run contract per format through the
// rewrite: json ends with "[]" (the documented --out behavior: a valid
// empty array for json consumers), jsonl and csv write nothing — so with
// --out the lazy file is never created for them.
func TestWriter_ZeroRecords(t *testing.T) {
	dir := t.TempDir()
	jsonPath := filepath.Join(dir, "e.json")
	w, err := newWriter(jsonPath, "json", mustTestSchema(t), nil, "run", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.close(); err != nil {
		t.Fatal(err)
	}
	if got := mustOutRead(t, jsonPath); got != "[]\n" {
		t.Errorf("empty json run = %q, want \"[]\\n\"", got)
	}
	for _, format := range []string{"jsonl", "csv"} {
		p := filepath.Join(dir, "e."+format)
		w, err := newWriter(p, format, mustTestSchema(t), nil, "run", false)
		if err != nil {
			t.Fatal(err)
		}
		if err := w.close(); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: empty run created %s (stat err = %v), want no file", format, p, err)
		}
	}
}
