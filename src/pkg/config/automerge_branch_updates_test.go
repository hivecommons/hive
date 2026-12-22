package config

import (
	"testing"

	"gopkg.in/yaml.v3"
)

// auto_merge.branch_updates (hivecommons/hive#26219): unset keeps the budget
// of five and turns the strict-base rule on; both are settable.
func TestBranchUpdatesAutoMergeConfigDefaults(t *testing.T) {
	off, on := false, true
	for _, tc := range []struct {
		name      string
		cfg       BranchUpdatesAutoMergeConfig
		wantMax   int
		wantReady bool
	}{
		{"unset is the default budget with the rule on", BranchUpdatesAutoMergeConfig{}, DefaultBranchUpdatesMaxPerRepoPerSweep, true},
		{"explicit budget", BranchUpdatesAutoMergeConfig{MaxPerRepoPerSweep: 2}, 2, true},
		{"negative budget falls back", BranchUpdatesAutoMergeConfig{MaxPerRepoPerSweep: -1}, DefaultBranchUpdatesMaxPerRepoPerSweep, true},
		{"rule explicitly on", BranchUpdatesAutoMergeConfig{MergeReadyOnlyOnStrictBase: &on}, DefaultBranchUpdatesMaxPerRepoPerSweep, true},
		{"rule explicitly off", BranchUpdatesAutoMergeConfig{MergeReadyOnlyOnStrictBase: &off}, DefaultBranchUpdatesMaxPerRepoPerSweep, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.cfg.EffectiveMaxPerRepoPerSweep(); got != tc.wantMax {
				t.Fatalf("EffectiveMaxPerRepoPerSweep = %d, want %d", got, tc.wantMax)
			}
			if got := tc.cfg.MergeReadyOnlyOnStrictBaseEnabled(); got != tc.wantReady {
				t.Fatalf("MergeReadyOnlyOnStrictBaseEnabled = %v, want %v", got, tc.wantReady)
			}
		})
	}
}

func TestBranchUpdatesAutoMergeConfigYAMLKeys(t *testing.T) {
	var cfg AutoMergeConfig
	src := "branch_updates:\n  max_per_repo_per_sweep: 3\n  merge_ready_only_on_strict_base: false\n"
	if err := yaml.Unmarshal([]byte(src), &cfg); err != nil {
		t.Fatal(err)
	}
	if got := cfg.BranchUpdates.EffectiveMaxPerRepoPerSweep(); got != 3 {
		t.Fatalf("max_per_repo_per_sweep = %d, want 3", got)
	}
	if cfg.BranchUpdates.MergeReadyOnlyOnStrictBaseEnabled() {
		t.Fatal("merge_ready_only_on_strict_base: false was not read")
	}
}
