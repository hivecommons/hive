package main

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// An owner's dashboard save made while a reload waits is newer than the
// reload, so it survives it, in memory and on disk. Without such a save the
// reload's own dashboard section is applied.
func TestApplyPendingReload_KeepsDashboardSettingsSavedWhileParked(t *testing.T) {
	b, _, _ := newLoopBoot(t, 60, 0)
	b.reloadApply = func(newCfg *config.Config) (int, int) {
		*b.cfg = *newCfg
		return 0, 0
	}
	var seq uint64
	b.configSaveSeq = func() uint64 { return seq }
	var saved []string
	b.saveConfig = func() error {
		saved = append(saved, b.cfg.Dashboard.EffectiveModels.RouterAliases["team/glm"])
		return nil
	}
	reload := func(repo string, port int) *config.Config {
		c := &config.Config{AgentRuntimeConfig: config.AgentRuntimeConfig{Agents: map[string]config.AgentConfig{"alpha": {Enabled: true}}}}
		c.Project.Repos = []string{repo}
		c.Dashboard.Port = port
		return c
	}

	b.lockCfg()
	b.submitConfigReload(reload("first", 4001))
	config.MarkDashboardSave()
	b.cfg.Dashboard.EffectiveModels.RouterAliases = map[string]string{"team/glm": "glm-5.3"}
	seq++
	b.unlockCfg()

	if got := b.cfg.Dashboard.EffectiveModels.RouterAliases; got["team/glm"] != "glm-5.3" {
		t.Fatalf("router aliases after the reload = %v, want the save made while the reload waited", got)
	}
	if len(saved) != 1 || saved[0] != "glm-5.3" {
		t.Fatalf("aliases written back = %q, want one write with the saved alias", saved)
	}
	if !sameStringSlice(b.cfg.Project.Repos, []string{"first"}) {
		t.Fatalf("repos = %v, want the reload applied outside the dashboard section", b.cfg.Project.Repos)
	}

	b.lockCfg()
	b.submitConfigReload(reload("second", 4002))
	b.unlockCfg()
	if b.cfg.Dashboard.Port != 4002 {
		t.Fatalf("dashboard port = %d, want 4002 from a reload with no save while it waited", b.cfg.Dashboard.Port)
	}
}

// Turning sessions on is allowed while Quorum runs as a child, and a reload
// that turns pod mode on is allowed while sessions are off. When the first
// lands while the second is parked, the merged config breaks the Quorum pod
// gate (#27251), so the reload is refused and nothing is written back.
func TestApplyPendingReload_RefusesQuorumPodModeWithSessionsSavedWhileParked(t *testing.T) {
	t.Setenv(config.MeetingsEnabledEnv, "")
	t.Setenv(config.MeetingsQuorumModeEnv, "")
	t.Setenv(config.EnvSessionsEnabled, "")
	yes, no := true, false

	for _, tc := range []struct {
		name     string
		sessions *bool
		wantPod  bool
	}{
		{name: "sessions turned on", sessions: &yes, wantPod: false},
		{name: "sessions left off", sessions: &no, wantPod: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, logs, _ := newLoopBoot(t, 60, 0)
			b.cfg.Dashboard.Sessions.Enabled = &no
			applied := 0
			b.reloadApply = func(newCfg *config.Config) (int, int) {
				applied++
				*b.cfg = *newCfg
				return 0, 0
			}
			var seq uint64
			b.configSaveSeq = func() uint64 { return seq }
			saves := 0
			b.saveConfig = func() error { saves++; return nil }

			reload := &config.Config{AgentRuntimeConfig: config.AgentRuntimeConfig{Agents: map[string]config.AgentConfig{
				"alpha": {Enabled: true, Sandbox: &config.AgentSandboxOverride{Enabled: &yes, Runtime: config.SandboxRuntimeJob}},
			}}}
			reload.AgentSandbox.Enabled = true
			reload.Dashboard.Sessions.Enabled = &no
			reload.Meetings = config.MeetingsConfig{Enabled: true, Quorum: config.MeetingsQuorumConfig{Mode: config.MeetingsQuorumModePod}}
			if err := reload.ValidateQuorumPodGate(); err != nil {
				t.Fatalf("the reload must meet the gate on its own: %v", err)
			}

			b.lockCfg()
			b.submitConfigReload(reload)
			config.MarkDashboardSave()
			b.cfg.Dashboard.Sessions.Enabled = tc.sessions
			seq++
			b.unlockCfg()

			if err := b.cfg.ValidateQuorumPodGate(); err != nil {
				t.Fatalf("the live config breaks the Quorum pod gate after the reload: %v", err)
			}
			if got := b.cfg.QuorumPodModeActive(); got != tc.wantPod {
				t.Fatalf("pod mode live = %v, want %v", got, tc.wantPod)
			}
			if got := b.cfg.SessionsEnabled(); got != *tc.sessions {
				t.Fatalf("sessions = %v, want the save made while the reload waited (%v)", got, *tc.sessions)
			}
			want := 0
			if tc.wantPod {
				want = 1
			}
			if applied != want || saves != want {
				t.Fatalf("applied = %d, written back = %d, want %d of each", applied, saves, want)
			}
			if refused := strings.Contains(logs.String(), "dashboard.sessions.enabled is on"); refused == tc.wantPod {
				t.Fatalf("log names the setting at fault = %v, want %v:\n%s", refused, !tc.wantPod, logs.String())
			}
		})
	}
}
