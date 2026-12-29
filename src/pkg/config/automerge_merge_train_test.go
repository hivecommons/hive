package config

import (
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestMergeTrainAutoMergeConfigDefaults(t *testing.T) {
	off, on := false, true
	tests := []struct {
		name        string
		cfg         MergeTrainAutoMergeConfig
		wantEnabled bool
		wantMax     int
	}{
		{"unset is on with the default guard", MergeTrainAutoMergeConfig{}, true, DefaultMergeTrainMaxRebaseAttempts},
		{"explicit on", MergeTrainAutoMergeConfig{Enabled: &on, MaxRebaseAttempts: 3}, true, 3},
		{"explicit off", MergeTrainAutoMergeConfig{Enabled: &off}, false, DefaultMergeTrainMaxRebaseAttempts},
		{"negative guard falls back", MergeTrainAutoMergeConfig{MaxRebaseAttempts: -1}, true, DefaultMergeTrainMaxRebaseAttempts},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.cfg.IsEnabled(); got != tc.wantEnabled {
				t.Fatalf("IsEnabled = %v, want %v", got, tc.wantEnabled)
			}
			if got := tc.cfg.EffectiveMaxRebaseAttempts(); got != tc.wantMax {
				t.Fatalf("EffectiveMaxRebaseAttempts = %d, want %d", got, tc.wantMax)
			}
		})
	}
}

func TestHiveSupersedingAutoMergeEnabledDefaultsOn(t *testing.T) {
	on, off := true, false
	for _, tc := range []struct {
		name string
		cfg  HiveSupersedingAutoMergeConfig
		want bool
	}{
		{"default", HiveSupersedingAutoMergeConfig{}, true},
		{"explicit on", HiveSupersedingAutoMergeConfig{AutoMerge: &on}, true},
		{"explicit off", HiveSupersedingAutoMergeConfig{AutoMerge: &off}, false},
	} {
		if got := tc.cfg.AutoMergeEnabled(); got != tc.want {
			t.Fatalf("%s: AutoMergeEnabled = %v want %v", tc.name, got, tc.want)
		}
	}
}

// The merge-train front and refresh settings of hivecommons/hive#26258:
// every one has a default and none changes behaviour until it is set.
func TestMergeTrainFrontSettings(t *testing.T) {
	var unset MergeTrainAutoMergeConfig
	if got := unset.EffectiveFrontGreenWithin(); got != DefaultMergeTrainFrontGreenWithin {
		t.Fatalf("front_green_within default = %v", got)
	}
	if got := unset.EffectiveMaxConcurrentRefreshes(); DefaultMergeTrainMaxConcurrentRefreshes != 1 || got != 1 {
		t.Fatalf("max_concurrent_refreshes default = %d, want 1", got)
	}
	if got := unset.EffectiveRefreshedSeatWindow(); DefaultMergeTrainRefreshedSeatWindow != 30*time.Minute || got != 30*time.Minute {
		t.Fatalf("refreshed_seat_window default = %v, want the 30m it replaced", got)
	}
	if unset.SkipDisjointRefreshEnabled() {
		t.Fatal("skip_disjoint_refresh must default to off")
	}
	if err := unset.Validate(); err != nil {
		t.Fatalf("unset settings rejected: %v", err)
	}

	var cfg AutoMergeConfig
	src := "merge_train:\n  front_green_within: 20m\n  max_concurrent_refreshes: 3\n  refreshed_seat_window: 10m\n  skip_disjoint_refresh: true\n"
	if err := yaml.Unmarshal([]byte(src), &cfg); err != nil {
		t.Fatal(err)
	}
	mt := cfg.MergeTrain
	if mt.EffectiveFrontGreenWithin() != 20*time.Minute || mt.EffectiveMaxConcurrentRefreshes() != 3 ||
		mt.EffectiveRefreshedSeatWindow() != 10*time.Minute || !mt.SkipDisjointRefreshEnabled() {
		t.Fatalf("yaml keys not read: %+v", mt)
	}
	if err := mt.Validate(); err != nil {
		t.Fatalf("valid settings rejected: %v", err)
	}

	for name, bad := range map[string]MergeTrainAutoMergeConfig{
		"auto_merge.merge_train.front_green_within":       {FrontGreenWithin: "soon"},
		"auto_merge.merge_train.refreshed_seat_window":    {RefreshedSeatWindow: "-5m"},
		"auto_merge.merge_train.max_concurrent_refreshes": {MaxConcurrentRefreshes: -1},
	} {
		if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: error %v does not name the setting", name, err)
		}
	}
	if got := (MergeTrainAutoMergeConfig{FrontGreenWithin: "0s"}).Validate(); got == nil {
		t.Error("a zero front_green_within must be rejected, not read as never")
	}
}

// auto_merge.merge_train.skip_disjoint_max_base_commits (hivecommons/hive#28017).
func TestMergeTrainSkipDisjointMaxBaseCommits(t *testing.T) {
	const raised = 50
	var unset MergeTrainAutoMergeConfig
	if got := unset.EffectiveSkipDisjointMaxBaseCommits(); DefaultMergeTrainSkipDisjointMaxBaseCommits != 10 || got != 10 {
		t.Fatalf("default = %d, want the 10 it replaced", got)
	}
	var cfg AutoMergeConfig
	if err := yaml.Unmarshal([]byte("merge_train:\n  skip_disjoint_max_base_commits: 50\n"), &cfg); err != nil {
		t.Fatal(err)
	}
	if got := cfg.MergeTrain.EffectiveSkipDisjointMaxBaseCommits(); got != raised {
		t.Fatalf("configured limit = %d, want %d", got, raised)
	}
	if cfg.MergeTrain.SkipDisjointRefreshEnabled() {
		t.Fatal("the limit turned the skip itself on")
	}
	if err := cfg.MergeTrain.Validate(); err != nil {
		t.Fatalf("valid limit rejected: %v", err)
	}
	if err := (MergeTrainAutoMergeConfig{SkipDisjointMaxBaseCommits: -1}).Validate(); err == nil || !strings.Contains(err.Error(), "auto_merge.merge_train.skip_disjoint_max_base_commits") {
		t.Fatalf("negative limit: %v", err)
	}
}

func TestMergeTrainFrontMaxPasses(t *testing.T) {
	var unset MergeTrainAutoMergeConfig
	if got := unset.EffectiveFrontMaxPasses(); DefaultMergeTrainFrontMaxPasses != 3 || got != 3 {
		t.Fatalf("default = %d, want 3", got)
	}
	var cfg AutoMergeConfig
	if err := yaml.Unmarshal([]byte("merge_train:\n  front_max_passes: 0\n"), &cfg); err != nil {
		t.Fatal(err)
	}
	if got := cfg.MergeTrain.EffectiveFrontMaxPasses(); got != 0 {
		t.Fatalf("an explicit 0 (no limit) read as %d", got)
	}
	negative := -1
	if err := (MergeTrainAutoMergeConfig{FrontMaxPasses: &negative}).Validate(); err == nil || !strings.Contains(err.Error(), "auto_merge.merge_train.front_max_passes") {
		t.Fatalf("negative limit: %v", err)
	}
}
