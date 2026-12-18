package dashboard

import (
	"encoding/json"
	"io/fs"
	"net/http"

	"github.com/hivecommons/hive/pkg/config"
)

// handleManifestWebmanifest serves the dashboard's web app manifest with the
// display member resolved from dashboard.pwa_display (RFC #22969 S-19): the
// static manifest ships "browser"; an owner who sets pwa_display: standalone
// gets the chrome-less app presentation without editing the embedded file.
// The route is more specific than the static "GET /" file server, so it wins
// for the exact path head.html links. It is PUBLIC (isPublicPath): the
// manifest is public metadata (name, icons, theme colour, display), and the
// browser fetches it as a subresource that carries no more credentials than
// the page did — on a hosted spoke an auth-gated answer is a 302 to the hub
// login, a cross-origin URL the dashboard CSP blocks, so the manifest never
// loaded at all.
//
// The remaining members (name, icons, colors) come from the static file, so
// they keep their existing branding pipeline (static/manifest.webmanifest,
// static_stray_branding_test.go).
func (s *Server) handleManifestWebmanifest(w http.ResponseWriter, r *http.Request) {
	raw, err := fs.ReadFile(staticFS, "static/manifest.webmanifest")
	if err != nil {
		jsonError(w, "manifest unavailable", http.StatusInternalServerError)
		return
	}
	var manifest map[string]any
	if err := json.Unmarshal(raw, &manifest); err != nil {
		jsonError(w, "manifest unreadable", http.StatusInternalServerError)
		return
	}
	display := config.PWADisplayBrowser
	if s.deps != nil && s.deps.Config != nil {
		display = config.PWADisplayOrDefault(s.deps.Config.Dashboard)
	}
	manifest["display"] = display
	out, err := json.Marshal(manifest)
	if err != nil {
		jsonError(w, "manifest unreadable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/manifest+json; charset=utf-8")
	// The display member can change with a config edit; a short revalidating
	// cache matches /api/theme.css's policy for a small derived asset.
	w.Header().Set("Cache-Control", "private, max-age=60, must-revalidate")
	_, _ = w.Write(out)
}
