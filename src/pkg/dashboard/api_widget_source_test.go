package dashboard

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/dashboard/ubersichtwidget"
)

func TestWidgetSourceRequiresWidgetToken(t *testing.T) {
	s := serverWithWidgetToken(t)
	minted := mintWidgetTokenAsOwner(t, s)
	token, _ := minted["token"].(string)

	path := widgetSourcePrefix + "hive-status"
	noToken := httptest.NewRequest(http.MethodGet, path, nil)
	if widgetTokenAuthenticates(noToken) {
		t.Error("a request without the widget token must not authenticate")
	}

	withToken := httptest.NewRequest(http.MethodGet, path, nil)
	withToken.Header.Set(widgetTokenHeader, token)
	if !widgetTokenAuthenticates(withToken) {
		t.Error("the read-only widget token must admit the source path")
	}

	// Only GET and HEAD.
	if widgetTokenAuthenticates(func() *http.Request {
		r := httptest.NewRequest(http.MethodPost, path, nil)
		r.Header.Set(widgetTokenHeader, token)
		return r
	}()) {
		t.Error("POST must never be admitted by the widget token")
	}

	// A single-segment name authenticates so the handler can answer it (an
	// unknown name is a 404, not a 401); a nested path or any other route is
	// never a read path, so the token cannot reach it.
	unknown := httptest.NewRequest(http.MethodGet, widgetSourcePrefix+"unknown", nil)
	unknown.Header.Set(widgetTokenHeader, token)
	if !widgetTokenAuthenticates(unknown) {
		t.Error("an authenticated unknown name must reach the handler for its 404")
	}
	for _, bad := range []string{
		widgetSourcePrefix + "hive-status/extra",
		widgetSourcePrefix,
		"/api/widget/token",
		"/api/status",
	} {
		r := httptest.NewRequest(http.MethodGet, bad, nil)
		r.Header.Set(widgetTokenHeader, token)
		if widgetTokenAuthenticates(r) {
			t.Errorf("%s must not be admitted by the widget token", bad)
		}
	}
}

func TestWidgetSourceThroughAuthMiddleware(t *testing.T) {
	s := serverWithWidgetToken(t)
	token := mintWidgetTokenAsOwner(t, s)["token"].(string)
	h := s.Handler()
	path := widgetSourcePrefix + "activity"

	// No token: the dashboard's normal 401.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("GET without token = %d, want 401", rec.Code)
	}

	// A valid widget token reads the source.
	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set(widgetTokenHeader, token)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET with widget token = %d, want 200; body=%q", rec.Code, rec.Body.String())
	}
	if rec.Header().Get(widgetSourceVersionHeader) == "" {
		t.Error("middleware response lost the version header")
	}

	// The widget token is read-only here: a POST is refused before the handler.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, path, nil)
	req.Header.Set(widgetTokenHeader, token)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("POST with widget token = %d, want 401", rec.Code)
	}

	// An unknown name is authenticated on the source shape, then a 404.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, widgetSourcePrefix+"unknown", nil)
	req.Header.Set(widgetTokenHeader, token)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("unknown name = %d, want 404", rec.Code)
	}
}

