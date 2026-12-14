package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// GET /api/widget/skin (RFC #22969 S-51): the resolved widget palette.

func widgetSkinGet(s *Server, query string) (*httptest.ResponseRecorder, map[string]any) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/widget/skin"+query, nil)
	s.handleWidgetSkin(rec, req)
	var body map[string]any
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			return rec, nil
		}
	}
	return rec, body
}

func TestWidgetSkinServesDefaultLookPalette(t *testing.T) {
	s := govServer(t)
	s.deps.Config.Dashboard.Theme = "nord"
	rec, body := widgetSkinGet(s, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/widget/skin = %d: %s", rec.Code, rec.Body.String())
	}
	if body["skin"] != "hive/nord@1.0.0" {
		t.Fatalf("skin = %v, want hive/nord@1.0.0", body["skin"])
	}
	if body["target"] != "ubersicht" {
		t.Fatalf("target = %v", body["target"])
	}
	if digest, _ := body["digest"].(string); !strings.HasPrefix(digest, "sha256:") {
		t.Fatalf("digest = %v", body["digest"])
	}
	for _, mode := range []string{"dark", "light"} {
		palette, ok := body[mode].(map[string]any)
		if !ok {
			t.Fatalf("%s palette missing: %v", mode, body)
		}
		for _, slot := range []string{"background", "surface", "text", "muted", "border", "ok", "warn", "error", "info", "accent"} {
			value, ok := palette[slot].(string)
			if !ok || value == "" || strings.Contains(value, "var(") {
				t.Errorf("%s palette slot %s = %v", mode, slot, palette[slot])
			}
		}
	}
	if radius, _ := body["radius"].(float64); radius != widgetRadiusSoft {
		t.Fatalf("radius = %v, want the soft default %d", body["radius"], widgetRadiusSoft)
	}
	if body["density"] != "cozy" {
		t.Fatalf("density = %v, want cozy", body["density"])
	}
	if panels, _ := body["panels"].([]any); len(panels) != len(widgetPanels) {
		t.Fatalf("panels = %v, want %v", body["panels"], widgetPanels)
	}
}

func TestWidgetSkinDefaultIsTheOperatorPaletteWhenCustomised(t *testing.T) {
	s := govServer(t)
	s.deps.Config.Dashboard.ThemeOverrides.Tokens = map[string]string{"--accent": "#e0a33a"}
	rec, body := widgetSkinGet(s, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/widget/skin = %d: %s", rec.Code, rec.Body.String())
	}
	if body["skin"] != localOverridesSkinID {
		t.Fatalf("skin = %v, want %s", body["skin"], localOverridesSkinID)
	}
}

func TestWidgetSkinPinsAndRejectsRefs(t *testing.T) {
	s := govServer(t)
	rec, body := widgetSkinGet(s, "?skin=hive/nord")
	if rec.Code != http.StatusOK || body["skin"] != "hive/nord@1.0.0" {
		t.Fatalf("pinned nord = %d %v", rec.Code, body["skin"])
	}
	rec, _ = widgetSkinGet(s, "?skin=hive/no-such-theme")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown skin = %d, want 404", rec.Code)
	}
	rec, _ = widgetSkinGet(s, "?target=sidecar")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown target = %d, want 400", rec.Code)
	}
	rec, _ = widgetSkinGet(s, "?panels=agents,governor")
	if rec.Code != http.StatusOK {
		t.Fatalf("panel subset = %d, want 200", rec.Code)
	}
	rec, _ = widgetSkinGet(s, "?panels=bogus")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown panel = %d, want 400", rec.Code)
	}
	rec, _ = widgetSkinGet(s, "?panels=,")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty panel selection = %d, want 400", rec.Code)
	}
}

