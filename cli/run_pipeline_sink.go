package cli

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/motherlodelab/magpie/crawl"
	"github.com/motherlodelab/magpie/recipe"
	"github.com/motherlodelab/magpie/store"
	"github.com/motherlodelab/magpie/webhook"
	"github.com/motherlodelab/magpie/xlsx"
)

func execPipelineSink(ctx context.Context, cmdDB *store.DB, st recipe.PipelineStep, state *pipelineState) error {
	format := cfgString(st.Config, "format")
	outPath := cfgString(st.Config, "out")

	switch format {
	case "jsonl":
		w, closeFn, err := openPipelineOut(outPath)
		if err != nil {
			return fmt.Errorf("pipeline: step %q: %w", st.ID, err)
		}
		enc := json.NewEncoder(w)
		for _, rec := range state.records {
			if err := enc.Encode(rec); err != nil {
				_ = closeFn() //nolint:errcheck // write already failed
				return fmt.Errorf("pipeline: step %q: jsonl encode: %w", st.ID, err)
			}
		}
		return closeFn()

	case "json":
		w, closeFn, err := openPipelineOut(outPath)
		if err != nil {
			return fmt.Errorf("pipeline: step %q: %w", st.ID, err)
		}
		recs := state.records
		if recs == nil {
			recs = []map[string]any{}
		}
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		if err := enc.Encode(recs); err != nil {
			_ = closeFn() //nolint:errcheck // write already failed
			return fmt.Errorf("pipeline: step %q: json encode: %w", st.ID, err)
		}
		return closeFn()

	case "markdown":
		w, closeFn, err := openPipelineOut(outPath)
		if err != nil {
			return fmt.Errorf("pipeline: step %q: %w", st.ID, err)
		}
		if _, err := io.WriteString(w, recipe.FormatDossierMarkdown(state.records)); err != nil {
			_ = closeFn() //nolint:errcheck // write already failed
			return fmt.Errorf("pipeline: step %q: markdown write: %w", st.ID, err)
		}
		return closeFn()

	case "csv":
		w, closeFn, err := openPipelineOut(outPath)
		if err != nil {
			return fmt.Errorf("pipeline: step %q: %w", st.ID, err)
		}
		cols := pipelineColumns(state.records)
		cw := csv.NewWriter(w)
		if len(cols) > 0 {
			if err := cw.Write(cols); err != nil {
				_ = closeFn() //nolint:errcheck // write already failed
				return fmt.Errorf("pipeline: step %q: csv header: %w", st.ID, err)
			}
		}
		for _, rec := range state.records {
			row := make([]string, len(cols))
			for i, col := range cols {
				row[i] = pipelineCSVCell(rec[col])
			}
			if err := cw.Write(row); err != nil {
				_ = closeFn() //nolint:errcheck // write already failed
				return fmt.Errorf("pipeline: step %q: csv write: %w", st.ID, err)
			}
		}
		cw.Flush()
		if err := cw.Error(); err != nil {
			_ = closeFn() //nolint:errcheck // flush already failed
			return fmt.Errorf("pipeline: step %q: csv flush: %w", st.ID, err)
		}
		return closeFn()

	case "xlsx":
		cols := pipelineColumns(state.records)
		if len(state.records) == 0 || len(cols) == 0 {
			return nil
		}
		w, closeFn, err := openPipelineOut(outPath)
		if err != nil {
			return fmt.Errorf("pipeline: step %q: %w", st.ID, err)
		}
		xw, err := xlsx.New(w, cols)
		if err != nil {
			_ = closeFn() //nolint:errcheck // init already failed
			return fmt.Errorf("pipeline: step %q: xlsx init: %w", st.ID, err)
		}
		for _, rec := range state.records {
			row := make([]any, len(cols))
			for i, col := range cols {
				row[i] = pipelineScalarCell(rec[col])
			}
			if err := xw.Write(row); err != nil {
				_ = closeFn() //nolint:errcheck // write already failed
				return fmt.Errorf("pipeline: step %q: xlsx write: %w", st.ID, err)
			}
		}
		if err := xw.Close(); err != nil {
			_ = closeFn() //nolint:errcheck // close already failed
			return fmt.Errorf("pipeline: step %q: xlsx close: %w", st.ID, err)
		}
		return closeFn()

	case "parquet":
		cols := pipelineColumns(state.records)
		if len(state.records) == 0 || len(cols) == 0 {
			return nil
		}
		w, closeFn, err := openPipelineOut(outPath)
		if err != nil {
			return fmt.Errorf("pipeline: step %q: %w", st.ID, err)
		}
		if err := crawl.WriteParquetRecords(w, cols, state.records); err != nil {
			_ = closeFn() //nolint:errcheck // write already failed
			return fmt.Errorf("pipeline: step %q: %w", st.ID, err)
		}
		return closeFn()

	case "sqlite":
		targetDB := cmdDB
		closeTarget := func() error { return nil }
		if outPath != "" {
			if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
				return fmt.Errorf("pipeline: step %q: mkdir: %w", st.ID, err)
			}
			opened, err := store.Open(outPath)
			if err != nil {
				return fmt.Errorf("pipeline: step %q: open sqlite: %w", st.ID, err)
			}
			targetDB = opened
			closeTarget = opened.Close
		}
		runID := store.NewRunID()
		if err := targetDB.BeginRun(runID, "pipeline"); err != nil {
			_ = closeTarget() //nolint:errcheck // error-path teardown
			return fmt.Errorf("pipeline: step %q: begin run: %w", st.ID, err)
		}
		tagRunProject(targetDB, runID)
		for _, rec := range state.records {
			raw, err := json.Marshal(rec)
			if err != nil {
				_ = targetDB.FinishRun(runID, 0, 1, "error") //nolint:errcheck // error-path teardown
				_ = closeTarget()                            //nolint:errcheck // error-path teardown
				return fmt.Errorf("pipeline: step %q: marshal record: %w", st.ID, err)
			}
			u, _ := rec["url"].(string)
			if err := targetDB.InsertRecord(runID, u, string(raw)); err != nil {
				_ = targetDB.FinishRun(runID, 0, 1, "error") //nolint:errcheck // error-path teardown
				_ = closeTarget()                            //nolint:errcheck // error-path teardown
				return fmt.Errorf("pipeline: step %q: insert record: %w", st.ID, err)
			}
		}
		if err := targetDB.FinishRun(runID, len(state.records), 0, "finished"); err != nil {
			_ = closeTarget() //nolint:errcheck // error-path teardown
			return fmt.Errorf("pipeline: step %q: finish run: %w", st.ID, err)
		}
		return closeTarget()

	case "webhook":
		targetURL := cfgString(st.Config, "url")
		if targetURL == "" {
			targetURL = outPath
		}
		secret := cfgString(st.Config, "secret")
		body, err := json.Marshal(map[string]any{
			"event":   "pipeline.completed",
			"count":   len(state.records),
			"records": state.records,
		})
		if err != nil {
			return fmt.Errorf("pipeline: step %q: marshal webhook body: %w", st.ID, err)
		}
		res := webhook.Send(ctx, targetURL, secret, "msg_"+store.NewRunID(), body, webhook.Options{})
		if res.Err != nil {
			return fmt.Errorf("pipeline: step %q: webhook send: %w", st.ID, res.Err)
		}
		return nil

	default:
		return fail(2, "pipeline: step %q: unsupported sink format %q", st.ID, format)
	}
}

