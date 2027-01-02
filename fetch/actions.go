package fetch

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/input"
	"github.com/go-rod/rod/lib/proto"
)

// Action is one browser-interaction step. Field meaning per verb:
// click/wait-for/hover → Sel; type/select → Sel + Text; scroll → Text
// (arg, and Ms when numeric); wait/wait-idle → Ms; screenshot → Text
// (path); eval-js/press → Text (expression / key name). One flat struct —
// no tagged-union ceremony for eleven verbs.
type Action struct {
	Verb string
	Sel  string
	Text string
	Ms   int
}

// ActionWaitCap bounds a single wait line: long pauses belong to the
// caller's budget, not to a DSL line that can silently eat it.
const ActionWaitCap = 30000

// actionSettle is the fixed pause after click/type/scroll — no
// network-idle heuristic; slower UIs use an explicit wait-for line.
const actionSettle = 500 * time.Millisecond

// actionVerbs is the DSL's vocabulary — the help text and the
// unknown-verb error list it in this order.
const actionVerbs = "click|type|scroll|wait|wait-for|screenshot|eval-js|select|press|hover|wait-idle|paginate|scroll-until-stable"

// ActionVerbsHelp is the DSL summary the CLI and MCP help texts carry —
// one spelling of the grammar across every surface.
const ActionVerbsHelp = "click <sel> | type <sel> <text…> | scroll <n|top|bottom> | wait <ms> | wait-for <sel> | screenshot <path> | eval-js <expr…> | select <sel> <value> | press <key> | hover <sel> | wait-idle [ms] | paginate <next-sel> [max-pages=10] | scroll-until-stable [max-scrolls=10]"

// keyNames maps the press verb's key names to rod keys; a single
// character is itself (press a → the "a" key).
var keyNames = map[string]input.Key{
	"Enter": input.Enter, "Tab": input.Tab, "Escape": input.Escape, "Space": input.Space,
	"Backspace": input.Backspace, "Delete": input.Delete,
	"ArrowUp": input.ArrowUp, "ArrowDown": input.ArrowDown, "ArrowLeft": input.ArrowLeft, "ArrowRight": input.ArrowRight,
	"Home": input.Home, "End": input.End, "PageUp": input.PageUp, "PageDown": input.PageDown,
}

