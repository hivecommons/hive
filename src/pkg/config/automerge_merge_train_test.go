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

// The drain settings of hivecommons/hive#26258 (auto_merge.merge_train.*):
// every new behaviour carries a named setting with a default.
func TestMergeTrainDrainSettings(t *testing.T) {
	off, on := false, true
	for _, tc := range []struct {
		name              string
		cfg               MergeTrainAutoMergeConfig
		wantFrontGreen    time.Duration
		wantRerank        time.Duration
		wantMaxConcurrent int
	}{
		{"unset is measured defaults", MergeTrainAutoMergeConfig{}, DefaultMergeTrainFrontGreenWithin, DefaultMergeTrainRerankInterval, DefaultMergeTrainMaxConcurrentRefreshes},
		{"explicit values", MergeTrainAutoMergeConfig{FrontGreenWithin: "20m", RerankInterval: "5m", MaxConcurrentRefreshes: 3}, 20 * time.Minute, 5 * time.Minute, 3},
		{"unparsable and non-positive fall back", MergeTrainAutoMergeConfig{FrontGreenWithin: "soon", RerankInterval: "-5m", MaxConcurrentRefreshes: -2}, DefaultMergeTrainFrontGreenWithin, DefaultMergeTrainRerankInterval, DefaultMergeTrainMaxConcurrentRefreshes},
	} {
		if got := tc.cfg.EffectiveFrontGreenWithin(); got != tc.wantFrontGreen {
			t.Fatalf("%s: EffectiveFrontGreenWithin = %v, want %v", tc.name, got, tc.wantFrontGreen)
		}
		if got := tc.cfg.EffectiveRerankInterval(); got != tc.wantRerank {
			t.Fatalf("%s: EffectiveRerankInterval = %v, want %v", tc.name, got, tc.wantRerank)
		}
		if got := tc.cfg.EffectiveMaxConcurrentRefreshes(); got != tc.wantMaxConcurrent {
			t.Fatalf("%s: EffectiveMaxConcurrentRefreshes = %v, want %v", tc.name, got, tc.wantMaxConcurrent)
		}
	}
	if (MergeTrainAutoMergeConfig{}).SkipDisjointRefreshEnabled() {
		t.Fatal("skip_disjoint_refresh defaults off")
	}
	if (MergeTrainAutoMergeConfig{SkipDisjointRefresh: &off}).SkipDisjointRefreshEnabled() {
		t.Fatal("skip_disjoint_refresh explicit off must stay off")
	}
	if !(MergeTrainAutoMergeConfig{SkipDisjointRefresh: &on}).SkipDisjointRefreshEnabled() {
		t.Fatal("skip_disjoint_refresh explicit on must be on")
	}
}

func TestMergeTrainDrainSettingsValidate(t *testing.T) {
	for _, tc := range []struct {
		raw     string
		wantErr bool
	}{
		{"", false},
		{"45m", false},
		{"1h30m", false},
		{"soon", true},
		{"-5m", true},
		{"0s", true},
	} {
		cfg := MergeTrainAutoMergeConfig{FrontGreenWithin: tc.raw}
		if got := cfg.Validate() != nil; got != tc.wantErr {
			t.Fatalf("front_green_within %q: err=%v wantErr=%v", tc.raw, cfg.Validate(), tc.wantErr)
		}
		cfg = MergeTrainAutoMergeConfig{RerankInterval: tc.raw}
		if got := cfg.Validate() != nil; got != tc.wantErr {
			t.Fatalf("rerank_interval %q: err=%v wantErr=%v", tc.raw, cfg.Validate(), tc.wantErr)
		}
	}
	if err := (MergeTrainAutoMergeConfig{}).Validate(); err != nil {
		t.Fatalf("empty config: %v", err)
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