func TestWidgetSkinAdmittedByWidgetTokenOnly(t *testing.T) {
	s := serverWithWidgetToken(t)
	token := mintWidgetTokenAsOwner(t, s)["token"].(string)
	h := s.Handler()

	// The widget token admits the palette path.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, widgetSkinPath, nil)
	req.Header.Set(widgetTokenHeader, token)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("widget skin with token = %d, want 200; body=%q", rec.Code, rec.Body.String())
	}

	// No credentials: 401, and the widget keeps its offline palette.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, widgetSkinPath, nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("widget skin without token = %d, want 401", rec.Code)
	}

	// The token stays header-only: Authorization is not a widget token.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, widgetSkinPath, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("widget skin with token in Authorization = %d, want 401", rec.Code)
	}

	// A mutation with the widget token is still refused everywhere else.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, widgetSkinPath, nil)
	req.Header.Set(widgetTokenHeader, token)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("POST widget skin with token = %d, want 401", rec.Code)
	}
}

func TestManifestWebmanifestDisplayFromConfig(t *testing.T) {
	s := govServer(t)
	rec := doGet(s, "/manifest.webmanifest")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /manifest.webmanifest = %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "application/manifest+json") {
		t.Fatalf("content type = %q", ct)
	}
	var manifest map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &manifest); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	if manifest["display"] != "browser" {
		t.Fatalf("default display = %v, want browser", manifest["display"])
	}
	if manifest["short_name"] != "Hive" {
		t.Fatalf("static members lost: %v", manifest)
	}

	s.deps.Config.Dashboard.PWADisplay = "standalone"
	rec = doGet(s, "/manifest.webmanifest")
	_ = json.Unmarshal(rec.Body.Bytes(), &manifest)
	if manifest["display"] != "standalone" {
		t.Fatalf("configured display = %v, want standalone", manifest["display"])
	}
}

// TestWidgetSkinServesLinuxTargets covers the KDE and GNOME targets (#23679):
// the same palette, fonts and feel metrics as macOS, with the target echoed;
// an unknown target stays a client error and no target stays ubersicht.
func TestWidgetSkinServesLinuxTargets(t *testing.T) {
	s := govServer(t)
	_, base := widgetSkinGet(s, "")
	for _, target := range []string{"kde", "gnome"} {
		rec, body := widgetSkinGet(s, "?target="+target)
		if rec.Code != http.StatusOK {
			t.Fatalf("target %s = %d: %s", target, rec.Code, rec.Body.String())
		}
		if body["target"] != target {
			t.Errorf("target = %v, want %s", body["target"], target)
		}
		for _, mode := range []string{"dark", "light"} {
			palette, _ := body[mode].(map[string]any)
			if len(palette) != len(widgetPaletteKeys) {
				t.Errorf("%s %s palette has %d slots, want %d", target, mode, len(palette), len(widgetPaletteKeys))
			}
			for slot := range widgetPaletteKeys {
				if v, _ := palette[slot].(string); v == "" || strings.Contains(v, "var(") {
					t.Errorf("%s %s slot %s = %v", target, mode, slot, palette[slot])
				}
			}
		}
		for _, key := range []string{"skin", "fonts", "radius", "density"} {
			if body[key] == nil {
				t.Errorf("%s response missing %s", target, key)
			}
		}
		if body["skin"] != base["skin"] || body["radius"] != base["radius"] {
			t.Errorf("%s resolves a different look (%v) from ubersicht (%v)", target, body["skin"], base["skin"])
		}
	}
	for _, q := range []string{"", "?target=ubersicht"} {
		_, body := widgetSkinGet(s, q)
		if body["target"] != "ubersicht" {
			t.Errorf("%q target = %v, want ubersicht", q, body["target"])
		}
	}
	if rec, _ := widgetSkinGet(s, "?target=bogus"); rec.Code != http.StatusBadRequest {
		t.Errorf("unknown target = %d, want 400", rec.Code)
	}
}

// TestWidgetSkinAdmitsALinuxWidgetKey: a Linux key reads the palette for its
// target through the full handler chain.
func TestWidgetSkinAdmitsALinuxWidgetKey(t *testing.T) {
	s := serverWithWidgetKeys(t)
	key := createTestWidgetKeys(t, 1, "kde")[0].Token
	if code := widgetGet(s.Handler(), widgetSkinPath+"?target=kde", key); code != http.StatusOK {
		t.Fatalf("skin with a Linux key = %d, want 200", code)
	}
}
