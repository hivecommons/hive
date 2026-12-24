package config

import (
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// auto_merge.pr_overlap (hivecommons/hive#26250): unset is on with the
// documented defaults; every leaf is settable, and an explicit zero gap is
// kept.
func TestPROverlapAutoMergeConfigDefaults(t *testing.T) {
	var unset PROverlapAutoMergeConfig
	if !unset.IsEnabled() || unset.EffectiveMaxFileReadsPerPass() != DefaultPROverlapMaxFileReadsPerPass ||
		unset.EffectiveAdjacentLines() != DefaultPROverlapAdjacentLines || unset.EffectiveGroupBy() != PROverlapGroupByLines ||
		unset.EffectiveConsolidationMinFileSharePct() != DefaultPROverlapConsolidationMinFileSharePct {
		t.Fatalf("unset config does not read as the defaults: %+v", unset)
	}
	if err := unset.Validate(); err != nil {
		t.Fatalf("unset config must validate: %v", err)
	}
	off, zero, negative := false, 0, -1
	set := PROverlapAutoMergeConfig{Enabled: &off, MaxFileReadsPerPass: 4, AdjacentLines: &zero, GroupBy: " Files ", ConsolidationMinFileSharePct: 80}
	if set.IsEnabled() || set.EffectiveMaxFileReadsPerPass() != 4 || set.EffectiveAdjacentLines() != 0 ||
		set.EffectiveGroupBy() != PROverlapGroupByFiles || set.EffectiveConsolidationMinFileSharePct() != 80 {
		t.Fatalf("explicit values were not kept: %+v", set)
	}
	if err := set.Validate(); err != nil {
		t.Fatalf("explicit values must validate: %v", err)
	}
	fallback := PROverlapAutoMergeConfig{MaxFileReadsPerPass: -3, AdjacentLines: &negative, ConsolidationMinFileSharePct: -1, GroupBy: "lines"}
	if fallback.EffectiveMaxFileReadsPerPass() != DefaultPROverlapMaxFileReadsPerPass || fallback.EffectiveAdjacentLines() != DefaultPROverlapAdjacentLines ||
		fallback.EffectiveConsolidationMinFileSharePct() != DefaultPROverlapConsolidationMinFileSharePct || fallback.EffectiveGroupBy() != PROverlapGroupByLines {
		t.Fatalf("out-of-range values must fall back to the defaults: %+v", fallback)
	}
}

func TestPROverlapAutoMergeConfigValidation(t *testing.T) {
	negative, zero := -1, 0
	for _, tc := range []struct {
		name string
		cfg  PROverlapAutoMergeConfig
		want string
	}{
		{"unknown group_by", PROverlapAutoMergeConfig{GroupBy: "hunks"}, "group_by"},
		{"negative budget", PROverlapAutoMergeConfig{MaxFileReadsPerPass: -1}, "max_file_reads_per_pass"},
		{"negative gap", PROverlapAutoMergeConfig{AdjacentLines: &negative}, "adjacent_lines"},
		{"negative share", PROverlapAutoMergeConfig{ConsolidationMinFileSharePct: -1}, "consolidation_min_file_share_pct"},
		{"share over a hundred", PROverlapAutoMergeConfig{ConsolidationMinFileSharePct: 101}, "consolidation_min_file_share_pct"},
		{"a hundred is a share", PROverlapAutoMergeConfig{ConsolidationMinFileSharePct: 100, AdjacentLines: &zero}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.cfg.Validate()
			if tc.want == "" {
				if err != nil {
					t.Fatalf("Validate = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "auto_merge.pr_overlap."+tc.want) {
				t.Fatalf("Validate = %v, want an error naming auto_merge.pr_overlap.%s", err, tc.want)
			}
		})
	}
	bad := &Config{}
	bad.AutoMerge.PROverlap.GroupBy = "hunks"
	if err := bad.AutoMerge.PROverlap.Validate(); err == nil {
		t.Fatal("an unknown group_by must be refused")
	}
}

func TestPROverlapAutoMergeConfigYAMLKeys(t *testing.T) {
	var cfg AutoMergeConfig
	src := "pr_overlap:\n  enabled: false\n  max_file_reads_per_pass: 3\n  adjacent_lines: 0\n  group_by: files\n  consolidation_min_file_share_pct: 75\n"
	if err := yaml.Unmarshal([]byte(src), &cfg); err != nil {
		t.Fatal(err)
	}
	p := cfg.PROverlap
	if p.IsEnabled() || p.EffectiveMaxFileReadsPerPass() != 3 || p.EffectiveAdjacentLines() != 0 || p.EffectiveGroupBy() != PROverlapGroupByFiles || p.EffectiveConsolidationMinFileSharePct() != 75 {
		t.Fatalf("yaml keys were not read: %+v", p)
	}
}

// The hand-out mode of hivecommons/hive#26263: on by default, off with the
// comparison, threshold 0 and a four-hour bound unless set.
func TestPROverlapOutsideTrainsFirstConfig(t *testing.T) {
	var unset PROverlapAutoMergeConfig
	if !unset.OutsideTrainsFirstEnabled() || unset.EffectiveOutsideTrainsThreshold() != DefaultPROverlapOutsideTrainsThreshold ||
		unset.EffectiveTrainMemberMaxWait() != time.Duration(DefaultPROverlapTrainMemberMaxWaitMinutes)*time.Minute {
		t.Fatalf("unset does not read as the defaults: %+v", unset)
	}
	off, two, negative := false, 2, -1
	if (PROverlapAutoMergeConfig{Enabled: &off}).OutsideTrainsFirstEnabled() {
		t.Fatal("the mode needs the comparison: off with pr_overlap.enabled false")
	}
	if (PROverlapAutoMergeConfig{OutsideTrainsFirst: &off}).OutsideTrainsFirstEnabled() {
		t.Fatal("outside_trains_first: false was not read")
	}
	set := PROverlapAutoMergeConfig{OutsideTrainsThreshold: &two, TrainMemberMaxWaitMinutes: 30}
	if set.EffectiveOutsideTrainsThreshold() != 2 || set.EffectiveTrainMemberMaxWait() != 30*time.Minute || set.Validate() != nil {
		t.Fatalf("explicit values were not kept: %+v", set)
	}
	if got := (PROverlapAutoMergeConfig{OutsideTrainsThreshold: &negative}); got.EffectiveOutsideTrainsThreshold() != 0 || got.Validate() == nil || !strings.Contains(got.Validate().Error(), "outside_trains_threshold") {
		t.Fatalf("a negative threshold must fall back and be refused: %v", got.Validate())
	}
	if err := (PROverlapAutoMergeConfig{TrainMemberMaxWaitMinutes: -1}).Validate(); err == nil || !strings.Contains(err.Error(), "train_member_max_wait_minutes") {
		t.Fatalf("a negative wait must be refused: %v", err)
	}
	var cfg AutoMergeConfig
	if err := yaml.Unmarshal([]byte("pr_overlap:\n  outside_trains_first: false\n  outside_trains_threshold: 3\n  train_member_max_wait_minutes: 45\n"), &cfg); err != nil {
		t.Fatal(err)
	}
	if p := cfg.PROverlap; p.OutsideTrainsFirstEnabled() || p.EffectiveOutsideTrainsThreshold() != 3 || p.EffectiveTrainMemberMaxWait() != 45*time.Minute {
		t.Fatalf("yaml keys were not read: %+v", cfg.PROverlap)
	}
}

// auto_merge.pr_overlap.trial_merge (hivecommons/hive#26264): unset is on
// with the default mirror, size bound and budget; every leaf is settable.
func TestPROverlapTrialMergeConfigDefaults(t *testing.T) {
	var unset PROverlapTrialMergeConfig
	if !unset.IsEnabled() || unset.EffectiveMirrorDir() != DefaultPROverlapMirrorDir ||
		unset.EffectiveMaxMirrorSizeBytes() != int64(DefaultPROverlapMaxMirrorSizeMB)*1024*1024 ||
		unset.EffectiveMaxPerPass() != DefaultPROverlapTrialMergesPerPass {
		t.Fatalf("unset config does not read as the defaults: %+v", unset)
	}
	if err := unset.Validate(); err != nil {
		t.Fatalf("unset config must validate: %v", err)
	}
	off := false
	set := PROverlapTrialMergeConfig{Enabled: &off, MirrorDir: "/var/mirror", MaxMirrorSizeMB: 8, MaxPerPass: 12}
	if set.IsEnabled() || set.EffectiveMirrorDir() != "/var/mirror" || set.EffectiveMaxMirrorSizeBytes() != 8*1024*1024 || set.EffectiveMaxPerPass() != 12 {
		t.Fatalf("explicit values were not kept: %+v", set)
	}
	if err := set.Validate(); err != nil {
		t.Fatalf("explicit values must validate: %v", err)
	}
}

func TestPROverlapTrialMergeConfigValidation(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  PROverlapTrialMergeConfig
		want string
	}{
		{"relative mirror dir", PROverlapTrialMergeConfig{MirrorDir: "mirror"}, "mirror_dir"},
		{"negative size bound", PROverlapTrialMergeConfig{MaxMirrorSizeMB: -1}, "max_mirror_size_mb"},
		{"negative budget", PROverlapTrialMergeConfig{MaxPerPass: -1}, "max_per_pass"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.cfg.Validate()
			if err == nil || !strings.Contains(err.Error(), "auto_merge.pr_overlap.trial_merge."+tc.want) {
				t.Fatalf("Validate = %v, want an error naming auto_merge.pr_overlap.trial_merge.%s", err, tc.want)
			}
		})
	}
}

func TestPROverlapTrialMergeConfigYAMLKeys(t *testing.T) {
	var cfg AutoMergeConfig
	src := "pr_overlap:\n  trial_merge:\n    enabled: false\n    mirror_dir: /var/mirror\n    max_mirror_size_mb: 8\n    max_per_pass: 12\n"
	if err := yaml.Unmarshal([]byte(src), &cfg); err != nil {
		t.Fatal(err)
	}
	tm := cfg.PROverlap.TrialMerge
	if tm.IsEnabled() || tm.EffectiveMirrorDir() != "/var/mirror" || tm.EffectiveMaxMirrorSizeBytes() != 8*1024*1024 || tm.EffectiveMaxPerPass() != 12 {
		t.Fatalf("yaml keys were not read: %+v", tm)
	}
}
