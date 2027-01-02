package fetch

import (
	"net/url"
	"strings"
)

// trackerDomains is a curated static blocklist of analytics, ad-network, and
// session-replay tracker hosts (H10-D-I). Never includes general-purpose CDNs
// (jsdelivr, cdnjs, unpkg, cloudflare) or webfont hosts (fonts.googleapis.com).
var trackerDomains = []string{
	// Analytics & tag managers
	"google-analytics.com",
	"googletagmanager.com",
	"googletagservices.com",
	"analytics.google.com",
	"stats.g.doubleclick.net",
	"mc.yandex.ru",
	"plausible.io",
	"matomo.cloud",
	"mixpanel.com",
	"api-js.mixpanel.com",
	"amplitude.com",
	"api.amplitude.com",
	"segment.com",
	"segment.io",
	"heapanalytics.com",
	"posthog.com",
	"us.i.posthog.com",
	"eu.i.posthog.com",
	"chartbeat.com",
	"chartbeat.net",
	"scorecardresearch.com",
	"quantserve.com",
	"newrelic.com",
	"bam.nr-data.net",
	"omtrdc.net",
	"2o7.net",
	"demdex.net",
	"kissmetrics.com",
	"woopra.com",
	"clicky.com",
	// Session replay & heatmaps
	"hotjar.com",
	"hotjar.io",
	"fullstory.com",
	"mouseflow.com",
	"crazyegg.com",
	"clarity.ms",
	"logrocket.io",
	"logrocket.com",
	"smartlook.com",
	"luckyorange.com",
	"inspectlet.com",
	"contentsquare.net",
	// Ad networks & conversion pixels
	"doubleclick.net",
	"googlesyndication.com",
	"googleadservices.com",
	"adservice.google.com",
	"connect.facebook.net",
	"pixel.facebook.com",
	"tr.facebook.com",
	"bat.bing.com",
	"ads.linkedin.com",
	"px.ads.linkedin.com",
	"snap.licdn.com",
	"analytics.tiktok.com",
	"ads-twitter.com",
	"analytics.twitter.com",
	"ct.pinterest.com",
	"tr.snapchat.com",
	"sc-static.net",
	"criteo.com",
	"criteo.net",
	"taboola.com",
	"outbrain.com",
	"adnxs.com",
	"rubiconproject.com",
	"pubmatic.com",
	"openx.net",
	"casalemedia.com",
	"amazon-adsystem.com",
	"adsrvr.org",
	"krxd.net",
	"bluekai.com",
	"rlcdn.com",
	"branch.io",
	"appsflyer.com",
	"adjust.com",
	"braze.com",
	"klaviyo.com",
	"hs-analytics.net",
	"hs-scripts.com",
	"hsadspixel.net",
	"marketo.net",
	"mktoresp.com",
	"pardot.com",
}

// IsTrackerURL reports whether rawURL targets a known analytics, ad-network,
// or session-replay tracker domain (exact host or subdomain match).
func IsTrackerURL(rawURL string) bool {
	if rawURL == "" {
		return false
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" {
		return false
	}
	for _, d := range trackerDomains {
		if host == d || strings.HasSuffix(host, "."+d) {
			return true
		}
	}
	return false
}
