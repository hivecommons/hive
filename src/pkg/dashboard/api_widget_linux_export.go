package dashboard

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/hivecommons/hive/pkg/dashboard/linuxwidget"
)

// GET /api/widget/export?target=kde|gnome (hivecommons/hive#23679): ready
// Linux desktop widgets. Owner-only like the macOS export, because the
// response carries key plaintext.
//
// Query:
//
//	target=kde|gnome   the desktop (KDE Plasma 6 or GNOME Shell 45+)
//	widgets=a,b|all    which of the seven widgets (default all)
//	skin=<ref>|follow  pin one skin (default follow the hive's current look)
//	name=<label>       key name prefix (default the desktop's name)
//	format=zip         one widget only: the installable archive itself
//
// Unlike the macOS export, it validates the whole request before creating
// anything, then creates one named Linux key per widget, so each installed
// widget can be revoked on its own and no other widget (Linux, macOS or
// iPhone) is disconnected. The JSON form carries, per widget, the package
// files as text (for the in-app copy viewer) and a single install command the
// owner pastes into a terminal; the dashboard never triggers a download.

// linuxWidgetExport is one exported widget.
type linuxWidgetExport struct {
	Widget         string             `json:"widget"`
	KeyID          string             `json:"keyId"`
	KeyName        string             `json:"keyName"`
	Token          string             `json:"token"`
	PackageName    string             `json:"packageName"`
	PackageID      string             `json:"packageId"`
	Files          []widgetExportFile `json:"files"`
	InstallCommand string             `json:"installCommand"`
}

// linuxTargetLabel is the desktop's display name, used in default key names.
func linuxTargetLabel(target string) string {
	if target == widgetTargetGNOME {
		return "GNOME"
	}
	return "KDE"
}

