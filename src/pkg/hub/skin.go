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
// contract on the hub binary with the same shapes the spoke endpoints use:
// every embedded theme preset is a built-in skin hive/<id>@1.0.0 whose CSS is
// byte-identical to the theme's, `?skin=off` is safe mode, an unknown skin is
// a 404, and responses carry an ETag with 60 s revalidation.
//
// The hub has no per-hive look of its own yet (that arrives with the S-33
// catalogue), so its current look IS the safe default — which is also the
// fallback the dashboard boot applies when a skin fails to load.

const (
	// hubSkinSurface is the only surface the hub serves skin CSS for; the
	// spoke dashboard and contributor pages own theirs.
	hubSkinSurface = "hub"
	// hubSkinSafeMode is the ?skin= value that forces the safe default
	// whatever the viewer picked (ADR-0102 safe mode).
	hubSkinSafeMode = "off"
	// hubSkinBuiltinOwner and hubSkinBuiltinVersion mirror the reserved
	// built-in skin prefix and version (ADR-0102): a preset edit ships with
	// a hive release, so the release, not this number, tells two copies
	// apart.
	hubSkinBuiltinOwner   = "hive"
	hubSkinBuiltinVersion = "1.0.0"
	// hubSkinBuiltinLicense is the default licence for built-in skins
	// (ADR-0102 open question 4).
	hubSkinBuiltinLicense = "CC-BY-4.0"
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
// renders: every theme preset that applies to a dashboard, wrapped as the
// built-in skin hive/<id>, plus the hub's default look. Presentation only —
// names, swatches and digests, never data or permissions — so like the
// spoke's skin routes it is public.
func (s *HubServer) handleHubSkinsList(w http.ResponseWriter, r *http.Request) {
	surface := strings.TrimSpace(r.URL.Query().Get("surface"))
	// The hub serves only its own surface; a request for another surface is
	// a client bug and gets an empty catalogue, the same answer the spoke
	// gives for a surface no skin covers.
	applies := surface == "" || surface == hubSkinSurface
	cat := config.DashboardThemeCatalog()
	items := make([]hubSkinListItem, 0, len(cat))
	for _, th := range cat {
		if applies && hubThemeAppliesToSurface(th) {
			items = append(items, hubSkinFromTheme(th))
		}
	}
	safe := hubSkinDefaultID()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"skins":   items,
		"default": safe,
		"safe":    safe,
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
	base := strings.TrimRight(strings.TrimSpace(os.Getenv(hubSkinsGalleryURLEnv)), "/")
	if base == "" {
		base = hubSkinsGalleryDefaultURL
	}
	target := base
	if rest := r.PathValue("path"); rest != "" {
		target += "/" + rest
	}
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	http.Redirect(w, r, target, http.StatusFound)
}

// hubSkinDefaultID names the look the hub wears when nothing is picked. The
// hub has no configured look, so its default and its safe mode are the same
// built-in skin.
func hubSkinDefaultID() string {
	return hubSkinBuiltinOwner + "/" + config.DefaultDashboardThemeID()
}

// hubSkinTheme resolves a skin ref to the theme it compiles from. No ref and
// the safe mode (?skin=off) both mean the safe default; anything else must
// name a built-in hive/<id>[@1.0.0], accepting a bare theme id and its
// legacy aliases like the spoke's skin refs do.
func hubSkinTheme(ref string) (config.DashboardTheme, bool) {
	if ref == "" || ref == hubSkinSafeMode {
		return config.DashboardThemeBuiltin(config.DefaultDashboardThemeID())
	}
	id, version, _ := strings.Cut(ref, "@")
	if version != "" && version != hubSkinBuiltinVersion {
		return config.DashboardTheme{}, false
	}
	owner, slug, hasOwner := strings.Cut(id, "/")
	if hasOwner {
		if owner != hubSkinBuiltinOwner {
			return config.DashboardTheme{}, false
		}
	} else {
		slug = owner
	}
	th, ok := config.DashboardThemeBuiltin(slug)
	if !ok || !hubThemeAppliesToSurface(th) {
		return config.DashboardTheme{}, false
	}
	return th, true
}

// hubThemeAppliesToSurface reports whether a theme preset may dress the hub
// dashboard: scopes are the theme package's, where a missing scope means
// dashboard-only and "dashboard" covers every dashboard-shaped surface.
func hubThemeAppliesToSurface(th config.DashboardTheme) bool {
	if len(th.Scopes) == 0 {
		return true
	}
	for _, sc := range th.Scopes {
		if sc == "dashboard" {
			return true
		}
	}
	return false
}

// hubSkinFromTheme wraps a theme preset as the built-in skin hive/<id>. The
// theme is carried unchanged in spec.theme (gate G1: zero visual change) and
// the digest is the S-02 canonical-JSON digest of that document, so the same
// preset always reports the same digest. Surfaces is the hub's own view —
// the surfaces this server serves the skin for.
func hubSkinFromTheme(th config.DashboardTheme) hubSkinListItem {
	doc := skin.Skin{
		APIVersion: skin.APIVersion,
		Kind:       skin.KindSkin,
		Metadata: skin.Metadata{
			ID:          hubSkinBuiltinOwner + "/" + th.ID,
			Name:        th.Name,
			Version:     hubSkinBuiltinVersion,
			Description: th.Description,
			Author:      th.Author,
			License:     hubSkinBuiltinLicense,
			Surfaces:    []string{hubSkinSurface},
		},
		Spec: skin.Spec{Theme: skin.ThemeSpec{Theme: th}},
	}
	digest, err := skin.Digest(&doc)
	if err != nil {
		digest = ""
	}
	return hubSkinListItem{
		ID:          doc.Metadata.ID,
		Version:     hubSkinBuiltinVersion,
		Name:        th.Name,
		Description: th.Description,
		Author:      th.Author,
		Dark:        th.Dark,
		Swatches:    hubSkinSwatches(th),
		Surfaces:    []string{hubSkinSurface},
		Digest:      digest,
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
