package config

import (
	"fmt"
	"strings"
	"time"
)

// PROverlapAutoMergeConfig is auto_merge.pr_overlap: the early comparison of
// every open pull-request head with every other (hivecommons/hive#26250).
// It reads and reports, and the merge-train hand-out order is built on it
// (hivecommons/hive#26263: outside_trains_first and its two bounds below);
// it decides nothing a merge lane does.
type PROverlapAutoMergeConfig struct {
	// Enabled turns the comparison on. Unset is on. Off, no head is recorded,
	// no file list is read for the comparison and the stage tracker carries
	// no head_overlap.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// MaxFileReadsPerPass is how many file-list reads (GET /pulls/{n}/files,
	// one per head, paged by the hundred files) one automerge lane pass may
	// spend in one repository on heads it has not compared yet. A head past
	// the budget is read on a later pass. Unset or 0 uses
	// DefaultPROverlapMaxFileReadsPerPass.
	MaxFileReadsPerPass int `yaml:"max_file_reads_per_pass,omitempty" json:"max_file_reads_per_pass,omitempty"`
	// AdjacentLines is how many lines may lie between two pull requests'
	// hunks in one file for them still to count as changing the same lines.
	// Unset uses DefaultPROverlapAdjacentLines; 0 requires the hunks to
	// touch.
	AdjacentLines *int `yaml:"adjacent_lines,omitempty" json:"adjacent_lines,omitempty"`
	// GroupBy decides which relations put two pull requests in one early
	// train: "lines" (the default) groups pull requests expected to force
	// each other to rebase, "files" groups every pair that shares a file.
	GroupBy string `yaml:"group_by,omitempty" json:"group_by,omitempty"`
	// ConsolidationMinFileSharePct is the share of a train's files, in
	// percent, that at least two members must change before a train whose
	// members have one kind of author is reported as a consolidation
	// candidate. Unset or 0 uses DefaultPROverlapConsolidationMinFileSharePct.
	ConsolidationMinFileSharePct int `yaml:"consolidation_min_file_share_pct,omitempty" json:"consolidation_min_file_share_pct,omitempty"`
	// OutsideTrainsFirst is the hand-out mode of hivecommons/hive#26263:
	// pull requests in no merge train are handed out before train members,
	// and a train member that is not the front is not offered for rework
	// whose only cause is its base. Priority items are not affected. Unset
	// is on.
	OutsideTrainsFirst *bool `yaml:"outside_trains_first,omitempty" json:"outside_trains_first,omitempty"`
	// OutsideTrainsThreshold: train members are put after the others only
	// while more than this many pull requests outside trains are ready or
	// reworkable in the repository. Unset uses
	// DefaultPROverlapOutsideTrainsThreshold.
	OutsideTrainsThreshold *int `yaml:"outside_trains_threshold,omitempty" json:"outside_trains_threshold,omitempty"`
	// TrainMemberMaxWaitMinutes bounds how long a train member is put after
	// the others or withheld for its turn. Unset or 0 uses
	// DefaultPROverlapTrainMemberMaxWaitMinutes.
	TrainMemberMaxWaitMinutes int `yaml:"train_member_max_wait_minutes,omitempty" json:"train_member_max_wait_minutes,omitempty"`
}

// Defaults and values of auto_merge.pr_overlap.
const (
	DefaultPROverlapMaxFileReadsPerPass          = 10
	DefaultPROverlapAdjacentLines                = 3
	DefaultPROverlapConsolidationMinFileSharePct = 50
	// DefaultPROverlapOutsideTrainsThreshold: trains are worked as soon as
	// no pull request outside trains is waiting.
	DefaultPROverlapOutsideTrainsThreshold = 0
	// DefaultPROverlapTrainMemberMaxWaitMinutes: four hours.
	DefaultPROverlapTrainMemberMaxWaitMinutes = 240
	// PROverlapGroupByLines and PROverlapGroupByFiles are the values of
	// auto_merge.pr_overlap.group_by.
	PROverlapGroupByLines = "lines"
	PROverlapGroupByFiles = "files"
	// maxPROverlapSharePct is the top of a percentage.
	maxPROverlapSharePct = 100
)

