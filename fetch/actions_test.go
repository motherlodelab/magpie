package fetch_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/fetch"
)

func TestParseActions(t *testing.T) {
	t.Run("seven verbs field-by-field", func(t *testing.T) {
		acts, err := fetch.ParseActions([]string{
			"click #consent-accept",
			"type #search multi word query text",
			"scroll 500",
			"scroll top",
			"scroll bottom",
			"wait 1200",
			"wait-for .item:nth-child(30)",
			"screenshot /tmp/shot one.png",
			"eval-js window.scrollTo(0, document.body.scrollHeight)",
		})
		if err != nil {
			t.Fatalf("ParseActions: %v", err)
		}
		want := []fetch.Action{
			{Verb: "click", Sel: "#consent-accept"},
			{Verb: "type", Sel: "#search", Text: "multi word query text"},
			{Verb: "scroll", Text: "500", Ms: 500},
			{Verb: "scroll", Text: "top"},
			{Verb: "scroll", Text: "bottom"},
			{Verb: "wait", Ms: 1200},
			{Verb: "wait-for", Sel: ".item:nth-child(30)"},
			{Verb: "screenshot", Text: "/tmp/shot one.png"},
			{Verb: "eval-js", Text: "window.scrollTo(0, document.body.scrollHeight)"},
		}
		if len(acts) != len(want) {
			t.Fatalf("got %d actions, want %d: %+v", len(acts), len(want), acts)
		}
		for i := range want {
			if acts[i] != want[i] {
				t.Errorf("action %d = %+v, want %+v", i, acts[i], want[i])
			}
		}
	})

	t.Run("comments blanks skipped; empty input", func(t *testing.T) {
		acts, err := fetch.ParseActions([]string{
			"# a comment line",
			"",
			"   ",
			"click #x",
			"  # indented comment",
		})
		if err != nil {
			t.Fatalf("ParseActions: %v", err)
		}
		if len(acts) != 1 || acts[0].Verb != "click" || acts[0].Sel != "#x" {
			t.Errorf("actions = %+v, want one click #x", acts)
		}
		empty, err := fetch.ParseActions(nil)
		if err != nil || len(empty) != 0 {
			t.Errorf("nil input = (%+v, %v), want empty,nil", empty, err)
		}
		empty, err = fetch.ParseActions([]string{"", "# only comments"})
		if err != nil || len(empty) != 0 {
			t.Errorf("comment-only input = (%+v, %v), want empty,nil", empty, err)
		}
	})

	t.Run("errors carry line number and verb", func(t *testing.T) {
		cases := []struct {
			name  string
			lines []string
			verb  string // substring the error must name ("" = none)
			line  int    // 1-based input line the error must name
		}{
			{"unknown verb", []string{"click #a", "frobnicate #x"}, "frobnicate", 2},
			{"empty click selector", []string{"click"}, "click", 1},
			{"empty type text", []string{"type #field"}, "type", 1},
			{"empty screenshot path", []string{"screenshot"}, "screenshot", 1},
			{"empty eval-js expr", []string{"eval-js   "}, "eval-js", 1},
			{"non-numeric wait", []string{"wait soon"}, "wait", 1},
			{"negative wait", []string{"wait -5"}, "wait", 1},
			{"wait cap", []string{"wait 99999"}, "30000", 1},
			{"bad scroll arg", []string{"scroll sideways"}, "scroll", 1},
			{"negative scroll", []string{"scroll -3"}, "scroll", 1},
			{"empty wait-for", []string{"wait-for"}, "wait-for", 1},
			{"line number counts comments", []string{"# c", "", "bogus #x"}, "bogus", 3},
		}
		for _, c := range cases {
			_, err := fetch.ParseActions(c.lines)
			if err == nil {
				t.Errorf("%s: want error, got nil", c.name)
				continue
			}
			if !strings.Contains(err.Error(), fmt.Sprintf("line %d", c.line)) {
				t.Errorf("%s: error %q lacks line number %d", c.name, err, c.line)
			}
			if c.verb != "" && !strings.Contains(err.Error(), c.verb) {
				t.Errorf("%s: error %q lacks verb %q", c.name, err, c.verb)
			}
		}
	})

	t.Run("wait cap boundary accepted", func(t *testing.T) {
		acts, err := fetch.ParseActions([]string{"wait 30000"})
		if err != nil || len(acts) != 1 || acts[0].Ms != 30000 {
			t.Errorf("wait 30000 = (%+v, %v), want one 30000ms wait", acts, err)
		}
	})
}

