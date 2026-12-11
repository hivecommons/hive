package dashboard

import (
	"errors"
	"net/http"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard/skin"
)

// skinSafeMode is the ?skin= value that forces the default built-in skin
// whatever the viewer or the owner picked (ADR-0102 safe mode).
const skinSafeMode = "off"

// localOverridesSkinID names the hive's current look when it is not a plain
// built-in: dashboard.theme "custom" or a built-in with theme_overrides.
const localOverridesSkinID = config.DashboardSkinOverridesRef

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
	// Valid is false only for a saved document that no longer validates; a
	// built-in is valid by definition.
	Valid bool `json:"valid"`
	// Selected is true for the skin the resolved selection names.
	Selected bool `json:"selected,omitempty"`
	// Problems carries the coded reasons a saved document is invalid.
	Problems []skin.Problem `json:"problems,omitempty"`
}

// handleSkinsList serves the skin catalogue a one-click switcher renders:
// every built-in skin (the theme presets wrapped by skin.Builtins), the
// owner-imported library skins and the saved skin documents, with swatches,
// the id of the hive's default look, the viewer-choice policy from
// dashboard.skins and the resolved look for this person and device.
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
			Valid:       true,
		})
	}
	installed, err := s.skins().List()
	if err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	for _, e := range installed {
		sk, ok, err := s.skins().Get(e.ID + "@" + e.Version)
		if err != nil || !ok || !sk.HasSurface(surface) {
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
			Digest:      e.Digest,
			Source:      "installed",
			Valid:       true,
		})
	}
	// Saved skins join the same catalogue, so one switcher renders built-ins,
	// installed library skins and documents people made. The remaining fields
	// are the resolved look for this person and device (issue #23000).
	items = append(items, s.savedSkinItems(surface)...)
	payload := s.skinsPayload(r, items)
	cfg := config.DashboardConfig{}
	if s.deps != nil && s.deps.Config != nil {
		cfg = s.deps.Config.Dashboard
	}
	jsonResponse(w, map[string]any{
		"skins":           items,
		"default":         s.defaultSkinID(),
		"safe":            skin.DefaultID,
		"viewer_choice":   cfg.Skins.ViewerChoiceEnabled(),
		"allowed_sources": cfg.Skins.AllowedSourcesOrDefault(),
		// by_device and lock_layout feed the Settings Skins tab's Layouts
		// section (RFC #22969 S-11): the per-form-factor fallback picks and
		// the owner's layout lock. They name skin ids only, never documents.
		"by_device":     cfg.Skins.ByDevice,
		"lock_layout":   cfg.Skins.LockLayout,
		"api_version":   payload.APIVersion,
		"surface":       payload.Surface,
		"device":        payload.Device,
		"user":          payload.User,
		"selection":     payload.Selection,
		"effective":     payload.Effective,
		"schema_url":    payload.SchemaURL,
		"authoring_url": payload.AuthoringURL,
	})
}

// defaultSkinID names the hive-wide look: dashboard.skin when the owner set
// it, else the skin the dashboard.theme selection maps onto —
// local/overrides when the owner customised it, hive/<theme> otherwise.
func (s *Server) defaultSkinID() string {
	cfg := config.DashboardConfig{}
	if s.deps != nil && s.deps.Config != nil {
		cfg = s.deps.Config.Dashboard
	}
	return config.DashboardSkinRef(cfg)
}

