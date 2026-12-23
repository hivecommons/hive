package config

import (
	"fmt"
	"strings"
	"time"
)

// CIRerunConfig is auto_merge.ci_rerun: what the hive does about a head whose
// CI needs a person to press a button (hivecommons/hive#26368,
// hivecommons/hive#26370).
//
// It re-runs, through the Actions API and a bounded number of times per head,
// the red runs on a head a worker reported as needing no change, and the runs
// of an optional check that ended cancelled or timed out. It never pushes.
// Where the re-run cannot happen, or did not help, the pull request is parked
// for a person with the reason on its row. It also names a required check
// that no run on the head produces.
type CIRerunConfig struct {
	// Enabled turns the re-runs off when explicitly false. nil means on.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// MaxPerHead bounds the re-runs of one workflow run, counted by GitHub's
	// run attempt, so a restart does not reset it. 0/unset means
	// DefaultCIRerunMaxPerHead.
	MaxPerHead int `yaml:"max_per_head,omitempty" json:"max_per_head,omitempty"`
	// RequiredCheckReportGrace is how long after the hive first saw a head a
	// required check may stay unreported, with every run on the head finished,
	// before the pull request is parked with that check named. A duration
	// string ("60m"); "0" turns the check off. Unset means
	// DefaultRequiredCheckReportGrace.
	RequiredCheckReportGrace string `yaml:"required_check_report_grace,omitempty" json:"required_check_report_grace,omitempty"`
}

const (
	// DefaultCIRerunMaxPerHead: one re-run tells a flake from a failure, a
	// second covers a runner outage that outlasted the first.
	DefaultCIRerunMaxPerHead = 2
	// DefaultRequiredCheckReportGrace is longer than the 30 to 44 minute CI
	// runs measured in hivecommons/hive#26258.
	DefaultRequiredCheckReportGrace = time.Hour
)

// IsEnabled reports whether the re-runs are on (the default).
func (c CIRerunConfig) IsEnabled() bool { return c.Enabled == nil || *c.Enabled }

// EffectiveMaxPerHead applies the default re-run bound.
func (c CIRerunConfig) EffectiveMaxPerHead() int {
	if c.MaxPerHead <= 0 {
		return DefaultCIRerunMaxPerHead
	}
	return c.MaxPerHead
}

// EffectiveRequiredCheckReportGrace parses RequiredCheckReportGrace; 0 is off.
func (c CIRerunConfig) EffectiveRequiredCheckReportGrace() time.Duration {
	raw := strings.TrimSpace(c.RequiredCheckReportGrace)
	if raw == "" {
		return DefaultRequiredCheckReportGrace
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < 0 {
		return DefaultRequiredCheckReportGrace
	}
	return d
}

// Validate rejects a negative bound and a grace that is not a duration.
func (c CIRerunConfig) Validate() error {
	if c.MaxPerHead < 0 {
		return fmt.Errorf("auto_merge.ci_rerun.max_per_head must not be negative, got %d", c.MaxPerHead)
	}
	if raw := strings.TrimSpace(c.RequiredCheckReportGrace); raw != "" {
		if d, err := time.ParseDuration(raw); err != nil || d < 0 {
			return fmt.Errorf("auto_merge.ci_rerun.required_check_report_grace must be a duration of 0 or more, got %q", raw)
		}
	}
	return nil
}

// DefaultMergeTrainRequeueTurnsPerPass is
// auto_merge.merge_train.requeue_turns_per_pass when unset: enough to put a
// line of stranded pull requests back in a few passes without turning one
// lane's pass into a full sweep of another's.
const DefaultMergeTrainRequeueTurnsPerPass = 5

// EffectiveRequeueTurnsPerPass applies the default; an explicit 0 is off.
func (m MergeTrainAutoMergeConfig) EffectiveRequeueTurnsPerPass() int {
	if m.RequeueTurnsPerPass == nil {
		return DefaultMergeTrainRequeueTurnsPerPass
	}
	return *m.RequeueTurnsPerPass
}
