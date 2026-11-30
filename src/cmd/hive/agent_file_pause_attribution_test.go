package main

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/cruxtest"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/snapshot"
)

// hivecommons/hive#20628: an agent held paused by `paused: true` in its
// per-agent file showed only "state-restore: persisted pause state" (or no
// reason at all) on the dashboard, so its owner could not see why it kept
// pausing. Boot must name the file; a pause with a real recorded cause keeps
// that cause.
func TestAttributeAgentFilePauses(t *testing.T) {
	const filePath = "/data/agent-configs/sec-check.yaml"
	cfg := &config.Config{
		Project: config.ProjectConfig{Org: "testorg", Repos: []string{"r"}},
		AgentRuntimeConfig: config.AgentRuntimeConfig{
			Agents: map[string]config.AgentConfig{
				"sec-check": {Backend: "claude", Enabled: true, Paused: true},
				"scanner":   {Backend: "claude", Enabled: true, Paused: true},
				"quality":   {Backend: "claude", Enabled: true, Paused: true},
				"guide":     {Backend: "claude", Enabled: true, Paused: true},
			},
		},
		AgentFilePauses: map[string]string{
			"sec-check": filePath,
			"scanner":   "/data/agent-configs/scanner.yaml",
			"quality":   "/data/agent-configs/quality.yaml",
		},
	}
	pausedAt := time.Date(2026, 11, 25, 18, 13, 7, 0, time.UTC)
	saved := &snapshot.PersistedState{
		Agents: map[string]snapshot.AgentState{
			// The laundered shape found on the reporter's hive.
			"sec-check": {Paused: true, PausedAt: &pausedAt, PausedTrigger: "state-restore", PausedReason: "persisted pause state"},
			// A real owner pause keeps its provenance.
			"scanner": {Paused: true, PausedAt: &pausedAt, PausedTrigger: "dashboard-api", PausedReason: "manual pause", PausedBy: "owner"},
			// quality has no saved state at all: paused only by config.
			// guide is paused by hive.yaml, not by a file.
		},
	}
	m := cruxtest.NewRuntime(cfg.Agents, restoreTestLogger(), crux.ProjectContext{})
	restoreAgentRuntimeState(saved, cfg, m, restoreTestLogger())
	attributeAgentFilePauses(cfg, m, restoreTestLogger())

	status := func(name string) *crux.Process {
		t.Helper()
		proc, err := m.GetStatusFast(name)
		if err != nil || proc == nil {
			t.Fatalf("GetStatusFast(%s): %v", name, err)
		}
		return proc
	}

	sec := status("sec-check")
	if sec.PausedTrigger != agentFilePauseTrigger {
		t.Errorf("sec-check trigger = %q, want %q", sec.PausedTrigger, agentFilePauseTrigger)
	}
	if !strings.Contains(sec.PausedReason, filePath) {
		t.Errorf("sec-check reason %q does not name %s", sec.PausedReason, filePath)
	}
	if !sec.PausedAt.Equal(pausedAt) {
		t.Errorf("sec-check PausedAt = %v, want the persisted %v", sec.PausedAt, pausedAt)
	}

	scanner := status("scanner")
	if scanner.PausedTrigger != "dashboard-api" || scanner.PausedBy != "owner" {
		t.Errorf("scanner provenance overwritten: trigger=%q by=%q", scanner.PausedTrigger, scanner.PausedBy)
	}

	quality := status("quality")
	if quality.PausedTrigger != agentFilePauseTrigger {
		t.Errorf("quality (config-only pause) trigger = %q, want %q", quality.PausedTrigger, agentFilePauseTrigger)
	}
	if quality.PausedAt.IsZero() {
		t.Errorf("quality PausedAt left zero")
	}

	if guide := status("guide"); guide.PausedTrigger == agentFilePauseTrigger {
		t.Errorf("guide is not file-paused but was attributed to a file")
	}

	// The boot audit line counts the file-paused agents under their cause,
	// not under "unknown" / "state-restore".
	detail := pausedRestoreDetail(cfg.EnabledAgents(), nil, m.AllStatuses())
	if !strings.Contains(detail, agentFilePauseTrigger+": 2") {
		t.Errorf("boot detail %q does not attribute 2 pauses to %s", detail, agentFilePauseTrigger)
	}
}

// A pause attributed to the file on an earlier boot whose file no longer
// holds it goes back to the generic label instead of naming that file.
func TestAttributeAgentFilePauses_RelabelsStaleAttribution(t *testing.T) {
	cfg := &config.Config{
		Project: config.ProjectConfig{Org: "testorg", Repos: []string{"r"}},
		AgentRuntimeConfig: config.AgentRuntimeConfig{
			Agents: map[string]config.AgentConfig{
				"sec-check": {Backend: "claude", Enabled: true},
			},
		},
	}
	pausedAt := time.Date(2026, 11, 25, 18, 13, 7, 0, time.UTC)
	saved := &snapshot.PersistedState{
		Agents: map[string]snapshot.AgentState{
			"sec-check": {Paused: true, PausedAt: &pausedAt, PausedTrigger: agentFilePauseTrigger, PausedReason: "paused: true in /data/agent-configs/sec-check.yaml"},
		},
	}
	m := cruxtest.NewRuntime(cfg.Agents, restoreTestLogger(), crux.ProjectContext{})
	restoreAgentRuntimeState(saved, cfg, m, restoreTestLogger())
	attributeAgentFilePauses(cfg, m, restoreTestLogger())

	proc, err := m.GetStatusFast("sec-check")
	if err != nil || proc == nil {
		t.Fatalf("GetStatusFast: %v", err)
	}
	if !proc.Paused {
		t.Fatalf("relabel must not change the pause itself")
	}
	if proc.PausedTrigger != stateRestorePauseTrigger || strings.Contains(proc.PausedReason, "agent-configs") {
		t.Errorf("stale file attribution kept: trigger=%q reason=%q", proc.PausedTrigger, proc.PausedReason)
	}
}

func TestAttributeAgentFilePauses_NilSafe(t *testing.T) {
	attributeAgentFilePauses(nil, nil, restoreTestLogger())
	attributeAgentFilePauses(&config.Config{AgentFilePauses: map[string]string{"x": "/p"}}, nil, restoreTestLogger())
}
