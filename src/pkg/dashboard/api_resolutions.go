package dashboard

import (
	"errors"
	"net/http"

	"github.com/hivecommons/hive/pkg/knowledge"
)

// Failure-resolution memory API (#24455). A human records the fix for a
// failure, then a human approves it; only approved fixes reach a step prompt
// (see knowledge.ResolutionStore). Both mutations need the owner role.

// registerResolutionRoutes wires the resolution surface.
func (s *Server) registerResolutionRoutes() {
	s.mux.HandleFunc("GET /api/knowledge/resolutions", s.handleResolutionsList)
	s.mux.HandleFunc("POST /api/knowledge/resolutions", s.handleResolutionRecord)
	s.mux.HandleFunc("POST /api/knowledge/resolutions/{id}/approve", s.handleResolutionApprove)
}

type resolutionBody struct {
	Failure  string `json:"failure"`
	Fix      string `json:"fix"`
	Workflow string `json:"workflow"`
	Step     string `json:"step"`
}

func (s *Server) handleResolutionsList(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	list, err := knowledge.NewResolutionStore(knowledge.ResolutionsDir).List()
	if err != nil {
		jsonError(w, "cannot read resolutions: "+err.Error(), http.StatusInternalServerError)
		return
	}
	jsonResponse(w, map[string]any{"resolutions": list})
}

func (s *Server) handleResolutionRecord(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	var body resolutionBody
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}
	rec, err := knowledge.NewResolutionStore(knowledge.ResolutionsDir).
		Record(body.Failure, body.Fix, requestUser(r), body.Workflow, body.Step)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.auditFromRequest(r, "knowledge_resolution", auditDetail("action", "record", "id", rec.ID), "")
	jsonResponse(w, rec)
}

func (s *Server) handleResolutionApprove(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	rec, err := knowledge.NewResolutionStore(knowledge.ResolutionsDir).Approve(r.PathValue("id"), requestUser(r))
	if err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, knowledge.ErrResolutionNotFound) {
			code = http.StatusNotFound
		}
		jsonError(w, err.Error(), code)
		return
	}
	s.auditFromRequest(r, "knowledge_resolution", auditDetail("action", "approve", "id", rec.ID), "")
	jsonResponse(w, rec)
}
