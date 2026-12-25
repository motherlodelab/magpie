package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/motherlodelab/magpie/config"
	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/scrape"
	"github.com/motherlodelab/magpie/vertical"

	"github.com/spf13/cobra"
)

// `magpie schema` — the JSON Schema contract of every vertical, and the
// shared schema library: plain schema files beside config.yaml
// (config.SchemaDir) that `--schema <name>` resolves wherever a schema
// path is accepted (scrape, crawl, extract, cache heal).

func newSchemaCmd() *cobra.Command {
	var save string
	cmd := &cobra.Command{
		Use:   "schema [<vertical> | ls | new | validate | draft]",
		Short: "Print a vertical's JSON Schema; manage the shared schema library",
		Long: `Print a vertical's JSON Schema (draft 2020-12), or manage the shared schema
library — plain files beside config.yaml that --schema <name> resolves
wherever a schema path is accepted (scrape, crawl, extract, cache heal).

Forms:
  magpie schema <vertical>                    print the vertical's schema
  magpie schema <vertical> --save <name>      ...and save it into the library to customise
  magpie schema ls [--json]                   list the library (name, fields, error)
  magpie schema new <name> [--from <vert>]    save a starter schema, or a vertical's
  magpie schema validate <file|name>          compile a schema and count its cacheable fields
  magpie schema draft "<description>"         ask the LLM for a schema (needs an API key)`,
		Args:      cobra.MaximumNArgs(1),
		ValidArgs: verticalNames(),
		RunE: func(_ *cobra.Command, args []string) error {
			if len(args) == 0 {
				return fail(2, "schema: name a vertical, or one of: ls, new, validate, draft (see `magpie schema --help`)")
			}
			return runSchemaVertical(args[0], save)
		},
	}
	cmd.Flags().StringVar(&save, "save", "", "also write the schema into the library under this name (--schema <name> then loads it)")
	cmd.AddCommand(newSchemaLSCmd(), newSchemaNewCmd(), newSchemaValidateCmd(), newSchemaDraftCmd())
	return cmd
}

// unknownVerticalErr names the whole valid set so a typo is self-explanatory.
func unknownVerticalErr(what string, name string) error {
	names := make([]string, 0, len(vertical.List()))
	for _, info := range vertical.List() {
		names = append(names, info.Name)
	}
	return fail(2, "schema %s: unknown vertical %q — valid names: %s", what, name, strings.Join(names, ", "))
}

func runSchemaVertical(name, saveTo string) error {
	sch, ok := vertical.Schema(name)
	if !ok {
		return unknownVerticalErr("", name)
	}
	doc, err := marshalOut(sch, "schema")
	if err != nil {
		return err
	}
	if saveTo != "" {
		e, err := extract.SaveSchema(config.SchemaDir(), saveTo, doc, false)
		if err != nil {
			return fail(2, "schema: save %s: %v", saveTo, err)
		}
		fmt.Fprintf(os.Stderr, "schema: saved %s\n", e.Path)
	}
	return writeOut("", doc)
}

func newSchemaLSCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "ls",
		Short: "List the schema library (name, fields, error)",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			ents, err := extract.ListSchemas(config.SchemaDir())
			if err != nil {
				return err
			}
			if asJSON {
				doc, merr := marshalOut(ents, "schema ls")
				if merr != nil {
					return merr
				}
				return writeOut("", doc)
			}
			if len(ents) == 0 {
				fmt.Fprintf(os.Stderr, "schema: no schemas in %s yet — save one with `magpie schema <vertical> --save <name>`\n", config.SchemaDir())
				return nil
			}
			if err := writeSchemaTable(os.Stdout, ents); err != nil {
				return fmt.Errorf("schema ls: %w", err)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the library as JSON ([]{name,path,text,fields,err})")
	return cmd
}

// writeSchemaTable renders the library as a NAME / FIELDS / ERR table —
// a broken entry shows its error instead of hiding the rest.
func writeSchemaTable(w io.Writer, ents []extract.SchemaEntry) error {
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tFIELDS\tERR") //nolint:errcheck // tabwriter buffers; Flush reports the write error
	for _, e := range ents {
		fmt.Fprintf(tw, "%s\t%s\t%s\n", e.Name, strings.Join(e.Fields, ","), e.Err) //nolint:errcheck // same: Flush reports
	}
	return tw.Flush()
}

