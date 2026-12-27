// Synchronous routes: decode → validate pre-I/O → run → write. Errors
// only through writeError (the one envelope). Every handler is a row of
// Server.routes().
package api

import (
	"encoding/json"
	"net/http"

	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/scrape"
)

// handleScrape is POST /api/v1/scrape: one page through scrape.Run with
// the Deps defaults for provider/model (the route has no provider field).
func (s *Server) handleScrape(w http.ResponseWriter, r *http.Request) {
	var req ScrapeRequest
	if err := readJSON(w, r, true, &req); err != nil {
		writeError(w, r, err)
		return
	}
	sch, err := s.resolveSchema(r, req.Schema, req.SchemaName)
	if err != nil {
		writeError(w, r, err)
		return
	}
	res, err := scrape.Run(r.Context(), s.deps.ScrapeDeps, req.URL, scrape.Options{
		Schema: sch, Render: req.Render, PageFormat: req.PageFormat,
		Provider: s.deps.DefaultProvider, Model: s.deps.DefaultModel, MaxCost: s.deps.MaxCost,
		Vertical: req.Vertical, Actions: req.Actions, Lang: req.Lang,
		Headers: req.Headers, Cookies: req.Cookies, Browser: req.Browser, Profile: req.Profile,
		CaptureXHR: req.CaptureXHR, SuggestAPI: req.SuggestAPI != nil && *req.SuggestAPI,
		CDP: req.CDP, Proxy: req.Proxy, UseCache: true,
	})
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, newScrapeResponse(res, sch))
}

// resolveSchema is the one schema resolver behind every `schema` /
// `schema_name` pair: inline wins (mutually exclusive — both set is a
// usage error), a name goes through the shared library.
func (s *Server) resolveSchema(r *http.Request, inline any, name string) (*extract.Schema, error) {
	if inline != nil {
		if name != "" {
			return nil, badRequest("schema and schema_name are mutually exclusive")
		}
		raw, err := json.Marshal(inline)
		if err != nil {
			return nil, badRequest("schema: %v", err)
		}
		sch, err := extract.ParseSchema(raw)
		if err != nil {
			return nil, badRequest("schema: %v", err)
		}
		return sch, nil
	}
	if name == "" {
		return nil, nil
	}
	sch, _, err := extract.ResolveSchema(s.deps.SchemaDir, name)
	if err != nil {
		return nil, badRequest("schema_name %q: %v", name, err)
	}
	return sch, nil
}

// structuredData turns the cleaner's raw JSON into a real value so the
// envelope carries objects, never byte arrays.
func structuredData(raw json.RawMessage) any {
	if len(raw) == 0 {
		return nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil
	}
	return v
}