// ParseActions parses the line DSL: one action per input line.
//
//	click <sel> | type <sel> <text…> | scroll <n|top|bottom>
//	wait <ms> | wait-for <sel> | screenshot <path> | eval-js <expr…>
//	select <sel> <value> | press <key> | hover <sel> | wait-idle [ms]
//
// type/select/screenshot/eval-js take the rest of the line (spaces need no
// quoting); '#' comments and blank lines are skipped. Errors carry the
// 1-based input line number and the offending verb. Pure: no I/O.
func ParseActions(lines []string) ([]Action, error) {
	out := make([]Action, 0, len(lines))
	for i, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		ln := i + 1
		verb, rest, _ := strings.Cut(line, " ")
		rest = strings.TrimSpace(rest)
		var a Action
		switch verb {
		case "click":
			if rest == "" {
				return nil, fmt.Errorf("fetch: action line %d: click needs a selector", ln)
			}
			a = Action{Verb: verb, Sel: rest}
		case "type":
			sel, text, _ := strings.Cut(rest, " ")
			if strings.TrimSpace(sel) == "" || strings.TrimSpace(text) == "" {
				return nil, fmt.Errorf("fetch: action line %d: type needs a selector and text", ln)
			}
			a = Action{Verb: verb, Sel: sel, Text: text}
		case "scroll":
			switch rest {
			case "top", "bottom":
			default:
				n, err := strconv.Atoi(rest)
				if err != nil || n < 0 {
					return nil, fmt.Errorf("fetch: action line %d: scroll wants top|bottom|<pixels>", ln)
				}
				a.Ms = n
			}
			a.Verb, a.Text = verb, rest
		case "select":
			sel, text, _ := strings.Cut(rest, " ")
			if strings.TrimSpace(sel) == "" {
				return nil, fmt.Errorf("fetch: action line %d: select needs a selector and a value", ln)
			}
			if strings.TrimSpace(text) == "" {
				return nil, fmt.Errorf("fetch: action line %d: select needs a value (option value or label)", ln)
			}
			a = Action{Verb: verb, Sel: sel, Text: text}
		case "press":
			if rest == "" {
				return nil, fmt.Errorf("fetch: action line %d: press needs a key", ln)
			}
			if _, err := keyFor(rest); err != nil {
				return nil, fmt.Errorf("fetch: action line %d: %w", ln, err)
			}
			a = Action{Verb: verb, Text: rest}
		case "hover":
			if rest == "" {
				return nil, fmt.Errorf("fetch: action line %d: hover needs a selector", ln)
			}
			a = Action{Verb: verb, Sel: rest}
		case "paginate":
			sel, arg, _ := strings.Cut(rest, " ")
			if sel == "" {
				return nil, fmt.Errorf("fetch: action line %d: paginate needs a next selector", ln)
			}
			ms, err := parseBudget(ln, verb, arg)
			if err != nil {
				return nil, err
			}
			a = Action{Verb: verb, Sel: sel, Ms: ms}
		case "scroll-until-stable":
			ms, err := parseBudget(ln, verb, rest)
			if err != nil {
				return nil, err
			}
			a = Action{Verb: verb, Ms: ms}
		case "wait", "wait-idle":
			ms := DefaultIdleWait // wait-idle with no budget: the default cap
			if rest != "" || verb == "wait" {
				n, err := strconv.Atoi(rest)
				if err != nil || n < 0 {
					return nil, fmt.Errorf("fetch: action line %d: %s wants milliseconds", ln, verb)
				}
				ms = n
			}
			if ms > ActionWaitCap {
				return nil, fmt.Errorf("fetch: action line %d: %s %d exceeds the %d ms cap (use repeated %s lines)", ln, verb, ms, ActionWaitCap, verb)
			}
			a = Action{Verb: verb, Ms: ms}
		case "wait-for":
			if rest == "" {
				return nil, fmt.Errorf("fetch: action line %d: wait-for needs a selector", ln)
			}
			a = Action{Verb: verb, Sel: rest}
		case "screenshot":
			if rest == "" {
				return nil, fmt.Errorf("fetch: action line %d: screenshot needs a path", ln)
			}
			a = Action{Verb: verb, Text: rest}
		case "eval-js":
			if rest == "" {
				return nil, fmt.Errorf("fetch: action line %d: eval-js needs an expression", ln)
			}
			a = Action{Verb: verb, Text: rest}
		default:
			return nil, fmt.Errorf("fetch: action line %d: unknown verb %q (want %s)", ln, verb, actionVerbs)
		}
		out = append(out, a)
	}
	return out, nil
}

// parseBudget reads a pagination verb's optional positional budget
// (1..100; empty = the default). Positional, not a flag: the DSL has no
// flag grammar (wait <ms>, scroll <n> precedent).
func parseBudget(ln int, verb, arg string) (int, error) {
	if arg == "" {
		return defaultPaginateMax, nil
	}
	n, err := strconv.Atoi(arg)
	if err != nil || n < 1 || n > 100 {
		return 0, fmt.Errorf("fetch: action line %d: %s budget must be 1..100 (got %q)", ln, verb, arg)
	}
	return n, nil
}

