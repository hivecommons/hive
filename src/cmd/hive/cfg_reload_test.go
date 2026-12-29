package main

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// A save that ran from the pre-reload config while the reload was parked
// left hive.yaml without the operator's edit; applying the reload must save
// the reloaded config back (hivecommons/hive#17467).
func TestApplyPendingReload_SavesBackAfterStaleSaveWhileParked(t *testing.T) {
	b, log, _ := newLoopBoot(t, 60, 0)
	b.reloadApply = func(newCfg *config.Config) (int, int) {
		*b.cfg = *newCfg
		return 0, 0
	}
	var seq uint64
	b.configSaveSeq = func() uint64 { return seq }
	var saved [][]string
	b.saveConfig = func() error {
		saved = append(saved, append([]string(nil), b.cfg.Project.Repos...))
		return nil
	}

	newCfg := &config.Config{AgentRuntimeConfig: config.AgentRuntimeConfig{Agents: map[string]config.AgentConfig{"alpha": {Enabled: true}}}}
	newCfg.Project.Repos = []string{"reloaded"}

	b.lockCfg()
	b.submitConfigReload(newCfg)
	seq++ // e.g. a heartbeat callback's cfg.Save() from the stale config
	b.unlockCfg()

	if !sameStringSlice(b.cfg.Project.Repos, []string{"reloaded"}) {
		t.Fatalf("repos = %v, want the reloaded config applied", b.cfg.Project.Repos)
	}
	if len(saved) != 1 || !sameStringSlice(saved[0], []string{"reloaded"}) {
		t.Fatalf("saves after reload = %v, want exactly one save of the reloaded config", saved)
	}
	if !strings.Contains(log.String(), "saving the reloaded config back to disk") {
		t.Fatalf("write-back not logged:\n%s", log.String())
	}
}

func TestApplyPendingReload_NoSaveBackWithoutStaleSave(t *testing.T) {
	b, _, _ := newLoopBoot(t, 60, 0)
	b.reloadApply = func(newCfg *config.Config) (int, int) {
		*b.cfg = *newCfg
		return 0, 0
	}
	b.configSaveSeq = func() uint64 { return 7 }
	saves := 0
	b.saveConfig = func() error { saves++; return nil }

	newCfg := &config.Config{AgentRuntimeConfig: config.AgentRuntimeConfig{Agents: map[string]config.AgentConfig{"alpha": {Enabled: true}}}}
	newCfg.Project.Repos = []string{"reloaded"}

	// Deferred and immediate paths both leave disk alone when nothing saved.
	b.lockCfg()
	b.submitConfigReload(newCfg)
	b.unlockCfg()
	b.submitConfigReload(newCfg)

	if saves != 0 {
		t.Fatalf("saves = %d, want 0 when no save ran while the reload was pending", saves)
	}
	if !sameStringSlice(b.cfg.Project.Repos, []string{"reloaded"}) {
		t.Fatalf("repos = %v, want the reloaded config applied", b.cfg.Project.Repos)
	}
}

// parkedSaveSeq belongs to the oldest unapplied reload: a save between two
// parked reloads still counts, since the disk may hold neither edit.
func TestApplyPendingReload_SaveSeqAnchoredToOldestParkedReload(t *testing.T) {
	b, _, _ := newLoopBoot(t, 60, 0)
	b.reloadApply = func(newCfg *config.Config) (int, int) {
		*b.cfg = *newCfg
		return 0, 0
	}
	var seq uint64
	b.configSaveSeq = func() uint64 { return seq }
	saves := 0
	b.saveConfig = func() error { saves++; return nil }

	first := &config.Config{AgentRuntimeConfig: config.AgentRuntimeConfig{Agents: map[string]config.AgentConfig{"alpha": {Enabled: true}}}}
	first.Project.Repos = []string{"first"}
	second := &config.Config{AgentRuntimeConfig: config.AgentRuntimeConfig{Agents: map[string]config.AgentConfig{"alpha": {Enabled: true}}}}
	second.Project.Repos = []string{"second"}

	b.lockCfg()
	b.submitConfigReload(first)
	seq++
	b.submitConfigReload(second)
	b.unlockCfg()

	if saves != 1 {
		t.Fatalf("saves = %d, want 1", saves)
	}
	if !sameStringSlice(b.cfg.Project.Repos, []string{"second"}) {
		t.Fatalf("repos = %v, want the newest reload applied", b.cfg.Project.Repos)
	}
}

// A reload read from disk before this process's later save is older than
// what is in memory. Applying it put every setting saved in between back to
// its old value and wrote that to disk (hivecommons/hive#27780). It is
// dropped and the config is read again instead.
func TestApplyPendingReload_DropsAReloadOlderThanALaterSave(t *testing.T) {
	b, log, _ := newLoopBoot(t, 60, 0)
	b.cfg.Project.Repos = []string{"saved-after-the-reload-was-read"}
	b.reloadApply = func(newCfg *config.Config) (int, int) {
		*b.cfg = *newCfg
		return 0, 0
	}
	var seq uint64
	b.configSaveSeq = func() uint64 { return seq }
	saves := 0
	b.saveConfig = func() error { saves++; return nil }
	b.reloadSupersededFn = func(*config.Config) bool { return true }
	fresh := &config.Config{AgentRuntimeConfig: config.AgentRuntimeConfig{Agents: map[string]config.AgentConfig{"alpha": {Enabled: true}}}}
	fresh.Project.Repos = []string{"saved-after-the-reload-was-read"}
	reads := 0
	b.loadConfigForReload = func() (*config.Config, error) { reads++; return fresh, nil }

	stale := &config.Config{AgentRuntimeConfig: config.AgentRuntimeConfig{Agents: map[string]config.AgentConfig{"alpha": {Enabled: true}}}}
	stale.Project.Repos = []string{"value-from-before-the-save"}

	b.lockCfg()
	b.submitConfigReload(stale)
	seq += 5 // settings saved while the reload was parked
	b.unlockCfg()

	if !sameStringSlice(b.cfg.Project.Repos, []string{"saved-after-the-reload-was-read"}) {
		t.Fatalf("repos = %v: the stale reload was applied over a later save", b.cfg.Project.Repos)
	}
	if saves != 0 {
		t.Fatalf("%d save(s) after the reload: the stale config was written back to disk", saves)
	}
	if reads != 1 {
		t.Fatalf("the config was read again %d time(s), want once", reads)
	}
	if !strings.Contains(log.String(), "older than this process's later save was dropped") {
		t.Fatalf("the drop was not logged:\n%s", log.String())
	}
}
