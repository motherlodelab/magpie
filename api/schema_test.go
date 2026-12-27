package api

// Schema plumbing the contract tests share: every live response is
// validated against the OpenAPI document the server itself serves. The
// resolver follows $ref inside the document (a component is compiled as
// the root of a document that carries every component, so "#/…/Name"
// resolves in-process) with a bare jsonschema.NewCompiler() — no
// URLLoader, so an external $ref is a loud compile error, never a dial.
// (v6's AddResource takes a decoded value, not a reader.)

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

func openAPIDoc(t *testing.T, s *Server) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(s.openapi, &doc); err != nil {
		t.Fatalf("openapi.json: %v", err)
	}
	return doc
}

// compileComponent validates instances against components.schemas[name]
// of the served document.
func compileComponent(t *testing.T, s *Server, name string) *jsonschema.Schema {
	t.Helper()
	doc := openAPIDoc(t, s)
	root := map[string]any{"$ref": "#/components/schemas/" + name, "components": doc["components"]}
	raw, err := json.Marshal(root)
	if err != nil {
		t.Fatal(err)
	}
	// v6 takes a decoded JSON value (UseNumber via the library's own
	// decoder), never a reader.
	decoded, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("decode %s: %v", name, err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource("openapi.json", decoded); err != nil {
		t.Fatalf("compile %s: %v", name, err)
	}
	sch, err := c.Compile("openapi.json")
	if err != nil {
		t.Fatalf("compile %s: %v", name, err)
	}
	return sch
}

func validateJSON(t *testing.T, sch *jsonschema.Schema, name string, body []byte) {
	t.Helper()
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("%s: body is not JSON: %v (%s)", name, err, body)
	}
	if err := sch.Validate(v); err != nil {
		t.Errorf("%s: response does not validate against its schema: %v\nbody: %s", name, err, body)
	}
}

// routeFor finds the table row for a native path.
func routeFor(t *testing.T, s *Server, method, path string) Route {
	t.Helper()
	for _, r := range s.routes() {
		if r.Method == method && r.Path == path {
			return r
		}
	}
	t.Fatalf("%s %s is not in the route table", method, path)
	return Route{}
}

// assertResponse validates a live response against its declared schema:
// 2xx against the route's response component, anything else against the
// error envelope.
func assertResponse(t *testing.T, s *Server, method, path string, status int, body []byte) {
	t.Helper()
	r := routeFor(t, s, method, path)
	if status >= 200 && status < 300 {
		for _, rd := range r.responses {
			if rd.status == status {
				validateJSON(t, compileComponent(t, s, rd.name), fmt.Sprintf("%s %s %d → %s", method, path, status, rd.name), body)
				return
			}
		}
		if len(r.responses) == 0 {
			if strings.HasPrefix(contentType(r.ContentType), "application/json") {
				t.Fatalf("%s %s answered %d JSON but declares no response schema", method, path, status)
			}
			return
		}
		t.Fatalf("%s %s answered %d, which the route does not declare (declared: %v)", method, path, status, r.responses)
		return
	}
	validateJSON(t, compileComponent(t, s, "Error"), fmt.Sprintf("%s %s %d → Error", method, path, status), body)
}

// requestSchema returns the compiled request component for a route.
func requestSchema(t *testing.T, s *Server, method, path string) *jsonschema.Schema {
	t.Helper()
	r := routeFor(t, s, method, path)
	if r.reqName == "" {
		t.Fatalf("%s %s declares no request schema", method, path)
	}
	return compileComponent(t, s, r.reqName)
}
