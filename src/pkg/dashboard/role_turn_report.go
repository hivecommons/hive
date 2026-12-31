package dashboard

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

// POST /api/contribute/role-turn: a Clanker-run role reporting a turn's
// start and finish (hivecommons/hive#26195), split out of role_cadence.go
// when the visit recording below grew the handler past that file's
// line-count ratchet baseline. The cadence machinery the reports feed stays
// in role_cadence.go; this file is the report boundary — decode, gate,
// record, answer.
//
// The report is also where the producer rotation flag learns its evidence
// (hivecommons/hive#28769): a producer-class role's report names the
// repositories its turn touched — the focus repository and the owner/repo of
// every issue and pull request it opened — and noteProducerVisits records
// them as the repository's last producer visit, so the dashboard can flag a
// managed repository no producer has visited within its expected rotation.

// roleTurnReportRequest is POST /api/contribute/role-turn.
type roleTurnReportRequest struct {
	Role           string `json:"role"`
	TurnID         string `json:"turn_id"`
	Phase          string `json:"phase"`
	Status         string `json:"status"`
	IssuesFiled    int    `json:"issues_filed"`
	IssuesVerified int    `json:"issues_verified"`
	// Instance names the worker that runs the turn, for the roster. Optional
	// and display only; a name outside the presence alphabet is ignored.
	Instance string `json:"instance"`
	// Repo is the repository the turn focuses on; Issues and Pulls name what
	// it opened, as owner/repo#number. Optional, dropped when malformed:
	// shown on the roster, and — for a producer-class role — recorded as the
	// repository's last producer visit (#28769).
	Repo   string   `json:"repo"`
	Issues []string `json:"issues"`
	Pulls  []string `json:"pulls"`
}

// roleTurnReportResponse is the answer to a turn report.
type roleTurnReportResponse struct {
	OK bool `json:"ok"`
	// Recorded is false when the report named a turn that is no longer the
	// role's current one; nothing was changed.
	Recorded bool          `json:"recorded"`
	Role     string        `json:"role"`
	Phase    string        `json:"phase"`
	Refusal  string        `json:"refusal,omitempty"`
	Reason   string        `json:"reason,omitempty"`
	Turn     *roleTurnView `json:"turn,omitempty"`
}

// clampRoleTurnIssues bounds a reported issue count.
func clampRoleTurnIssues(n int) int {
	if n < 0 {
		return 0
	}
	if n > roleTurnMaxIssues {
		return roleTurnMaxIssues
	}
	return n
}

// handleContributeRoleTurn serves POST /api/contribute/role-turn: a worker
// reporting that a turn of its role started or finished, and how many issues
// it filed. It applies the same identity and grant gate as producer-allowed.
// The report is accounting: it never grants a turn, and a hive that never
// receives one still paces the role from the moment it allowed the turn.
func (s *Server) handleContributeRoleTurn(w http.ResponseWriter, r *http.Request) {
	var req roleTurnReportRequest
	r.Body = http.MaxBytesReader(w, r.Body, roleTurnReportMaxBodyBytes)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, "invalid role-turn JSON: "+err.Error(), http.StatusBadRequest)
		return
	}
	rawRole := normalizeAgentRole(req.Role)
	role := rawRole
	if role != "" {
		role = s.sanitizeClankerRole(rawRole)
	}
	phase := strings.ToLower(strings.TrimSpace(req.Phase))
	resp := roleTurnReportResponse{Role: role, Phase: phase}
	username := s.resolveVerifiedContributorIdentity(r)
	if username == "" {
		resp.Refusal = "identity_unknown"
		resp.Reason = "caller identity unknown: sign in or present a GitHub token; refusing"
		writeJSONStatus(w, http.StatusUnauthorized, resp)
		return
	}
	if role == "" || role != rawRole {
		resp.Refusal = taskUnavailableRoleNotPermitted
		resp.Reason = "unknown agent role: refusing"
		writeJSONStatus(w, http.StatusForbidden, resp)
		return
	}
	if allowed, reason, _ := s.localClankerGate(username, role); !allowed {
		resp.Refusal = taskUnavailableRoleNotPermitted
		resp.Reason = reason
		writeJSONStatus(w, http.StatusForbidden, resp)
		return
	}
	now := time.Now().UTC()
	turnID := strings.TrimSpace(req.TurnID)
	detail := roleTurnDetail{Instance: req.Instance, Repo: req.Repo, Issues: req.Issues, Pulls: req.Pulls}
	switch phase {
	case roleTurnPhaseStarted:
		rec := s.roleTurns().reportStarted(role, turnID, roleTurnTransportOneShot, username, now)
		s.roleTurns().noteDetail(role, rec.TurnID, detail)
		s.noteProducerVisits(role, username, rec.TurnID, detail, now)
		rec, _ = s.roleTurns().get(role)
		resp.OK, resp.Recorded, resp.Turn = true, true, roleTurnViewOf(rec)
	case roleTurnPhaseFinished:
		status := strings.TrimSpace(req.Status)
		if len(status) > roleTurnMaxStatusLen {
			status = status[:roleTurnMaxStatusLen]
		}
		s.roleTurns().noteDetail(role, turnID, detail)
		rec, recorded := s.roleTurns().reportFinished(role, turnID, status, clampRoleTurnIssues(req.IssuesFiled), clampRoleTurnIssues(req.IssuesVerified), now)
		resp.OK, resp.Recorded = true, recorded
		if recorded {
			s.noteProducerVisits(role, username, rec.TurnID, detail, now)
			resp.Turn = roleTurnViewOf(rec)
		} else {
			resp.Reason = "turn " + turnID + " is not the current turn of role " + role + ": nothing was changed"
		}
	default:
		resp.Reason = "phase must be \"" + roleTurnPhaseStarted + "\" or \"" + roleTurnPhaseFinished + "\""
		writeJSONStatus(w, http.StatusBadRequest, resp)
		return
	}
	jsonResponse(w, resp)
}
