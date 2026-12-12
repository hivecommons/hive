package dashboard

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
)

// Diagnostic reads of Inception (spek) terminal sessions
// (hivecommons/hive#23425). Both wrap the dashboard's own session endpoints
// through the mux as the caller, so canViewSession still decides which
// sessions are listed or readable, and the existing endpoints are unchanged.

// handleDiagSessionsList wraps GET /api/sessions. The list is oldest first;
// the oldest sessions are dropped to fit the result cap.
func (s *Server) handleDiagSessionsList(w http.ResponseWriter, r *http.Request) {
	s.serveDiagJSON(w, r, "sessions_list", "/api/sessions", "response", nil,
		func(root, body any) []diagTrim {
			holder, ok := body.(map[string]any)
			if !ok {
				return nil
			}
			if t, ok := fitDiagList(root, holder, "sessions", false); ok {
				t.Field = "response.sessions"
				return []diagTrim{t}
			}
			return nil
		})
}

// handleDiagSessionLog wraps GET /api/sessions/{id}/log. The endpoint returns
// the scrollback and visible screen as lines; they are joined into one text
// and scrubbed and bounded like an agent's terminal log, with the session's
// status added.
func (s *Server) handleDiagSessionLog(w http.ResponseWriter, r *http.Request) {
	const read = "session_log"
	maxBytes, clamped, msg := diagMaxBytes(r)
	if msg != "" {
		jsonError(w, msg, http.StatusBadRequest)
		return
	}
	id := r.PathValue("id")
	query := url.Values{}
	if lines := r.URL.Query().Get("lines"); lines != "" {
		query.Set("lines", lines)
	}
	rec := s.diagInner(r, "/api/sessions/"+url.PathEscape(id)+"/log", query)
	if rec.Code != http.StatusOK {
		diagRefuse(w, read, rec.Code)
		return
	}
	var payload struct {
		Lines  []string `json:"lines"`
		Status string   `json:"status"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		jsonError(w, read+": the dashboard endpoint answered with unreadable JSON", http.StatusBadGateway)
		return
	}
	text := strings.Join(payload.Lines, "\n")
	diagWriteJSON(w, buildDiagTextMarked(read, "text/plain; charset=utf-8", []byte(text), maxBytes, clamped, s.diagSecrets(),
		func(res *diagTextResult) {
			res.Session = id
			res.SessionStatus = payload.Status
		}))
}
