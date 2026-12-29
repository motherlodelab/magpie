package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Conflict policies for ImportSelectors.
const (
	ConflictSkip      = "skip"
	ConflictOverwrite = "overwrite"
)

// ImportReport summarizes the outcome of ImportSelectors.
type ImportReport struct {
	Imported    int `json:"imported"`
	Skipped     int `json:"skipped"`
	Overwritten int `json:"overwritten"`
}

// ExportSelectors returns cached selector_cache rows, optionally filtered by
// domain and/or schemaHash, ordered deterministically by (domain, schema_hash).
func (d *DB) ExportSelectors(domain, schemaHash string) ([]SelectorEntry, error) {
	q := `SELECT domain, schema_hash, fields_json, samples_used, engine_version, synthesized_at FROM selector_cache`
	var conds []string
	var args []any
	if domain != "" {
		conds = append(conds, "domain=?")
		args = append(args, domain)
	}
	if schemaHash != "" {
		conds = append(conds, "schema_hash=?")
		args = append(args, schemaHash)
	}
	if len(conds) > 0 {
		q += " WHERE " + strings.Join(conds, " AND ")
	}
	q += " ORDER BY domain, schema_hash"

	rows, err := d.db.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("store: export selectors: %w", err)
	}
	defer func() { _ = rows.Close() }() //nolint:errcheck // drain-only close
	var out []SelectorEntry
	for rows.Next() {
		var e SelectorEntry
		if err := rows.Scan(&e.Domain, &e.SchemaHash, &e.FieldsJSON, &e.SamplesUsed, &e.EngineVersion, &e.SynthesizedAt); err != nil {
			return nil, fmt.Errorf("store: export selectors: %w", err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: export selectors: %w", err)
	}
	return out, nil
}

// ImportSelectors imports selector_cache rows atomically in a single
// transaction under onConflict ("skip"|"overwrite"). When dryRun is true,
// counts are computed without committing any writes.
func (d *DB) ImportSelectors(entries []SelectorEntry, onConflict string, dryRun bool) (ImportReport, error) {
	if onConflict != ConflictSkip && onConflict != ConflictOverwrite {
		return ImportReport{}, fmt.Errorf("store: import selectors: invalid conflict policy %q (want %s|%s)", onConflict, ConflictSkip, ConflictOverwrite)
	}
	for i, e := range entries {
		if strings.TrimSpace(e.Domain) == "" || strings.TrimSpace(e.SchemaHash) == "" || strings.TrimSpace(e.FieldsJSON) == "" {
			return ImportReport{}, fmt.Errorf("store: import selectors: entry %d has empty domain, schema_hash, or fields_json", i)
		}
	}

	tx, err := d.db.Begin()
	if err != nil {
		return ImportReport{}, fmt.Errorf("store: import selectors: %w", err)
	}
	// ponytail: single deferred Rollback covers all error paths and dryRun; harmless after Commit.
	defer func() { _ = tx.Rollback() }() //nolint:errcheck // Rollback after Commit is a no-op by design

	now := time.Now().UTC().Format(time.RFC3339)
	seen := make(map[[2]string]bool, len(entries))
	var rep ImportReport

	for _, e := range entries {
		key := [2]string{e.Domain, e.SchemaHash}
		exists := seen[key]
		if !exists {
			var one int
			err := tx.QueryRow(`SELECT 1 FROM selector_cache WHERE domain=? AND schema_hash=?`, e.Domain, e.SchemaHash).Scan(&one)
			switch {
			case err == nil:
				exists = true
			case errors.Is(err, sql.ErrNoRows):
				exists = false
			default:
				return ImportReport{}, fmt.Errorf("store: import selectors: lookup %s/%s: %w", e.Domain, e.SchemaHash, err)
			}
		}

		engineVer := e.EngineVersion
		if engineVer <= 0 {
			engineVer = 1
		}
		synthAt := e.SynthesizedAt
		if synthAt == "" {
			synthAt = now
		}

		if exists {
			if onConflict == ConflictSkip {
				rep.Skipped++
				continue
			}
			rep.Overwritten++
			if !dryRun {
				if _, err := tx.Exec(`UPDATE selector_cache
					SET fields_json=?, samples_used=?, engine_version=?, synthesized_at=?, updated_at=?
					WHERE domain=? AND schema_hash=?`,
					e.FieldsJSON, e.SamplesUsed, engineVer, synthAt, now, e.Domain, e.SchemaHash); err != nil {
					return ImportReport{}, fmt.Errorf("store: import selectors: overwrite %s/%s: %w", e.Domain, e.SchemaHash, err)
				}
			}
			continue
		}

		rep.Imported++
		seen[key] = true
		if !dryRun {
			if _, err := tx.Exec(`INSERT INTO selector_cache(domain, schema_hash, fields_json, samples_used, engine_version, synthesized_at, updated_at)
				VALUES(?,?,?,?,?,?,?)`,
				e.Domain, e.SchemaHash, e.FieldsJSON, e.SamplesUsed, engineVer, synthAt, now); err != nil {
				return ImportReport{}, fmt.Errorf("store: import selectors: insert %s/%s: %w", e.Domain, e.SchemaHash, err)
			}
		}
	}

	if dryRun {
		return rep, nil
	}
	if err := tx.Commit(); err != nil {
		return ImportReport{}, fmt.Errorf("store: import selectors: commit: %w", err)
	}
	return rep, nil
}
