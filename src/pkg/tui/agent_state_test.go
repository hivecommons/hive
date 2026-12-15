package tui

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/tui/client"
	"github.com/hivecommons/hive/pkg/tui/panes"
)

// TestLiveAgentStateMatchesTheWebAgentCard pins the state word to the web
// agent card's precedence, so the TUI and the browser cannot disagree about
// the same agent.
func TestLiveAgentStateMatchesTheWebAgentCard(t *testing.T) {
	healthy := func(change func(*client.AgentLive)) client.AgentLive {
		a := client.AgentLive{
			Name: "scanner", Enabled: true, State: "running", Busy: "idle",
			AuthKnown: true, AuthAvailable: true,
		}
		if change != nil {
			change(&a)
		}
		return a
	}
	cases := []struct {
		name   string
		agent  client.AgentLive
		status panes.AgentStatus
		label  string
		detail string
	}{
		{"working", healthy(func(a *client.AgentLive) { a.Busy = "working"; a.Doing = "hivecommons/hive#1" }),
			panes.AgentStatusRunning, "working", "on hivecommons/hive#1"},
		{"waiting on CI", healthy(func(a *client.AgentLive) { a.Busy = "working"; a.AwaitingCI = true }),
			panes.AgentStatusRunning, "waiting on CI", ""},
		{"idle", healthy(nil), panes.AgentStatusIdle, "idle", ""},
		{"disabled outranks down", healthy(func(a *client.AgentLive) { a.Enabled = false; a.State = "stopped" }),
			panes.AgentStatusPaused, "disabled", ""},
		{"login prompt on a running agent", healthy(func(a *client.AgentLive) { a.Busy = "working"; a.NeedsLogin = true }),
			panes.AgentStatusError, "needs login", ""},
		{"down without a usable login", healthy(func(a *client.AgentLive) { a.State = "stopped"; a.AuthAvailable = false }),
			panes.AgentStatusError, "needs login", ""},
		{"credential bridge broken", healthy(func(a *client.AgentLive) { a.NeedsLogin = true; a.CredentialBridgeBroken = true }),
			panes.AgentStatusError, "bridge broken", "credential bridge broken (private stale file)"},
		{"out of quota", healthy(func(a *client.AgentLive) { a.QuotaExhausted = true }),
			panes.AgentStatusError, "out of quota", "provider: out of quota"},
		{"quota is not painted on a paused agent", healthy(func(a *client.AgentLive) { a.QuotaExhausted = true; a.Paused = true }),
			panes.AgentStatusPaused, "paused", ""},
		{"starting", healthy(func(a *client.AgentLive) { a.State = "stopped"; a.Starting = true }),
			panes.AgentStatusStarting, "starting", ""},
		{"down", healthy(func(a *client.AgentLive) { a.State = "stopped" }),
			panes.AgentStatusError, "down", ""},
		{"stopped by operator", healthy(func(a *client.AgentLive) { a.State = "stopped"; a.OperatorStopped = true }),
			panes.AgentStatusError, "stopped", "stopped by operator"},
		{"sandboxed run waiting for a node", healthy(func(a *client.AgentLive) {
			a.State, a.Sandboxed = "stopped", true
			a.SandboxRun = &client.AgentSandboxRun{Health: "failed", FailReason: "waiting_for_node"}
		}), panes.AgentStatusError, "no node", "no node available"},
		{"sandboxed agent between healthy runs", healthy(func(a *client.AgentLive) {
			a.State, a.Sandboxed = "stopped", true
			a.SandboxRun = &client.AgentSandboxRun{Health: "ok"}
		}), panes.AgentStatusIdle, "idle", ""},
		{"on demand", healthy(func(a *client.AgentLive) { a.OnDemand = true; a.Paused = true }),
			panes.AgentStatusIdle, "on demand", ""},
		{"paused with a reason", healthy(func(a *client.AgentLive) { a.Paused = true; a.PausedReason = "crash loop" }),
			panes.AgentStatusPaused, "paused", "paused: crash loop"},
		{"held by mode", healthy(func(a *client.AgentLive) { a.OffByCadence = true }),
			panes.AgentStatusIdle, "no cadence", "no cadence in surge"},
		{"blocked", healthy(func(a *client.AgentLive) { a.StructuredStatus = "BLOCKED"; a.BlockedReason = "inference auth failed" }),
			panes.AgentStatusError, "blocked", "blocked: inference auth failed"},
		{"recorded error", healthy(func(a *client.AgentLive) { a.Busy = "working"; a.LastError = "backend auth failed" }),
			panes.AgentStatusError, "working", "backend auth failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := liveAgentState(tc.agent, "SURGE")
			if got.Status != tc.status || got.Label != tc.label || got.Detail != tc.detail {
				t.Errorf("liveAgentState() = (%q, %q, %q), want (%q, %q, %q)",
					got.Status, got.Label, got.Detail, tc.status, tc.label, tc.detail)
			}
		})
	}
}

