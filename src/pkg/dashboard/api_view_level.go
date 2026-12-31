package dashboard

import (
	"encoding/json"
	"net/http"
	"slices"
)

// maxViewLevelBody bounds the PUT /api/experience/tier body.
const maxViewLevelBody = 1024

func (s *Server) viewLevels() *viewLevelStore {
	s.viewLevelsOnce.Do(func() {
		if s.viewLevelStoreInst == nil {
			s.viewLevelStoreInst = newViewLevelStore(dashboardViewLevelsPath)
		}
	})
	return s.viewLevelStoreInst
}

// GET /api/experience/tier → {"account": bool, "tier": "beginner" |
// "intermediate" | "advanced" | ""}. An empty tier means the account never
// chose one. account is false on a hive without sign-in: there is nobody to
// keep the choice for, and it stays in the browser.
func (s *Server) handleViewLevelGet(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	user, _ := s.npsActor(r)
	if user == "" {
		jsonResponse(w, map[string]any{"account": false, "tier": ""})
		return
	}
	tier, err := s.viewLevels().Get(user)
	if err != nil {
		jsonError(w, "saved view level cannot be read right now", http.StatusServiceUnavailable)
		return
	}
	jsonResponse(w, map[string]any{"account": true, "tier": tier})
}

// PUT /api/experience/tier {"tier":"advanced"} saves the signed-in account's
// own choice. It is presentation only and never changes a permission, so a
// read-only viewer may set theirs too (roleEnforcement).
func (s *Server) handleViewLevelPut(w http.ResponseWriter, r *http.Request) {
	user, _ := s.npsActor(r)
	if user == "" {
		jsonError(w, "sign in to keep a view level", http.StatusUnauthorized)
		return
	}
	var body struct {
		Tier string `json:"tier"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxViewLevelBody)).Decode(&body); err != nil {
		jsonError(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	if !slices.Contains(experienceTiers, body.Tier) {
		jsonError(w, "tier must be beginner, intermediate or advanced", http.StatusBadRequest)
		return
	}
	if err := s.viewLevels().Set(user, body.Tier); err != nil {
		jsonError(w, "could not save the view level", http.StatusInternalServerError)
		return
	}
	jsonResponse(w, map[string]any{"account": true, "tier": body.Tier})
}
