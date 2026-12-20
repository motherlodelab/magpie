package extract

import (
	"errors"
	"net/http"
	"strings"
	"testing"
)

func TestGoogleUltraErrors_Matrix(t *testing.T) {
	t.Parallel()

	hdr := func(kv ...string) http.Header {
		h := http.Header{}
		for i := 0; i+1 < len(kv); i += 2 {
			h.Set(kv[i], kv[i+1])
		}
		return h
	}

	tests := []struct {
		name         string
		status       int
		headers      http.Header
		body         string
		model        string
		wantFinal    bool
		wantSentinel error
		wantSubs     []string
		forbidSubs   []string
	}{
		{
			name:         "401-array-status",
			status:       401,
			body:         `[{"error":{"code":401,"message":"Request had invalid authentication credentials."}}]`,
			model:        "gemini-3.5-flash-lite",
			wantFinal:    true,
			wantSentinel: ErrOAuthReauth,
			wantSubs:     []string{"401", "sign in again"},
		},
		{
			name:         "403-insufficient-scope-details",
			status:       403,
			body:         `[{"error":{"code":403,"message":"Request had insufficient authentication scopes.","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"ACCESS_TOKEN_SCOPE_INSUFFICIENT"}]}}]`,
			model:        "gemini-3.5-flash-lite",
			wantFinal:    true,
			wantSentinel: ErrOAuthReauth,
			wantSubs:     []string{"403", "sign in again"},
		},
		{
			name:         "403-service-disabled",
			status:       403,
			body:         `{"error":{"code":403,"message":"API disabled","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"SERVICE_DISABLED"}]}}`,
			model:        "gemini-3.5-flash-lite",
			wantFinal:    true,
			wantSentinel: ErrOAuthClientUnauthorized,
			wantSubs:     []string{"403", "unavailable"},
		},
		{
			name:         "403-client-not-authorized",
			status:       403,
			body:         "event: error\ndata: {\"error\":{\"message\":\"OAuth client is not authorized for this endpoint\"}}\n\n",
			model:        "gemini-3.5-flash-lite",
			wantFinal:    true,
			wantSentinel: ErrOAuthClientUnauthorized,
			wantSubs:     []string{"403", "not authorized"},
		},
		{
			name:      "402-ineligible-plan",
			status:    402,
			body:      `{"error":{"message":"Subscription required"}}`,
			model:     "gemini-3.5-flash-lite",
			wantFinal: true,
			wantSubs:  []string{"402", GoogleUltraUpgradeURL, "Gemini API key"},
		},
		{
			name:      "403-ineligible-plan",
			status:    403,
			body:      `{"error":{"message":"Account is not eligible"}}`,
			model:     "gemini-3.5-flash-lite",
			wantFinal: true,
			wantSubs:  []string{"403", GoogleUltraUpgradeURL, "Gemini API key"},
		},
		{
			name:      "400-unsupported-model",
			status:    400,
			body:      `{"error":{"message":"Model gemini-foo is not supported for per-user quota"}}`,
			model:     "gemini-foo",
			wantFinal: true,
			wantSubs:  []string{"400", "gemini-foo is not available on the Google AI Ultra plan"},
		},
		{
			name:      "429-per-minute-retryable",
			status:    429,
			headers:   hdr("Retry-After", "15"),
			body:      `{"error":{"message":"Too many requests per minute"}}`,
			model:     "gemini-3.5-flash-lite",
			wantFinal: false,
			wantSubs:  []string{"429", "Too many requests"},
		},
		{
			name:       "429-monthly-allowance-with-reset",
			status:     429,
			headers:    hdr("Retry-After", "90000"),
			body:       `{"error":{"message":"You've reached your monthly Google AI Ultra allowance in third-party apps."}}`,
			model:      "gemini-3.5-flash-lite",
			wantFinal:  true,
			wantSubs:   []string{"429", "Resets in 1d 1h", GoogleUltraGuideURL},
			forbidSubs: []string{"Choose another model"},
		},
		{
			name:       "429-monthly-allowance-short-retry-after-omits-reset",
			status:     429,
			headers:    hdr("Retry-After", "30"),
			body:       `{"error":{"message":"You've reached your monthly Google AI Ultra allowance in third-party apps."}}`,
			model:      "gemini-3.5-flash-lite",
			wantFinal:  true,
			wantSubs:   []string{"429", GoogleUltraGuideURL},
			forbidSubs: []string{"Resets in", "Choose another model"},
		},
		{
			name:       "429-quota-failure-array-gt-500-bytes",
			status:     429,
			headers:    hdr("Retry-After", "19080"),
			body:       `[{"error":{"message":"Quota exceeded: ` + strings.Repeat("a", 600) + `","details":[{"@type":"type.googleapis.com/google.rpc.QuotaFailure","violations":[{"quotaId":"RequestsPerMonth","quotaValue":"500"}]}]}}]`,
			model:      "gemini-3.5-flash-lite",
			wantFinal:  true,
			wantSubs:   []string{"429", "5h 18m", "Gemini API key", GoogleUltraGuideURL},
			forbidSubs: []string{"Choose another model"},
		},
		{
			name:      "429-zero-limit-quota",
			status:    429,
			body:      `{"error":{"message":"Rate limit exceeded","details":[{"@type":"type.googleapis.com/google.rpc.QuotaFailure","violations":[{"quotaId":"PerMinute","quotaValue":"0"}]}]}}`,
			model:     "gemini-pro-x",
			wantFinal: true,
			wantSubs:  []string{"gemini-pro-x is not available on the Google AI Ultra plan"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := classifyGoogleInteractionsError(tc.status, tc.headers, []byte(tc.body), tc.model)
			if got.final != tc.wantFinal {
				t.Errorf("final = %v, want %v (msg=%q)", got.final, tc.wantFinal, got.message)
			}
			err := got.asError()
			if tc.wantSentinel != nil && !errors.Is(err, tc.wantSentinel) {
				t.Errorf("err = %v, want errors.Is(_, %v)", err, tc.wantSentinel)
			}
			for _, sub := range tc.wantSubs {
				if !strings.Contains(got.message, sub) {
					t.Errorf("message = %q, want substring %q", got.message, sub)
				}
			}
			for _, bad := range tc.forbidSubs {
				if strings.Contains(got.message, bad) {
					t.Errorf("message = %q, MUST NOT contain %q", got.message, bad)
				}
			}
		})
	}
}

func TestFormatResetDuration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		sec  int64
		want string
	}{
		{420, "7m"},
		{19080, "5h 18m"},
		{90000, "1d 1h"},
		{1051200, "12d 4h"},
	} {
		if got := formatResetDuration(tc.sec); got != tc.want {
			t.Errorf("formatResetDuration(%d) = %q, want %q", tc.sec, got, tc.want)
		}
	}
}
