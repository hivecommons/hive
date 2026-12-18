package main

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard"
)

// The governor's sweep workers (automerge, sentinel, issue_unpark,
// good_first_issue and the rest) run on b.sweepConfig, a copy of the config
// that publishSweepConfig takes. A dashboard or admin MCP save changes b.cfg
// and writes hive.yaml, and every config save arms the file watcher's
// SkipNext, so the save's own write never comes back as a reload. Before the
// save republished the copy, a merge-policy change saved from Settings
// reached the sweeps only when the next governor cycle started, minutes
// later.

// newSettingsSaveBoot is a boot wired the way a running hive is when an owner
// saves a setting: the hive.yaml watcher phase has run (it registers the
// config save observers) and the dashboard serves its API over b.cfg, which
// has a real file to save to.
func newSettingsSaveBoot(t *testing.T) *boot {
	t.Helper()
	dir := t.TempDir()
	oldRuntime, oldOverlay := config.RuntimeConfigFile, config.DashboardOverlayFile
	config.RuntimeConfigFile, config.DashboardOverlayFile = filepath.Join(dir, "runtime.yaml"), filepath.Join(dir, "overlay.yaml")
	t.Cleanup(func() { config.RuntimeConfigFile, config.DashboardOverlayFile = oldRuntime, oldOverlay })
	f := newBootWatchersFake()
	cfg := bootWatchersConfig()
	cfg.SourcePath = filepath.Join(dir, "hive.yaml")
	b, _ := newBootWatchersBoot(t, f, cfg)
	b.dashSrv.RegisterAPI(&dashboard.Dependencies{Config: cfg})
	t.Cleanup(b.dashSrv.CloseContributeHub)
	b.bootWatchersWith(f.deps)
	return b
}

// saveHumanMergePaths saves auto_merge.human_merge_paths for acme/widgets
// through the dashboard's own handler, as Settings and the admin MCP's
// confirmed write both do.
func saveHumanMergePaths(t *testing.T, b *boot, pattern string) {
	t.Helper()
	body := `{"human_merge_paths":{"widgets":["` + pattern + `"]}}`
	req := httptest.NewRequest(http.MethodPut, "/api/config/auto-merge", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	b.dashSrv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/config/auto-merge = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if got := b.cfg.AutoMerge.HumanMergePaths["acme/widgets"]; !slices.Equal(got, []string{pattern}) {
		t.Fatalf("the save left human_merge_paths[acme/widgets] = %v in the hive's config, want [%s]", got, pattern)
	}
}

func sweepHumanMergePaths(t *testing.T, b *boot) []string {
	t.Helper()
	snapshot := b.sweepConfig.Load()
	if snapshot == nil {
		t.Fatal("no sweep configuration snapshot published")
	}
	return snapshot.AutoMerge.HumanMergePaths["acme/widgets"]
}

// With no governor cycle running, the sweeps see the saved merge policy as
// soon as the save returns, not at the next cycle.
func TestSettingsSaveRepublishesSweepConfigAtOnce(t *testing.T) {
	b := newSettingsSaveBoot(t)
	b.lockCfg()
	b.publishSweepConfig() // as the governor's last cycle start did
	b.unlockCfg()
	if got := sweepHumanMergePaths(t, b); len(got) != 0 {
		t.Fatalf("the starting snapshot already has human_merge_paths %v", got)
	}

	saveHumanMergePaths(t, b, "deploy/**")

	if got := sweepHumanMergePaths(t, b); !slices.Equal(got, []string{"deploy/**"}) {
		t.Fatalf("after the save the sweeps read human_merge_paths[acme/widgets] = %v, want [deploy/**] with no governor cycle in between", got)
	}
}

// While a governor cycle holds cfgReloadMu, the save does not wait for it and
// does not snapshot behind its back: the cycle publishes the saved policy when
// it releases the lock, without waiting for the next cycle to start.
func TestSettingsSaveDuringGovernorCycleRepublishesWhenCycleEnds(t *testing.T) {
	b := newSettingsSaveBoot(t)
	b.lockCfg()
	b.publishSweepConfig() // the running cycle's own publish at its start

	saveHumanMergePaths(t, b, "infra/*")
	if got := sweepHumanMergePaths(t, b); len(got) != 0 {
		b.unlockCfg()
		t.Fatalf("the snapshot changed to %v while the governor cycle held the config lock", got)
	}

	b.unlockCfg()
	if got := sweepHumanMergePaths(t, b); !slices.Equal(got, []string{"infra/*"}) {
		t.Fatalf("after the cycle released the config lock the sweeps read human_merge_paths[acme/widgets] = %v, want [infra/*]", got)
	}
}

// A republish that cannot copy the config stores no snapshot rather than
// leaving the sweeps on the policy from before the save: the workers then
// skip their passes until a copy succeeds.
func TestSettingsSaveRepublishFailsClosed(t *testing.T) {
	b := newSettingsSaveBoot(t)
	b.lockCfg()
	b.publishSweepConfig()
	b.unlockCfg()
	if b.sweepConfig.Load() == nil {
		t.Fatal("no starting snapshot")
	}

	// A mode whose cadences name "threshold" marshals, but its YAML does not
	// read back (the threshold must be a number), so the copy fails.
	b.cfg.Governor.Modes = map[string]config.ModeConfig{
		"idle": {Cadences: map[string]config.Cadence{"threshold": config.NewIntervalCadence("never")}},
	}
	if _, err := b.cfg.Snapshot(); err == nil {
		t.Fatal("test setup: the config still copies, so this cannot show the fail-closed path")
	}

	saveHumanMergePaths(t, b, "deploy/**")

	if snapshot := b.sweepConfig.Load(); snapshot != nil {
		t.Fatalf("a republish that could not copy the config left a snapshot (human_merge_paths %v); want none, so the sweeps do not run on stale policy", snapshot.AutoMerge.HumanMergePaths)
	}
}