// IsEnabled reports the auto_merge.pr_overlap.enabled switch; unset is on.
func (p PROverlapAutoMergeConfig) IsEnabled() bool {
	return p.Enabled == nil || *p.Enabled
}

// EffectiveMaxFileReadsPerPass applies the default budget.
func (p PROverlapAutoMergeConfig) EffectiveMaxFileReadsPerPass() int {
	if p.MaxFileReadsPerPass <= 0 {
		return DefaultPROverlapMaxFileReadsPerPass
	}
	return p.MaxFileReadsPerPass
}

// EffectiveAdjacentLines applies the default gap; an explicit 0 is kept.
func (p PROverlapAutoMergeConfig) EffectiveAdjacentLines() int {
	if p.AdjacentLines == nil || *p.AdjacentLines < 0 {
		return DefaultPROverlapAdjacentLines
	}
	return *p.AdjacentLines
}

// EffectiveGroupBy is "files" when set so, "lines" otherwise.
func (p PROverlapAutoMergeConfig) EffectiveGroupBy() string {
	if strings.EqualFold(strings.TrimSpace(p.GroupBy), PROverlapGroupByFiles) {
		return PROverlapGroupByFiles
	}
	return PROverlapGroupByLines
}

// EffectiveConsolidationMinFileSharePct applies the default share.
func (p PROverlapAutoMergeConfig) EffectiveConsolidationMinFileSharePct() int {
	if p.ConsolidationMinFileSharePct <= 0 {
		return DefaultPROverlapConsolidationMinFileSharePct
	}
	return p.ConsolidationMinFileSharePct
}

// OutsideTrainsFirstEnabled reports the hand-out mode. It needs the
// comparison: with auto_merge.pr_overlap.enabled off it is off.
func (p PROverlapAutoMergeConfig) OutsideTrainsFirstEnabled() bool {
	return p.IsEnabled() && (p.OutsideTrainsFirst == nil || *p.OutsideTrainsFirst)
}

// EffectiveOutsideTrainsThreshold applies the default threshold.
func (p PROverlapAutoMergeConfig) EffectiveOutsideTrainsThreshold() int {
	if p.OutsideTrainsThreshold == nil || *p.OutsideTrainsThreshold < 0 {
		return DefaultPROverlapOutsideTrainsThreshold
	}
	return *p.OutsideTrainsThreshold
}

// EffectiveTrainMemberMaxWait applies the default bound.
func (p PROverlapAutoMergeConfig) EffectiveTrainMemberMaxWait() time.Duration {
	minutes := p.TrainMemberMaxWaitMinutes
	if minutes <= 0 {
		minutes = DefaultPROverlapTrainMemberMaxWaitMinutes
	}
	return time.Duration(minutes) * time.Minute
}

// Validate rejects values no reading of the setting could mean.
func (p PROverlapAutoMergeConfig) Validate() error {
	switch strings.ToLower(strings.TrimSpace(p.GroupBy)) {
	case "", PROverlapGroupByLines, PROverlapGroupByFiles:
	default:
		return fmt.Errorf("auto_merge.pr_overlap.group_by must be lines or files, got %q", p.GroupBy)
	}
	if p.MaxFileReadsPerPass < 0 {
		return fmt.Errorf("auto_merge.pr_overlap.max_file_reads_per_pass must be at least 0")
	}
	if p.AdjacentLines != nil && *p.AdjacentLines < 0 {
		return fmt.Errorf("auto_merge.pr_overlap.adjacent_lines must be at least 0")
	}
	if p.ConsolidationMinFileSharePct < 0 || p.ConsolidationMinFileSharePct > maxPROverlapSharePct {
		return fmt.Errorf("auto_merge.pr_overlap.consolidation_min_file_share_pct must be between 0 and %d", maxPROverlapSharePct)
	}
	if p.OutsideTrainsThreshold != nil && *p.OutsideTrainsThreshold < 0 {
		return fmt.Errorf("auto_merge.pr_overlap.outside_trains_threshold must be at least 0")
	}
	if p.TrainMemberMaxWaitMinutes < 0 {
		return fmt.Errorf("auto_merge.pr_overlap.train_member_max_wait_minutes must be at least 0")
	}
	return nil
}
