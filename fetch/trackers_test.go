package fetch

import "testing"

func TestTrackers_MatchesKnownAndAllowsContent(t *testing.T) {
	t.Parallel()

	blocked := []string{
		"https://www.google-analytics.com/g/collect?v=2",
		"https://google-analytics.com/analytics.js",
		"https://www.googletagmanager.com/gtm.js?id=GTM-123",
		"https://connect.facebook.net/en_US/fbevents.js",
		"https://bat.bing.com/bat.js",
		"https://static.hotjar.com/c/hotjar-123.js",
		"https://cdn.segment.com/analytics.js/v1/abc/analytics.min.js",
		"https://doubleclick.net/pixel",
		"https://adservice.google.com/adsid/integrator.js",
	}
	for _, u := range blocked {
		if !IsTrackerURL(u) {
			t.Errorf("IsTrackerURL(%q) = false, want true", u)
		}
	}

	allowed := []string{
		"https://example.com/app.js",
		"https://cdn.jsdelivr.net/npm/vue@3/dist/vue.global.js",
		"https://fonts.googleapis.com/css2?family=Inter",
		"https://cdnjs.cloudflare.com/ajax/libs/lodash.js/4.17.21/lodash.min.js",
		"https://unpkg.com/react@18/umd/react.production.min.js",
		"https://notgoogle-analytics.com/script.js",
		"not-a-url",
		"",
	}
	for _, u := range allowed {
		if IsTrackerURL(u) {
			t.Errorf("IsTrackerURL(%q) = true, want false", u)
		}
	}
}
