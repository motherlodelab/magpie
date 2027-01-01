package vertical

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"
)

const defaultSECUserAgent = "magpie/0.8 (+https://magpiescraper.com)"

var (
	secBaseURL = "https://data.sec.gov"
	secCIKRe   = regexp.MustCompile(`(?i)^(?:CIK)?(\d{1,10})$`)
)

func secHeaders() []string {
	ua := strings.TrimSpace(os.Getenv("MAGPIE_SEC_UA"))
	if ua == "" {
		ua = defaultSECUserAgent
	}
	return []string{
		"User-Agent: " + ua,
		"Accept: application/json",
	}
}

func padCIK(raw string) (string, bool) {
	m := secCIKRe.FindStringSubmatch(strings.TrimSpace(raw))
	if len(m) != 2 {
		return "", false
	}
	digits := m[1]
	if len(digits) < 10 {
		digits = strings.Repeat("0", 10-len(digits)) + digits
	}
	return digits, true
}

func init() {
	register(Extractor{
		Info: Info{
			Name:     "sec_filing",
			Label:    "SEC filing",
			Desc:     "US public company metadata and recent SEC EDGAR filings (10-K, 10-Q, 8-K, S-1) via data.sec.gov submissions API (zero-key, UA-required)",
			Patterns: []string{"https://data.sec.gov/submissions/CIK0000320193.json", "https://www.sec.gov/edgar/browse/?CIK=0000320193", "sec://CIK0000320193"},
		},
		NormalizeInput: normalizeSECFilingInput,
		Match:          matchSECFiling,
		Extract:        extractSECFiling,
	})
	register(Extractor{
		Info: Info{
			Name:     "sec_financials",
			Label:    "SEC financials",
			Desc:     "Standardized XBRL financial facts (revenue, net income, assets, liabilities, equity, EPS) via data.sec.gov companyfacts API (zero-key, UA-required)",
			Patterns: []string{"https://data.sec.gov/api/xbrl/companyfacts/CIK0000320193.json", "sec-financials://CIK0000320193"},
		},
		NormalizeInput: normalizeSECFinancialsInput,
		Match:          matchSECFinancials,
		Extract:        extractSECFinancials,
	})
}

func normalizeSECFilingInput(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.Contains(s, "://") {
		return s, s != ""
	}
	if cik, ok := padCIK(s); ok {
		return "sec://CIK" + cik, true
	}
	return "", false
}

func normalizeSECFinancialsInput(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.Contains(s, "://") {
		return s, s != ""
	}
	if cik, ok := padCIK(s); ok {
		return "sec-financials://CIK" + cik, true
	}
	return "", false
}

func cikFromURL(u *url.URL) (string, bool) {
	if u == nil {
		return "", false
	}
	if u.Scheme == "sec" || u.Scheme == "sec-financials" {
		id := strings.TrimSpace(u.Host)
		if id == "" {
			id = lastSegment(u.Path)
		}
		return padCIK(id)
	}
	if q := u.Query().Get("CIK"); q != "" {
		return padCIK(q)
	}
	if q := u.Query().Get("cik"); q != "" {
		return padCIK(q)
	}
	seg := strings.TrimSuffix(lastSegment(u.Path), ".json")
	return padCIK(seg)
}

func matchSECFiling(u *url.URL) bool {
	if u == nil {
		return false
	}
	if u.Scheme == "sec" {
		_, ok := cikFromURL(u)
		return ok
	}
	if !matchHTTP(u) {
		return false
	}
	if hostIs(u, "data.sec.gov") && strings.HasPrefix(u.Path, "/submissions/") {
		_, ok := cikFromURL(u)
		return ok
	}
	if (hostIs(u, "sec.gov") || hostIs(u, "www.sec.gov")) && strings.HasPrefix(u.Path, "/edgar/browse") {
		_, ok := cikFromURL(u)
		return ok
	}
	return false
}

func matchSECFinancials(u *url.URL) bool {
	if u == nil {
		return false
	}
	if u.Scheme == "sec-financials" {
		_, ok := cikFromURL(u)
		return ok
	}
	if !matchHTTP(u) {
		return false
	}
	if hostIs(u, "data.sec.gov") && strings.HasPrefix(u.Path, "/api/xbrl/companyfacts/") {
		_, ok := cikFromURL(u)
		return ok
	}
	return false
}

func extractSECFiling(ctx context.Context, f Fetcher, u *url.URL) (map[string]any, error) {
	cik, ok := cikFromURL(u)
	if !ok {
		return nil, fmt.Errorf("vertical: sec_filing: unable to parse CIK from %s", u.String())
	}
	endpoint := fmt.Sprintf("%s/submissions/CIK%s.json", secBaseURL, cik)
	raw, err := fetchJSON(ctx, f, endpoint, secHeaders()...)
	if err != nil {
		return nil, err
	}
	out := map[string]any{
		"cik":        cik,
		"source_url": endpoint,
	}
	if v := str(raw, "name"); v != "" {
		out["name"] = v
	}
	if v := str(raw, "entityType"); v != "" {
		out["entity_type"] = v
	}
	if v := str(raw, "sic"); v != "" {
		out["sic"] = v
	}
	if v := str(raw, "sicDescription"); v != "" {
		out["sic_description"] = v
	}
	if v := str(raw, "fiscalYearEnd"); v != "" {
		out["fiscal_year_end"] = v
	}
	if tickers := nameList(raw["tickers"]); len(tickers) > 0 {
		out["tickers"] = tickers
	}
	if exchanges := nameList(raw["exchanges"]); len(exchanges) > 0 {
		out["exchanges"] = exchanges
	}

	var filings []map[string]any
	if fMap := child(raw, "filings"); fMap != nil {
		if recent := child(fMap, "recent"); recent != nil {
			forms := nameList(recent["form"])
			dates := nameList(recent["filingDate"])
			reports := nameList(recent["reportDate"])
			accNums := nameList(recent["accessionNumber"])
			primDocs := nameList(recent["primaryDocument"])

			cikNum := strings.TrimLeft(cik, "0")
			if cikNum == "" {
				cikNum = "0"
			}
			limit := len(forms)
			if limit > 25 {
				limit = 25
			}
			for i := 0; i < limit; i++ {
				row := map[string]any{"form": forms[i]}
				if i < len(dates) && dates[i] != "" {
					row["filing_date"] = dates[i]
				}
				if i < len(reports) && reports[i] != "" {
					row["report_date"] = reports[i]
				}
				if i < len(accNums) && accNums[i] != "" {
					row["accession_number"] = accNums[i]
					if i < len(primDocs) && primDocs[i] != "" {
						row["primary_document"] = primDocs[i]
						accNoDash := strings.ReplaceAll(accNums[i], "-", "")
						row["document_url"] = fmt.Sprintf("https://www.sec.gov/Archives/edgar/data/%s/%s/%s", cikNum, accNoDash, primDocs[i])
					}
				}
				filings = append(filings, row)
			}
		}
	}
	out["filings"] = nonNilMaps(filings)
	return out, nil
}

