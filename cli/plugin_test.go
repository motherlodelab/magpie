package cli

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/plugin/wasm"
)

func compileWASMPkg(t *testing.T, srcDir, outPath string) string {
	t.Helper()
	cmd := exec.Command("go", "build", "-buildmode=c-shared", "-o", outPath, ".")
	cmd.Dir = srcDir
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build wasip1 module in %s: %v\n%s", srcDir, err, out)
	}
	return outPath
}

func TestPluginInit_AllLangs(t *testing.T) {
	base := t.TempDir()

	// Go scaffold: verify files, compile with stdlib wasip1 reactor mode, run through wasm.NewRunner.
	goDir := filepath.Join(base, "go-plug")
	root := rootCmd()
	root.SetArgs([]string{"plugin", "init", "my-go-plug", "--lang", "go", "--dir", goDir})
	if err := root.Execute(); err != nil {
		t.Fatalf("plugin init go: %v", err)
	}
	for _, f := range []string{"go.mod", "main.go", "README.md"} {
		if _, err := os.Stat(filepath.Join(goDir, f)); err != nil {
			t.Errorf("go scaffold missing %s: %v", f, err)
		}
	}
	wasmPath := compileWASMPkg(t, goDir, filepath.Join(base, "my-go-plug.wasm"))
	raw, err := os.ReadFile(wasmPath)
	if err != nil {
		t.Fatal(err)
	}
	rn, err := wasm.NewRunner(context.Background(), raw)
	if err != nil {
		t.Fatalf("wasm.NewRunner(go scaffold): %v", err)
	}
	t.Cleanup(func() { _ = rn.Close(context.Background()) }) //nolint:errcheck // test teardown
	out, err := rn.Transform(context.Background(), []byte(`{"hello":"world"}`))
	if err != nil {
		t.Fatalf("Transform(go scaffold): %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("go scaffold output not JSON (%q): %v", out, err)
	}
	if got["hello"] != "world" {
		t.Errorf("go scaffold output = %v, want hello=world", got)
	}

	// Rust scaffold.
	rustDir := filepath.Join(base, "rust-plug")
	root = rootCmd()
	root.SetArgs([]string{"plugin", "init", "my-rust-plug", "--lang", "rust", "--dir", rustDir})
	if err := root.Execute(); err != nil {
		t.Fatalf("plugin init rust: %v", err)
	}
	for _, f := range []string{"Cargo.toml", filepath.Join("src", "lib.rs"), "README.md"} {
		if _, err := os.Stat(filepath.Join(rustDir, f)); err != nil {
			t.Errorf("rust scaffold missing %s: %v", f, err)
		}
	}
	rsSrc := string(mustRead(t, filepath.Join(rustDir, "src", "lib.rs")))
	for _, sym := range []string{"magpie_api_version", "magpie_alloc", "magpie_get_input", "run"} {
		if !strings.Contains(rsSrc, sym) {
			t.Errorf("rust lib.rs missing %q", sym)
		}
	}

	// JS (AssemblyScript) scaffold.
	jsDir := filepath.Join(base, "js-plug")
	root = rootCmd()
	root.SetArgs([]string{"plugin", "init", "my-js-plug", "--lang", "js", "--dir", jsDir})
	if err := root.Execute(); err != nil {
		t.Fatalf("plugin init js: %v", err)
	}
	for _, f := range []string{"package.json", filepath.Join("assembly", "index.ts"), "README.md"} {
		if _, err := os.Stat(filepath.Join(jsDir, f)); err != nil {
			t.Errorf("js scaffold missing %s: %v", f, err)
		}
	}
	pkgSrc := string(mustRead(t, filepath.Join(jsDir, "package.json")))
	if !strings.Contains(pkgSrc, "asc assembly/index.ts") || !strings.Contains(pkgSrc, `"assemblyscript"`) {
		t.Errorf("js package.json missing asc build script / assemblyscript devDependency:\n%s", pkgSrc)
	}
	asSrc := string(mustRead(t, filepath.Join(jsDir, "assembly", "index.ts")))
	for _, sym := range []string{
		`@external("magpie", "magpie_log")`,
		`@external("magpie", "magpie_get_input")`,
		`@external("magpie", "magpie_set_output")`,
		`@external("magpie", "magpie_config_get")`,
		"magpie_api_version(): u32",
		"magpie_alloc(size: u32): u32",
		"heap.alloc",
		">> 32",
		"0xffffffff",
		"run(): i32",
	} {
		if !strings.Contains(asSrc, sym) {
			t.Errorf("assembly/index.ts missing %q", sym)
		}
	}

	// Invalid language rejected with exit 2.
	root = rootCmd()
	root.SetArgs([]string{"plugin", "init", "bad", "--lang", "cobol", "--dir", filepath.Join(base, "bad")})
	if err := root.Execute(); codeOf(err) != 2 {
		t.Errorf("invalid --lang exit = %d (err=%v), want 2", codeOf(err), err)
	}
}

func TestWASM_FourStarters(t *testing.T) {
	outDir := t.TempDir()
	ctx := context.Background()

	// 1. redact-pii
	t.Run("redact-pii", func(t *testing.T) {
		t.Parallel()
		p := compileWASMPkg(t, filepath.Join("..", "examples", "wasm", "redact-pii"), filepath.Join(outDir, "redact-pii.wasm"))
		chain, err := wasm.LoadChain(ctx, []string{p}, wasm.Options{})
		if err != nil {
			t.Fatalf("LoadChain(redact-pii): %v", err)
		}
		t.Cleanup(func() { _ = chain.Close(ctx) }) //nolint:errcheck // test teardown

		rec := map[string]any{
			"email": "reach alice@example.com now",
			"ssn":   "123-45-6789",
			"card":  "4111-2222-3333-4444",
			"phone": "call 555-867-5309",
			"safe":  "keep me",
		}
		out, keep, err := chain.TransformRecord(ctx, rec)
		if err != nil || !keep {
			t.Fatalf("TransformRecord: keep=%v err=%v", keep, err)
		}
		for _, field := range []string{"email", "ssn", "card", "phone"} {
			s, _ := out[field].(string)
			if !strings.Contains(s, "REDACTED") {
				t.Errorf("%s = %q, want REDACTED", field, s)
			}
		}
		raw, merr := json.Marshal(out)
		if merr != nil {
			t.Fatalf("marshal output: %v", merr)
		}
		for _, leak := range []string{"alice@example.com", "123-45-6789", "4111-2222-3333-4444", "555-867-5309"} {
			if strings.Contains(string(raw), leak) {
				t.Errorf("output leaked PII %q: %s", leak, raw)
			}
		}
		if out["safe"] != "keep me" {
			t.Errorf("safe = %v, want keep me", out["safe"])
		}
	})

	// 2. normalize-fields
	t.Run("normalize-fields", func(t *testing.T) {
		t.Parallel()
		p := compileWASMPkg(t, filepath.Join("..", "examples", "wasm", "normalize-fields"), filepath.Join(outDir, "normalize-fields.wasm"))
		chain, err := wasm.LoadChain(ctx, []string{p}, wasm.Options{})
		if err != nil {
			t.Fatalf("LoadChain(normalize-fields): %v", err)
		}
		t.Cleanup(func() { _ = chain.Close(ctx) }) //nolint:errcheck // test teardown

		rec := map[string]any{
			"title":     "   Widget   Pro  ",
			"published": "Jan 15, 2026",
			"updated":   "2026/02/03",
			"price":     "$1,234.50",
		}
		out, keep, err := chain.TransformRecord(ctx, rec)
		if err != nil || !keep {
			t.Fatalf("TransformRecord: keep=%v err=%v", keep, err)
		}
		if out["title"] != "Widget Pro" {
			t.Errorf("title = %q, want %q", out["title"], "Widget Pro")
		}
		if out["published"] != "2026-01-15" {
			t.Errorf("published = %q, want 2026-01-15", out["published"])
		}
		if out["updated"] != "2026-02-03" {
			t.Errorf("updated = %q, want 2026-02-03", out["updated"])
		}
		if out["price"] != "1234.50" {
			t.Errorf("price = %q, want 1234.50", out["price"])
		}
	})

	// 3. html-to-json
	t.Run("html-to-json", func(t *testing.T) {
		t.Parallel()
		p := compileWASMPkg(t, filepath.Join("..", "examples", "wasm", "html-to-json"), filepath.Join(outDir, "html-to-json.wasm"))
		chain, err := wasm.LoadChain(ctx, []string{p}, wasm.Options{})
		if err != nil {
			t.Fatalf("LoadChain(html-to-json): %v", err)
		}
		t.Cleanup(func() { _ = chain.Close(ctx) }) //nolint:errcheck // test teardown

		rec := map[string]any{
			"summary":  "<p>Hello <b>world</b> &amp; friends</p>",
			"features": "<ul><li>Fast</li><li>Safe</li></ul>",
			"bullets":  "- Alpha\n- Beta",
		}
		out, keep, err := chain.TransformRecord(ctx, rec)
		if err != nil || !keep {
			t.Fatalf("TransformRecord: keep=%v err=%v", keep, err)
		}
		if out["summary"] != "Hello world & friends" {
			t.Errorf("summary = %q, want %q", out["summary"], "Hello world & friends")
		}
		toStrings := func(v any) []string {
			xs, _ := v.([]any)
			res := make([]string, 0, len(xs))
			for _, x := range xs {
				if s, ok := x.(string); ok {
					res = append(res, s)
				}
			}
			return res
		}
		if got := toStrings(out["features"]); !slices.Equal(got, []string{"Fast", "Safe"}) {
			t.Errorf("features = %v, want [Fast Safe]", out["features"])
		}
		if got := toStrings(out["bullets"]); !slices.Equal(got, []string{"Alpha", "Beta"}) {
			t.Errorf("bullets = %v, want [Alpha Beta]", out["bullets"])
		}
	})

	// 4. dedup-filter
	t.Run("dedup-filter", func(t *testing.T) {
		t.Parallel()
		p := compileWASMPkg(t, filepath.Join("..", "examples", "wasm", "dedup-filter"), filepath.Join(outDir, "dedup-filter.wasm"))
		chain, err := wasm.LoadChain(ctx, []string{p}, wasm.Options{
			Config: map[string]string{
				"field":     "domain",
				"blocklist": "spam.example,ads.example",
			},
		})
		if err != nil {
			t.Fatalf("LoadChain(dedup-filter): %v", err)
		}
		t.Cleanup(func() { _ = chain.Close(ctx) }) //nolint:errcheck // test teardown

		dropped, keep, err := chain.TransformRecord(ctx, map[string]any{"domain": "spam.example", "title": "Ad"})
		if err != nil {
			t.Fatalf("TransformRecord(blocked): %v", err)
		}
		if keep || dropped != nil {
			t.Errorf("blocked record = (%v, %v), want (nil, false)", dropped, keep)
		}

		kept, keep, err := chain.TransformRecord(ctx, map[string]any{"domain": "good.example", "title": "Article"})
		if err != nil {
			t.Fatalf("TransformRecord(allowed): %v", err)
		}
		if !keep || kept["title"] != "Article" {
			t.Errorf("allowed record = (%v, %v), want Article kept", kept, keep)
		}
	})
}

func TestCrawlCmd_WASMFlag(t *testing.T) {
	testEnv(t, "cache.db")
	tmp := t.TempDir()
	wasmPath := compileWASMPkg(t, filepath.Join("..", "examples", "wasm", "redact-pii"), filepath.Join(tmp, "redact-pii.wasm"))

	// Verify --wasm and --no-wasm flags exist on scrape, crawl, and batch.
	root := rootCmd()
	for _, name := range []string{"scrape", "crawl", "batch"} {
		sub, _, err := root.Find([]string{name})
		if err != nil || sub == nil {
			t.Fatalf("subcommand %q not found: %v", name, err)
		}
		if sub.Flags().Lookup("wasm") == nil {
			t.Errorf("%s missing --wasm flag", name)
		}
		if sub.Flags().Lookup("no-wasm") == nil {
			t.Errorf("%s missing --no-wasm flag", name)
		}
	}

	// Write a local HTML page with PII and enough prose for the quality gate.
	siteDir := t.TempDir()
	html := `<!doctype html><html><head><title>Contact Directory</title></head><body><main><article>
<h1>Contact Directory</h1>
<p>Please reach our support team at alice@example.com or reference ticket 123-45-6789 when filing a support request. We provide comprehensive customer service across all regions with full documentation and detailed troubleshooting guides for every product line.</p>
</article></main></body></html>`
	pageFile := filepath.Join(siteDir, "index.html")
	if err := os.WriteFile(pageFile, []byte(html), 0o600); err != nil {
		t.Fatal(err)
	}
	seedURL := "file://" + pageFile

	// Run crawl with --wasm redact-pii.wasm -> PII must be REDACTED.
	out1 := filepath.Join(tmp, "redacted.jsonl")
	cfgFile = ""
	root = rootCmd()
	root.SetArgs([]string{"crawl", seedURL, "--corpus", "--out", out1, "--wasm", wasmPath, "--max-pages", "5", "--rate", "1000"})
	if err := root.Execute(); err != nil {
		t.Fatalf("crawl --wasm: %v", err)
	}
	body1 := string(mustRead(t, out1))
	if !strings.Contains(body1, "REDACTED") {
		t.Errorf("crawl --wasm output missing REDACTED:\n%s", body1)
	}
	if strings.Contains(body1, "alice@example.com") || strings.Contains(body1, "123-45-6789") {
		t.Errorf("crawl --wasm output leaked PII:\n%s", body1)
	}

	// Put redact-pii.wasm in config.yaml, then run with --no-wasm -> config transforms skipped.
	cfgPath := filepath.Join(tmp, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte("wasm_transforms:\n  - "+wasmPath+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out2 := filepath.Join(tmp, "raw.jsonl")
	root = rootCmd()
	root.SetArgs([]string{"--config", cfgPath, "crawl", seedURL, "--corpus", "--out", out2, "--no-wasm", "--max-pages", "5", "--rate", "1000"})
	t.Cleanup(func() { cfgFile = "" })
	if err := root.Execute(); err != nil {
		t.Fatalf("crawl --no-wasm: %v", err)
	}
	body2 := string(mustRead(t, out2))
	if !strings.Contains(body2, "alice@example.com") {
		t.Errorf("crawl --no-wasm output unexpectedly redacted (config wasm_transforms was not skipped):\n%s", body2)
	}
}
