package dashboard

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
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

// ── Resolution: the widget follows the dashboard's own selection ────────────
//
// The topbar quick picker (js/skins.js choose()) writes PUT /api/skins/selection
// with scope "person". The widget endpoint used to resolve only the hive-wide
// default, so a following widget kept the old look while the dashboard showed
// the new one. These tests pin the order the endpoint now uses:
// person > device > hive > dashboard default.

// widgetSkinTokenServer is an authenticating server (so the widget token path
// really runs) with an isolated token store and a writable config, so a
// selection PUT persists the way it does on a live hive.
func widgetSkinTokenServer(t *testing.T) *Server {
	t.Helper()
	isolateWidgetTokenFile(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError}))
	s := NewServerWithAuth(0, "dashboard-secret", logger)
	s.RegisterAPI(testDeps(t))
	writableConfig(t, s.deps.Config)
	return s
}

// mintWidgetTokenFor mints the read-only widget token as user, so the token
// record's CreatedBy is that person.
func mintWidgetTokenFor(t *testing.T, s *Server, user string) string {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/widget/token", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hive-User", user)
	markOwnerRequest(req)
	s.handleWidgetTokenMint(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("mint widget token for %s = %d: %s", user, rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode mint response: %v", err)
	}
	token, _ := body["token"].(string)
	if token == "" {
		t.Fatalf("mint returned no token: %v", body)
	}
	return token
}

// widgetSkinViaToken GETs the palette through the full auth chain with the
// read-only widget token, exactly as a desktop widget does.
func widgetSkinViaToken(t *testing.T, s *Server, token, query string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, widgetSkinPath+query, nil)
	req.Header.Set(widgetTokenHeader, token)
	s.Handler().ServeHTTP(rec, req)
	var body map[string]any
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode widget skin: %v", err)
		}
	}
	return rec, body
}

// selectSkin PUTs one selection as user, the way the theme menu's picker does
// (scope person, the browser's device class). The hive scope is owner-only, so
// it carries the verified owner role.
func selectSkin(t *testing.T, s *Server, user, scope, device, id string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"skin_id": id, "scope": scope, "device": device})
	if err != nil {
		t.Fatalf("encode selection: %v", err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/skins/selection", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hive-User", user)
	if scope == "hive" {
		markOwnerRequest(req)
	}
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("select %s/%s=%q as %s = %d: %s", scope, device, id, user, rec.Code, rec.Body.String())
	}
}

// TestWidgetSkinFollowsTheQuickPickerSelection is the reported bug: after the
// owner picks a look in the theme menu's Skins row, the widget token's skin
// endpoint must serve that look, not the hive default.
func TestWidgetSkinFollowsTheQuickPickerSelection(t *testing.T) {
	s := widgetSkinTokenServer(t)
	token := mintWidgetTokenFor(t, s, "alice")

	// With no selection at all the widget follows the hive default, the same
	// look an anonymous read resolves (hive/hive when nothing is configured).
	_, baseline := widgetSkinGet(s, "")
	if _, body := widgetSkinViaToken(t, s, token, ""); body["skin"] != baseline["skin"] {
		t.Fatalf("default look = %v, want %v", body["skin"], baseline["skin"])
	}
	if baseline["skin"] == "hive/nord@1.0.0" {
		t.Fatal("the configured default is already the skin this test picks; pick another")
	}

	// Alice uses the quick picker: scope person, desktop device.
	selectSkin(t, s, "alice", "person", "desktop", "hive/nord")

	// The dashboard itself now shows nord.
	dash := decodeSkinsResponse(t, skinRequest(s, http.MethodGet, "/api/skins?device=desktop", "alice", nil))
	if dash.Effective.ID != "hive/nord" || dash.Selection.Source != "person" {
		t.Fatalf("dashboard effective = %+v, want alice's nord", dash.Effective)
	}

	// The widget following the hive now gets the SAME look and digest.
	rec, body := widgetSkinViaToken(t, s, token, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("widget skin = %d: %s", rec.Code, rec.Body.String())
	}
	if body["skin"] != "hive/nord@1.0.0" {
		t.Fatalf("widget skin = %v, want hive/nord@1.0.0 (the quick pick)", body["skin"])
	}
	if body["digest"] != dash.Effective.Digest {
		t.Fatalf("widget digest = %v, dashboard digest = %v", body["digest"], dash.Effective.Digest)
	}
	// The digest header carries the same value, so a widget can notice.
	if got := rec.Header().Get(skinDigestHeader); got != dash.Effective.Digest {
		t.Fatalf("%s = %q, want %q", skinDigestHeader, got, dash.Effective.Digest)
	}

	// Another person's pick does not follow alice's widget.
	selectSkin(t, s, "bob", "person", "desktop", "hive/cyberpunk")
	if _, body := widgetSkinViaToken(t, s, token, ""); body["skin"] != "hive/nord@1.0.0" {
		t.Fatalf("bob's pick leaked into alice's widget: %v", body["skin"])
	}

	// Clearing the pick returns the widget to the hive default, exactly as the
	// dashboard's Skins row says "follow".
	selectSkin(t, s, "alice", "person", "desktop", "")
	if _, body := widgetSkinViaToken(t, s, token, ""); body["skin"] != baseline["skin"] {
		t.Fatalf("after clearing, widget skin = %v, want the hive default %v", body["skin"], baseline["skin"])
	}
}

