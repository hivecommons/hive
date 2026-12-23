package governor

import (
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// TestAgentPausedByMode pins the read the review-fix planner uses
// (hivecommons/hive#26536). The cadences are the ones seen on the
// reporting hive: telemetry runs in idle and quiet and is paused in busy and
// surge; scanner runs in every mode.
func TestAgentPausedByMode(t *testing.T) {
	cfg := config.GovernorConfig{
		Modes: map[string]config.ModeConfig{
			"idle":  {Threshold: 0, Cadences: map[string]config.Cadence{"telemetry": "1h", "scanner": "15m"}},
			"quiet": {Threshold: 2, Cadences: map[string]config.Cadence{"telemetry": "3h", "scanner": "15m"}},
			"busy":  {Threshold: 10, Cadences: map[string]config.Cadence{"telemetry": "pause", "scanner": "15m"}},
			"surge": {Threshold: 20, Cadences: map[string]config.Cadence{"telemetry": "pause", "scanner": "15m"}},
		},
	}
	agents := map[string]config.AgentConfig{
		"telemetry": {Enabled: true},
		"scanner":   {Enabled: true},
	}
	g := New(cfg, agents, testLogger())

	g.Evaluate(queueDepthSurge, 0, 0, 0)
	if !g.AgentPausedByMode("telemetry") {
		t.Fatal("surge: AgentPausedByMode(telemetry) = false, want true")
	}
	if g.AgentPausedByMode("scanner") {
		t.Fatal("surge: AgentPausedByMode(scanner) = true, want false")
	}
	if g.AgentPausedByMode("no-such-agent") {
		t.Fatal("surge: AgentPausedByMode(no-such-agent) = true, want false")
	}
	// The gate's answer is unchanged: it still refuses the paused agent.
	if g.AgentEligibleForCELKick("telemetry") {
		t.Fatal("surge: AgentEligibleForCELKick(telemetry) = true, want false")
	}
	if !g.AgentEligibleForCELKick("scanner") {
		t.Fatal("surge: AgentEligibleForCELKick(scanner) = false, want true")
	}

	// The mode drops to quiet, where telemetry has a 3h cadence.
	g.Evaluate(queueDepthQuiet, 0, 0, 0)
	if g.AgentPausedByMode("telemetry") {
		t.Fatal("quiet: AgentPausedByMode(telemetry) = true, want false")
	}
	if !g.AgentEligibleForCELKick("telemetry") {
		t.Fatal("quiet: AgentEligibleForCELKick(telemetry) = false, want true")
	}
}
