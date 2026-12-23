package config

import (
	"fmt"
	"strings"
)

// PROverlapAutoMergeConfig is auto_merge.pr_overlap: the early comparison of
// every open pull-request head with every other (hivecommons/hive#26250).
// It reads and reports; it decides nothing a merge lane does.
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
}

// Defaults and values of auto_merge.pr_overlap.
const (
	DefaultPROverlapMaxFileReadsPerPass          = 10
	DefaultPROverlapAdjacentLines                = 3
	DefaultPROverlapConsolidationMinFileSharePct = 50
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
	return nil
}
