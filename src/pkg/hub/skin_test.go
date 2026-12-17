package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard/skin"
)

// hubApplicableBuiltinCount counts the built-in skins a hub list may show:
// every preset whose scopes are empty (dashboard-only) or include
// "dashboard".
func hubApplicableBuiltinCount(t *testing.T) int {
	t.Helper()
	builtins, err := skin.Builtins()
	if err != nil {
		t.Fatalf("skin.Builtins: %v", err)
	}
	n := 0
	for _, sk := range builtins {
		if hubSkinAppliesToHub(sk) {
			n++
		}
	}
	return n
}

// The hub catalogue serves the built-in skins for its own surface with the
// same entry shape the spoke's /api/skins uses, and the hub's default look
// is the safe default (the hub has no configured look of its own).
func TestHubSkinsListServesBuiltinsForHubSurface(t *testing.T) {
	srv := newHubServerForTest(t)
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/skins?surface=hub", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/skins = %d: %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Skins []struct {
			ID       string   `json:"id"`
			Version  string   `json:"version"`
			Name     string   `json:"name"`
			Swatches []string `json:"swatches"`
			Surfaces []string `json:"surfaces"`
			Digest   string   `json:"digest"`
			Source   string   `json:"source"`
		} `json:"skins"`
		Default string `json:"default"`
		Safe    string `json:"safe"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if payload.Default != "hive/hive" || payload.Safe != "hive/hive" {
		t.Fatalf("default=%q safe=%q, want the safe default hive/hive", payload.Default, payload.Safe)
	}
	if want := hubApplicableBuiltinCount(t); len(payload.Skins) != want {
		t.Fatalf("listed %d skins, want the %d dashboard-scope presets", len(payload.Skins), want)
	}
	found := false
	for _, sk := range payload.Skins {
		if !strings.HasPrefix(sk.ID, "hive/") || sk.Version != "1.0.0" || sk.Source != "built-in" {
			t.Errorf("incomplete entry %+v", sk)
		}
		if len(sk.Swatches) == 0 {
			t.Errorf("%s has no swatches", sk.ID)
		}
		if len(sk.Surfaces) != 1 || sk.Surfaces[0] != "hub" {
			t.Errorf("%s surfaces = %v, want [hub]", sk.ID, sk.Surfaces)
		}
		if !strings.HasPrefix(sk.Digest, "sha256:") {
			t.Errorf("%s digest %q is not a sha256", sk.ID, sk.Digest)
		}
		found = found || sk.ID == "hive/nord"
	}
	if !found {
		t.Error("hive/nord missing from the hub catalogue")
	}

	// Another surface is not this server's to serve: an empty catalogue,
	// the same answer the spoke gives for a surface no skin covers.
	rec = httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/skins?surface=spoke", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/skins?surface=spoke = %d", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(payload.Skins) != 0 {
		t.Fatalf("surface=spoke listed %d skins, want none", len(payload.Skins))
	}
}

// Hub skin CSS is the theme's own CSS byte for byte (gate G1: zero visual
// change), resolves the same refs the spoke accepts, honours safe mode, 404s
// unknown skins and other surfaces, and revalidates by ETag.
func TestHubSkinCSSMatchesThemeCSS(t *testing.T) {
	srv := newHubServerForTest(t)

	nord, ok := config.DashboardThemeBuiltin("nord")
	if !ok {
		t.Fatal("nord preset missing")
	}
	wantNord, err := config.DashboardThemeCSS(nord)
	if err != nil {
		t.Fatalf("theme CSS: %v", err)
	}
	for _, ref := range []string{"hive/nord", "hive/nord@1.0.0", "nord"} {
		rec := httptest.NewRecorder()
		srv.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/skin.css?skin="+ref, nil))
		if rec.Code != http.StatusOK || rec.Body.String() != wantNord {
			t.Errorf("skin %s (%d) differs from the nord theme CSS", ref, rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); ct != "text/css; charset=utf-8" {
			t.Errorf("skin %s Content-Type = %q", ref, ct)
		}
	}

	// Legacy theme aliases resolve like they do on the spoke.
	dark, ok := config.DashboardThemeBuiltin("hive-dark")
	if !ok {
		t.Fatal("hive-dark preset missing")
	}
	wantDark, err := config.DashboardThemeCSS(dark)
	if err != nil {
		t.Fatalf("theme CSS: %v", err)
	}
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/skin.css?skin=openclaw", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != wantDark {
		t.Errorf("legacy alias openclaw (%d) differs from the hive-dark theme CSS", rec.Code)
	}

	def, ok := config.DashboardThemeBuiltin(config.DefaultDashboardThemeID())
	if !ok {
		t.Fatal("default preset missing")
	}
	wantDefault, err := config.DashboardThemeCSS(def)
	if err != nil {
		t.Fatalf("theme CSS: %v", err)
	}
	for _, path := range []string{"/api/skin.css", "/api/skin.css?skin=off", "/api/skin.css?surface=hub"} {
		rec := httptest.NewRecorder()
		srv.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK || rec.Body.String() != wantDefault {
			t.Errorf("GET %s (%d) is not the safe default look", path, rec.Code)
		}
	}

	for _, path := range []string{
		"/api/skin.css?skin=hive/no-such",
		"/api/skin.css?skin=other/nord",
		"/api/skin.css?skin=hive/nord@2.0.0",
		"/api/skin.css?skin=hive/nord&surface=spoke",
	} {
		rec := httptest.NewRecorder()
		srv.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", path, rec.Code)
		}
	}

	rec = httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/skin.css?skin=hive/nord", nil))
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("no ETag on skin CSS")
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "private, max-age=60, must-revalidate" {
		t.Errorf("Cache-Control = %q", cc)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/skin.css?skin=hive/nord", nil)
	req.Header.Set("If-None-Match", etag)
	rec = httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotModified {
		t.Fatalf("conditional GET = %d, want 304", rec.Code)
	}
}

// The catalogue digest is the skin document's own (S-02 canonical JSON), so
// the same preset reports the same digest on the hub and the spoke.
func TestHubSkinDigestMatchesSkinDocument(t *testing.T) {
	builtins, err := skin.Builtins()
	if err != nil {
		t.Fatalf("skin.Builtins: %v", err)
	}
	if len(builtins) < 2 {
		t.Fatal("too few built-ins to compare")
	}
	nord, ok := skin.Builtin("hive/nord")
	if !ok {
		t.Fatal("hive/nord missing from skin.Builtins")
	}
	item := hubSkinListItemFromSkin(nord)
	if item.Digest == "" || item.Digest != nord.Digest {
		t.Fatalf("catalogue digest %q differs from the skin document digest %q", item.Digest, nord.Digest)
	}
	if builtins[0].Digest == builtins[1].Digest {
		t.Fatalf("two presets share a digest: %q", builtins[0].Digest)
	}
}

// /skins and its subpaths hand the viewer to the marketplace storefront
// with path and query intact; HIVE_HUB_SKINS_URL overrides the target.
func TestHubSkinsRedirectToDocsStorefront(t *testing.T) {
	srv := newHubServerForTest(t)

	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/skins", nil))
	if rec.Code != http.StatusFound {
		t.Fatalf("GET /skins = %d, want 302", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != hubSkinsGalleryDefaultURL {
		t.Errorf("GET /skins Location = %q, want %q", loc, hubSkinsGalleryDefaultURL)
	}

	rec = httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/skins/owner/slug?surface=hub", nil))
	want := hubSkinsGalleryDefaultURL + "/owner/slug?surface=hub"
	if loc := rec.Header().Get("Location"); loc != want {
		t.Errorf("GET /skins/owner/slug Location = %q, want %q", loc, want)
	}

	t.Setenv(hubSkinsGalleryURLEnv, "https://skins.example/gal/")
	rec = httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/skins", nil))
	if loc := rec.Header().Get("Location"); loc != "https://skins.example/gal" {
		t.Errorf("overridden Location = %q", loc)
	}
}

// The My Hives dashboard uses the skin engine: it links the hub's skin CSS,
// registers its panels as skin sections, carries the skin card, and both the
// dashboard header and the landing page link to Skins.
func TestHubDashboardUsesSkinEngineMarkup(t *testing.T) {
	for _, want := range []string{
		`<link id="hive-skin-css" rel="stylesheet" href="/api/skin.css?surface=hub">`,
		`--hub-dashboard-accent: var(--brand)`,
		`data-hive-section="usage-panel"`,
		`data-hive-section="public-hives-section"`,
		`data-hive-section="cluster-health-section"`,
		`data-hive-section="scale-controls-section"`,
		`data-hive-section="reach-section"`,
		`data-hive-section="notifications-section"`,
		`id="hub-skins-section"`,
		`id="hub-skin-picker"`,
		`function loadHubSkinCard(`,
		`function hubSkinApply(`,
		`hive.skin.selected.hub`,
		`/api/skins?surface=hub`,
	} {
		if !strings.Contains(dashboardHTML, want) {
			t.Errorf("dashboard.html missing %q", want)
		}
	}

	landing, err := staticFS.ReadFile("static/index.html")
	if err != nil {
		t.Fatalf("reading landing page: %v", err)
	}
	if !strings.Contains(string(landing), `href="/skins"`) {
		t.Error("landing page nav does not link /skins")
	}
}