// TestWidgetSkinFollowsASavedDocumentPick: the look a person makes in Skin
// Studio is a saved document under dashboard.skins.documents, not a built-in,
// and the widget must serve it too. Before the resolution fix the palette
// endpoint could not reach a saved document at all.
func TestWidgetSkinFollowsASavedDocumentPick(t *testing.T) {
	s := widgetSkinTokenServer(t)
	token := mintWidgetTokenFor(t, s, "owner")
	rec := skinRequest(s, http.MethodPost, "/api/skins", "owner", map[string]any{
		"document": apiSkinDocument("owner/calm-hive"),
		"select":   true,
		"scope":    "person",
		"device":   "desktop",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("save-and-select saved document = %d: %s", rec.Code, rec.Body.String())
	}
	dash := decodeSkinsResponse(t, skinRequest(s, http.MethodGet, "/api/skins?device=desktop", "owner", nil))
	if dash.Effective.ID != "owner/calm-hive" {
		t.Fatalf("dashboard effective = %+v, want the saved document", dash.Effective)
	}
	_, body := widgetSkinViaToken(t, s, token, "")
	if body["skin"] != "owner/calm-hive@1.0.0" {
		t.Fatalf("widget skin = %v, want the saved document the owner picked", body["skin"])
	}
	if body["digest"] != dash.Effective.Digest {
		t.Fatalf("widget digest = %v, dashboard digest = %v", body["digest"], dash.Effective.Digest)
	}
}

// TestWidgetSkinResolutionOrder pins person > device > hive > default.
func TestWidgetSkinResolutionOrder(t *testing.T) {
	s := widgetSkinTokenServer(t)
	token := mintWidgetTokenFor(t, s, "alice")
	want := func(step, id string) {
		t.Helper()
		if _, body := widgetSkinViaToken(t, s, token, ""); body["skin"] != id {
			t.Fatalf("%s: widget skin = %v, want %s", step, body["skin"], id)
		}
	}

	// The dashboard default (step 4) is the legacy dashboard.skin / theme.
	s.deps.Config.Dashboard.Skin = "hive/solarized-dark"
	want("default", "hive/solarized-dark@1.0.0")

	// The hive selection (step 3) wins over the default for everyone.
	selectSkin(t, s, "owner", "hive", "", "hive/cyberpunk")
	want("hive", "hive/cyberpunk@1.0.0")

	// The desktop device selection (step 2) wins over the hive selection.
	selectSkin(t, s, "owner", "device", "desktop", "hive/nord")
	want("device", "hive/nord@1.0.0")

	// alice's own person selection (step 1) wins over both.
	selectSkin(t, s, "alice", "person", "desktop", "hive/terminal")
	want("person", "hive/terminal@1.0.0")

	// Dropping each layer falls back one step, in order.
	selectSkin(t, s, "alice", "person", "desktop", "")
	want("person cleared", "hive/nord@1.0.0")
	selectSkin(t, s, "owner", "device", "desktop", "")
	want("device cleared", "hive/cyberpunk@1.0.0")
	selectSkin(t, s, "owner", "hive", "", "")
	want("hive cleared", "hive/solarized-dark@1.0.0")
}

// TestWidgetSkinViewerChoiceOffPinsTheHiveSelection: a hive that pins every
// viewer (viewer_choice false) resolves the hive selection for the widget too,
// exactly as the dashboard does.
func TestWidgetSkinViewerChoiceOffPinsTheHiveSelection(t *testing.T) {
	s := widgetSkinTokenServer(t)
	token := mintWidgetTokenFor(t, s, "alice")
	off := false
	s.deps.Config.Dashboard.Skins.ViewerChoice = &off
	s.deps.Config.Dashboard.Skins.Selection = "hive/cyberpunk"
	s.deps.Config.Dashboard.Skins.ByUser = map[string]string{"alice": "hive/nord"}

	if _, body := widgetSkinViaToken(t, s, token, ""); body["skin"] != "hive/cyberpunk@1.0.0" {
		t.Fatalf("pinned hive: widget skin = %v, want the hive selection", body["skin"])
	}
}

// TestWidgetSkinPinStillWins: ?skin= always beats the selection, so a pinned
// widget keeps the look the export baked in.
func TestWidgetSkinPinStillWins(t *testing.T) {
	s := widgetSkinTokenServer(t)
	token := mintWidgetTokenFor(t, s, "alice")
	selectSkin(t, s, "alice", "person", "desktop", "hive/nord")
	if _, body := widgetSkinViaToken(t, s, token, "?skin=hive%2Fcyberpunk"); body["skin"] != "hive/cyberpunk@1.0.0" {
		t.Fatalf("pinned skin = %v, want the pin", body["skin"])
	}
}

// TestWidgetPanelsCarryTheFollowedSkinDigest: every widget read response names
// the digest of the look a following widget renders, so the widget refreshes
// on the next poll instead of waiting out its cache TTL.
func TestWidgetPanelsCarryTheFollowedSkinDigest(t *testing.T) {
	s := widgetSkinTokenServer(t)
	token := mintWidgetTokenFor(t, s, "alice")
	h := s.Handler()

	digestNow := func(path string) string {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set(widgetTokenHeader, token)
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d: %s", path, rec.Code, rec.Body.String())
		}
		return rec.Header().Get(skinDigestHeader)
	}

	before := digestNow(widgetCostPath)
	if !strings.HasPrefix(before, "sha256:") {
		t.Fatalf("%s on %s = %q, want a skin digest", skinDigestHeader, widgetCostPath, before)
	}
	// Every token-admitted read surface reports the same digest.
	for _, path := range []string{widgetSummaryPath, widgetGovernorPath, widgetActivityPath, widgetActivityDetailPath, widgetContributorsPath, widgetCustomersPath, widgetSkinPath} {
		if got := digestNow(path); got != before {
			t.Errorf("%s on %s = %q, want %q", skinDigestHeader, path, got, before)
		}
	}
	selectSkin(t, s, "alice", "person", "desktop", "hive/nord")
	after := digestNow(widgetCostPath)
	if after == before {
		t.Fatalf("digest did not change with the selection (%q)", after)
	}
	if _, body := widgetSkinViaToken(t, s, token, ""); body["digest"] != after {
		t.Fatalf("panel digest %q disagrees with the palette endpoint %v", after, body["digest"])
	}
}

// TestWidgetSkinLinuxKeyFollowsItsCreator: a Linux key follows the selection
// of the person who created it, the same way the shared widget token follows
// its minter's. createTestWidgetKeys records the creator as "owner".
func TestWidgetSkinLinuxKeyFollowsItsCreator(t *testing.T) {
	s := serverWithWidgetKeys(t)
	writableConfig(t, s.deps.Config)
	key := createTestWidgetKeys(t, 1, "kde")[0].Token
	selectSkin(t, s, "owner", "person", "desktop", "hive/nord")
	if _, body := widgetSkinViaToken(t, s, key, "?target=kde"); body["skin"] != "hive/nord@1.0.0" {
		t.Fatalf("linux key skin = %v, want the creator's selection", body["skin"])
	}
}
