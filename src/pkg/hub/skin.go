package hub

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard/skin"
)

// Hub skin engine (RFC hivecommons/hive#22969, S-32 and S-45). The My Hives
// dashboard is the `hub` skin surface: assets/dashboard.html links
// /api/skin.css?surface=hub and maps the hub's --hub-dashboard-* names onto
// the ADR-0018 tokens those stylesheets override. This file serves that
// contract on the hub binary with the same shapes the spoke endpoints use
// (pkg/dashboard/api_skin.go): every embedded theme preset is a built-in skin
// hive/<id>@1.0.0 whose CSS is byte-identical to the theme's, `?skin=off` is
// safe mode, an unknown skin is a 404, and responses carry an ETag with 60 s
// revalidation. Skin refs resolve through the shared skin package, so a ref
// means the same skin on both surfaces.
//
// The hub has no per-hive look of its own yet (that arrives with the S-33
// catalogue), so its current look IS the safe default — which is also the
// fallback the dashboard boot applies when a skin fails to load.

const (
	// hubSkinSurface is the only surface the hub serves skin CSS for; the
	// spoke dashboard and contributor pages own theirs. Built-ins carry the
	// surfaces their theme scopes map to on the spoke; whether a preset may
	// dress the hub is decided here, from the same "dashboard" scope.
	hubSkinSurface = "hub"
	// hubSkinSafeMode is the ?skin= value that forces the safe default
	// whatever the viewer picked (ADR-0102 safe mode).
	hubSkinSafeMode = "off"
	// hubSkinsGalleryDefaultURL is the marketplace storefront (built in
	// hivecommons/docs, S-40) that the hub's /skins hands viewers to.
	hubSkinsGalleryDefaultURL = "https://docs.hivecommons.dev/skins"
	// hubSkinsGalleryURLEnv overrides the storefront URL, for staging hubs
	// and tests.
	hubSkinsGalleryURLEnv = "HIVE_HUB_SKINS_URL"
)

// hubSkinListItem is one catalogue entry. The shape matches the spoke's
// /api/skins entries so one switcher UI serves both surfaces.
type hubSkinListItem struct {
	ID          string   `json:"id"`
	Version     string   `json:"version"`
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Author      string   `json:"author,omitempty"`
	Dark        bool     `json:"dark"`
	Swatches    []string `json:"swatches"`
	Surfaces    []string `json:"surfaces"`
	Digest      string   `json:"digest"`
	Source      string   `json:"source"`
}

func (s *HubServer) registerSkinRoutes() {
	s.mux.HandleFunc("GET /api/skins", s.handleHubSkinsList)
	s.mux.HandleFunc("GET /api/skin.css", s.handleHubSkinCSS)
	// Storefront redirect (S-45): the gallery itself lives in
	// hivecommons/docs; /skins and every subpath hand the viewer over with
	// path and query intact.
	s.mux.HandleFunc("GET /skins", s.handleSkinsRedirect)
	s.mux.HandleFunc("GET /skins/{path...}", s.handleSkinsRedirect)
}

// handleHubSkinsList serves the skin catalogue the My Hives skin card
// renders: every built-in skin whose preset may dress a dashboard, plus the
// hub's default look. Presentation only — names, swatches and digests, never
// data or permissions — so like the spoke's skin routes it is public.
func (s *HubServer) handleHubSkinsList(w http.ResponseWriter, r *http.Request) {
	surface := strings.TrimSpace(r.URL.Query().Get("surface"))
	// The hub serves only its own surface; a request for another surface is
	// a client bug and gets an empty catalogue, the same answer the spoke
	// gives for a surface no skin covers.
	applies := surface == "" || surface == hubSkinSurface
	builtins, err := skin.Builtins()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	items := make([]hubSkinListItem, 0, len(builtins))
	for _, sk := range builtins {
		if applies && hubSkinAppliesToHub(sk) {
			items = append(items, hubSkinListItemFromSkin(sk))
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"skins":   items,
		"default": skin.DefaultID,
		"safe":    skin.DefaultID,
	})
}

// handleHubSkinCSS serves compiled skin CSS for the hub surface. With no
// ?skin= (or ?skin=off) it is the hub's safe default look; ?skin=hive/<id>
// (optionally @1.0.0, or a bare theme id including its legacy aliases) is
// that built-in skin. The bytes come from the same theme compiler as the
// spoke's /api/theme.css, so a preset renders identically on both surfaces.
func (s *HubServer) handleHubSkinCSS(w http.ResponseWriter, r *http.Request) {
	surface := strings.TrimSpace(r.URL.Query().Get("surface"))
	if surface != "" && surface != hubSkinSurface {
		writeJSONError(w, http.StatusNotFound, "the hub serves skin CSS for surface "+hubSkinSurface+", not "+surface)
		return
	}
	ref := strings.TrimSpace(r.URL.Query().Get("skin"))
	th, ok := hubSkinTheme(ref)
	if !ok {
		writeJSONError(w, http.StatusNotFound, "unknown skin "+ref)
		return
	}
	css, err := config.DashboardThemeCSS(th)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	etag, err := config.DashboardThemeETag(th)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("Cache-Control", "private, max-age=60, must-revalidate")
	w.Header().Set("ETag", etag)
	if match := strings.TrimSpace(r.Header.Get("If-None-Match")); match == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = w.Write([]byte(css))
}