// TestParseActions_NewVerbs: the F-12 verbs — select, press, hover and the
// network-quiet wait-idle — parse field-by-field with positional validation.
func TestParseActions_NewVerbs(t *testing.T) {
	t.Parallel()
	acts, err := fetch.ParseActions([]string{
		"select #country DE",
		"press Enter",
		"hover .item",
		"wait-idle 5000",
		"wait-idle",
	})
	if err != nil {
		t.Fatalf("ParseActions: %v", err)
	}
	want := []fetch.Action{
		{Verb: "select", Sel: "#country", Text: "DE"},
		{Verb: "press", Text: "Enter"},
		{Verb: "hover", Sel: ".item"},
		{Verb: "wait-idle", Ms: 5000},
		{Verb: "wait-idle", Ms: fetch.DefaultIdleWait},
	}
	if len(acts) != len(want) {
		t.Fatalf("got %d actions, want %d: %+v", len(acts), len(want), acts)
	}
	for i := range want {
		if acts[i] != want[i] {
			t.Errorf("action %d = %+v, want %+v", i, acts[i], want[i])
		}
	}
	for _, c := range []struct {
		name string
		line string
		want []string // substrings the error must carry
	}{
		{"select needs a selector", "select", []string{"line 1", "select", "selector"}},
		{"select needs a value", "select #country", []string{"line 1", "select", "value"}},
		{"press needs a key", "press", []string{"line 1", "press", "key"}},
		{"press unknown key", "press Frobnicate", []string{"line 1", "Frobnicate", "Enter"}},
		{"hover needs a selector", "hover", []string{"line 1", "hover", "selector"}},
		{"wait-idle non-numeric", "wait-idle soon", []string{"line 1", "wait-idle", "milliseconds"}},
		{"wait-idle negative", "wait-idle -1", []string{"line 1", "wait-idle"}},
		{"wait-idle cap", "wait-idle 40000", []string{"line 1", "40000", "30000"}},
	} {
		_, err := fetch.ParseActions([]string{c.line})
		if err == nil {
			t.Errorf("%s: want error, got nil", c.name)
			continue
		}
		for _, s := range c.want {
			if !strings.Contains(err.Error(), s) {
				t.Errorf("%s: error %q lacks %q", c.name, err, s)
			}
		}
	}
}

// TestParseActions_UnknownVerbMessage: the unknown-verb error names every
// verb the DSL knows, so a typo is self-explanatory.
func TestParseActions_UnknownVerbMessage(t *testing.T) {
	t.Parallel()
	_, err := fetch.ParseActions([]string{"click #a", "frobnicate #x"})
	if err == nil {
		t.Fatal("want error")
	}
	for _, verb := range []string{"click", "type", "scroll", "wait", "wait-for", "screenshot", "eval-js", "select", "press", "hover", "wait-idle"} {
		if !strings.Contains(err.Error(), verb) {
			t.Errorf("unknown-verb error %q does not list %q", err, verb)
		}
	}
	if !strings.Contains(err.Error(), "line 2") {
		t.Errorf("unknown-verb error %q lacks the line number", err)
	}
}

// TestParseActions_Paginate — LIST.10: paginate and scroll-until-stable
// parse with positional budgets (defaults 10; 1..100), the unknown-verb
// message names them, and bad positional args carry the line number.
func TestParseActions_Paginate(t *testing.T) {
	t.Parallel()
	acts, err := fetch.ParseActions([]string{
		"paginate button.next",
		"paginate a.rel-next 3",
		"scroll-until-stable",
		"scroll-until-stable 1",
	})
	if err != nil {
		t.Fatalf("ParseActions: %v", err)
	}
	want := []fetch.Action{
		{Verb: "paginate", Sel: "button.next", Ms: 10},
		{Verb: "paginate", Sel: "a.rel-next", Ms: 3},
		{Verb: "scroll-until-stable", Ms: 10},
		{Verb: "scroll-until-stable", Ms: 1},
	}
	for i := range want {
		if acts[i] != want[i] {
			t.Errorf("action %d = %+v, want %+v", i, acts[i], want[i])
		}
	}
	for _, c := range []struct {
		name string
		line string
		want []string
	}{
		{"paginate needs a selector", "paginate", []string{"paginate", "selector"}},
		{"paginate max 0", "paginate .next 0", []string{"paginate", "1..100"}},
		{"paginate max 101", "paginate .next 101", []string{"paginate", "1..100"}},
		{"paginate max not a number", "paginate .next many", []string{"paginate", "1..100"}},
		{"scroll max 0", "scroll-until-stable 0", []string{"scroll-until-stable", "1..100"}},
		{"scroll max -1", "scroll-until-stable -1", []string{"scroll-until-stable", "1..100"}},
	} {
		_, err := fetch.ParseActions([]string{"# c", c.line})
		if err == nil {
			t.Errorf("%s: want error, got nil", c.name)
			continue
		}
		if !strings.Contains(err.Error(), "line 2") { // the comment line counts
			t.Errorf("%s: error %q lacks line 2", c.name, err)
		}
		for _, s := range c.want {
			if !strings.Contains(err.Error(), s) {
				t.Errorf("%s: error %q lacks %q", c.name, err, s)
			}
		}
	}
	_, err = fetch.ParseActions([]string{"frobnicate #x"})
	if err == nil || !strings.Contains(err.Error(), "paginate") || !strings.Contains(err.Error(), "scroll-until-stable") {
		t.Errorf("unknown-verb error %q must list the pagination verbs", err)
	}
}
