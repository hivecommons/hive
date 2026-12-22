package config

import (
	"testing"
	"time"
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

// hivecommons/hive#26258: the front-yield bound and the front-only sibling
// refresh carry defaults, and unknown values are refused at load.
func TestMergeTrainDrainConfigDefaults(t *testing.T) {
	for _, tc := range []struct {
		name            string
		cfg             MergeTrainAutoMergeConfig
		wantGreenWithin time.Duration
		wantSiblingMode string
		wantValidateErr bool
	}{
		{name: "unset uses the measured CI bound and front-only", cfg: MergeTrainAutoMergeConfig{}, wantGreenWithin: DefaultMergeTrainFrontGreenWithin, wantSiblingMode: MergeTrainSiblingRefreshFrontOnly},
		{name: "explicit bound and all", cfg: MergeTrainAutoMergeConfig{FrontGreenWithin: "15m", SiblingRefresh: "all"}, wantGreenWithin: 15 * time.Minute, wantSiblingMode: MergeTrainSiblingRefreshAll},
		{name: "unparsable bound falls back", cfg: MergeTrainAutoMergeConfig{FrontGreenWithin: "soon"}, wantGreenWithin: DefaultMergeTrainFrontGreenWithin, wantSiblingMode: MergeTrainSiblingRefreshFrontOnly},
		{name: "unknown sibling mode is refused", cfg: MergeTrainAutoMergeConfig{SiblingRefresh: "sometimes"}, wantGreenWithin: DefaultMergeTrainFrontGreenWithin, wantSiblingMode: MergeTrainSiblingRefreshFrontOnly, wantValidateErr: true},
		{name: "non-positive bound is refused", cfg: MergeTrainAutoMergeConfig{FrontGreenWithin: "0m"}, wantValidateErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.cfg.EffectiveFrontGreenWithin(); got != tc.wantGreenWithin {
				t.Fatalf("EffectiveFrontGreenWithin = %v, want %v", got, tc.wantGreenWithin)
			}
			if got := tc.cfg.EffectiveSiblingRefresh(); got != tc.wantSiblingMode {
				t.Fatalf("EffectiveSiblingRefresh = %q, want %q", got, tc.wantSiblingMode)
			}
			err := tc.cfg.ValidateMergeTrain()
			if tc.wantValidateErr && err == nil {
				t.Fatalf("ValidateMergeTrain accepted %+v", tc.cfg)
			}
			if !tc.wantValidateErr && err != nil {
				t.Fatalf("ValidateMergeTrain rejected %+v: %v", tc.cfg, err)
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
