package recipe

import (
	"reflect"
	"strings"
	"testing"
)

func TestMergeRecord_URLFieldAndScalarTarget(t *testing.T) {
	t.Parallel()

	t.Run("url_field merges in place on originating record", func(t *testing.T) {
		t.Parallel()
		records := []map[string]any{
			{"url": "https://example.com", "profile_url": "https://github.com/acme"},
			{"url": "https://beta.com", "profile_url": "https://github.com/beta"},
		}
		if got := RecordURLField(records[0], "profile_url"); got != "https://github.com/acme" {
			t.Fatalf("RecordURLField = %q, want https://github.com/acme", got)
		}
		records = MergeRecord(records, MergeOptions{
			MergeAs:   "github",
			URLField:  "profile_url",
			RecordIdx: 0,
		}, map[string]any{"stars": 42})

		if len(records) != 2 {
			t.Fatalf("len(records) = %d, want 2", len(records))
		}
		if !reflect.DeepEqual(records[0]["github"], map[string]any{"stars": 42}) {
			t.Errorf("records[0][github] = %#v, want stars:42", records[0]["github"])
		}
		if _, has := records[1]["github"]; has {
			t.Errorf("records[1] unexpectedly mutated: %#v", records[1])
		}
	})

	t.Run("scalar target attaches onto existing record and skips blank target", func(t *testing.T) {
		t.Parallel()
		// Blank target skips cleanly.
		target, hasTarget, skip := SkipEmptyTarget(map[string]any{"target": "   "})
		if !hasTarget || !skip || target != "" {
			t.Fatalf("SkipEmptyTarget(blank) = (%q, %v, %v), want (\"\", true, true)", target, hasTarget, skip)
		}
		target, hasTarget, skip = SkipEmptyTarget(map[string]any{"target": "0000320193"})
		if !hasTarget || skip || target != "0000320193" {
			t.Fatalf("SkipEmptyTarget(cik) = (%q, %v, %v), want (\"0000320193\", true, false)", target, hasTarget, skip)
		}

		// Attaches onto existing https://example.com record (NOT a detached second record).
		records := []map[string]any{
			{"url": "https://example.com", "rdap": map[string]any{"domain": "example.com"}},
		}
		records = MergeRecord(records, MergeOptions{
			MergeAs: "sec_financials",
			Target:  "0000320193",
		}, map[string]any{"cik": "0000320193", "revenue": 100})

		if len(records) != 1 {
			t.Fatalf("len(records) = %d, want 1 (must attach onto existing record, not append detached)", len(records))
		}
		if !reflect.DeepEqual(records[0]["sec_financials"], map[string]any{"cik": "0000320193", "revenue": 100}) {
			t.Errorf("records[0][sec_financials] = %#v", records[0]["sec_financials"])
		}

		// When records is empty, creates one record.
		created := MergeRecord(nil, MergeOptions{
			MergeAs: "sec_financials",
			Target:  "0000320193",
		}, map[string]any{"cik": "0000320193"})
		if len(created) != 1 || created[0]["url"] != "0000320193" {
			t.Errorf("created from empty = %#v, want 1 record with url=0000320193", created)
		}
	})

	t.Run("standard URL-matched merge_as", func(t *testing.T) {
		t.Parallel()
		records := []map[string]any{
			{"url": "https://example.com", "dns": map[string]any{"a": "1.2.3.4"}},
		}
		records = MergeRecord(records, MergeOptions{
			MergeAs:   "rdap",
			TargetURL: "https://example.com",
		}, map[string]any{"registrar": "IANA"})
		if len(records) != 1 || records[0]["rdap"] == nil {
			t.Fatalf("URL-matched merge = %#v", records)
		}
		records = MergeRecord(records, MergeOptions{
			MergeAs:   "rdap",
			TargetURL: "https://new.example.com",
		}, map[string]any{"registrar": "NewReg"})
		if len(records) != 2 || records[1]["url"] != "https://new.example.com" {
			t.Fatalf("URL-unmatched append = %#v", records)
		}
	})
}

func TestFormatDossierMarkdown(t *testing.T) {
	t.Parallel()
	if got := FormatDossierMarkdown(nil); got != "" {
		t.Errorf("empty records = %q, want empty", got)
	}
	records := []map[string]any{
		{
			"url":   "https://example.com",
			"title": "Example Corp",
			"rdap": map[string]any{
				"registrar": "IANA",
				"status":    []string{"clientTransferProhibited"},
			},
			"sec_financials": map[string]any{
				"cik":     "0000320193",
				"revenue": 383285000000,
			},
		},
	}
	md := FormatDossierMarkdown(records)
	for _, want := range []string{
		"# Example Corp",
		"https://example.com",
		"## rdap",
		"registrar",
		"IANA",
		"clientTransferProhibited",
		"## sec_financials",
		"0000320193",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("FormatDossierMarkdown missing %q:\n%s", want, md)
		}
	}

	// Whitespace-padded url without title should trim once and not duplicate URL bullet.
	mdTrim := FormatDossierMarkdown([]map[string]any{
		{"url": "  https://example.com  ", "note": "ok"},
	})
	if strings.Contains(mdTrim, "- **URL**:") {
		t.Errorf("whitespace-padded url duplicated URL bullet:\n%s", mdTrim)
	}
}
