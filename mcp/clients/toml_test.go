package clients

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestFormatTOMLValue_InlineTable(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		in   any
		want string
	}{
		{
			name: "empty_map",
			in:   map[string]any{},
			want: "{}",
		},
		{
			name: "sorted_bare_keys",
			in:   map[string]any{"X": "1", "Authorization": "Bearer t"},
			want: `{ Authorization = "Bearer t", X = "1" }`,
		},
		{
			name: "non_bare_key_quoted",
			in:   map[string]any{"X-Custom.Key": "val", "Authorization": "Bearer t"},
			want: `{ Authorization = "Bearer t", "X-Custom.Key" = "val" }`,
		},
		{
			name: "nested_map",
			in:   map[string]any{"outer": map[string]any{"b": 2, "a": "x"}},
			want: `{ outer = { a = "x", b = 2 } }`,
		},
		{
			name: "array_of_maps",
			in: []any{
				map[string]any{"k": "v1"},
				map[string]any{"k": "v2"},
			},
			want: `[{ k = "v1" }, { k = "v2" }]`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := formatTOMLValue(tc.in)
			if err != nil {
				t.Fatalf("formatTOMLValue(%#v) err = %v", tc.in, err)
			}
			if got != tc.want {
				t.Errorf("formatTOMLValue = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestFormatTOMLValue_RejectsUnsupported(t *testing.T) {
	t.Parallel()
	for _, in := range []any{
		map[string]string{"Authorization": "Bearer t"},
		map[int]any{1: "a"},
	} {
		if got, err := formatTOMLValue(in); err == nil {
			t.Errorf("formatTOMLValue(%T) = %q, nil; want error", in, got)
		}
	}
}

func TestMergeTOML_InlineTableRoundTrip(t *testing.T) {
	t.Parallel()
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not found on PATH; cannot run tomllib parse verification")
	}

	path := filepath.Join(t.TempDir(), "config.toml")
	original := `# User Codex settings
model = "o3"

[mcp_servers.other]
# keep sibling comment
command = "/usr/bin/other"
args = ["--stdio"]
`
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}

	entry1 := map[string]any{
		"url": "http://127.0.0.1:41234/mcp",
		"http_headers": map[string]any{
			"Authorization": "Bearer tok-1",
		},
	}
	if err := MergeTOML(path, "mcp_servers", "magpie-desktop", entry1); err != nil {
		t.Fatalf("MergeTOML 1: %v", err)
	}

	entry2 := map[string]any{
		"url": "http://127.0.0.1:41235/mcp",
		"http_headers": map[string]any{
			"Authorization": "Bearer tok-2",
		},
	}
	if err := MergeTOML(path, "mcp_servers", "magpie-desktop", entry2); err != nil {
		t.Fatalf("MergeTOML 2: %v", err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	for _, must := range []string{
		"# User Codex settings",
		`model = "o3"`,
		"[mcp_servers.other]",
		"# keep sibling comment",
		"[mcp_servers.magpie-desktop]",
		`url = "http://127.0.0.1:41235/mcp"`,
		`http_headers = { Authorization = "Bearer tok-2" }`,
	} {
		if !strings.Contains(got, must) {
			t.Errorf("missing %q in:\n%s", must, got)
		}
	}
	if strings.Contains(got, "tok-1") {
		t.Errorf("old token survived re-run:\n%s", got)
	}
	if strings.Count(got, "[mcp_servers.magpie-desktop]") != 1 {
		t.Errorf("duplicate table header:\n%s", got)
	}

	bak, err := os.ReadFile(path + ".magpie.bak")
	if err != nil || !bytes.Equal(bak, []byte(original)) {
		t.Fatalf("backup mismatch (%v): %q", err, bak)
	}

	cmd := exec.Command(py, "-c", `
import sys, tomllib
with open(sys.argv[1], "rb") as f:
    d = tomllib.load(f)
s = d["mcp_servers"]["magpie-desktop"]
assert s["url"] == "http://127.0.0.1:41235/mcp", s
assert s["http_headers"] == {"Authorization": "Bearer tok-2"}, s
assert d["mcp_servers"]["other"]["command"] == "/usr/bin/other", d
`, path)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("python3 tomllib parse failed: %v\n%s\nTOML:\n%s", err, out, got)
	}
}
