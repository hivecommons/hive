package dashboard

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"
)

// stars is the server's per-user star store, opened on first use.
func (s *Server) stars() *starStore {
	s.starsOnce.Do(func() {
		if s.starStoreInst == nil {
			s.starStoreInst = newStarStore(dashboardStarsPath)
		}
	})
	return s.starStoreInst
}

// GET /api/stars → {"stars": [...]} for the signed-in user.
func (s *Server) handleStarsList(w http.ResponseWriter, r *http.Request) {
	user, role := s.npsActor(r)
	if user == "" {
		jsonError(w, "sign in to use stars", http.StatusUnauthorized)
		return
	}
	s.stars().NoteRole(user, role, time.Now())
	jsonResponse(w, map[string]any{"stars": s.stars().List(user)})
}

// PUT /api/stars {"key":"owner/repo#N","starred":true} → {"stars": [...]}.
func (s *Server) handleStarsSet(w http.ResponseWriter, r *http.Request) {
	user, role := s.npsActor(r)
	if user == "" {
		jsonError(w, "sign in to use stars", http.StatusUnauthorized)
		return
	}
	s.stars().NoteRole(user, role, time.Now())
	var body struct {
		Key     string `json:"key"`
		Starred bool   `json:"starred"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
		jsonError(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	key := normalizeStarKey(body.Key)
	if key == "" {
		jsonError(w, "key must look like owner/repo#123", http.StatusBadRequest)
		return
	}
	list, err := s.stars().Set(user, key, body.Starred)
	if errors.Is(err, errStarLimit) {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err != nil {
		jsonError(w, "could not save stars", http.StatusInternalServerError)
		return
	}
	jsonResponse(w, map[string]any{"stars": list})
}
