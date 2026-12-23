package config

import (
	"strings"
	"testing"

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
