package main

import (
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
