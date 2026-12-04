package config

// ScannerConfig tunes live pre-dispatch guards.
type ScannerConfig struct {
	// Autoscale lets the scanner lane grow and shrink with its unclaimed
	// stage/010-actionable backlog instead of running a fixed replica count
	// (hivecommons/hive#21236). Off by default.
	Autoscale            ScannerAutoscaleConfig `yaml:"autoscale,omitempty" json:"autoscale,omitzero"`
	SkipIssuesWithOpenPR *bool                  `yaml:"skip_issues_with_open_pr,omitempty" json:"skip_issues_with_open_pr,omitempty"`
}

func (c ScannerConfig) IsSkipIssuesWithOpenPR() bool {
	return c.SkipIssuesWithOpenPR == nil || *c.SkipIssuesWithOpenPR
}
