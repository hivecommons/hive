package tui

import (
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/tui/client"
	"github.com/hivecommons/hive/pkg/tui/panes"
)

// sseAgentStateRunning is the one agent.ProcessState value that means the
// process is up ("running"; the only other is "stopped").
const sseAgentStateRunning = "running"

// liveAgentState derives what the Agents pane shows for one agent from the
// status payload.
//
// The state word follows the web dashboard's agent card so the terminal and
// the browser never disagree about the same agent: the precedence is
// agent-detail.js stateLabel, with the card's out-of-quota and starting states
// (agent-cards.js) and its BLOCKED treatment of a live agent. Where the web
// word does not fit the pane's column, Label is shortened and Detail carries
// the web's full text.
//
// mode is the governor's current mode, for the "no cadence" detail.
func liveAgentState(a client.AgentLive, mode string) panes.AgentState {
	onDemand := a.OnDemand
	paused := a.Paused && !onDemand
	heldByMode := (a.OffByCadence || a.UnscheduledInMode) && !paused && !onDemand
	starting := a.Starting && a.State != sseAgentStateRunning && !paused && !heldByMode
	down := agentSessionDown(a) && !paused && !heldByMode && !onDemand && !starting
	needsLogin := a.NeedsLogin || (down && a.AuthKnown && !a.AuthAvailable)
	disabled := !a.Enabled && a.State != sseAgentStateRunning
	outOfQuota := !needsLogin && a.Enabled &&
		(a.QuotaExhausted || a.BackendAuthStatus == "quota") &&
		!paused && !heldByMode && !starting && !down
	working := a.Busy == "working" && !paused && !heldByMode && !down
	blocked := a.StructuredStatus == "BLOCKED"

	state := panes.AgentState{
		LastActivity: parseKickTime(a.LastKickAt),
	}
	if !disabled && !paused {
		state.NextKick = parseKickTime(a.NextKickAt)
	}

	switch {
	case disabled:
		state.Status, state.Label = panes.AgentStatusPaused, "disabled"
	case needsLogin && a.CredentialBridgeBroken:
		state.Status, state.Label = panes.AgentStatusError, "bridge broken"
		state.Detail = "credential bridge broken (private stale file)"
	case needsLogin:
		state.Status, state.Label = panes.AgentStatusError, "needs login"
	case outOfQuota:
		state.Status, state.Label = panes.AgentStatusError, "out of quota"
		state.Detail = "provider: out of quota"
	case starting:
		state.Status, state.Label = panes.AgentStatusStarting, "starting"
	case down:
		state.Status = panes.AgentStatusError
		state.Label, state.Detail = sandboxDownLabel(a)
		if state.Label == "" {
			state.Label = "down"
			if a.OperatorStopped {
				state.Label, state.Detail = "stopped", "stopped by operator"
			}
		}
	case onDemand && !working:
		state.Status, state.Label = panes.AgentStatusIdle, "on demand"
	case paused:
		state.Status, state.Label = panes.AgentStatusPaused, "paused"
		if reason := strings.TrimSpace(a.PausedReason); reason != "" {
			state.Detail = "paused: " + reason
		}
	case heldByMode:
		state.Status, state.Label = panes.AgentStatusIdle, "no cadence"
		state.Detail = "no cadence in this mode"
		if mode = strings.ToLower(strings.TrimSpace(mode)); mode != "" {
			state.Detail = "no cadence in " + mode
		}
	case blocked:
		state.Status, state.Label = panes.AgentStatusError, "blocked"
	case working && a.AwaitingCI:
		state.Status, state.Label = panes.AgentStatusRunning, "waiting on CI"
	case working:
		state.Status, state.Label = panes.AgentStatusRunning, "working"
	default:
		state.Status, state.Label = panes.AgentStatusIdle, "idle"
	}

	// A recorded error is the thing to say about an agent whatever its state
	// word, and a blocked agent's reason outranks the generic detail above.
	if a.LastError != "" {
		state.Status = panes.AgentStatusError
	}
	switch {
	case blocked && strings.TrimSpace(a.BlockedReason) != "":
		state.Detail = "blocked: " + strings.TrimSpace(a.BlockedReason)
	case state.Detail == "" && a.LastError != "":
		state.Detail = a.LastError
	case state.Detail == "" && strings.TrimSpace(a.Doing) != "":
		state.Detail = "on " + strings.TrimSpace(a.Doing)
	}
	return state
}

// agentSessionDown is agent-cards.js agentSessionDown: a sandboxed agent has no
// session between kicks, so it is down only when its last run says so;
// anything else is down whenever its process is not running.
func agentSessionDown(a client.AgentLive) bool {
	if run := a.SandboxRun; a.Sandboxed && run != nil && run.Health != "" {
		return run.Health == "failed" || run.Health == "node_unhealthy" || run.Health == "overdue"
	}
	return a.State != sseAgentStateRunning
}

// sandboxDownLabel is agent-cards.js agentSandboxDownLabel as a short column
// label and the web's full wording. Both are empty for an agent whose last
// sandboxed run does not explain why it is down.
func sandboxDownLabel(a client.AgentLive) (label, detail string) {
	run := a.SandboxRun
	if !a.Sandboxed || run == nil || run.Health == "" {
		return "", ""
	}
	switch run.Health {
	case "node_unhealthy":
		return "node unhealthy", "node unhealthy"
	case "overdue":
		return "run overdue", "run overdue"
	case "failed":
		switch {
		case run.FailReason == "waiting_for_node":
			return "no node", "no node available"
		case run.FailReason == "setup_failed":
			return "setup failed", "setup failed"
		case run.TimedOut:
			return "run timed out", "last run timed out"
		default:
			return "run failed", "last run failed"
		}
	}
	return "", ""
}

// parseKickTime reads the payload's RFC 3339 kick times. An empty or
// unreadable value is zero, which the pane renders as a dash.
func parseKickTime(value string) time.Time {
	if value == "" {
		return time.Time{}
	}
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return time.Time{}
	}
	return parsed
}
