package dashboard

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/governor"
)

// Audit actions for the timed boost. Start and stop are sensitive because a
// boost spends tokens at the continuous rate; an expiry is not an operator
// action.
const (
	auditGovernorBoostStarted = "governor_boost_started"
	auditGovernorBoostStopped = "governor_boost_stopped"
	auditGovernorBoostExpired = "governor_boost_expired"
)

func (s *Server) registerGovernorBoostRoutes() {
	s.mux.HandleFunc("GET /api/governor/boost", s.handleGovernorBoostGet)
	s.mux.HandleFunc("POST /api/governor/boost", s.handleGovernorBoostStart)
	s.mux.HandleFunc("DELETE /api/governor/boost", s.handleGovernorBoostStop)
	// The Flow panel's targets (api_flow_balance.go).
	s.mux.HandleFunc("PUT /api/config/governor/flow-balance", s.handleFlowBalanceSettingsPut)
}

// governorBoostPayload is the boost state the API reports. Active is false,
// and the other fields are omitted, when no boost is running.
type governorBoostPayload struct {
	Active       bool     `json:"active"`
	StartedAt    string   `json:"startedAt,omitempty"`
	ExpiresAt    string   `json:"expiresAt,omitempty"`
	StartedBy    string   `json:"startedBy,omitempty"`
	Agents       []string `json:"agents,omitempty"`
	AutoscaleMax bool     `json:"autoscaleMax,omitempty"`
	IssuesTaken  int      `json:"issuesTaken"`
	QueueIssues  int      `json:"queueIssues"`
}

func governorBoostPayloadFrom(state governor.State) governorBoostPayload {
	p := governorBoostPayload{QueueIssues: state.QueueIssues}
	if b := state.Boost; b != nil {
		p.Active = true
		p.StartedAt = b.StartedAt.UTC().Format(time.RFC3339)
		p.ExpiresAt = b.ExpiresAt.UTC().Format(time.RFC3339)
		p.StartedBy = b.StartedBy
		p.Agents = b.Agents
		p.AutoscaleMax = b.AutoscaleMax
		p.IssuesTaken = b.IssuesTaken
	}
	return p
}

// requireBoostGovernor is the owner gate plus the governor lookup shared by
// the three boost handlers.
func (s *Server) requireBoostGovernor(w http.ResponseWriter, r *http.Request) *governor.Governor {
	if !requireOwnerRole(w, r) {
		return nil
	}
	if s.deps == nil || s.deps.Governor == nil {
		jsonError(w, "governor unavailable", http.StatusServiceUnavailable)
		return nil
	}
	return s.deps.Governor
}

// handleGovernorBoostGet reports the running boost: its end time and the
// issues taken so far. Owner only.
func (s *Server) handleGovernorBoostGet(w http.ResponseWriter, r *http.Request) {
	gov := s.requireBoostGovernor(w, r)
	if gov == nil {
		return
	}
	jsonResponse(w, governorBoostPayloadFrom(gov.GetState()))
}

// handleGovernorBoostStart starts or replaces the boost. Owner only.
// Body: {"duration":"2h","agents":["scanner"],"autoscaleMax":false}. An empty
// duration is the 24h default; agents default to every scanner-role agent.
// The audit entry is written by the governor's boost observer (see
// AuditBoostEvent), so a start from any caller is recorded the same way.
func (s *Server) handleGovernorBoostStart(w http.ResponseWriter, r *http.Request) {
	gov := s.requireBoostGovernor(w, r)
	if gov == nil {
		return
	}
	var body struct {
		Duration     string   `json:"duration"`
		Agents       []string `json:"agents"`
		AutoscaleMax bool     `json:"autoscaleMax"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}
	var duration time.Duration
	if d := strings.TrimSpace(body.Duration); d != "" {
		parsed, err := time.ParseDuration(d)
		if err != nil {
			jsonError(w, "duration must be a duration like 2h", http.StatusBadRequest)
			return
		}
		duration = parsed
	}
	if _, err := gov.StartBoost(duration, body.Agents, body.AutoscaleMax, requestUser(r)); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	jsonResponse(w, governorBoostPayloadFrom(gov.GetState()))
}

// handleGovernorBoostStop ends the running boost. Owner only. Stopping when
// nothing is boosted is not an error: the response says active=false.
func (s *Server) handleGovernorBoostStop(w http.ResponseWriter, r *http.Request) {
	gov := s.requireBoostGovernor(w, r)
	if gov == nil {
		return
	}
	gov.StopBoost(requestUser(r))
	jsonResponse(w, governorBoostPayloadFrom(gov.GetState()))
}

// AuditBoostEvent writes one boost change to the audit log. Install it from
// the governor's boost observer. A start or operator stop is attributed to
// the identity that asked; an expiry or automatic stop is attributed to
// "system", with the identity that started the boost in the detail.
func (s *Server) AuditBoostEvent(ev governor.BoostEvent) {
	if s == nil || s.audit == nil {
		return
	}
	user, action, reason := "system", auditGovernorBoostStopped, string(ev.Kind)
	switch ev.Kind {
	case governor.BoostEventStarted:
		action, reason = auditGovernorBoostStarted, ""
		user = ev.By
	case governor.BoostEventStopped:
		reason = "operator"
		user = ev.By
	case governor.BoostEventExpired:
		action = auditGovernorBoostExpired
	}
	if user == "" {
		user = "system"
	}
	agents := "scanner roles"
	if len(ev.Boost.Agents) > 0 {
		agents = strings.Join(ev.Boost.Agents, "+")
	}
	kv := []string{
		"started_by", ev.Boost.StartedBy,
		"started_at", ev.Boost.StartedAt.UTC().Format(time.RFC3339),
		"expires_at", ev.Boost.ExpiresAt.UTC().Format(time.RFC3339),
		"agents", agents,
		"autoscale_max", strconv.FormatBool(ev.Boost.AutoscaleMax),
	}
	if reason != "" {
		kv = append(kv, "reason", reason)
	}
	if !ev.Active() {
		kv = append(kv, "issues_taken", strconv.Itoa(ev.Boost.IssuesTaken))
	}
	s.audit.Log(user, action, auditDetail(kv...), "")
}
