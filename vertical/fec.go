package vertical

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"
)

var (
	fecBaseURL = "https://api.open.fec.gov/v1"
	fecCandRe  = regexp.MustCompile(`^[HSP][0-9][A-Z0-9]{2}[0-9]{5}$`)
	fecCommRe  = regexp.MustCompile(`^C[0-9]{8}$`)
)

func init() {
	register(Extractor{
		Info: Info{
			Name:     "fec",
			Label:    "FEC",
			Desc:     "US Federal Election Commission candidate and committee records via OpenFEC API (requires MAGPIE_FEC_API_KEY)",
			Patterns: []string{"P80001571", "C00401224", "fec://P80001571", "https://api.open.fec.gov/v1/candidate/P80001571/"},
		},
		OptIn:          true,
		NormalizeInput: normalizeFECInput,
		Match:          matchFEC,
		Extract:        extractFEC,
	})
}

func normalizeFECInput(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	if strings.Contains(s, "://") {
		return s, true
	}
	upper := strings.ToUpper(s)
	if fecCandRe.MatchString(upper) || fecCommRe.MatchString(upper) {
		return "fec://" + upper, true
	}
	return "", false
}

func matchFEC(u *url.URL) bool {
	if u == nil {
		return false
	}
	if u.Scheme == "fec" {
		id := strings.ToUpper(strings.TrimSpace(u.Host))
		if id == "" {
			id = strings.ToUpper(lastSegment(u.Path))
		}
		return fecCandRe.MatchString(id) || fecCommRe.MatchString(id)
	}
	return matchHTTP(u) && hostIs(u, "api.open.fec.gov")
}

func extractFEC(ctx context.Context, f Fetcher, u *url.URL) (map[string]any, error) {
	apiKey := strings.TrimSpace(os.Getenv("MAGPIE_FEC_API_KEY"))
	if apiKey == "" {
		return nil, fmt.Errorf("%w: fec requires MAGPIE_FEC_API_KEY (free key at https://api.data.gov/signup/)", ErrMissingKey)
	}

	var endpoint string
	var entityType string
	if u.Scheme == "fec" {
		id := strings.ToUpper(strings.TrimSpace(u.Host))
		if id == "" {
			id = strings.ToUpper(lastSegment(u.Path))
		}
		switch {
		case fecCommRe.MatchString(id):
			entityType = "committee"
			endpoint = fecBaseURL + "/committee/" + url.PathEscape(id) + "/"
		case fecCandRe.MatchString(id):
			entityType = "candidate"
			endpoint = fecBaseURL + "/candidate/" + url.PathEscape(id) + "/"
		default:
			return nil, fmt.Errorf("vertical: fec: unsupported identifier %q", id)
		}
	} else {
		endpoint = u.String()
		if strings.Contains(strings.ToLower(u.Path), "/committee/") {
			entityType = "committee"
		} else {
			entityType = "candidate"
		}
	}

	reqURL, err := url.Parse(endpoint)
	if err != nil {
		return nil, fmt.Errorf("vertical: fec: invalid URL %q: %w", endpoint, err)
	}
	cleanURL := *reqURL
	cleanQ := cleanURL.Query()
	cleanQ.Del("api_key")
	cleanURL.RawQuery = cleanQ.Encode()

	authHeaders := []string{"Accept: application/json", "X-Api-Key: " + apiKey}
	raw, err := fetchJSON(ctx, f, cleanURL.String(), authHeaders...)
	if err != nil {
		return nil, err
	}
	results, _ := raw["results"].([]any)
	if len(results) == 0 {
		return nil, fmt.Errorf("vertical: fec: no results returned for %s", cleanURL.String())
	}
	rec := anyMap(results[0])
	if rec == nil {
		return nil, fmt.Errorf("vertical: fec: unexpected result shape for %s", cleanURL.String())
	}

	id := str(rec, "candidate_id", "committee_id")

	var cycles []int
	if arr, ok := rec["cycles"].([]any); ok {
		for _, c := range arr {
			if n := int(numVal(c)); n > 0 {
				cycles = append(cycles, n)
			}
		}
	}
	if cycles == nil {
		cycles = []int{}
	}

	totalsRec := rec
	// OpenFEC biographical /candidate/{id}/ and /committee/{id}/ endpoints omit
	// financial totals; fetch the latest cycle from /totals/ when needed.
	if num(rec, "total_receipts", "receipts") == 0 &&
		num(rec, "total_disbursements", "disbursements") == 0 &&
		num(rec, "cash_on_hand_end_period", "cash_on_hand") == 0 &&
		!strings.Contains(strings.ToLower(cleanURL.Path), "/totals") {
		totalsURL := strings.TrimRight(cleanURL.Scheme+"://"+cleanURL.Host+cleanURL.Path, "/") + "/totals/?sort=-cycle&per_page=1"
		if tRaw, terr := fetchJSON(ctx, f, totalsURL, authHeaders...); terr == nil {
			if tRes, _ := tRaw["results"].([]any); len(tRes) > 0 {
				if m := anyMap(tRes[0]); m != nil {
					totalsRec = m
				}
			}
		}
	}

	out := map[string]any{
		"id":                  id,
		"name":                str(rec, "name"),
		"entity_type":         entityType,
		"cycles":              cycles,
		"total_receipts":      num(totalsRec, "total_receipts", "receipts"),
		"total_disbursements": num(totalsRec, "total_disbursements", "disbursements"),
		"cash_on_hand":        num(totalsRec, "cash_on_hand_end_period", "cash_on_hand"),
		"source_url":          cleanURL.String(),
	}
	if p := str(rec, "party", "party_full"); p != "" {
		out["party"] = p
	}
	if o := str(rec, "office", "office_full"); o != "" {
		out["office"] = o
	}
	if st := str(rec, "state"); st != "" {
		out["state"] = st
	}
	return out, nil
}
