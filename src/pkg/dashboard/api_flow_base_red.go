package dashboard

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// The Flow panel's Start a fix button (hivecommons/hive#28743). When the
// sentence says the base branch is failing its checks, the one button beside
// it files or reuses the `[shared-ci]` tracking issue for the checks that
// fail on the base and kicks the agent the issue is routed to
// (ghpkg.SharedCIIssueLane). It never reverts or merges anything, and it is
// the owner's: filing an issue in a repository and kicking an agent are both
// writes a read-only contributor may not make.

// flowBaseRedFixIssue is one check's outcome in the button's answer.
type flowBaseRedFixIssue struct {
	Check  string `json:"check"`
	Issue  int    `json:"issue,omitempty"`
	URL    string `json:"issue_url,omitempty"`
	Action string `json:"action"`
	Note   string `json:"note,omitempty"`
}

// handleFlowBaseRedStartFix is POST /api/stage-tracker/flow/base-red/start-fix.
// The cluster it files is read from the same board the sentence is, so the
// button never files for a base the sentence does not name. A second click
// reuses the tracker the first filed: the filing path is the sweep's own,
// which never duplicates an open incident.
func (s *Server) handleFlowBaseRedStartFix(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	if s.deps == nil || s.deps.Config == nil {
		jsonError(w, "the hive's configuration is unavailable", http.StatusServiceUnavailable)
		return
	}
	if !s.deps.Config.SharedCIIssues.IsEnabled() {
		jsonError(w, "filing [shared-ci] tracking issues is switched off (shared_ci_issues.enabled: false)", http.StatusConflict)
		return
	}
	if s.deps.GHClient == nil {
		jsonError(w, "the forge is not connected", http.StatusServiceUnavailable)
		return
	}
	s.statusMu.RLock()
	status := s.status
	s.statusMu.RUnlock()
	board := readFlowBaseRedBoard(s.deps, s.deps.Config, status, time.Now().UTC())
	if board == nil || board.detail == nil || len(board.clusters) == 0 {
		jsonError(w, "the base branch is not failing its checks", http.StatusConflict)
		return
	}
	var issues []flowBaseRedFixIssue
	failed := 0
	for i, check := range board.detail.Checks {
		if i >= ghpkg.DefaultSharedCIIssueMaxWrites {
			break
		}
		// BaseRedRunRead carries what the board read: a tracker may say the
		// base branch is red only for a check a run on the base was read red
		// for (hivecommons/hive#29016), so an inferred one keeps the weaker
		// body the sweep's own trackers use.
		cl := ghpkg.SharedCICluster{Repo: board.detail.Repo, Check: check, BaseRed: true, BaseRedRunRead: board.runRead[check], PRs: board.clusters[check]}
		res, err := s.deps.GHClient.EnsureSharedCIIssue(r.Context(), cl)
		if err != nil {
			failed++
			s.deps.Logger.Warn("flow base-red start-fix: the tracking issue could not be filed", "repo", board.detail.Repo, "check", check, "error", err)
			issues = append(issues, flowBaseRedFixIssue{Check: check, Action: "not-filed", Note: "the forge could not be asked"})
			continue
		}
		issues = append(issues, flowBaseRedFixIssue{Check: check, Issue: res.Issue, URL: res.URL, Action: res.Action, Note: res.Note})
	}
	if failed > 0 && failed == len(issues) {
		jsonError(w, "the tracking issue could not be filed; the hive's log says why", http.StatusBadGateway)
		return
	}
	agent, kicked, kickNote := s.kickFlowBaseRedAgent(r)
	s.auditFromRequest(r, "flow_base_red_start_fix", auditDetail("repo", board.detail.Repo, "checks", strings.Join(board.detail.Checks, ","), "agent", agent, "kicked", strconv.FormatBool(kicked)), agent)
	s.refreshAfterMutation()
	line := flowBaseRedStartFixLine(issues, agent, kicked, kickNote)
	jsonStatusResponse(w, http.StatusOK, map[string]interface{}{
		"ok": true, "repo": board.detail.Repo, "issues": issues, "agent": agent, "kicked": kicked, "note": kickNote, "line": line,
	})
}

