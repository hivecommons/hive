package config

// ScannerConfig tunes live pre-dispatch guards.
type ScannerConfig struct {
	// Autoscale lets the scanner lane grow and shrink with its unclaimed
	// stage/010-actionable backlog instead of running a fixed replica count
	// (hivecommons/hive#21236). Off by default.
	Autoscale            ScannerAutoscaleConfig `yaml:"autoscale,omitempty" json:"autoscale,omitzero"`
	SkipIssuesWithOpenPR *bool                  `yaml:"skip_issues_with_open_pr,omitempty" json:"skip_issues_with_open_pr,omitempty"`
	// ActOnDedupeFindings lets the hive act on the dedupe agent's verified
	// findings (hivecommons/hive#26376). Off by default: the agent's
	// checklist stays a recommendation until the operator opts in.
	ActOnDedupeFindings *bool `yaml:"act_on_dedupe_findings,omitempty" json:"act_on_dedupe_findings,omitempty"`
}

func (c ScannerConfig) IsSkipIssuesWithOpenPR() bool {
	return c.SkipIssuesWithOpenPR == nil || *c.SkipIssuesWithOpenPR
}

// IsActOnDedupeFindings reports whether the dedupe-action sweep is on. Off
// unless explicitly set: acting on findings is an opt-in, the opposite
// default polarity from IsSkipIssuesWithOpenPR.
func (c ScannerConfig) IsActOnDedupeFindings() bool {
	return c.ActOnDedupeFindings != nil && *c.ActOnDedupeFindings
}
