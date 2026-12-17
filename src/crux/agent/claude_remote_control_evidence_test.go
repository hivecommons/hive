package agent

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

// The hasUsedRemoteControl marker is sticky, so every relaunch of an agent
// sees it again. It must WARN once per agent, not once per launch: repeats
// were self-reported fleet-wide as unclassified_error_repeated
// (hivecommons/hive#24411).
func TestEnsureClaudeRemoteControlDefault_BridgeEvidenceWarnsOncePerAgent(t *testing.T) {
	withSharedClaudeDir(t)
	var logs bytes.Buffer
	m := &Manager{logger: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))}
	agent := rcTestAgent()
	writeSession(t, AgentHome(agent.Name, agent.UID, "claude"), `{"hasUsedRemoteControl":true}`)

	for range 5 {
		m.ensureClaudeRemoteControlDefault(agent)
	}

	out := logs.String()
	if got := strings.Count(out, "level=WARN msg=\"claude remote control bridge has run"); got != 1 {
		t.Fatalf("bridge evidence WARN count = %d over 5 launches, want 1\n%s", got, out)
	}
	if got := strings.Count(out, "level=DEBUG msg=\"claude remote control bridge marker still present"); got != 4 {
		t.Fatalf("bridge evidence DEBUG count = %d, want 4 for the relaunches\n%s", got, out)
	}

	// A second agent with the same marker still gets its own WARN.
	other := &AgentProcess{Name: "reviewer", UID: 1002}
	writeSession(t, AgentHome(other.Name, other.UID, "claude"), `{"hasUsedRemoteControl":true}`)
	m.ensureClaudeRemoteControlDefault(other)
	if got := strings.Count(logs.String(), "level=WARN msg=\"claude remote control bridge has run"); got != 2 {
		t.Fatalf("bridge evidence WARN count = %d after a second agent, want 2", got)
	}
}

// An explicit operator opt-in makes the marker expected, so it is a receipt
// at INFO rather than a warning.
func TestLogRemoteControlBridgeEvidence_OptedInIsInfo(t *testing.T) {
	var logs bytes.Buffer
	m := &Manager{logger: slog.New(slog.NewTextHandler(&logs, nil))}
	m.logRemoteControlBridgeEvidence("scanner", "/x/.claude.json", true)
	out := logs.String()
	if strings.Contains(out, "level=WARN") {
		t.Fatalf("opted-in bridge evidence logged a WARN:\n%s", out)
	}
	if !strings.Contains(out, "level=INFO") {
		t.Fatalf("opted-in bridge evidence should log an INFO receipt:\n%s", out)
	}
}
