package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// The branding stylesheet and the PWA manifest must be reachable WITHOUT a
// session. Both are subresources the browser fetches alongside (or before
// being able to authenticate for) the page: behind the auth gate an
// unauthenticated fetch of /branding/custom.css is answered by the sign-in
// page — on a hosted spoke, by the Ingress's 302 to the hub login — which the
// browser refuses to apply as CSS; the manifest's redirect to the hub login is
// cross-origin, so the dashboard CSP (default-src 'self', no manifest-src)
// blocks it and the manifest silently never loaded. These tests run the real
// routing stack (authenticate around the registered mux) with an auth boundary
// present, so a regression to an auth-gated answer fails here instead of in a
// customer's browser console.

// brandingManifestServer returns a server whose routes are registered like
// Start() registers them, wrapped in the real authenticate middleware, with a
// dashboard auth token set so an auth boundary genuinely exists: a path that
// is not public would 401, not silently pass.
func brandingManifestServer(t *testing.T) http.Handler {
	t.Helper()
	s := newTestServer()
	s.authToken = "test-token-boundary"
	s.RegisterAPI(testDeps(t))
	s.mux.HandleFunc("GET /branding/custom.css", s.handleBrandingCSS)
	return s.authenticate(s.mux)
}

func getNoSession(h http.Handler, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	return w
}

// The manifest is public metadata (name, icons, theme colour, display) and is
// served same-origin to an anonymous caller, so no redirect ever happens.
func TestManifestWebmanifestReachableWithoutSession(t *testing.T) {
	if !isPublicPath("/manifest.webmanifest") {
		t.Fatal("isPublicPath(\"/manifest.webmanifest\") = false, want true")
	}
	h := brandingManifestServer(t)
	w := getNoSession(h, "/manifest.webmanifest")
	if w.Code != http.StatusOK {
		t.Fatalf("anonymous GET /manifest.webmanifest: got %d, want 200 (body: %s)", w.Code, w.Body.String())
	}
	if loc := w.Header().Get("Location"); loc != "" {
		t.Errorf("manifest answered with a redirect to %q; it must be served same-origin", loc)
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/manifest+json; charset=utf-8" {
		t.Errorf("manifest Content-Type = %q, want application/manifest+json", ct)
	}
	var manifest map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &manifest); err != nil {
		t.Fatalf("manifest body is not JSON: %v (%s)", err, w.Body.String())
	}
	if manifest["display"] != "browser" {
		t.Errorf("manifest display = %v, want browser (the config default)", manifest["display"])
	}
}

// The branding stylesheet is linked from the served index and must be loadable
// pre-authentication: a stylesheet cannot require a session.
func TestBrandingCSSReachableWithoutSession(t *testing.T) {
	if !isPublicPath("/branding/custom.css") {
		t.Fatal("isPublicPath(\"/branding/custom.css\") = false, want true")
	}
	dir := t.TempDir()
	cssPath := filepath.Join(dir, "custom.css")
	t.Setenv("HIVE_BRANDING_CSS", cssPath)

	h := brandingManifestServer(t)

	// Absent override: a plain 404, never a 401 sign-in page or a redirect.
	w := getNoSession(h, "/branding/custom.css")
	if w.Code != http.StatusNotFound {
		t.Fatalf("anonymous GET /branding/custom.css (no override): got %d, want 404 (body: %s)", w.Code, w.Body.String())
	}
	if loc := w.Header().Get("Location"); loc != "" {
		t.Errorf("missing override redirected to %q; it must be a plain 404", loc)
	}

	// Present override: served as CSS without a session.
	css := ":root{--accent:#0aa}"
	if err := os.WriteFile(cssPath, []byte(css), 0o644); err != nil {
		t.Fatal(err)
	}
	w = getNoSession(h, "/branding/custom.css")
	if w.Code != http.StatusOK || w.Body.String() != css {
		t.Fatalf("anonymous GET /branding/custom.css (override present): got %d %q, want 200 %q", w.Code, w.Body.String(), css)
	}
	if ct := w.Header().Get("Content-Type"); ct != "text/css; charset=utf-8" {
		t.Errorf("Content-Type = %q, want text/css; charset=utf-8", ct)
	}
}

// A path that is NOT public must still 401 through the same stack, proving the
// two tests above pass because the routes are public, not because the auth
// boundary is absent.
func TestBrandingManifestPublicTestsHaveAuthBoundary(t *testing.T) {
	h := brandingManifestServer(t)
	w := getNoSession(h, "/api/status")
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous GET /api/status: got %d, want 401 (the auth boundary must be real)", w.Code)
	}
}