func TestWidgetSourceServesShippedSourceAndDigest(t *testing.T) {
	s := serverWithWidgetToken(t)
	for _, name := range ubersichtwidget.Names() {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, widgetSourcePrefix+name, nil)
		s.handleWidgetSource(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d, want 200", name, rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); ct != widgetSourceContentType {
			t.Errorf("%s: Content-Type = %q, want %q", name, ct, widgetSourceContentType)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("%s: Cache-Control = %q, want no-store", name, cc)
		}
		if got := rec.Header().Get(widgetSourceNameHeader); got != name {
			t.Errorf("%s: name header = %q", name, got)
		}
		version := rec.Header().Get(widgetSourceVersionHeader)
		if !strings.HasPrefix(version, "sha256:") || len(version) != len("sha256:")+64 {
			t.Errorf("%s: version header = %q, want sha256:<64 hex>", name, version)
		}
		body := rec.Body.String()
		if !strings.Contains(body, ubersichtwidget.VersionMarkerPrefix+" "+version) {
			t.Errorf("%s: body does not carry the header digest marker", name)
		}
		if strings.Contains(body, "sha256:unknown") {
			t.Errorf("%s: body still carries the authoring placeholder marker", name)
		}
		if !strings.Contains(body, "hive-widget-name: "+name) {
			t.Errorf("%s: body is missing its name marker", name)
		}
		if !strings.Contains(body, "hive-widget-config:start") {
			t.Errorf("%s: body is missing the config block the updater merges", name)
		}
		if len(body) > widgetSourceMaxBytes {
			t.Errorf("%s: body = %d bytes, exceeds the cap", name, len(body))
		}

		// The monotonic guard's header is this binary's build time, in
		// decimal unix seconds, and matches the WIDGET_BUILT_AT line the
		// served source carries. A build without a vcs.time omits it.
		builtAtHeader := rec.Header().Get(widgetSourceBuiltAtHeader)
		if got := ubersichtwidget.BuiltAt(); got > 0 {
			want := strconv.FormatInt(got, 10)
			if builtAtHeader != want {
				t.Errorf("%s: %s = %q, want %q", name, widgetSourceBuiltAtHeader, builtAtHeader, want)
			}
			if !strings.Contains(body, ubersichtwidget.BuiltAtMarkerPrefix+want+";") {
				t.Errorf("%s: body does not carry the built-at line %q", name, ubersichtwidget.BuiltAtMarkerPrefix+want+";")
			}
		} else if builtAtHeader != "" {
			t.Errorf("%s: %s = %q, want it omitted for an unstamped build", name, widgetSourceBuiltAtHeader, builtAtHeader)
		}

		// Stable across calls: the digest is a pure function of the source.
		again := httptest.NewRecorder()
		s.handleWidgetSource(again, httptest.NewRequest(http.MethodGet, widgetSourcePrefix+name, nil))
		if got := again.Header().Get(widgetSourceVersionHeader); got != version {
			t.Errorf("%s: digest is not stable across calls (%q vs %q)", name, version, got)
		}
		if got := again.Header().Get(widgetSourceBuiltAtHeader); got != builtAtHeader {
			t.Errorf("%s: built-at is not stable across calls (%q vs %q)", name, builtAtHeader, got)
		}
	}
}

func TestWidgetSourceUnknownNameIs404(t *testing.T) {
	s := serverWithWidgetToken(t)
	for _, path := range []string{
		widgetSourcePrefix + "nope",
		widgetSourcePrefix + "hive-status/../cost",
		widgetSourcePrefix + "../../etc/passwd",
		widgetSourcePrefix,
	} {
		rec := httptest.NewRecorder()
		s.handleWidgetSource(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: status = %d, want 404", path, rec.Code)
		}
		if strings.Contains(rec.Body.String(), "const HIVE_URL") {
			t.Errorf("%s: 404 leaked widget source", path)
		}
	}
}

func TestWidgetSourceHeadHasHeadersNoBody(t *testing.T) {
	s := serverWithWidgetToken(t)
	rec := httptest.NewRecorder()
	s.handleWidgetSource(rec, httptest.NewRequest(http.MethodHead, widgetSourcePrefix+"activity", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("HEAD status = %d, want 200", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Errorf("HEAD returned %d body bytes, want 0", rec.Body.Len())
	}
	if rec.Header().Get(widgetSourceVersionHeader) == "" {
		t.Error("HEAD must still carry the version header")
	}
	if got := ubersichtwidget.BuiltAt(); got > 0 && rec.Header().Get(widgetSourceBuiltAtHeader) != strconv.FormatInt(got, 10) {
		t.Errorf("HEAD must still carry the built-at header, got %q", rec.Header().Get(widgetSourceBuiltAtHeader))
	}
}

func TestWidgetSourceNameShape(t *testing.T) {
	for _, path := range []string{
		widgetSourcePrefix,
		widgetSourcePrefix + "..",
		widgetSourcePrefix + "hive-status/extra",
		widgetSourcePrefix + "%2e%2e",
		widgetSourcePrefix + "hive-status%2f..%2fcost",
		widgetSourcePrefix + "Upper",
	} {
		if name, ok := widgetSourceName(path); ok {
			t.Errorf("%s resolved to %q, want shape rejection", path, name)
		}
	}
	if name, ok := widgetSourceName(widgetSourcePrefix + "activity-detail"); !ok || name != "activity-detail" {
		t.Errorf("activity-detail did not resolve: %q %v", name, ok)
	}
	// A name outside the allowlist is shaped like a name; the handler's
	// Known check, not the shape, rejects it with a 404.
	if name, ok := widgetSourceName(widgetSourcePrefix + "unknown"); !ok || name != "unknown" {
		t.Errorf("unknown name should reach the handler: %q %v", name, ok)
	}
}
