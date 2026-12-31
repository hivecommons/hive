package viewlevel

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
)

// maxBody bounds the PUT /api/experience/tier body.
const maxBody = 1024

// HandleGet answers GET /api/experience/tier with {"account": bool, "tier":
// "beginner" | "intermediate" | "advanced" | ""}. An empty tier means the
// account never chose one. account is false on a hive without sign-in: there
// is nobody to keep the choice for, and it stays in the browser.
//
// actor resolves the signed-in account of the request, "" when there is
// none; server.go passes the npsActor reader so no Server method is needed
// here.
func HandleGet(actor func(*http.Request) string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		user := actor(r)
		if user == "" {
			writeJSON(w, map[string]any{"account": false, "tier": ""})
			return
		}
		tier, err := Default().Get(user)
		if err != nil {
			writeError(w, "saved view level cannot be read right now", http.StatusServiceUnavailable)
			return
		}
		writeJSON(w, map[string]any{"account": true, "tier": tier})
	}
}

// HandlePut answers PUT /api/experience/tier {"tier":"advanced"}, saving the
// signed-in account's own choice. It is presentation only and never changes
// a permission, so a read-only viewer may set theirs too (roleEnforcement).
// tiers is the accepted vocabulary, the dashboard's experienceTiers.
func HandlePut(actor func(*http.Request) string, tiers []string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user := actor(r)
		if user == "" {
			writeError(w, "sign in to keep a view level", http.StatusUnauthorized)
			return
		}
		var body struct {
			Tier string `json:"tier"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&body); err != nil {
			writeError(w, "invalid JSON body", http.StatusBadRequest)
			return
		}
		if !slices.Contains(tiers, body.Tier) {
			writeError(w, "tier must be beginner, intermediate or advanced", http.StatusBadRequest)
			return
		}
		if err := Default().Set(user, body.Tier); err != nil {
			writeError(w, "could not save the view level", http.StatusInternalServerError)
			return
		}
		writeJSON(w, map[string]any{"account": true, "tier": body.Tier})
	}
}

// writeJSON and writeError mirror the dashboard package's jsonResponse and
// jsonError: the same content type and {"ok":false,"error":...} error shape
// clients parse.
func writeJSON(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(data); err != nil {
		slog.Warn("viewlevel: encode failed", "error", err)
	}
}

func writeError(w http.ResponseWriter, msg string, code int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	if err := json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": msg}); err != nil {
		slog.Warn("viewlevel: encode failed", "error", err)
	}
}