// starterSchema is what `schema new <name>` saves: a closed object schema
// whose two properties show the x-magpie hint syntax to copy (css_hint,
// trim, coerce). Title is derived from the name so the file reads as
// yours, not as a template.
const starterSchema = `{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "title": %q,
  "type": "object",
  "properties": {
    "name": { "type": "string", "x-magpie": { "css_hint": "h1", "trim": true } },
    "price": { "type": "number", "x-magpie": { "css_hint": ".price", "coerce": "eur_decimal" } }
  },
  "required": ["name"],
  "additionalProperties": false
}`

// nameTitle turns a library name into a readable schema title
// ("job-posting" → "Job posting").
func nameTitle(name string) string {
	words := strings.FieldsFunc(name, func(r rune) bool { return r == '-' || r == '_' })
	for i, w := range words {
		words[i] = strings.ToUpper(w[:1]) + w[1:]
	}
	return strings.Join(words, " ")
}

func newSchemaNewCmd() *cobra.Command {
	var from string
	var replace bool
	cmd := &cobra.Command{
		Use:   "new <name>",
		Short: "Save a starter schema (or a vertical's) into the library",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			text := fmt.Sprintf(starterSchema, nameTitle(strings.TrimSpace(args[0])))
			if from != "" {
				sch, ok := vertical.Schema(from)
				if !ok {
					return unknownVerticalErr("new", from)
				}
				doc, err := marshalOut(sch, "schema")
				if err != nil {
					return err
				}
				text = doc
			}
			e, err := extract.SaveSchema(config.SchemaDir(), args[0], text, replace)
			if err != nil {
				return fail(2, "schema new: %v", err)
			}
			fmt.Fprintf(os.Stderr, "schema: saved %s (%d fields)\n", e.Path, len(e.Fields))
			return nil
		},
	}
	cmd.Flags().StringVar(&from, "from", "", "start from this vertical's schema (see `magpie schema <vertical>`) instead of the starter")
	cmd.Flags().BoolVar(&replace, "replace", false, "overwrite an existing entry of the same name")
	return cmd
}

func newSchemaValidateCmd() *cobra.Command {
	var record string
	cmd := &cobra.Command{
		Use:   "validate <file|name>",
		Short: "Compile a schema (file or library name); with --record, validate a record against it",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			return runSchemaValidate(args[0], record)
		},
	}
	cmd.Flags().StringVar(&record, "record", "", "validate this JSON record file against the schema (exit 1 + the validator's message when it fails)")
	return cmd
}

func runSchemaValidate(ref, recordPath string) error {
	// loadSchemaRef("") is (nil, nil) by contract; the ref must name something.
	if strings.TrimSpace(ref) == "" {
		return fail(2, "schema validate: name a schema file or a library name")
	}
	sch, err := loadSchemaRef(ref)
	if err != nil {
		return err
	}
	var record []byte
	if recordPath != "" {
		record, err = os.ReadFile(recordPath)
		if err != nil {
			return fmt.Errorf("schema validate: read record %s: %w", recordPath, err)
		}
		// Printed verbatim: the validator's message is the fix.
		if verr := sch.Validate(record); verr != nil {
			return fail(1, "schema validate: record %s does not match %s:\n%v", recordPath, ref, verr)
		}
	}
	n, cacheable := 0, 0
	if fields := extract.SchemaFields(sch); fields != nil {
		n, cacheable = len(fields), cacheableFields(sch)
	}
	if recordPath != "" {
		fmt.Printf("ok: %d fields (%d cacheable); record valid\n", n, cacheable)
	} else {
		fmt.Printf("ok: %d fields (%d cacheable)\n", n, cacheable)
	}
	return nil
}

