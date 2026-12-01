package dashboard

import (
	"net/http"
	"time"
)

const (
	// SessionTaintStatusDisabled is the status GET /api/session-taint
	// reports when `session_taint.enabled` is off (no observer is running).
	SessionTaintStatusDisabled = "disabled"
	// SessionTaintStatusObserve is the status while the observe-only
	// recorder runs. Nothing is held or denied in this mode.
	SessionTaintStatusObserve = "observe"
)

// SessionTaintView is the GET /api/session-taint response: the observe-only
// session taint store (crux/sessiontaint, #18987 phase 1) as ids, label kinds
// and timestamps. It never carries a credential, a body or file content; the
// store holds none. cmd/hive fills it so this package does not import the
// Crux module.
type SessionTaintView struct {
	// Enabled is false, and Status is "disabled", when session_taint is off.
	Enabled bool   `json:"enabled"`
	Status  string `json:"status"`
	// Sessions lists every session the store holds, most recently touched
	// first.
	Sessions []SessionTaintSession `json:"sessions"`
	// Recent is the bounded ring of recent would-act decisions, oldest first.
	Recent []SessionTaintDecision `json:"recent"`
	// WouldAct counts would-act findings per rule id, every request counted.
	WouldAct map[string]uint64 `json:"would_act"`
	// Counters from the observer, for judging the false-positive budget.
	SinksObserved   uint64 `json:"sinks_observed"`
	SinksClean      uint64 `json:"sinks_clean"`
	SessionsEvicted uint64 `json:"sessions_evicted"`
	LabelsDropped   uint64 `json:"labels_dropped"`
}

// SessionTaintSession is one agent session and its labels.
type SessionTaintSession struct {
	Agent  string              `json:"agent"`
	Labels []SessionTaintLabel `json:"labels"`
}

// SessionTaintLabel is one label: its kind, origin id (a category name, an
// owner/repo or a host, never a value), the source that set it and when.
type SessionTaintLabel struct {
	Kind      string    `json:"kind"`
	Origin    string    `json:"origin"`
	Source    string    `json:"source"`
	FirstSeen time.Time `json:"first_seen"`
}

// SessionTaintDecision is one recorded would-act decision. It names the rule,
// the sink and ids only.
type SessionTaintDecision struct {
	At       time.Time `json:"at"`
	Agent    string    `json:"agent"`
	Rule     string    `json:"rule"`
	Verdict  string    `json:"verdict"`
	Sink     string    `json:"sink"`
	DestRepo string    `json:"dest_repo"`
	Label    string    `json:"label"`
	Origin   string    `json:"origin"`
}

// SetSessionTaintView registers the cmd/hive-side provider for GET
// /api/session-taint. Called once at startup, before the HTTP server serves
// requests.
func (s *Server) SetSessionTaintView(fn func() SessionTaintView) {
	s.sessionTaintViewFn = fn
}

func (s *Server) registerSessionTaintRoutes() {
	s.mux.HandleFunc("GET /api/session-taint", s.handleSessionTaint)
}

// handleSessionTaint serves GET /api/session-taint. Read-only: there is no
// clear or release action in this phase. Owner only, because it names which
// agents were exposed to secret-shaped markers and where they wrote.
func (s *Server) handleSessionTaint(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	view := SessionTaintView{Status: SessionTaintStatusDisabled}
	if s.sessionTaintViewFn != nil {
		if v := s.sessionTaintViewFn(); v.Enabled {
			view = v
			view.Status = SessionTaintStatusObserve
		}
	}
	// Empty lists, never null, so clients can iterate without a nil check.
	if view.Sessions == nil {
		view.Sessions = []SessionTaintSession{}
	}
	if view.Recent == nil {
		view.Recent = []SessionTaintDecision{}
	}
	if view.WouldAct == nil {
		view.WouldAct = map[string]uint64{}
	}
	jsonResponse(w, view)
}
