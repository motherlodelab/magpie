// One error envelope, one exit-code home. Every non-2xx body the native
// API writes is {error:{code, message, exit_code}}: exit_code is what the
// CLI would exit with (scrape.ExitCode — the single table, never copied
// here), message is the pipeline error verbatim, and code is a slug from
// a closed set. The Firecrawl mount reuses httpFor for its own
// {success:false, error} shape.
package api

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"

	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/jobs"
	"github.com/motherlodelab/magpie/scrape"
	"github.com/motherlodelab/magpie/store"
)

// Slugs — the closed set (pinned by TestErrors_SlugsClosed).
const (
	SlugValidation    = "validation"
	SlugBadRequest    = "bad_request"
	SlugRobotsBlocked = "robots_blocked"
	SlugCostCeiling   = "cost_ceiling"
	SlugMissingKey    = "missing_key"
	SlugChallenge     = "challenge"
	SlugQuality       = "quality"
	SlugTimeout       = "timeout"
	SlugInternal      = "internal"
	SlugNotFound      = "not_found"
	SlugConflict      = "conflict"
)

// errNotFound is the API's own unknown-route sentinel (the /api/v1/
// subtree fallback); store.ErrNoJob maps the same way.
var errNotFound = errors.New("api: not found")

// Body errors: both are 400 bad_request, exit 2 (D4's first row groups
// decode failures with the usage errors).
var (
	ErrBadBody      = errors.New("api: bad request body")
	ErrBodyTooLarge = errors.New("api: request body exceeds 4 MiB")
)

// ErrorDetail is the envelope's payload.
type ErrorDetail struct {
	Code     string `json:"code"`
	Message  string `json:"message"`
	ExitCode int    `json:"exit_code"`
}

// ErrorBody is every non-2xx native body.
type ErrorBody struct {
	Error ErrorDetail `json:"error"`
}

// httpFor maps an error to (HTTP status, slug) per D4. The exit code is
// scrape's; the HTTP class follows it:
//
//	2 → 400 validation · 5 → 403 robots_blocked · 6 → 402 cost_ceiling
//	7 → 412 missing_key · 8 → 422 challenge|quality · 3 → 200 (an empty
//	crawl is data) · timeout → 504 timeout · unknown id → 404 not_found
//	· cancel of a terminal job → 409 conflict · anything else → 500 internal
func httpFor(err error) (status int, slug string) {
	var netErr net.Error
	switch {
	case errors.Is(err, store.ErrNoJob), errors.Is(err, errNotFound):
		return http.StatusNotFound, SlugNotFound
	case errors.Is(err, jobs.ErrFinished):
		return http.StatusConflict, SlugConflict
	case errors.Is(err, ErrBadBody), errors.Is(err, ErrBodyTooLarge):
		return http.StatusBadRequest, SlugBadRequest
	case errors.As(err, new(validationError)):
		return http.StatusBadRequest, SlugValidation
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return http.StatusGatewayTimeout, SlugTimeout
	}
	var che *fetch.ChallengeError
	switch scrape.ExitCode(err) {
	case 2:
		return http.StatusBadRequest, SlugValidation
	case 3:
		return http.StatusOK, ""
	case 5:
		return http.StatusForbidden, SlugRobotsBlocked
	case 6:
		return http.StatusPaymentRequired, SlugCostCeiling
	case 7:
		return http.StatusPreconditionFailed, SlugMissingKey
	case 8:
		if errors.As(err, &che) {
			return http.StatusUnprocessableEntity, SlugChallenge
		}
		return http.StatusUnprocessableEntity, SlugQuality
	}
	return http.StatusInternalServerError, SlugInternal
}

// exitCodeFor is the envelope's exit_code: scrape's table, except the
// API's own usage errors (bad body, validation) which are exit 2 like the
// CLI's fail(2, …).
func exitCodeFor(err error) int {
	var ve validationError
	switch {
	case errors.Is(err, ErrBadBody), errors.Is(err, ErrBodyTooLarge), errors.As(err, &ve), errors.Is(err, errNotFound):
		return 2
	case errors.Is(err, jobs.ErrFinished):
		return 1
	}
	return scrape.ExitCode(err)
}

// writeError sends the native envelope for err.
func writeError(w http.ResponseWriter, r *http.Request, err error) {
	status, slug := httpFor(err)
	writeJSON(w, r, status, ErrorBody{Error: ErrorDetail{Code: slug, Message: err.Error(), ExitCode: exitCodeFor(err)}})
}

// validationError marks a usage error from a package whose errors are
// plain (crawl's sitemap pair): 400 validation, exit 2 — the CLI wraps
// the same errors with fail(2, …).
type validationError struct{ err error }

func (e validationError) Error() string { return e.err.Error() }
func (e validationError) Unwrap() error { return e.err }

func validation(err error) error { return validationError{err} }

// compatError is Firecrawl's failure object.
type compatError struct {
	Success bool   `json:"success"`
	Error   string `json:"error"`
}

// writeCompatError sends {success:false, error} with the D4 status for err
// (or an explicit one).
func writeCompatError(w http.ResponseWriter, r *http.Request, err error, status int) {
	if status == 0 {
		status, _ = httpFor(err)
	}
	writeJSON(w, r, status, compatError{Error: err.Error()})
}

// badRequest marks a decoded-body problem with its own text (400).
func badRequest(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrBadBody, fmt.Sprintf(format, args...))
}