// handleSkinCSS serves compiled skin CSS. With no ?skin= it is the hive's
// current look (byte-identical to /api/theme.css while the default is a
// theme selection); ?skin=off is safe mode; ?skin=hive/<id>[@version] (or a
// bare theme id) is a built-in skin; ?skin=<owner>/<slug>[@version] is an
// installed library skin. A default that no longer resolves (a library skin
// removed after an upgrade) falls back to the safe built-in so the
// dashboard never loses its stylesheet.
func (s *Server) handleSkinCSS(w http.ResponseWriter, r *http.Request) {
	ref := strings.TrimSpace(r.URL.Query().Get("skin"))
	surface := strings.TrimSpace(r.URL.Query().Get("surface"))
	if ref == skinSafeMode {
		ref = skin.DefaultID
	}
	css, etag, immutable, err := s.resolveSkinCSS(ref, surface)
	if err != nil {
		status := http.StatusInternalServerError
		var unknown errUnknownSkin
		var wrongSurface errUnknownSkinSurface
		if errors.As(err, &unknown) || errors.As(err, &wrongSurface) {
			status = http.StatusNotFound
		}
		jsonError(w, err.Error(), status)
		return
	}
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	if immutable {
		// A version-pinned library skin is immutable on disk, so its CSS can
		// be cached hard; built-ins keep revalidating like /api/theme.css
		// because their bytes may change with a hive release.
		w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "private, max-age=60, must-revalidate")
	}
	w.Header().Set("ETag", etag)
	if match := strings.TrimSpace(r.Header.Get("If-None-Match")); match == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = w.Write([]byte(css))
}

// resolveSkinCSS compiles the CSS, ETag and cache policy for a skin ref. An
// empty ref resolves the hive's default look.
func (s *Server) resolveSkinCSS(ref, surface string) (string, string, bool, error) {
	if ref == "" {
		ref = s.defaultSkinID()
	}
	if ref == localOverridesSkinID {
		th, err := s.currentDashboardTheme()
		if err != nil {
			return "", "", false, err
		}
		css, err := config.DashboardThemeCSS(th)
		if err != nil {
			return "", "", false, err
		}
		etag, err := config.DashboardThemeETag(th)
		if err != nil {
			return "", "", false, err
		}
		return css, etag, false, nil
	}
	if sk, ok := skin.Builtin(ref); ok {
		if !sk.HasSurface(surface) {
			return "", "", false, errUnknownSkinSurface{skin: sk.Metadata.ID, surface: surface}
		}
		return s.builtinSkinCSS(sk)
	}
	if sk, ok, err := s.skins().Get(ref); err == nil && ok {
		if !sk.HasSurface(surface) {
			return "", "", false, errUnknownSkinSurface{skin: sk.Metadata.ID, surface: surface}
		}
		css, err := skin.CSS(sk)
		if err != nil {
			return "", "", false, err
		}
		// A pinned ref names immutable bytes; an unpinned one may resolve to
		// a newer version after an import, so it revalidates.
		return css, skinCSSETag(sk.Digest), strings.Contains(ref, "@"), nil
	}
	// A default that cannot be resolved (for example an installed skin
	// deleted after it was made the default) falls back to the safe built-in
	// rather than leaving the page unstyled.
	if ref == s.defaultSkinID() {
		if sk, ok := skin.Builtin(skin.DefaultID); ok {
			return s.builtinSkinCSS(sk)
		}
	}
	return "", "", false, errUnknownSkin{ref: ref}
}

// builtinSkinCSS compiles a built-in skin with the ETag /api/theme.css
// serves for the same look.
func (s *Server) builtinSkinCSS(sk skin.Skin) (string, string, bool, error) {
	css, err := skin.CSS(sk)
	if err != nil {
		return "", "", false, err
	}
	th, err := skin.ResolvedTheme(sk)
	if err != nil {
		return "", "", false, err
	}
	etag, err := config.DashboardThemeETag(th)
	if err != nil {
		return "", "", false, err
	}
	return css, etag, false, nil
}

// errUnknownSkin and errUnknownSkinSurface keep the 404 wording stable for
// the API tests and docs.
type errUnknownSkin struct{ ref string }

func (e errUnknownSkin) Error() string { return "unknown skin " + e.ref }

type errUnknownSkinSurface struct{ skin, surface string }

func (e errUnknownSkinSurface) Error() string {
	return "skin " + e.skin + " does not apply to surface " + e.surface
}

// skinCSSETag derives a strong ETag from a skin digest.
func skinCSSETag(digest string) string {
	return `"` + strings.TrimPrefix(digest, "sha256:") + `"`
}