// linuxExportWidgets parses widgets=: a comma list or "all", de-duplicated,
// in the canonical order. Empty means all.
func linuxExportWidgets(raw string) ([]string, error) {
	all := linuxwidget.WidgetIDs()
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "all" {
		return all, nil
	}
	want := map[string]bool{}
	for _, name := range strings.Split(raw, ",") {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if name == "all" {
			return all, nil
		}
		if !slices.Contains(all, name) {
			return nil, fmt.Errorf("unknown widget %q (want one of %s, or all)", name, strings.Join(all, ", "))
		}
		want[name] = true
	}
	var out []string
	for _, id := range all {
		if want[id] {
			out = append(out, id)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("widgets selects no widget")
	}
	return out, nil
}

// handleLinuxWidgetExport is handleWidgetExport for target=kde|gnome. The
// caller has already checked the owner role.
func (s *Server) handleLinuxWidgetExport(w http.ResponseWriter, r *http.Request, target string) {
	q := r.URL.Query()
	// 1. Validate everything before creating any key.
	if !linuxwidget.Available(target) {
		jsonError(w, linuxTargetLabel(target)+" widgets are not available yet", http.StatusBadRequest)
		return
	}
	selected, err := linuxExportWidgets(q.Get("widgets"))
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	skinMode := strings.TrimSpace(q.Get("skin"))
	if skinMode == "" {
		skinMode = linuxwidget.SkinModeFollow
	}
	if skinMode != linuxwidget.SkinModeFollow {
		if _, _, err := s.resolveWidgetSkin(skinMode); err != nil {
			status := http.StatusBadRequest
			var unknown errUnknownSkin
			if errors.As(err, &unknown) {
				status = http.StatusNotFound
			}
			jsonError(w, err.Error(), status)
			return
		}
	}
	format := strings.TrimSpace(q.Get("format"))
	switch format {
	case "", "json":
	case "zip":
		if len(selected) != 1 {
			jsonError(w, "format=zip exports exactly one widget; name it in widgets=", http.StatusBadRequest)
			return
		}
	default:
		jsonError(w, "unknown format "+strconv.Quote(format)+" (want zip, or none for JSON)", http.StatusBadRequest)
		return
	}
	name := strings.TrimSpace(q.Get("name"))
	if utf8.RuneCountInString(name) > maxWidgetKeyNameRunes {
		jsonError(w, fmt.Sprintf("name is longer than %d characters", maxWidgetKeyNameRunes), http.StatusBadRequest)
		return
	}
	if strings.ContainsAny(name, "\r\n\t") {
		jsonError(w, "name must be one line", http.StatusBadRequest)
		return
	}
	if name == "" {
		name = linuxTargetLabel(target)
	}
	hiveURL := widgetHiveURL(r, "")

	// 2. Create one named key per widget, all or nothing.
	specs := make([]widgetKeySpec, 0, len(selected))
	for _, id := range selected {
		specs = append(specs, widgetKeySpec{Name: name + " · " + id, Target: target, Widget: id})
	}
	created, err := createWidgetKeys(specs, r.Header.Get("X-Hive-User"), time.Now())
	if errors.Is(err, errWidgetKeyCap) {
		have, _ := widgetKeyCount()
		jsonError(w, fmt.Sprintf("This hive already has %d of %d Linux widget keys; revoke an unused key first (Linux widgets in the dashboard, or DELETE /api/widget/keys/{id}).", have, maxWidgetKeys), http.StatusConflict)
		return
	}
	if err != nil {
		s.logger.Warn("linux widget export: key persist failed", "error", err)
		jsonError(w, "could not store the Linux widget keys", http.StatusInternalServerError)
		return
	}
	// A failure past this point would leave keys nobody holds; revoke them so
	// the key list stays exactly as it was.
	rollback := func() {
		for _, c := range created {
			_, _ = revokeWidgetKey(c.Record.ID)
		}
	}

	// 3. Render each package.
	out := make([]linuxWidgetExport, 0, len(created))
	var zipName string
	var zipBytes []byte
	for _, c := range created {
		pkg, err := linuxwidget.Render(linuxwidget.Config{
			Target:   target,
			Widget:   c.Record.Widget,
			HiveURL:  hiveURL,
			Key:      c.Token,
			SkinMode: skinMode,
		})
		if err != nil {
			rollback()
			jsonError(w, err.Error(), http.StatusInternalServerError)
			return
		}
		archive, err := linuxwidget.Archive(pkg)
		if err != nil {
			rollback()
			jsonError(w, err.Error(), http.StatusInternalServerError)
			return
		}
		cmd, err := linuxwidget.InstallCommand(pkg, archive)
		if err != nil {
			rollback()
			jsonError(w, err.Error(), http.StatusInternalServerError)
			return
		}
		files := make([]widgetExportFile, 0, len(pkg.Files))
		for _, f := range pkg.Files {
			files = append(files, widgetExportFile{Name: pkg.Name + "/" + f.Name, Contents: f.Contents})
		}
		out = append(out, linuxWidgetExport{
			Widget:         c.Record.Widget,
			KeyID:          c.Record.ID,
			KeyName:        c.Record.Name,
			Token:          c.Token,
			PackageName:    pkg.Name,
			PackageID:      pkg.ID,
			Files:          files,
			InstallCommand: cmd,
		})
		zipName = pkg.Name + pkg.Extension()
		zipBytes = archive
	}

	// 4. Audit each creation.
	for _, c := range created {
		s.auditFromRequest(r, "widget_key_export", target+":"+c.Record.Widget+":"+c.Record.ID, "")
	}

	// 5. Respond.
	w.Header().Set("Cache-Control", "no-store")
	if format == "zip" {
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", `attachment; filename="`+zipName+`"`)
		w.Header().Set("Content-Length", strconv.Itoa(len(zipBytes)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(zipBytes)
		return
	}
	used, _ := widgetKeyCount()
	jsonResponse(w, map[string]any{
		"ok":       true,
		"target":   target,
		"hiveUrl":  hiveURL,
		"skin":     skinMode,
		"widgets":  out,
		"keysUsed": used,
		"keysMax":  maxWidgetKeys,
	})
}
