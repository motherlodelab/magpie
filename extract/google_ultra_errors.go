package extract

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const googleUltraMinResetSeconds = 300

var (
	reUltraAllowanceMsg = regexp.MustCompile(`(?i)reached (?:your monthly|today's) .*?(?:allowance|limit)`)
	reUltraSanitized    = regexp.MustCompile(`(?i)rate limit exceeded(?: for model \S+)? \((?:limit: (\d+) )?(?:tokens|requests|usage|allowance) per (?:month|day)\)`)
	reUltraQuotaWindow  = regexp.MustCompile(`Month|Per30Days|Week|PerDay`)
	reUltraBadRequest   = regexp.MustCompile(`(?i)not supported for per-user quota|(?:isn't|aren't) supported for this request`)
	reUltraScopeInsuff  = regexp.MustCompile(`(?i)insufficient authentication scopes`)
	reUltraClientUnauth = regexp.MustCompile(`(?i)oauth client is not authorized`)
)

type googleQuotaViolation struct {
	allowance bool
	hasLimit  bool
	limit     int64
}

type parsedGoogleError struct {
	message string
	reason  string
	quota   *googleQuotaViolation
}

type classifiedGoogleError struct {
	message    string
	final      bool
	retryAfter time.Duration
	sentinel   error
}

func (e classifiedGoogleError) asError() error {
	if e.sentinel != nil {
		return fmt.Errorf("%s: %w", e.message, e.sentinel)
	}
	return fmt.Errorf("%s", e.message)
}

func classifyGoogleInteractionsError(status int, headers http.Header, body []byte, modelID string) classifiedGoogleError {
	parsed := parseGoogleErrorBody(body)
	formatMsg := func(hint string) string {
		parts := []string{strconv.Itoa(status)}
		if parsed.message != "" {
			parts = append(parts, parsed.message)
		}
		if hint != "" {
			parts = append(parts, hint)
		}
		return strings.Join(parts, " ")
	}

	if status == http.StatusTooManyRequests {
		wait, hasWait := parseRetryAfterSeconds(headers)
		allowanceMsg := reUltraAllowanceMsg.MatchString(parsed.message)
		sanitized := reUltraSanitized.FindStringSubmatch(parsed.message)
		upgradeOnly := strings.Contains(parsed.message, "Please upgrade your tier") &&
			!strings.Contains(parsed.message, "Please retry in") &&
			!hasWait

		notOnPlanLimit := (len(sanitized) > 1 && sanitized[1] == "0") ||
			(!allowanceMsg && ((parsed.quota != nil && parsed.quota.hasLimit && parsed.quota.limit == 0) || upgradeOnly))
		if notOnPlanLimit {
			return classifiedGoogleError{
				message: formatMsg(googleUltraNotOnPlan(modelID)),
				final:   true,
			}
		}

		isAllowance := allowanceMsg || sanitized != nil || (parsed.quota != nil && parsed.quota.allowance) || (hasWait && wait >= googleUltraMinResetSeconds)
		if isAllowance {
			var resetsIn string
			if hasWait && wait >= googleUltraMinResetSeconds {
				resetsIn = formatResetDuration(wait)
			}
			learnMore := "Learn more: " + GoogleUltraGuideURL
			var hint string
			if allowanceMsg {
				if resetsIn != "" {
					hint = fmt.Sprintf("Resets in %s. %s", resetsIn, learnMore)
				} else {
					hint = learnMore
				}
			} else {
				if resetsIn != "" {
					hint = fmt.Sprintf("Monthly Google AI Ultra allowance reached (resets in %s). Use a Gemini API key until then. %s", resetsIn, learnMore)
				} else {
					hint = fmt.Sprintf("Monthly Google AI Ultra allowance reached. Use a Gemini API key until then. %s", learnMore)
				}
			}
			return classifiedGoogleError{
				message: formatMsg(hint),
				final:   true,
			}
		}

		var ra time.Duration
		if hasWait && wait > 0 {
			ra = time.Duration(wait) * time.Second
		}
		return classifiedGoogleError{
			message:    formatMsg(""),
			final:      false,
			retryAfter: ra,
		}
	}

	if status == http.StatusBadRequest && reUltraBadRequest.MatchString(parsed.message) {
		return classifiedGoogleError{
			message: formatMsg(googleUltraNotOnPlan(modelID)),
			final:   true,
		}
	}
	if status == http.StatusUnauthorized {
		return classifiedGoogleError{
			message:  formatMsg("Run `magpie auth login google-ai-ultra` or reconnect in Settings to sign in again."),
			final:    true,
			sentinel: ErrOAuthReauth,
		}
	}
	if status == http.StatusForbidden && (parsed.reason == "ACCESS_TOKEN_SCOPE_INSUFFICIENT" || reUltraScopeInsuff.MatchString(parsed.message)) {
		return classifiedGoogleError{
			message:  formatMsg("Run `magpie auth login google-ai-ultra` or reconnect in Settings to sign in again."),
			final:    true,
			sentinel: ErrOAuthReauth,
		}
	}
	if status == http.StatusForbidden && (parsed.reason == "SERVICE_DISABLED" || reUltraClientUnauth.MatchString(parsed.message)) {
		return classifiedGoogleError{
			message:  formatMsg("The Google AI Ultra plan OAuth client is currently unavailable or not authorized for this build."),
			final:    true,
			sentinel: ErrOAuthClientUnauthorized,
		}
	}
	if status == http.StatusPaymentRequired || status == http.StatusForbidden {
		return classifiedGoogleError{
			message: formatMsg(fmt.Sprintf("Your Google account does not have an eligible Google AI Ultra plan. Upgrade at %s, or use a Gemini API key.", GoogleUltraUpgradeURL)),
			final:   true,
		}
	}

	return classifiedGoogleError{
		message: formatMsg(""),
		final:   true,
	}
}

