package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/vertical"
)

func TestVerticalList_Markdown(t *testing.T) {
	run := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		root := rootCmd()
		root.SetOut(&out)
		root.SetErr(&bytes.Buffer{})
		root.SetArgs(args)
		if err := root.Execute(); err != nil {
			t.Fatalf("execute %v: %v", args, err)
		}
		return out.String()
	}

	subOut := run("vertical", "list", "--md")
	flagOut := run("vertical", "--list", "--md")
	subOut2 := run("vertical", "list", "--md")

	if subOut != flagOut {
		t.Errorf("`vertical list --md` and `vertical --list --md` differ")
	}
	if subOut != subOut2 {
		t.Errorf("`vertical list --md` is not deterministic across runs")
	}
	if !strings.HasPrefix(subOut, "# Magpie Vertical Extractors") {
		t.Errorf("missing H1 header in:\n%s", subOut[:min(len(subOut), 120)])
	}
	for _, info := range vertical.List() {
		if !strings.Contains(subOut, info.Name) {
			t.Errorf("markdown catalog missing vertical %q", info.Name)
		}
		if !strings.Contains(subOut, info.Label) {
			t.Errorf("markdown catalog missing label %q for %s", info.Label, info.Name)
		}
	}
}