// cacheableFields counts the top-level properties the selector engine can
// cache without an LLM proposal: those with a jsonld_path hint (read off
// the sidecar whatever their type) and the scalar-typed ones
// (selector.truthNeedle's set — array and object truth is LLM-path only).
func cacheableFields(sch *extract.Schema) int {
	obj, _ := sch.Raw.(map[string]any)
	props, _ := obj["properties"].(map[string]any)
	n := 0
	for name, p := range props {
		if _, ok := sch.Hints.JSONLDPath[name]; ok || scalarSchema(p) {
			n++
		}
	}
	return n
}

var scalarTypes = []string{"string", "number", "integer", "boolean"}

// scalarSchema reports whether a property schema admits only scalar values
// (a "null" in a type list is ignored: a null truth is simply a miss, not
// an LLM-only shape).
func scalarSchema(p any) bool {
	m, ok := p.(map[string]any)
	if !ok {
		return false
	}
	if ts, ok := m["type"]; ok {
		list, isList := ts.([]any)
		if !isList {
			list = []any{ts}
		}
		some := false
		for _, t := range list {
			s, _ := t.(string)
			if s == "null" {
				continue
			}
			if !slices.Contains(scalarTypes, s) {
				return false
			}
			some = true
		}
		return some
	}
	if al, ok := m["anyOf"].([]any); ok && len(al) > 0 {
		for _, e := range al {
			if !scalarSchema(e) {
				return false
			}
		}
		return true
	}
	return false
}

func newSchemaDraftCmd() *cobra.Command {
	var sample string
	var save bool
	var provider, model string
	cmd := &cobra.Command{
		Use:   `draft "<description>"`,
		Short: "Ask the LLM for a JSON Schema that extracts what the description says",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runSchemaDraft(cmd.Context(), args[0], sample, save, provider, model)
		},
	}
	cmd.Flags().StringVar(&sample, "sample", "", "page sample file (markdown) the model reads for field names and shape, never values")
	cmd.Flags().BoolVar(&save, "save", false, "save the draft into the library under a name derived from its title")
	cmd.Flags().StringVar(&provider, "provider", "", ProviderHelp)
	cmd.Flags().StringVar(&model, "model", "", "model name")
	return cmd
}

// runSchemaDraft rides scrape.DraftSchema (one run row, up to three
// attempts). Exit classes are extract's: 7 missing key (pre-flight, before
// any request), 6 cost ceiling (exitFor owns both).
func runSchemaDraft(ctx context.Context, description, samplePath string, save bool, providerFlag, modelFlag string) error {
	if strings.TrimSpace(description) == "" {
		return fail(2, "schema draft: describe what to extract")
	}
	sample := ""
	if samplePath != "" {
		b, err := os.ReadFile(samplePath)
		if err != nil {
			return fmt.Errorf("schema draft: read sample %s: %w", samplePath, err)
		}
		sample = string(b)
	}
	cfg, err := resolveConfig()
	if err != nil {
		return err
	}
	provider, model := cfg.ExtractProvider, cfg.Model
	if providerFlag != "" {
		provider = providerFlag
	}
	if modelFlag != "" {
		model = modelFlag
	}
	if err := preflightProviderAuth(provider, cfg.APIKey(provider)); err != nil {
		return err
	}
	db, err := openCmdDB(cfg)
	if err != nil {
		return err
	}
	defer closeDB(db)
	out, err := scrape.DraftSchema(ctx, scrapeDeps(db, cfg), scrape.DraftOptions{
		Description: description, Sample: sample,
		Provider: provider, Model: model, MaxCost: cfg.MaxCost,
	})
	if err != nil {
		return keyHint(err, provider)
	}
	if save {
		name := extract.SlugName(out.Title)
		if name == "" {
			return fail(2, "schema draft: --save derives the library name from the schema's title, and %q yields none — ask for a clear title, or copy the schema into %s under a name of your choice", out.Title, config.SchemaDir())
		}
		e, err := extract.SaveSchema(config.SchemaDir(), name, out.Schema, false)
		if err != nil {
			return fail(2, "schema draft: save %s: %v", name, err)
		}
		fmt.Fprintf(os.Stderr, "schema: saved %s\n", e.Path)
	}
	return writeOut("", out.Schema)
}
