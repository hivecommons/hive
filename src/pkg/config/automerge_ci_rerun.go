package config

import (
	"fmt"
	"strings"
	"time"
)

// CIRerunConfig is auto_merge.ci_rerun: what the hive does about a head whose
// CI needs a person to press a button (hivecommons/hive#26368,
// hivecommons/hive#26370, hivecommons/hive#26444).
//
// Three re-runs are on unless switched off. One is the re-run before_asking
// allows, described below. Another is the red runs on a head a worker
// reported as needing no change. The worker asked for that re-run and may not
// press the button itself, so with it off the report could only end in a
// question to a person (hivecommons/hive#27632). The last is the one re-run
// of a job GitHub left reporting unfinished on the hive's own pull request
// (github.RerunStalledCheck, hivecommons/hive#29015), bounded by MaxPerHead
// like the rest. `enabled: false` turns all of them off.
//
// The other re-runs are an opt-in. On, the hive also re-runs, through the Actions API and
// a bounded number of times per head, the runs of an optional check that timed out (and
// any stale run beside it; before_asking allows this one too), and the failed
// jobs of an optional run that ended `failure` only because GitHub never gave its jobs a runner (and any timed-out
// or stale run beside it), and the red runs of another bot's pull request
// (hivecommons/hive#27329). A run that concluded cancelled is
// re-run by these only when it is optional and GitHub says its jobs hit their
// time limit and ran at least the timeout-minutes their workflow gives them, so
// that a person's cancel stands. It never
// pushes. Where the re-run cannot
// happen, or did not help, the pull request is parked for a person with the
// reason on its row; another bot's waits for the bot's next run instead.
// Separately, and with the re-runs off too, it names a
// required check that no run on the head produces.
//
// before_asking is the rule that the hive does not ask a person for a step it
// may take itself. Before a pull request is parked for its owner the hive
// works out what it would answer if the owner pressed "Let hive decide". Where
// that answer is one of a closed list of steps that approve nothing and can be
// undone, it takes the step and does not ask: re-run red runs that ended
// without a verdict (timed out, stale, or cancelled with nobody having chosen
// to cancel them; an optional run that timed out is one), send the pull request back to be rebased, send it back to
// get CI green, or hand the hive's own pull request back to its fix lane. It
// does so at most max_per_head times per head; after that the owner is asked,
// as before. On unless set to false.
type CIRerunConfig struct {
	// Enabled turns the re-runs on when explicitly true. nil leaves
	// on the one a worker asked for (NoChangeIsEnabled) and the one
	// before_asking allows (CutOffIsEnabled); the others are off. false turns every one of them off.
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
	// BeforeAsking lets the hive take a step it may take without a person
	// instead of asking the owner for it (see the type's comment). nil means
	// on; false asks the owner as before. The steps are bounded per head by
	// MaxPerHead.
	BeforeAsking *bool `yaml:"before_asking,omitempty" json:"before_asking,omitempty"`
	// RequestWorkflow lets the hive ask the repository's ci-rerun-request.yml
	// workflow for a re-run GitHub refuses its App for want of Actions write
	// (hivecommons/hive#27894). nil means on; it does nothing in a repository
	// without that workflow. It starts no re-run the keys above do not allow.
	RequestWorkflow *bool `yaml:"request_workflow,omitempty" json:"request_workflow,omitempty"`
}

const (
	// DefaultCIRerunMaxPerHead: one re-run tells a flake from a failure, a
	// second covers a runner outage that outlasted the first.
	DefaultCIRerunMaxPerHead = 2
	// DefaultRequiredCheckReportGrace is longer than the 30 to 44 minute CI
	// runs measured in hivecommons/hive#26258.
	DefaultRequiredCheckReportGrace = time.Hour
)

// IsEnabled reports whether the re-runs are on; unset is off.
func (c CIRerunConfig) IsEnabled() bool { return c.Enabled != nil && *c.Enabled }

// NoChangeIsEnabled reports whether the hive re-runs the red runs on a head a
// worker reported as needing no change. Unset is on: the worker asked for the
// re-run, and only an explicit `enabled: false` withholds it.
func (c CIRerunConfig) NoChangeIsEnabled() bool { return c.Enabled == nil || *c.Enabled }

// ActsBeforeAsking reports whether the hive takes a step it may take without
// a person instead of asking the owner for it. Unset is on.
func (c CIRerunConfig) ActsBeforeAsking() bool { return c.BeforeAsking == nil || *c.BeforeAsking }

// RequestsWorkflow reports whether the hive may ask the repository's own
// workflow for a re-run its App is refused. Unset is on.
func (c CIRerunConfig) RequestsWorkflow() bool {
	return c.RequestWorkflow == nil || *c.RequestWorkflow
}

// CutOffIsEnabled reports whether the hive re-runs, with nobody asking, the
// red runs on a head where every one of them ended without a verdict and none
// failed. It is one of the steps before_asking allows, and `enabled: false`
// withholds it like every other re-run.
func (c CIRerunConfig) CutOffIsEnabled() bool { return c.ActsBeforeAsking() && c.NoChangeIsEnabled() }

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