func googleUltraNotOnPlan(modelID string) string {
	return fmt.Sprintf("%s is not available on the Google AI Ultra plan. Choose another model.", modelID)
}

func parseRetryAfterSeconds(h http.Header) (int64, bool) {
	if h == nil {
		return 0, false
	}
	v := strings.TrimSpace(h.Get("Retry-After"))
	if v == "" {
		return 0, false
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f < 0 {
		return 0, false
	}
	return int64(math.Ceil(f)), true
}

func formatResetDuration(seconds int64) string {
	totalMinutes := (seconds + 59) / 60
	days := totalMinutes / 1440
	hours := (totalMinutes % 1440) / 60
	minutes := totalMinutes % 60
	if days > 0 {
		return fmt.Sprintf("%dd %dh", days, hours)
	}
	if hours > 0 {
		return fmt.Sprintf("%dh %dm", hours, minutes)
	}
	return fmt.Sprintf("%dm", minutes)
}

// parseGoogleErrorBody reads message, ErrorInfo.reason, and QuotaFailure
// violations from a JSON object, a JSON array of google.rpc.Status objects,
// or an SSE `data:` error frame.
func parseGoogleErrorBody(body []byte) parsedGoogleError {
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		return parsedGoogleError{}
	}
	candidate := trimmed
	if !strings.HasPrefix(trimmed, "{") && !strings.HasPrefix(trimmed, "[") {
		candidate = ""
		for _, line := range strings.Split(trimmed, "\n") {
			line = strings.TrimRight(line, "\r")
			if strings.HasPrefix(line, "data:") {
				candidate = strings.TrimSpace(line[5:])
				break
			}
		}
		if candidate == "" {
			return parsedGoogleError{message: trimmed}
		}
	}

	var first map[string]any
	if strings.HasPrefix(candidate, "[") {
		var arr []map[string]any
		if err := json.Unmarshal([]byte(candidate), &arr); err != nil || len(arr) == 0 {
			return parsedGoogleError{message: trimmed}
		}
		first = arr[0]
	} else {
		if err := json.Unmarshal([]byte(candidate), &first); err != nil {
			return parsedGoogleError{message: trimmed}
		}
	}

	errObj, ok := first["error"].(map[string]any)
	if !ok {
		return parsedGoogleError{message: trimmed}
	}
	msg, ok := errObj["message"].(string)
	if !ok || msg == "" {
		return parsedGoogleError{message: trimmed}
	}

	out := parsedGoogleError{message: msg}
	details, _ := errObj["details"].([]any)
	for _, rawDetail := range details {
		detail, ok := rawDetail.(map[string]any)
		if !ok {
			continue
		}
		typ, _ := detail["@type"].(string)
		if strings.HasSuffix(typ, "google.rpc.ErrorInfo") {
			if r, ok := detail["reason"].(string); ok && r != "" {
				out.reason = r
			}
		}
		if strings.HasSuffix(typ, "google.rpc.QuotaFailure") {
			viols, _ := detail["violations"].([]any)
			var chosen map[string]any
			for _, rawV := range viols {
				v, ok := rawV.(map[string]any)
				if !ok {
					continue
				}
				if chosen == nil {
					chosen = v
				}
				if qid, _ := v["quotaId"].(string); reUltraQuotaWindow.MatchString(qid) {
					chosen = v
					break
				}
			}
			if chosen != nil {
				qid, _ := chosen["quotaId"].(string)
				qv := &googleQuotaViolation{
					allowance: reUltraQuotaWindow.MatchString(qid),
				}
				switch val := chosen["quotaValue"].(type) {
				case float64:
					qv.hasLimit, qv.limit = true, int64(val)
				case string:
					if n, err := strconv.ParseInt(strings.TrimSpace(val), 10, 64); err == nil {
						qv.hasLimit, qv.limit = true, n
					}
				}
				out.quota = qv
			}
		}
	}
	return out
}
