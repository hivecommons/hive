package dashboard

import (
	"net/http"
	"strings"
)

// Linux widget key management (hivecommons/hive#23679). Owner-only list and
// revoke; keys are created only by the Linux widget export, which is the one
// response that ever carries a key's plaintext. Neither route is on the
// hosted hub's allowlist: like /api/widget/token they need a browser session.

// widgetKeyView is the listed form of a key: no hash, no value.
type widgetKeyView struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Target     string `json:"target"`
	Widget     string `json:"widget"`
	CreatedAt  string `json:"createdAt"`
	CreatedBy  string `json:"createdBy,omitempty"`
	LastUsedAt string `json:"lastUsedAt,omitempty"`
}

func widgetKeyViewOf(rec widgetKeyRecord) widgetKeyView {
	return widgetKeyView{
		ID:         rec.ID,
		Name:       rec.Name,
		Target:     rec.Target,
		Widget:     rec.Widget,
		CreatedAt:  rec.CreatedAt,
		CreatedBy:  rec.CreatedBy,
		LastUsedAt: rec.LastUsedAt,
	}
}

// handleWidgetKeysList serves GET /api/widget/keys: every Linux widget key
// with its name, target, widget, creation and last-use time.
func (s *Server) handleWidgetKeysList(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	recs, err := listWidgetKeys()
	if err != nil {
		s.logger.Warn("widget keys: read failed", "error", err)
		jsonError(w, "could not read the Linux widget keys", http.StatusInternalServerError)
		return
	}
	keys := make([]widgetKeyView, 0, len(recs))
	for _, rec := range recs {
		keys = append(keys, widgetKeyViewOf(rec))
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonResponse(w, map[string]any{"ok": true, "max": maxWidgetKeys, "keys": keys})
}

// handleWidgetKeyRevoke serves DELETE /api/widget/keys/{id}: it revokes one
// Linux widget key. Only the widgets using that key stop; every other Linux
// key and the macOS/iPhone widget token keep working.
func (s *Server) handleWidgetKeyRevoke(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		jsonError(w, "missing widget key id", http.StatusBadRequest)
		return
	}
	removed, err := revokeWidgetKey(id)
	if err != nil {
		s.logger.Warn("widget keys: revoke failed", "error", err)
		jsonError(w, "could not revoke the Linux widget key", http.StatusInternalServerError)
		return
	}
	if removed {
		s.auditFromRequest(r, "widget_key_revoke", id, "")
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonResponse(w, map[string]any{"ok": true, "revoked": removed})
}
