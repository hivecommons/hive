package config

import "strings"

// ScannerConfig tunes live pre-dispatch guards.
type ScannerConfig struct {
	// Autoscale lets the scanner lane grow and shrink with its unclaimed
	// stage/010-actionable backlog instead of running a fixed replica count
	// (hivecommons/hive#21236). Off by default.
	Autoscale            ScannerAutoscaleConfig `yaml:"autoscale,omitempty" json:"autoscale,omitzero"`
	SkipIssuesWithOpenPR *bool                  `yaml:"skip_issues_with_open_pr,omitempty" json:"skip_issues_with_open_pr,omitempty"`
	// DuplicateWorkerPRs is what the duplicate-fix sweep does with a duplicate
	// pull request opened by an agent session under a hive owner's login:
	// "hold" (default) or "close" (hivecommons/hive#26367).
	DuplicateWorkerPRs string `yaml:"duplicate_worker_prs,omitempty" json:"duplicate_worker_prs,omitempty"`
}

// Values of scanner.duplicate_worker_prs.
const (
	DuplicateWorkerPRsHold  = "hold"
	DuplicateWorkerPRsClose = "close"
)

// ClosesDuplicateWorkerPRs reports whether scanner.duplicate_worker_prs is
// "close". Any other value holds, the choice that closes nothing.
func (c ScannerConfig) ClosesDuplicateWorkerPRs() bool {
	return strings.EqualFold(strings.TrimSpace(c.DuplicateWorkerPRs), DuplicateWorkerPRsClose)
}

func (c ScannerConfig) IsSkipIssuesWithOpenPR() bool {
	return c.SkipIssuesWithOpenPR == nil || *c.SkipIssuesWithOpenPR
}