func openPipelineOut(outPath string) (io.Writer, func() error, error) {
	if outPath == "" {
		return os.Stdout, func() error { return nil }, nil
	}
	if dir := filepath.Dir(outPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, nil, fmt.Errorf("mkdir %s: %w", dir, err)
		}
	}
	f, err := os.Create(outPath)
	if err != nil {
		return nil, nil, fmt.Errorf("create %s: %w", outPath, err)
	}
	return f, f.Close, nil
}

func pipelineColumns(records []map[string]any) []string {
	seen := map[string]bool{}
	for _, rec := range records {
		for k := range rec {
			seen[k] = true
		}
	}
	var cols []string
	for _, pref := range []string{"url", "title"} {
		if seen[pref] {
			cols = append(cols, pref)
			delete(seen, pref)
		}
	}
	rest := make([]string, 0, len(seen))
	for k := range seen {
		rest = append(rest, k)
	}
	sort.Strings(rest)
	return append(cols, rest...)
}

func pipelineCellString(v any) string {
	if v == nil {
		return ""
	}
	switch t := v.(type) {
	case string:
		return t
	case float64, float32, int, int64, bool:
		return fmt.Sprintf("%v", t)
	default:
		b, err := json.Marshal(t)
		if err != nil {
			return fmt.Sprintf("%v", t)
		}
		return string(b)
	}
}

func pipelineCSVCell(v any) string {
	s := pipelineCellString(v)
	if s == "" || !strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return s
	}
	if _, err := strconv.ParseFloat(s, 64); err == nil {
		return s
	}
	return "'" + s
}

func pipelineScalarCell(v any) any {
	if v == nil {
		return nil
	}
	switch v.(type) {
	case string, float64, float32, int, int64, bool:
		return v
	default:
		return pipelineCellString(v)
	}
}

func cfgString(cfg map[string]any, key string) string {
	if cfg == nil {
		return ""
	}
	s, _ := cfg[key].(string)
	return s
}

func cfgBool(cfg map[string]any, key string) bool {
	if cfg == nil {
		return false
	}
	b, _ := cfg[key].(bool)
	return b
}

func cfgInt(cfg map[string]any, key string) int {
	if cfg == nil {
		return 0
	}
	switch n := cfg[key].(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	default:
		return 0
	}
}

func cfgStringSlice(cfg map[string]any, key string) ([]string, bool) {
	if cfg == nil {
		return nil, false
	}
	v, ok := cfg[key]
	if !ok || v == nil {
		return nil, false
	}
	switch s := v.(type) {
	case []string:
		return s, true
	case []any:
		out := make([]string, 0, len(s))
		for _, item := range s {
			str, ok := item.(string)
			if !ok {
				return nil, false
			}
			out = append(out, str)
		}
		return out, true
	default:
		return nil, false
	}
}

func compilePipelineGlob(g string) (*regexp.Regexp, error) {
	if len(g) > 1024 {
		return nil, fmt.Errorf("glob exceeds 1024 chars: %q", g)
	}
	if strings.Count(g, "**") > 4 {
		return nil, fmt.Errorf("glob %q: at most 4 **", g)
	}
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(g); {
		switch {
		case strings.HasPrefix(g[i:], "**"):
			b.WriteString(".*")
			i += 2
		case g[i] == '*':
			b.WriteString("[^/]*")
			i++
		case g[i] == '?':
			b.WriteString("[^/]")
			i++
		default:
			b.WriteString(regexp.QuoteMeta(string(g[i])))
			i++
		}
	}
	b.WriteString("$")
	return regexp.Compile(b.String()) //nolint:wrapcheck // caller adds step/field context
}