func TestLiveAgentStateReadsKickTimes(t *testing.T) {
	a := client.AgentLive{
		Name: "scanner", Enabled: true, State: "running", Busy: "idle",
		LastKickAt: "2026-12-12T14:58:00Z", NextKickAt: "2026-12-12T15:04:00Z",
	}
	got := liveAgentState(a, "")
	if want := time.Date(2026, 12, 12, 14, 58, 0, 0, time.UTC); !got.LastActivity.Equal(want) {
		t.Errorf("LastActivity = %v, want %v", got.LastActivity, want)
	}
	if want := time.Date(2026, 12, 12, 15, 4, 0, 0, time.UTC); !got.NextKick.Equal(want) {
		t.Errorf("NextKick = %v, want %v", got.NextKick, want)
	}

	// A paused agent has no next kick to show, whatever the payload says.
	a.Paused = true
	if got := liveAgentState(a, ""); !got.NextKick.IsZero() {
		t.Errorf("paused agent NextKick = %v, want zero", got.NextKick)
	}

	// The display string lastKick is not an instant; only RFC 3339 is read.
	a.LastKickAt = "12/12 2:58 PM EST"
	if got := liveAgentState(a, ""); !got.LastActivity.IsZero() {
		t.Errorf("LastActivity = %v from a display string, want zero", got.LastActivity)
	}
}

// TestPaneMsgsDeriveTheWebStateFromTheAgentStatusPush decodes a real
// agent-status frame, so the JSON tags and the govMode lookup are covered as
// well as the derivation.
func TestPaneMsgsDeriveTheWebStateFromTheAgentStatusPush(t *testing.T) {
	pinDashboard(t, closedDashboard)
	m := newModel()
	m.agents = []client.Agent{{Name: "scanner"}, {Name: "quality"}}

	msgs := m.paneMsgs(sseEvent(client.SSEEventTypeAgentStatus, `{
	  "timestamp": "2026-12-12T15:00:00Z",
	  "govMode": "surge",
	  "agents": [
	    {"name": "scanner", "enabled": true, "state": "running", "busy": "working", "awaitingCI": true,
	     "lastKickAt": "2026-12-12T14:58:00Z", "nextKickAt": "2026-12-12T15:04:00Z"},
	    {"name": "quality", "enabled": true, "state": "running", "busy": "idle", "unscheduledInMode": true}
	  ]
	}`))

	agents := findAgentsMsg(msgs)
	if agents == nil {
		t.Fatal("the push delivered no agents snapshot")
	}
	scanner := agents.States["scanner"]
	if scanner.Label != "waiting on CI" || scanner.NextKick.IsZero() || scanner.LastActivity.IsZero() {
		t.Errorf("scanner = %+v, want waiting on CI with both kick times", scanner)
	}
	if quality := agents.States["quality"]; quality.Label != "no cadence" || quality.Detail != "no cadence in surge" {
		t.Errorf("quality = %+v, want no cadence in the pushed govMode", quality)
	}
}
