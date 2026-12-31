package hub

import (
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// hubGA4Pages are the embedded hub pages that link the shared GA4 loader.
// Every page that wants analytics must go through /analytics.js so the
// GPC/DNT opt-out and the privacy flags cannot drift per page (#28537).
var hubGA4Pages = []string{
	"static/index.html",
	"static/learn.html",
	"static/reading.html",
	"static/get-started.html",
	"static/api-docs.html",
	"static/cncf-reference-architecture.html",
	"static/cncf-reference-architecture-console.html",
	"static/cncf-reference-architecture-bluefin.html",
}

func TestHubGA4MeasurementID(t *testing.T) {
	cases := []struct {
		name string
		env  string
		want string
	}{
		{name: "unset disables GA4", env: "", want: ""},
		{name: "valid id", env: "G-4707R797K3", want: "G-4707R797K3"},
		{name: "whitespace is trimmed", env: "  G-4707R797K3  ", want: "G-4707R797K3"},
		{name: "malformed fails closed", env: "G-4707R797K3\";alert(1)", want: ""},
		{name: "lowercase fails closed", env: "g-4707r797k3", want: ""},
		{name: "empty after trim disables", env: "   ", want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(hubGA4MeasurementIDEnvVar, tc.env)
			if got := hubGA4MeasurementID(); got != tc.want {
				t.Errorf("hubGA4MeasurementID() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestHandleAnalyticsJS(t *testing.T) {
	s := NewHubServer(0, slog.Default(), "test", "v6")

	// Unset: the loader ships with an empty measurement ID, which its own
	// empty-ID check turns into "load nothing, send nothing".
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/analytics.js", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("unset: status = %d, want 200", w.Code)
	}
	body := w.Body.String()
	if ct := w.Header().Get("Content-Type"); ct != "text/javascript; charset=utf-8" {
		t.Errorf("unset: Content-Type = %q", ct)
	}
	if strings.Contains(body, hubAnalyticsIDPlaceholder) {
		t.Error("unset: raw placeholder leaked into served loader")
	}
	if !strings.Contains(body, `var MEASUREMENT_ID = "";`) {
		t.Error("unset: loader should carry an empty measurement ID")
	}

	// Configured: the ID is substituted into the loader.
	t.Setenv(hubGA4MeasurementIDEnvVar, "G-TEST4707R797K3")
	w = httptest.NewRecorder()
	s.mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/analytics.js", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("configured: status = %d, want 200", w.Code)
	}
	body = w.Body.String()
	if !strings.Contains(body, `var MEASUREMENT_ID = "G-TEST4707R797K3";`) {
		t.Error("configured: substituted measurement ID missing from loader")
	}

	// Malformed: fails closed to the empty ID rather than interpolating.
	t.Setenv(hubGA4MeasurementIDEnvVar, `G-x";alert(1)`)
	w = httptest.NewRecorder()
	s.mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/analytics.js", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("malformed: status = %d, want 200", w.Code)
	}
	body = w.Body.String()
	if !strings.Contains(body, `var MEASUREMENT_ID = "";`) {
		t.Error("malformed: loader should fail closed to an empty measurement ID")
	}
	if strings.Contains(body, "alert(1)") {
		t.Error("malformed: value leaked into served loader")
	}

	// Revalidation: the ETag covers the exact substituted bytes.
	t.Setenv(hubGA4MeasurementIDEnvVar, "G-TEST4707R797K3")
	w = httptest.NewRecorder()
	s.mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/analytics.js", nil))
	etag := w.Header().Get("ETag")
	if etag == "" {
		t.Fatal("configured: no ETag on loader response")
	}
	r := httptest.NewRequest(http.MethodGet, "/analytics.js", nil)
	r.Header.Set("If-None-Match", etag)
	w = httptest.NewRecorder()
	s.mux.ServeHTTP(w, r)
	if w.Code != http.StatusNotModified || w.Body.Len() != 0 {
		t.Errorf("revalidation: status=%d body=%d bytes, want 304 with no body", w.Code, w.Body.Len())
	}
}

// TestAnalyticsLoaderFailsClosed pins the opt-out contract the loader must
// keep: the same signals the spoke dashboard's NPS analytics honors
// (src/pkg/dashboard/static-src/js/nps.js) — Global Privacy Control, Do Not
// Track, the shared per-browser opt-out key, and unreadable storage counted
// as opted out — plus the privacy flags on the config call.
func TestAnalyticsLoaderFailsClosed(t *testing.T) {
	for _, want := range []string{
		"navigator.globalPrivacyControl === true",
		"navigator.doNotTrack === '1'",
		"localStorage.getItem('hive-analytics-opt-out-v1') === '1'",
		"catch (e) { return true; }", // unreadable storage fails closed
		"send_page_view: false",
		"allow_google_signals: false",
		"allow_ad_personalization_signals: false",
	} {
		if !strings.Contains(analyticsJSTemplate, want) {
			t.Errorf("loader missing %q", want)
		}
	}
}

// TestHubPagesLoadGatedAnalyticsLoader guards the page side of #28537: every
// hub page that wants analytics links the shared loader, and none of them
// loads googletagmanager.com or configures gtag on its own any more.
func TestHubPagesLoadGatedAnalyticsLoader(t *testing.T) {
	pages := append([]string(nil), hubGA4Pages...)
	for _, p := range pages {
		data, err := fs.ReadFile(staticFS, p)
		if err != nil {
			t.Fatalf("reading embedded %s: %v", p, err)
		}
		assertPageUsesSharedLoader(t, p, string(data))
	}
	assertPageUsesSharedLoader(t, "assets/dashboard.html", dashboardHTML)
}

func assertPageUsesSharedLoader(t *testing.T, path, doc string) {
	t.Helper()
	if !strings.Contains(doc, `src="/analytics.js"`) {
		t.Errorf("%s: does not link the shared /analytics.js loader", path)
	}
	if strings.Contains(doc, "googletagmanager.com/gtag/js") {
		t.Errorf("%s: still loads gtag.js directly instead of the gated loader", path)
	}
	if strings.Contains(doc, `gtag("config"`) || strings.Contains(doc, `gtag('config'`) {
		t.Errorf("%s: still configures gtag itself instead of the gated loader", path)
	}
}

// TestHandleAccessDeniedTracksThroughLoader guards the dynamically generated
// access-denied page: the access_denied event must go through the gated
// loader helper, never through an unconditional gtag call.
func TestHandleAccessDeniedTracksThroughLoader(t *testing.T) {
	srv := newHubServerForTest(t)

	req := httptest.NewRequest("GET", "/access-denied?hive=test-hive", nil)
	w := httptest.NewRecorder()
	srv.mux.ServeHTTP(w, req)

	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, `src="/analytics.js"`) {
		t.Error("access-denied page should link the shared /analytics.js loader")
	}
	if !strings.Contains(body, `hiveHubAnalyticsEvent("access_denied",{hive_id:"test-hive"})`) {
		t.Error("access-denied page should send its event through the gated loader helper")
	}
	if strings.Contains(body, "googletagmanager.com/gtag/js") {
		t.Error("access-denied page must not load gtag.js directly")
	}
}
