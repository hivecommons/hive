package dashboard

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/dashboard/ubersichtwidget"
)

// GET/POST /api/widget/export (RFC #22969 S-51): a ready-to-install
// Übersicht widget with this hive's origin, a freshly minted read-only
// widget token and the skin choice baked in. Owner-only, because the
// response carries a widget token's plaintext (shown once, like the mint
// endpoint). The dashboard's own export dialog sends a POST (#28844):
// minting rotates the hive's single widget token, so it is a write, and the
// dialog asks before it fires. GET stays registered for API clients and the
// per-panel/pinned-skin spellings the exported widget's note advertises.
//
// Query:
//
//	skin=<ref>   pin one skin (default: follow the hive's current look)
//	panels=a,b   render only those panels (combined hive-status widget only)
//	per_panel=1  one widget file per panel instead of one combined widget
//	widget=<name>  export exactly one shipped widget (ubersichtwidget.Names():
//	             hive-status, activity, activity-detail, contributors, cost,
//	             customers, governor); absent keeps the combined/per-panel
//	             behaviour above. Cannot be combined with per_panel=1.
//
// target=kde|gnome (see api_widget_linux_export.go) also accepts widget=<name>,
// so `widget=cost` names one widget on every host.
//
// The response is JSON, not a file download: the dashboard renders binary
// and file exports through its in-app copy-based export viewer
// (hiveExportViewer), so the file contents travel as text the owner copies
// into ~/Library/Application Support/Übersicht/widgets/<name>.widget/.
type widgetExportFile struct {
	Name     string `json:"name"`
	Contents string `json:"contents"`
}

// handleWidgetExport mints a widget token and renders the widget file(s).
// Minting rotates any existing token (the same single-token model the
// iPhone widget dialog uses): the response says so, because rotating
// disconnects a previously exported widget until it is re-exported.
func (s *Server) handleWidgetExport(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	// Linux desktops (#23679) get named per-widget keys and installable
	// packages; no target, or ubersicht, keeps the macOS export below.
	if target := strings.TrimSpace(r.URL.Query().Get("target")); target != "" && target != widgetTargetUbersicht {
		if target != widgetTargetKDE && target != widgetTargetGNOME {
			jsonError(w, "unknown widget target "+target, http.StatusBadRequest)
			return
		}
		s.handleLinuxWidgetExport(w, r, target)
		return
	}
	hiveURL := widgetHiveURL(r, "")
	skinMode := strings.TrimSpace(r.URL.Query().Get("skin"))
	if skinMode == "" {
		skinMode = ubersichtwidget.SkinModeFollow
	}
	panelsParam := r.URL.Query().Get("panels")
	perPanel := r.URL.Query().Get("per_panel") == "1"
	widgetName := strings.TrimSpace(r.URL.Query().Get("widget"))

	// Validate the selection before minting: a rejected request must not
	// rotate the owner's existing widget token.
	if widgetName != "" {
		if !ubersichtwidget.Known(widgetName) {
			jsonError(w, fmt.Sprintf("unknown widget %q (want one of %s)", widgetName, strings.Join(ubersichtwidget.Names(), ", ")), http.StatusBadRequest)
			return
		}
		if perPanel {
			jsonError(w, "per_panel cannot be combined with widget; widget selects exactly one", http.StatusBadRequest)
			return
		}
		if widgetName != "hive-status" && strings.TrimSpace(panelsParam) != "" {
			jsonError(w, "panels applies to the combined hive-status widget only", http.StatusBadRequest)
			return
		}
	}
	panels, err := widgetPanelsForQuery(panelsParam)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}

	// The widget token is minted even when one exists: the plaintext is only
	// ever shown at mint time, so re-exporting is how a new copy gets it.
	rotated := false
	if rec, err := loadWidgetTokenRecord(); err == nil && rec != nil {
		rotated = true
	}
	user := r.Header.Get("X-Hive-User")
	token, rec, err := mintWidgetToken(user, time.Now())
	if err != nil {
		s.logger.Warn("widget export: token persist failed", "error", err)
		jsonError(w, "could not store the widget token", http.StatusInternalServerError)
		return
	}
	s.auditFromRequest(r, "widget_token_export", "", "")

	files := []widgetExportFile{}
	appendFile := func(name string, panels []string) bool {
		contents, err := ubersichtwidget.Render(ubersichtwidget.Config{
			HiveURL:     hiveURL,
			WidgetToken: token,
			SkinMode:    skinMode,
			Panels:      panels,
		})
		if err != nil {
			jsonError(w, err.Error(), http.StatusInternalServerError)
			return false
		}
		files = append(files, widgetExportFile{Name: name, Contents: contents})
		return true
	}
	switch {
	case widgetName != "" && widgetName != "hive-status":
		// A focused widget renders its own panel; panels= is refused above.
		contents, err := ubersichtwidget.RenderNamed(widgetName, ubersichtwidget.Config{
			HiveURL:     hiveURL,
			WidgetToken: token,
			SkinMode:    skinMode,
		})
		if err != nil {
			jsonError(w, err.Error(), http.StatusInternalServerError)
			return
		}
		files = append(files, widgetExportFile{
			Name:     widgetName + ".widget/" + widgetName + ".widget.jsx",
			Contents: contents,
		})
	case perPanel:
		for _, panel := range panels {
			if !appendFile("hive-"+panel+".widget/hive-"+panel+".widget.jsx", []string{panel}) {
				return
			}
		}
	default:
		if !appendFile("hive-status.widget/hive-status.widget.jsx", panels) {
			return
		}
	}

	w.Header().Set("Cache-Control", "no-store")
	jsonResponse(w, map[string]any{
		"ok":        true,
		"hiveUrl":   hiveURL,
		"token":     token,
		"rotated":   rotated,
		"skin":      skinMode,
		"files":     files,
		"createdAt": rec.CreatedAt,
	})
}