// handleSkinsRedirect sends /skins and its subpaths to the marketplace
// storefront in hivecommons/docs (S-45), preserving the path and query so a
// shared /skins/<owner>/<slug> link lands on that skin's page.
func (s *HubServer) handleSkinsRedirect(w http.ResponseWriter, r *http.Request) {
	target := hubSkinsGalleryBase()
	if rest := r.PathValue("path"); rest != "" {
		target += "/" + rest
	}
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	http.Redirect(w, r, target, http.StatusFound)
}

// hubSkinsGalleryBase is the storefront root every hub surface links to
// (the redirect, the skin card, the Skin of the Week detail link), with
// HIVE_HUB_SKINS_URL as the staging and test override.
func hubSkinsGalleryBase() string {
	base := strings.TrimRight(strings.TrimSpace(os.Getenv(hubSkinsGalleryURLEnv)), "/")
	if base == "" {
		base = hubSkinsGalleryDefaultURL
	}
	return base
}

// hubSkinTheme resolves a skin ref to the theme it compiles from. No ref and
// the safe mode (?skin=off) both mean the safe default; anything else
// resolves through the shared skin package, so hive/<id>[@1.0.0], bare theme
// ids and legacy aliases all mean what they mean on the spoke.
func hubSkinTheme(ref string) (config.DashboardTheme, bool) {
	if ref == "" || ref == hubSkinSafeMode {
		return config.DashboardThemeBuiltin(config.DefaultDashboardThemeID())
	}
	sk, ok := skin.Builtin(ref)
	if !ok || !hubSkinAppliesToHub(sk) {
		return config.DashboardTheme{}, false
	}
	return sk.Spec.Theme.Theme, true
}

// hubSkinAppliesToHub reports whether a built-in skin's preset may dress the
// hub dashboard. A preset's scopes are the theme package's, where a missing
// scope means dashboard-only and "dashboard" covers every dashboard-shaped
// surface; the spoke maps that scope to its own surface, and this is the
// hub's reading of the same scope.
func hubSkinAppliesToHub(sk skin.Skin) bool {
	scopes := sk.Spec.Theme.Scopes
	if len(scopes) == 0 {
		return true
	}
	for _, sc := range scopes {
		if sc == "dashboard" {
			return true
		}
	}
	return false
}

// hubSkinListItemFromSkin maps a built-in skin to its catalogue entry. The
// digest is the skin document's own (S-02 canonical JSON), so the same
// preset reports the same digest on the hub and the spoke; surfaces is the
// hub's own view, the surfaces this server serves the skin for.
func hubSkinListItemFromSkin(sk skin.Skin) hubSkinListItem {
	th := sk.Spec.Theme.Theme
	return hubSkinListItem{
		ID:          sk.Metadata.ID,
		Version:     sk.Metadata.Version,
		Name:        sk.Metadata.Name,
		Description: sk.Metadata.Description,
		Author:      sk.Metadata.Author,
		Dark:        th.Dark,
		Swatches:    hubSkinSwatches(th),
		Surfaces:    []string{hubSkinSurface},
		Digest:      sk.Digest,
		Source:      "built-in",
	}
}

// hubSkinSwatches picks the four swatch colours a skin chip shows: page
// surface, panel surface, accent, text. It mirrors themeSwatches in
// pkg/dashboard/api_theme.go, which serves the same purpose for /api/themes;
// keep the key groups in sync.
func hubSkinSwatches(th config.DashboardTheme) []string {
	keyGroups := [][]string{
		{"--surface-0", "--bg"},
		{"--surface-2", "--surface", "--panel", "--card-bg"},
		{"--accent", "--text-muted", "--brand", "--status-info"},
		{"--text", "--fg"},
	}
	out := make([]string, 0, len(keyGroups))
	for _, keys := range keyGroups {
		for _, key := range keys {
			if v := hubUsableSwatchColor(th.Tokens[key]); v != "" {
				out = append(out, v)
				break
			}
		}
	}
	return out
}

// hubUsableSwatchColor keeps a token value usable as a swatch: a plain colour
// passes, a var() falls back to its fallback. Mirrors usableSwatchColor in
// pkg/dashboard/api_theme.go.
func hubUsableSwatchColor(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	if !strings.HasPrefix(value, "var(") {
		return value
	}
	comma := strings.LastIndex(value, ",")
	if comma < 0 {
		return ""
	}
	fallback := strings.TrimSpace(strings.TrimSuffix(value[comma+1:], ")"))
	if fallback == "" {
		return ""
	}
	if strings.HasPrefix(fallback, "var(") {
		return hubUsableSwatchColor(fallback)
	}
	return value
}
