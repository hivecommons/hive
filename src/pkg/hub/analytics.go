package hub

import (
	_ "embed"
	"net/http"
	"os"
	"regexp"
	"strings"

	"github.com/hivecommons/hive/pkg/dashboard/webstatic"
)

// hubGA4MeasurementIDEnvVar names the GA4 measurement ID the hub's hosted
// pages send page-view and custom hive events to. Unset (the default)
// disables GA4 entirely on the hub: no gtag script is loaded and no event is
// sent. This is the disable path src/docs/telemetry.md documents for hosted
// hub web analytics, and it mirrors the spoke's HIVE_NPS_GA4_MEASUREMENT_ID
// (pkg/config/nps_options_config.go): an environment variable rather than a
// hive.yaml key, validated before use so a malformed value cannot reach the
// gtag URL. A hub that wants analytics sets it to its own property ID.
const hubGA4MeasurementIDEnvVar = "HIVE_HUB_GA4_MEASUREMENT_ID"

// hubGA4MeasurementIDRe is the shape of a GA4 measurement ID ("G-" plus an
// uppercase alphanumeric suffix), the same pattern the spoke applies to
// HIVE_NPS_GA4_MEASUREMENT_ID. Anything else is ignored, so a malformed
// value cannot be interpolated into the loader.
var hubGA4MeasurementIDRe = regexp.MustCompile(`^G-[A-Z0-9]{4,20}$`)

// hubGA4MeasurementID returns the configured hub GA4 measurement ID, or ""
// when GA4 is disabled (unset or malformed).
func hubGA4MeasurementID() string {
	id := strings.TrimSpace(os.Getenv(hubGA4MeasurementIDEnvVar))
	if !hubGA4MeasurementIDRe.MatchString(id) {
		return ""
	}
	return id
}

//go:embed assets/analytics.js
var analyticsJSTemplate string

// hubAnalyticsIDPlaceholder marks where the configured measurement ID goes
// in the embedded loader. An empty substitution leaves the loader's own
// empty-ID check, which disables GA4 client-side as well.
const hubAnalyticsIDPlaceholder = "__HIVE_HUB_GA4_MEASUREMENT_ID__"

// handleAnalyticsJS serves the shared GA4 loader every hub page loads
// instead of its own gtag snippet, so the Global Privacy Control / Do Not
// Track opt-out and the privacy flags live in exactly one place. The
// measurement ID is substituted per request so operators can turn GA4 on or
// off with a restart, not a rebuild.
func (s *HubServer) handleAnalyticsJS(w http.ResponseWriter, r *http.Request) {
	js := strings.Replace(analyticsJSTemplate, hubAnalyticsIDPlaceholder, hubGA4MeasurementID(), 1)
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	// Same revalidation contract as the hub's other embedded assets
	// (hivecommons/hive#9674): the ETag covers the exact served bytes, so a
	// restarted hub with a different measurement ID yields a different tag.
	if webstatic.WriteCacheHeaders(w, r, webstatic.ETagFor([]byte(js))) {
		return
	}
	_, _ = w.Write([]byte(js))
}
