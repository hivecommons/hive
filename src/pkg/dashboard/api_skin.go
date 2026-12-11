package dashboard

import (
	"net/http"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard/skin"
	dashboardtheme "github.com/hivecommons/hive/pkg/dashboard/theme"
)

// skinSafeMode is the ?skin= value that forces the default built-in skin
// whatever the viewer or the owner picked (ADR-0102 safe mode).
const skinSafeMode = "off"

// localOverridesSkinID names the hive's current look when it is not a plain
// built-in: dashboard.theme "custom" or a built-in with theme_overrides.
const localOverridesSkinID = "local/overrides"

type skinListItem struct {
	ID          string   `json:"id"`
	Version     string   `json:"version"`
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Author      string   `json:"author,omitempty"`
	License     string   `json:"license,omitempty"`
	Dark        bool     `json:"dark"`
	Swatches    []string `json:"swatches"`
	Surfaces    []string `json:"surfaces"`
	Digest      string   `json:"digest"`
	Source      string   `json:"source"`
}

// handleSkinsList serves the skin catalogue a one-click switcher renders:
// every built-in skin (the theme presets wrapped by skin.Builtins) with
// swatches, plus the id of the hive's default look.
func (s *Server) handleSkinsList(w http.ResponseWriter, r *http.Request) {
	surface := strings.TrimSpace(r.URL.Query().Get("surface"))
	builtins, err := skin.Builtins()
	if err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	items := make([]skinListItem, 0, len(builtins))
	for _, sk := range builtins {
		if !sk.HasSurface(surface) {
			continue
		}
		th := sk.Spec.Theme.Theme
		items = append(items, skinListItem{
			ID:          sk.Metadata.ID,
			Version:     sk.Metadata.Version,
			Name:        sk.Metadata.Name,
			Description: sk.Metadata.Description,
			Author:      sk.Metadata.Author,
			License:     sk.Metadata.License,
			Dark:        th.Dark,
			Swatches:    themeSwatches(th),
			Surfaces:    sk.Metadata.Surfaces,
			Digest:      sk.Digest,
			Source:      "built-in",
		})
	}
	jsonResponse(w, map[string]any{
		"skins":   items,
		"default": s.defaultSkinID(),
		"safe":    skin.DefaultID,
	})
}

// defaultSkinID names the hive-wide look: hive/<dashboard.theme> for a plain
// built-in, local/overrides when the owner customised it.
func (s *Server) defaultSkinID() string {
	cfg := config.DashboardConfig{}
	if s.deps != nil && s.deps.Config != nil {
		cfg = s.deps.Config.Dashboard
	}
	id := defaultDashboardThemeID(cfg.Theme)
	if id == dashboardtheme.CustomID || themeOverridesSet(cfg.ThemeOverrides) {
		return localOverridesSkinID
	}
	return skin.BuiltinOwner + "/" + id
}

func themeOverridesSet(o config.DashboardThemeOverrides) bool {
	return len(o.Tokens) > 0 || len(o.LightTokens) > 0 ||
		strings.TrimSpace(o.Fonts.UI) != "" || strings.TrimSpace(o.Fonts.Mono) != "" ||
		o.Background != nil || strings.TrimSpace(o.CustomCSS) != ""
}

// handleSkinCSS serves compiled skin CSS. With no ?skin= it is the hive's
// current look, byte-identical to /api/theme.css; ?skin=off is safe mode;
// ?skin=hive/<id>[@version] (or a bare theme id) is a built-in skin.
func (s *Server) handleSkinCSS(w http.ResponseWriter, r *http.Request) {
	ref := strings.TrimSpace(r.URL.Query().Get("skin"))
	surface := strings.TrimSpace(r.URL.Query().Get("surface"))
	var th dashboardtheme.Theme
	switch ref {
	case "", localOverridesSkinID:
		cur, err := s.currentDashboardTheme()
		if err != nil {
			jsonError(w, err.Error(), http.StatusInternalServerError)
			return
		}
		th = cur
	default:
		if ref == skinSafeMode {
			ref = skin.DefaultID
		}
		sk, ok := skin.Builtin(ref)
		if !ok {
			jsonError(w, "unknown skin "+ref, http.StatusNotFound)
			return
		}
		if !sk.HasSurface(surface) {
			jsonError(w, "skin "+sk.Metadata.ID+" does not apply to surface "+surface, http.StatusNotFound)
			return
		}
		resolved, err := skin.ResolvedTheme(sk)
		if err != nil {
			jsonError(w, err.Error(), http.StatusInternalServerError)
			return
		}
		th = resolved
	}
	css, err := dashboardtheme.CSS(th)
	if err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	etag, err := dashboardtheme.ETag(th)
	if err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	// Built-in skins keep version 1.0.0 across releases while their bytes may
	// change with an upgrade, so even a pinned ref revalidates like
	// /api/theme.css rather than being cached as immutable.
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("Cache-Control", "private, max-age=60, must-revalidate")
	w.Header().Set("ETag", etag)
	if match := strings.TrimSpace(r.Header.Get("If-None-Match")); match == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = w.Write([]byte(css))
}
