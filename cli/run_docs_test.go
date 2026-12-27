package cli

import (
	"os"
	"strings"
	"testing"
)

// The documented exclusion lists are also pinned here, so removing a key
// from a table in the README is a reviewable change, not a drift.
func TestRecipe_ExclusionsDocumented(t *testing.T) {
	t.Parallel()
	readme, err := os.ReadFile("../README.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"`--actions` (file)", "`--resume`", "`--status`", "`--file`", "`--yes`"} {
		if !strings.Contains(string(readme), want) {
			t.Errorf("README recipes section does not document the exclusion %s", want)
		}
	}
}
