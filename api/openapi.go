// The OpenAPI 3.1 document, built at New from the route table: each typed
// route contributes a request/response schema component (inferred from the
// Go DTO) and one operation; every operation declares the error envelope
// as its default response. Golden: testdata/openapi.json (-update).
package api

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
)

// NoBody marks a typed route without a request body (GET/DELETE).
type NoBody = struct{}

const openAPIVersion = "3.1.0"

// operationId derives a stable id from method + path: post_api_v1_scrape,
// get_api_v1_runs_id.
func operationID(method, path string) string {
	var b strings.Builder
	b.WriteString(strings.ToLower(method))
	for _, c := range path {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
			b.WriteRune(c)
		default:
			b.WriteByte('_')
		}
	}
	return b.String()
}

func ref(name string) map[string]any { return map[string]any{"$ref": "#/components/schemas/" + name} }
func contentType(ct string) string {
	if ct == "" {
		return "application/json"
	}
	return ct
}

func buildOpenAPI(routes []Route, version string) ([]byte, error) {
	if version == "" {
		version = "dev"
	}
	schemas := map[string]any{}
	errSchema, err := jsonschema.For[ErrorBody](nil)
	if err != nil {
		return nil, fmt.Errorf("api: openapi: error envelope: %w", err)
	}
	schemas["Error"] = errSchema

	paths := map[string]map[string]any{}
	for _, r := range routes {
		if r.Compat {
			continue
		}
		responses := map[string]any{
			"default": map[string]any{
				"description": "Every non-2xx answer carries the error envelope.",
				"content":     map[string]any{"application/json": map[string]any{"schema": ref("Error")}},
			},
		}
		op := map[string]any{"summary": r.Summary, "operationId": operationID(r.Method, r.Path), "responses": responses}
		if r.req != nil {
			sch, err := r.req()
			if err != nil {
				return nil, fmt.Errorf("api: openapi: %s %s request: %w", r.Method, r.Path, err)
			}
			if r.reqName != "" {
				schemas[r.reqName] = sch
				op["requestBody"] = map[string]any{
					"required": true,
					"content":  map[string]any{"application/json": map[string]any{"schema": ref(r.reqName)}},
				}
			}
		}
		ok := map[string]any{"description": "OK"}
		if r.resp != nil {
			sch, err := r.resp()
			if err != nil {
				return nil, fmt.Errorf("api: openapi: %s %s response: %w", r.Method, r.Path, err)
			}
			schemas[r.respName] = sch
			ok["content"] = map[string]any{contentType(r.ContentType): map[string]any{"schema": ref(r.respName)}}
		} else {
			ok["description"] = r.Summary
			ok["content"] = map[string]any{contentType(r.ContentType): map[string]any{"schema": true}}
		}
		responses["200"] = ok
		if r.Accepted {
			accepted := map[string]any{"description": "Accepted: the job runs in the background; poll status_url."}
			if r.resp != nil {
				accepted["content"] = map[string]any{"application/json": map[string]any{"schema": ref(r.respName)}}
			}
			responses["202"] = accepted
		}
		if paths[r.Path] == nil {
			paths[r.Path] = map[string]any{}
		}
		paths[r.Path][strings.ToLower(r.Method)] = op
	}
	doc := map[string]any{
		"openapi": openAPIVersion,
		"info": map[string]any{
			"title":       "magpie",
			"version":     version,
			"description": "Local REST API of `magpie serve --api`. Errors: {error:{code, message, exit_code}} with the CLI's exit codes.",
		},
		"servers":    []any{map[string]any{"url": "http://127.0.0.1:8080"}},
		"paths":      paths,
		"components": map[string]any{"schemas": schemas},
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("api: openapi: marshal: %w", err)
	}
	return append(out, '\n'), nil
}