// keyFor resolves a press verb key: a named key (Enter, Tab, ArrowDown…)
// or a single character.
func keyFor(name string) (input.Key, error) {
	if len(name) == 1 {
		return input.Key(name[0]), nil
	}
	if k, ok := keyNames[name]; ok {
		return k, nil
	}
	keys := make([]string, 0, len(keyNames))
	for k := range keyNames {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return 0, fmt.Errorf("unknown key %q (want a single character or one of %s)", name, strings.Join(keys, " "))
}

// sleepCtx waits d or fails with the ctx error — the one ctx-bounded
// pause helper (fetch settle, action settle, and the wait verb share it).
func sleepCtx(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// FetchWithActions navigates, waits for load, runs the action lines in
// order, settles, and returns the final HTML. Fetch is this with nil
// actions — one code path, so non-action browser behavior cannot drift.
// With CaptureXHR set, matching XHR/fetch response bodies ride the
// response; with SuggestAPI, all of them do (endpoint suggestion).
// Either way: subscribe BEFORE navigation, drain AFTER the settle and
// BEFORE page.Close (CDP evicts buffers on close).
func (r *RodFetcher) FetchWithActions(ctx context.Context, req FetchRequest, acts []Action) (*FetchResponse, error) {
	if err := r.ensureBrowser(); err != nil {
		return nil, err
	}
	cctx, cancel := context.WithTimeout(ctx, budget(req))
	defer cancel()
	var caps *xhrCollector
	if len(req.CaptureXHR) > 0 || req.SuggestAPI {
		patterns, err := ValidateXHRPatterns(req.CaptureXHR)
		if err != nil {
			return nil, err
		}
		caps = &xhrCollector{patterns: patterns, all: req.SuggestAPI}
	}
	page, idle, stopGuard, err := r.openLoadedPage(cctx, req, caps, nil)
	if err != nil {
		return nil, err
	}
	defer stopGuard()
	var pages []PageSnapshot // nil unless a pagination verb ran
	if err := runActions(cctx, page, idle, acts, req.FullPage, &pages); err != nil {
		_ = page.Close() //nolint:errcheck // error path; teardown failure unactionable
		return nil, err
	}
	// The network-quiet settle (idle.go): one policy for the fetch and
	// screenshot paths and the wait-idle verb.
	if err := settle(cctx, idle); err != nil {
		_ = page.Close() //nolint:errcheck // error path; teardown failure unactionable
		return nil, fmt.Errorf("fetch: settle: %w", err)
	}
	html, err := page.HTML()
	if err != nil {
		_ = page.Close() //nolint:errcheck // error path; teardown failure unactionable
		return nil, fmt.Errorf("fetch: read html: %w", err)
	}
	resp := &FetchResponse{URL: req.URL, FinalURL: req.URL, StatusCode: 200, HTML: []byte(html)}
	if len(pages) > 0 {
		resp.Pages = pages
		resp.FinalURL = pages[len(pages)-1].URL // the last snapshot's URL (page.HTML above IS its HTML)
	}
	if caps != nil {
		resp.XHR = caps.drain(page) // body buffers evict at page.Close — drain first
	}
	if err := page.Close(); err != nil {
		return nil, fmt.Errorf("fetch: close page: %w", err)
	}
	return resp, nil
}

// settle is the post-load pause: network-quiet for netQuietWindow, capped
// at DefaultIdleWait (the old fixed 2 s, now the ceiling).
func settle(ctx context.Context, idle *netIdle) error {
	return idle.wait(ctx, time.Duration(DefaultIdleWait)*time.Millisecond)
}

// runActions executes action lines in order under the fetch budget.
// fullPage is the screenshot verb's capture mode (FetchRequest.FullPage).
func runActions(ctx context.Context, page *rod.Page, idle *netIdle, acts []Action, fullPage bool, pages *[]PageSnapshot) error {
	for i, a := range acts {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("fetch: action %d (%s): %w", i+1, a.Verb, err)
		}
		if err := runAction(ctx, page, idle, a, fullPage, pages); err != nil {
			return fmt.Errorf("fetch: action %d (%s): %w", i+1, a.Verb, err)
		}
		switch a.Verb {
		case "click", "type", "scroll", "select", "press", "hover":
			if err := sleepCtx(ctx, actionSettle); err != nil {
				return fmt.Errorf("fetch: action %d (%s): %w", i+1, a.Verb, err)
			}
		}
	}
	return nil
}

func runAction(ctx context.Context, page *rod.Page, idle *netIdle, a Action, fullPage bool, pages *[]PageSnapshot) error {
	switch a.Verb {
	case "paginate":
		return paginate(ctx, page, idle, a, pages)
	case "scroll-until-stable":
		return scrollStable(ctx, page, idle, a, pages)
	case "click":
		el, err := page.Element(a.Sel)
		if err != nil {
			return err
		}
		return el.Click(proto.InputMouseButtonLeft, 1)
	case "type":
		el, err := page.Element(a.Sel)
		if err != nil {
			return err
		}
		// Input is InsertText with NO select-all — bare Input appends to
		// pre-filled fields; SelectAllText-first gives replace semantics.
		if err := el.SelectAllText(); err != nil {
			return err
		}
		return el.Input(a.Text)
	case "select":
		el, err := page.Element(a.Sel)
		if err != nil {
			return err
		}
		// Puppeteer's select contract: match an option by value, then by
		// visible label, and raise input+change so framework listeners see
		// it (a bare value assignment would not).
		res, err := el.Eval(`v => {
			const opts = Array.from(this.options || []);
			const hit = opts.find(o => o.value === v) || opts.find(o => o.textContent.trim() === v);
			if (!hit) return false;
			this.focus();
			this.value = hit.value;
			this.dispatchEvent(new Event('input', {bubbles: true}));
			this.dispatchEvent(new Event('change', {bubbles: true}));
			return true;
		}`, a.Text)
		if err != nil {
			return err
		}
		if !res.Value.Bool() {
			return fmt.Errorf("no option %q in %s", a.Text, a.Sel)
		}
		return nil
	case "press":
		k, err := keyFor(a.Text)
		if err != nil {
			return err
		}
		return page.Keyboard.Type(k)
	case "hover":
		el, err := page.Element(a.Sel)
		if err != nil {
			return err
		}
		return el.Hover()
	case "scroll":
		// rod's Eval wraps the expression as `(expr).apply(this, arguments)`,
		// so every Eval argument must BE a function expression — a bare
		// statement like `window.scrollTo(0, 0)` evaluates to undefined and
		// dies with "Cannot read properties of undefined (reading 'apply')"
		// on every page. The pixel branch already had the right shape.
		switch a.Text {
		case "top":
			_, err := page.Eval("() => window.scrollTo(0, 0)")
			return err
		case "bottom":
			_, err := page.Eval("() => window.scrollTo(0, document.body.scrollHeight)")
			return err
		default:
			_, err := page.Eval("n => window.scrollBy(0, n)", a.Ms)
			return err
		}
	case "wait":
		return sleepCtx(ctx, time.Duration(a.Ms)*time.Millisecond)
	case "wait-idle":
		// Network-quiet for netQuietWindow, or the line's budget — the
		// tracker was subscribed pre-navigation (openPage).
		return idle.wait(ctx, time.Duration(a.Ms)*time.Millisecond)
	case "wait-for":
		_, err := page.Element(a.Sel) // auto-waits under the ctx budget
		return err
	case "screenshot":
		png, err := page.Screenshot(fullPage, nil) // viewport unless --full-page; page-format captures are always full-page
		if err != nil {
			return err
		}
		return os.WriteFile(a.Text, png, 0o644)
	case "eval-js":
		// Result discarded; the text must still be a function expression —
		// same rod contract as scroll above. Documented in README's actions
		// table.
		_, err := page.Eval(a.Text)
		return err
	default:
		return fmt.Errorf("unknown verb %q", a.Verb)
	}
}

// screenshot is the shared capture path: nav → WaitLoad → actions →
// settle → full-page PNG.
func (r *RodFetcher) screenshot(ctx context.Context, rawURL string, width, height int, acts []Action) ([]byte, error) {
	if err := r.ensureBrowser(); err != nil {
		return nil, err
	}
	cctx, cancel := context.WithTimeout(ctx, screenshotBudget)
	defer cancel()
	page, idle, stopGuard, err := r.openLoadedPage(cctx, FetchRequest{URL: rawURL}, nil, func(p *rod.Page) error {
		if width > 0 && height > 0 {
			return p.SetViewport(&proto.EmulationSetDeviceMetricsOverride{Width: width, Height: height})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	defer stopGuard()
	defer func() { _ = page.Close() }() //nolint:errcheck // page teardown; failure unactionable
	if err := runActions(cctx, page, idle, acts, true, nil); err != nil {
		return nil, err
	}
	// Same settle as Fetch — one policy, no divergence.
	if err := settle(cctx, idle); err != nil {
		return nil, fmt.Errorf("fetch: settle: %w", err)
	}
	png, err := page.Screenshot(true, nil) // full-page, defaults
	if err != nil {
		return nil, fmt.Errorf("fetch: screenshot: %w", err)
	}
	return png, nil
}

// ScreenshotActions borrows a warm browser from the default pool, runs
// the actions, and captures a full-page PNG — one session for
// click-then-capture flows (CLI-only at the MCP boundary: an action line
// would hand an agent a server-side file-write).
func ScreenshotActions(ctx context.Context, rawURL string, width, height int, acts []Action) ([]byte, error) {
	r := Session("", "")
	defer func() { _ = r.Close() }() //nolint:errcheck // browser teardown; failure unactionable
	return r.screenshot(ctx, rawURL, width, height, acts)
}

// ScreenshotActions captures through THIS fetcher (the CDP field is
// honored) — scrape's screenshot path sets CDP and calls the method.
func (r *RodFetcher) ScreenshotActions(ctx context.Context, rawURL string, width, height int, acts []Action) ([]byte, error) {
	return r.screenshot(ctx, rawURL, width, height, acts)
}
