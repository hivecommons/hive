package dashboard

import (
	"net/http"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard/skin"
)

// api_skin_layout.go — GET /api/skin/layout (RFC #22969 S-17): compiles a
// skin's spec.layouts for a surface and form factor into the layout
// snapshot the dashboard applies (the same shape
// dashboardApplySnapshotState consumes), together with the skin's identity
// and the layout policy (dashboard.skins.lock_layout). Public like
// /api/skin.css: presentation only, never data or permissions.

// skinLayoutFormFactors are the form factors a layout may be compiled for;
// anything else falls back to base so a bad query cannot 500.
var skinLayoutFormFactors = map[string]bool{
	"base": true, "phone": true, "tablet": true,
	"desktop": true, "wide": true, "tv": true,
}

// handleSkinLayout serves the compiled layout snapshot for ?skin=&surface=&ff=.
// An empty skin resolves the hive's default look; ?skin=off is safe mode,
// the same resolution /api/skin.css applies.
func (s *Server) handleSkinLayout(w http.ResponseWriter, r *http.Request) {
	ref := strings.TrimSpace(r.URL.Query().Get("skin"))
	surface := strings.TrimSpace(r.URL.Query().Get("surface"))
	ff := strings.TrimSpace(r.URL.Query().Get("ff"))
	if ref == skinSafeMode {
		ref = skin.DefaultID
	}
	if !skinLayoutFormFactors[ff] {
		ff = "base"
	}
	sk, ok := s.resolveSkinDocument(ref)
	if !ok {
		jsonError(w, "unknown skin "+ref, http.StatusNotFound)
		return
	}
	if !sk.HasSurface(surface) {
		jsonError(w, "skin "+sk.Metadata.ID+" does not apply to surface "+surface, http.StatusNotFound)
		return
	}
	cfg := config.DashboardConfig{}
	if s.deps != nil && s.deps.Config != nil {
		cfg = s.deps.Config.Dashboard
	}
	jsonResponse(w, map[string]any{
		"skin": map[string]any{
			"id":      sk.Metadata.ID,
			"name":    sk.Metadata.Name,
			"version": sk.Metadata.Version,
			"digest":  sk.Digest,
		},
		"surface":     surface,
		"ff":          ff,
		"lock_layout": cfg.Skins.LockLayout,
		"snapshot":    skin.CompileLayout(sk, surface, ff),
	})
}

// resolveSkinDocument resolves a skin ref to its document: the hive default
// when empty, a built-in, or an installed library skin. It reports ok=false
// for a ref nothing resolves (the CSS handler's safe-default fallback does
// not apply here: a layout for a missing skin is simply absent).
func (s *Server) resolveSkinDocument(ref string) (skin.Skin, bool) {
	if ref == "" {
		ref = s.defaultSkinID()
	}
	if ref == localOverridesSkinID {
		// The operator palette is a look, not an arrangement: it compiles to
		// the identity snapshot, exactly like the theme presets.
		return skin.Skin{Metadata: skin.Metadata{ID: localOverridesSkinID, Name: "Operator palette"}}, true
	}
	if sk, ok := skin.Builtin(ref); ok {
		return sk, true
	}
	if sk, ok, err := s.skins().Get(ref); err == nil && ok {
		return sk, true
	}
	return skin.Skin{}, false
}