// kickFlowBaseRedAgent kicks the agent the tracking issue's lane is routed
// to, the same delivery the manual kick uses: the message is built from the
// governor's own snapshot of the queue, never typed by whoever clicked. A
// hive without such an agent, or before the first scan, files the issue all
// the same and says what it did not do.
func (s *Server) kickFlowBaseRedAgent(r *http.Request) (agent string, kicked bool, note string) {
	if s.deps == nil || s.deps.Config == nil {
		return "", false, "the hive's configuration is unavailable"
	}
	for name, ac := range s.deps.Config.Agents {
		if ac.ReplicaOf == "" && strings.EqualFold(name, ghpkg.SharedCIIssueLane) {
			agent = name
			break
		}
	}
	if agent == "" {
		return "", false, "no " + ghpkg.SharedCIIssueLane + " agent is configured, so the issue waits for its lane"
	}
	if s.deps.AgentMgr == nil {
		return agent, false, "the agent runtime is unavailable, so the issue waits for its lane"
	}
	kickUser := requestUser(r)
	deliver := func(msg string) bool {
		s.kickIntend(agent, kickTriggerDashboard, kickUser)
		started, err := s.deps.AgentMgr.SendKickAsync(agent, msg)
		s.kickRefusedOnError(agent, kickTriggerDashboard, kickUser, err)
		if started && err == nil {
			// The kick reaches the hive's own agent only; a Clanker that
			// runs the role takes its turn on its next ask (role_kick.go).
			s.noteClankerKick(agent)
			if s.deps.Governor != nil {
				s.deps.Governor.RecordKick(agent)
			}
		}
		return started && err == nil
	}
	if s.deps.Scheduler != nil && !s.deps.Scheduler.FirstScanDone() {
		s.deps.Scheduler.DeferKickUntilFirstScan(agent, func(msg string) {
			if deliver(msg) {
				s.deps.Logger.Info("audit: base-red fix kick delivered after the first scan", "agent", agent, "trigger", "flow-base-red")
			}
		})
		return agent, false, "the kick is queued until the hive has read the repositories once"
	}
	if s.deps.Scheduler == nil {
		return agent, false, "the scheduler is unavailable, so the agent was not kicked"
	}
	if deliver(s.deps.Scheduler.BuildAgentMessageFromLastActionable(agent)) {
		return agent, true, ""
	}
	return agent, false, "the kick was not delivered; the hive's log says why"
}

// flowBaseRedStartFixLine is the sentence the panel shows beside the button
// once it comes back.
func flowBaseRedStartFixLine(issues []flowBaseRedFixIssue, agent string, kicked bool, kickNote string) string {
	var b strings.Builder
	filed, reused := 0, 0
	for _, it := range issues {
		switch it.Action {
		case "filed":
			filed++
		case "reused", "updated":
			reused++
		}
	}
	switch {
	case filed > 0:
		b.WriteString("Tracking issue filed")
	case reused > 0:
		b.WriteString("Tracking issue already open")
	default:
		b.WriteString("No tracking issue filed")
	}
	if n := len(issues); n > 1 {
		b.WriteString(" for each of the checks")
	}
	if first := firstFlowBaseRedFixIssue(issues); first.Issue != 0 {
		b.WriteString(": #")
		b.WriteString(strconv.Itoa(first.Issue))
	}
	b.WriteString(".")
	if agent != "" {
		if kicked {
			b.WriteString(" " + agent + " was kicked.")
		} else if kickNote != "" {
			b.WriteString(" " + kickNote + ".")
		}
	} else if kickNote != "" {
		b.WriteString(" " + kickNote + ".")
	}
	return b.String()
}

func firstFlowBaseRedFixIssue(issues []flowBaseRedFixIssue) flowBaseRedFixIssue {
	for _, it := range issues {
		if it.Issue != 0 {
			return it
		}
	}
	return flowBaseRedFixIssue{}
}