var secKeyConcepts = []struct {
	metric   string
	concepts []string
}{
	{"revenue", []string{"RevenueFromContractWithCustomerExcludingAssessedTax", "Revenues", "SalesRevenueNet"}},
	{"net_income", []string{"NetIncomeLoss"}},
	{"operating_income", []string{"OperatingIncomeLoss"}},
	{"assets", []string{"Assets"}},
	{"liabilities", []string{"Liabilities"}},
	{"stockholders_equity", []string{"StockholdersEquity"}},
	{"cash", []string{"CashAndCashEquivalentsAtCarryingValue"}},
	{"eps_diluted", []string{"EarningsPerShareDiluted"}},
}

func extractSECFinancials(ctx context.Context, f Fetcher, u *url.URL) (map[string]any, error) {
	cik, ok := cikFromURL(u)
	if !ok {
		return nil, fmt.Errorf("vertical: sec_financials: unable to parse CIK from %s", u.String())
	}
	endpoint := fmt.Sprintf("%s/api/xbrl/companyfacts/CIK%s.json", secBaseURL, cik)
	raw, err := fetchJSON(ctx, f, endpoint, secHeaders()...)
	if err != nil {
		return nil, err
	}
	out := map[string]any{
		"cik":        cik,
		"source_url": endpoint,
	}
	if v := str(raw, "entityName"); v != "" {
		out["entity_name"] = v
	}

	var metrics []map[string]any
	if facts := child(raw, "facts"); facts != nil {
		if gaap := child(facts, "us-gaap"); gaap != nil {
			for _, spec := range secKeyConcepts {
				for _, cname := range spec.concepts {
					concept := child(gaap, cname)
					if concept == nil {
						continue
					}
					if latest, ok := latestXBRLFact(concept, spec.metric, cname); ok {
						metrics = append(metrics, latest)
						break
					}
				}
			}
		}
	}
	out["metrics"] = nonNilMaps(metrics)
	return out, nil
}

func isAnnualForm(form, fp string) bool {
	return fp == "FY" || form == "10-K" || form == "20-F" || form == "40-F"
}

func latestXBRLFact(concept map[string]any, metric, conceptName string) (map[string]any, bool) {
	units := child(concept, "units")
	if units == nil {
		return nil, false
	}
	var best map[string]any
	bestUnit := ""
	bestEnd := ""
	bestStart := ""
	bestFiled := ""
	bestAnnual := false
	for unitName, rawList := range units {
		arr, ok := rawList.([]any)
		if !ok {
			continue
		}
		for _, item := range arr {
			m := anyMap(item)
			if m == nil {
				continue
			}
			form := str(m, "form")
			if form != "10-K" && form != "10-Q" && form != "20-F" && form != "40-F" && form != "" {
				continue
			}
			end := str(m, "end")
			start := str(m, "start")
			filed := str(m, "filed")
			annual := isAnnualForm(form, str(m, "fp"))
			// Deterministic selection: newest end date wins; on ties prefer
			// full-year (10-K/FY) over interim (10-Q), then earlier start
			// (longer duration period, e.g. YTD over 3-month), then latest filed.
			better := best == nil ||
				end > bestEnd ||
				(end == bestEnd && annual && !bestAnnual) ||
				(end == bestEnd && annual == bestAnnual && start != "" && (bestStart == "" || start < bestStart)) ||
				(end == bestEnd && annual == bestAnnual && start == bestStart && filed > bestFiled)
			if better {
				best = m
				bestUnit = unitName
				bestEnd = end
				bestStart = start
				bestFiled = filed
				bestAnnual = annual
			}
		}
	}
	if best == nil {
		return nil, false
	}
	row := map[string]any{
		"metric":  metric,
		"concept": conceptName,
		"unit":    bestUnit,
		"value":   num(best, "val"),
	}
	if lbl := str(concept, "label"); lbl != "" {
		row["label"] = lbl
	}
	if bestStart != "" {
		row["start"] = bestStart
	}
	if bestEnd != "" {
		row["end"] = bestEnd
	}
	if bestFiled != "" {
		row["filed"] = bestFiled
	}
	if form := str(best, "form"); form != "" {
		row["form"] = form
	}
	if fy := int(num(best, "fy")); fy > 0 {
		row["fy"] = fy
	}
	if fp := str(best, "fp"); fp != "" {
		row["fp"] = fp
	}
	return row, true
}
