package dashboard

import (
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux"
)

// Publish attempt receipts (hivecommons/hive#23691). A publish-request keeps
// running after its client disconnects (context.WithoutCancel): it pushes,
// files and links every issue and only then answers. When the response is
// lost on the way back (a gateway timeout, a dropped connection) the
// dashboard cannot tell from its own failed request whether anything was
// filed, so it sends a client-generated attempt id with the POST and, on a
// lost response, asks GET /api/sessions/{id}/publish-attempts/{attempt} for
// that attempt's outcome instead of reporting a failure or posting again.
//
// The hive records an attempt once the publish has passed its initial checks and
// holds the session's publish lock, so "unknown" means the hive never started
// it. Records live in memory: a publish runs inside the hive process, so a
// restart ends the publish and its record together.

const (
	// sessionPublishAttemptRunning is an attempt still pushing or filing;
	// the finished states are the audit outcomes published, partial and
	// failed.
	sessionPublishAttemptRunning = "running"
	// sessionPublishAttemptUnknown answers for an attempt the hive never
	// started (refused before it began, never received, or expired).
	sessionPublishAttemptUnknown = "unknown"
	// sessionPublishAttemptTTL is how long a finished attempt stays
	// readable, well past the dashboard's own wait for it.
	sessionPublishAttemptTTL = time.Hour
	// sessionPublishAttemptMaxFinished bounds the finished attempts kept;
	// the oldest are dropped first.
	sessionPublishAttemptMaxFinished = 256
)

// sessionPublishAttemptIDPattern is the shape of a client attempt id: the
// dashboard sends 32 hex digits; anything in this alphabet and length works.
var sessionPublishAttemptIDPattern = regexp.MustCompile(`^[A-Za-z0-9-]{8,64}$`)

// sessionPublishAttempt is what the hive knows of one attempt.
type sessionPublishAttempt struct {
	// State is running, published, partial, failed or unknown.
	State string `json:"state"`
	// Publish is what the attempt filed (partial results included) once it
	// finished.
	Publish *sessionPublishResult `json:"publish,omitempty"`
	// Error is why a partial or failed attempt stopped.
	Error string `json:"error,omitempty"`
	// WorkflowConfirmation lets a caller recover a refused push's file list.
	WorkflowConfirmation *crux.UserSessionWorkflowConfirmation `json:"workflow_confirmation,omitempty"`
	finished             time.Time
}

func validSessionPublishAttemptID(id string) bool {
	return sessionPublishAttemptIDPattern.MatchString(id)
}

func sessionPublishAttemptKey(sessionID, attempt string) string {
	return sessionID + "/" + attempt
}

// startSessionPublishAttempt records attempt as running for sessionID; false
// when that attempt id was already used, so one attempt never files twice.
func (s *Server) startSessionPublishAttempt(sessionID, attempt string) bool {
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()
	key := sessionPublishAttemptKey(sessionID, attempt)
	if _, used := s.sessionPublishAttempts[key]; used {
		return false
	}
	if s.sessionPublishAttempts == nil {
		s.sessionPublishAttempts = map[string]*sessionPublishAttempt{}
	}
	s.pruneSessionPublishAttemptsLocked(time.Now())
	s.sessionPublishAttempts[key] = &sessionPublishAttempt{State: sessionPublishAttemptRunning}
	return true
}

// finishSessionPublishAttempt records how attempt ended.
func (s *Server) finishSessionPublishAttempt(sessionID, attempt string, res sessionPublishResult, err error) {
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()
	a, ok := s.sessionPublishAttempts[sessionPublishAttemptKey(sessionID, attempt)]
	if !ok {
		return
	}
	a.State = sessionPublishOutcome(res, err)
	a.Publish = &res
	if err != nil {
		_, a.Error, a.WorkflowConfirmation = sessionPublishErrorStatus(err)
	}
	a.finished = time.Now()
}

// sessionPublishAttemptOf returns a copy of the attempt's record, State
// unknown when the hive has none.
func (s *Server) sessionPublishAttemptOf(sessionID, attempt string) sessionPublishAttempt {
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()
	a, ok := s.sessionPublishAttempts[sessionPublishAttemptKey(sessionID, attempt)]
	if !ok || (!a.finished.IsZero() && time.Since(a.finished) > sessionPublishAttemptTTL) {
		return sessionPublishAttempt{State: sessionPublishAttemptUnknown}
	}
	return *a
}

// pruneSessionPublishAttemptsLocked drops finished attempts past the TTL,
// then the oldest finished ones over the cap. Running attempts are never
// dropped: there is at most one per session. Caller holds sessionsMu.
func (s *Server) pruneSessionPublishAttemptsLocked(now time.Time) {
	var finished []string
	for key, a := range s.sessionPublishAttempts {
		if a.finished.IsZero() {
			continue
		}
		if now.Sub(a.finished) > sessionPublishAttemptTTL {
			delete(s.sessionPublishAttempts, key)
			continue
		}
		finished = append(finished, key)
	}
	for len(finished) >= sessionPublishAttemptMaxFinished {
		oldest := 0
		for i, key := range finished {
			if s.sessionPublishAttempts[key].finished.Before(s.sessionPublishAttempts[finished[oldest]].finished) {
				oldest = i
			}
		}
		delete(s.sessionPublishAttempts, finished[oldest])
		finished = append(finished[:oldest], finished[oldest+1:]...)
	}
}

// handleSessionPublishAttempt is
// GET /api/sessions/{id}/publish-attempts/{attempt}: the outcome of one
// publish-request attempt, behind the same boundary as listing the session's
// requests. It files and pushes nothing. An attempt the hive never started
// answers 200 with state "unknown", not 404, so a client can tell it from a
// route the hive does not have.
func (s *Server) handleSessionPublishAttempt(w http.ResponseWriter, r *http.Request) {
	_, _, rec, _, _, ok := s.sessionPublishTarget(w, r, "reading a publish attempt", "only the session's creator may read its publish attempts", false)
	if !ok {
		return
	}
	attempt := strings.TrimSpace(r.PathValue("attempt"))
	if !validSessionPublishAttemptID(attempt) {
		jsonError(w, "invalid publish attempt id", http.StatusBadRequest)
		return
	}
	jsonStatusResponse(w, http.StatusOK, map[string]any{"ok": true, "attempt": s.sessionPublishAttemptOf(rec.ID, attempt)})
}
