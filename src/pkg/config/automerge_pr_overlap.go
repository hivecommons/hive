package config

import (
	"fmt"
	"path/filepath"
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
	// TrialMerge is auto_merge.pr_overlap.trial_merge: exact overlap from
	// trial merges on a local read-only mirror of each repository
	// (hivecommons/hive#26264). Unset is on wherever the comparison is.
	TrialMerge PROverlapTrialMergeConfig `yaml:"trial_merge,omitempty" json:"trial_merge,omitempty"`
}

// PROverlapTrialMergeConfig is auto_merge.pr_overlap.trial_merge. The mirror
// is read-only — the hive fetches it and runs `git merge-tree` on it, and
// never pushes from it.
type PROverlapTrialMergeConfig struct {
	// Enabled turns the trial merges on. Unset is on. Off, the levels stay
	// the file lists' predictions and Consolidation.TrialMerge stays
	// not-run; the comparison itself is unchanged.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// MirrorDir is where the mirrors live, one bare repository per watched
	// repository at MirrorDir/<owner>/<name>.git. Unset uses
	// DefaultPROverlapMirrorDir. It must be absolute.
	MirrorDir string `yaml:"mirror_dir,omitempty" json:"mirror_dir,omitempty"`
	// MaxMirrorSizeMB bounds the mirrors' size on disk, in megabytes. A pass
	// that finds the mirror past the bound stops before fetching; nothing is
	// deleted. Unset or 0 uses DefaultPROverlapMaxMirrorSizeMB.
	MaxMirrorSizeMB int `yaml:"max_mirror_size_mb,omitempty" json:"max_mirror_size_mb,omitempty"`
	// MaxPerPass is how many `git merge-tree` runs one pass may spend in one
	// repository: the heads merged onto the base tip, the pair trials and
	// the train folds all count. Unset or 0 uses
	// DefaultPROverlapTrialMergesPerPass.
	MaxPerPass int `yaml:"max_per_pass,omitempty" json:"max_per_pass,omitempty"`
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

	// DefaultPROverlapMirrorDir is where the trial-merge mirrors live: the
	// hive's durable storage.
	DefaultPROverlapMirrorDir = "/data/pr-overlap-mirror"
	// DefaultPROverlapMaxMirrorSizeMB bounds one mirror; two gibibytes
	// covers a repository the size of this one with its open pull requests'
	// heads.
	DefaultPROverlapMaxMirrorSizeMB = 2048
	// DefaultPROverlapTrialMergesPerPass is the merge-tree budget of one
	// pass: a repository with 100 open pull requests and 150 related pairs
	// is measured whole (100 head merges, 150 pair trials) and a train fold
	// costs one run per member after the first.
	DefaultPROverlapTrialMergesPerPass = 250
	// mbBytes is one megabyte in bytes.
	mbBytes = 1024 * 1024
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

// IsEnabled reports the auto_merge.pr_overlap.trial_merge.enabled switch;
// unset is on wherever the comparison itself is.
func (t PROverlapTrialMergeConfig) IsEnabled() bool {
	return t.Enabled == nil || *t.Enabled
}

// EffectiveMirrorDir applies the default mirror location.
func (t PROverlapTrialMergeConfig) EffectiveMirrorDir() string {
	if dir := strings.TrimSpace(t.MirrorDir); dir != "" {
		return dir
	}
	return DefaultPROverlapMirrorDir
}

// EffectiveMaxMirrorSizeBytes applies the default size bound; 0 means
// unbounded.
func (t PROverlapTrialMergeConfig) EffectiveMaxMirrorSizeBytes() int64 {
	if t.MaxMirrorSizeMB < 0 {
		return 0
	}
	if t.MaxMirrorSizeMB == 0 {
		return int64(DefaultPROverlapMaxMirrorSizeMB) * mbBytes
	}
	return int64(t.MaxMirrorSizeMB) * mbBytes
}

// EffectiveMaxPerPass applies the default merge-tree budget.
func (t PROverlapTrialMergeConfig) EffectiveMaxPerPass() int {
	if t.MaxPerPass <= 0 {
		return DefaultPROverlapTrialMergesPerPass
	}
	return t.MaxPerPass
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
	return p.TrialMerge.Validate()
}

// Validate rejects trial-merge values no reading of the setting could mean.
func (t PROverlapTrialMergeConfig) Validate() error {
	if dir := strings.TrimSpace(t.MirrorDir); dir != "" && !filepath.IsAbs(dir) {
		return fmt.Errorf("auto_merge.pr_overlap.trial_merge.mirror_dir must be an absolute path, got %q", t.MirrorDir)
	}
	if t.MaxMirrorSizeMB < 0 {
		return fmt.Errorf("auto_merge.pr_overlap.trial_merge.max_mirror_size_mb must be at least 0")
	}
	if t.MaxPerPass < 0 {
		return fmt.Errorf("auto_merge.pr_overlap.trial_merge.max_per_pass must be at least 0")
	}
	return nil
}
