package config

import (
	"fmt"
	"strings"
)

// CIAwarenessConfig is auto_merge.ci_awareness: the merge gate that looks at
// every GitHub Actions workflow run on a pull request's head, not just the
// required checks, before any automerge lane merges it.
//
// Required checks say whether the branch's protection is satisfied. They say
// nothing about a manually dispatched end-to-end run, a nightly workflow
// someone pointed at the PR's branch, or an optional workflow that is still
// running: tuna-os/escape-hatch#261 was merged by the contributor lane while
// four workflow_dispatch runs of its Windows end-to-end suite were in flight
// on the PR's head, and all four failed after the merge. With this gate on,
// a lane does not merge while any workflow run on the head is queued or in
// progress (`ci-in-flight`), nor while the latest run of any workflow on the
// head ended failed, cancelled or timed out (`ci-failed-run`), and the
// contributor lane's soak stretches to cover how long the repository's CI
// usually takes (the adaptive soak).
//
// Default ON. The zero value is the safe default.
type CIAwarenessConfig struct {
	// Enabled turns the gate off when explicitly false. nil means on.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// LookbackRuns is how many recently completed workflow runs per
	// repository (and per workflow, for a workflow that ran on the head but
	// not in that window) the adaptive soak learns run times from. 0/unset
	// means DefaultCIAwarenessLookbackRuns; GitHub serves at most 100.
	LookbackRuns int `yaml:"lookback_runs,omitempty" json:"lookback_runs,omitempty"`
	// Percentile is the run-time percentile the adaptive soak uses as a
	// workflow's "typical" duration. 0/unset means
	// DefaultCIAwarenessPercentile.
	Percentile int `yaml:"percentile,omitempty" json:"percentile,omitempty"`
	// MarginMinutes is added to the slowest workflow's typical duration.
	// nil means DefaultCIAwarenessMarginMinutes; an explicit 0 adds nothing.
	MarginMinutes *int `yaml:"margin_minutes,omitempty" json:"margin_minutes,omitempty"`
	// MaxSoakMinutes caps the adaptive soak. 0/unset means
	// DefaultCIAwarenessMaxSoakMinutes. It never shortens the configured
	// contributor-lane soak_minutes.
	MaxSoakMinutes int `yaml:"max_soak_minutes,omitempty" json:"max_soak_minutes,omitempty"`
	// BlockOnFailedRuns holds a merge while the latest run of any workflow
	// on the head concluded failure, cancelled, timed_out or
	// startup_failure, required or not. nil means on.
	BlockOnFailedRuns *bool `yaml:"block_on_failed_runs,omitempty" json:"block_on_failed_runs,omitempty"`
	// MaxAdvisoryHoldMinutes caps how long an in-flight run whose workflow
	// produced no check in the repository's required set (an advisory run)
	// holds a merge. Past the bound the gate proceeds on the required
	// checks and logs the release once; the reason and the stage caption
	// say `(advisory, held 12m/30m)`. A run in the required set holds
	// without bound, whatever this value. 0/unset means
	// DefaultCIAwarenessMaxAdvisoryHoldMinutes. The required set is the
	// operator-declared auto_merge.required_checks (per-repository
	// override included); where none is declared every run keeps the
	// unbounded hold and ignore_workflows is the configured advisory list.
	MaxAdvisoryHoldMinutes int `yaml:"max_advisory_hold_minutes,omitempty" json:"max_advisory_hold_minutes,omitempty"`
	// IgnoreWorkflows names workflows (by name, or by file name such as
	// `labeler.yml`) the gate does not wait for or block on, matched
	// case-insensitively. Empty (the default) ignores none.
	IgnoreWorkflows []string `yaml:"ignore_workflows,omitempty" json:"ignore_workflows,omitempty"`
	// HoldLabels are labels that hold a pull request out of every automerge
	// lane at the merge step. nil means DefaultCIAwarenessHoldLabels; an
	// explicit empty list holds on none.
	HoldLabels []string `yaml:"hold_labels,omitempty" json:"hold_labels,omitempty"`
	// HoldTitleMarkers are phrases that, anywhere in a pull request's title
	// (case-insensitively), hold it out of every automerge lane. nil means
	// DefaultCIAwarenessHoldTitleMarkers; an explicit empty list holds on
	// none.
	HoldTitleMarkers []string `yaml:"hold_title_markers,omitempty" json:"hold_title_markers,omitempty"`
}

const (
	// DefaultCIAwarenessLookbackRuns is how many completed runs the adaptive
	// soak reads per repository.
	DefaultCIAwarenessLookbackRuns = 50
	// DefaultCIAwarenessPercentile is the run-time percentile taken as a
	// workflow's typical duration.
	DefaultCIAwarenessPercentile = 90
	// DefaultCIAwarenessMarginMinutes is added to the slowest typical
	// duration.
	DefaultCIAwarenessMarginMinutes = 10
	// DefaultCIAwarenessMaxSoakMinutes caps the adaptive soak (6h).
	DefaultCIAwarenessMaxSoakMinutes = 360
	// DefaultCIAwarenessMaxAdvisoryHoldMinutes caps how long an advisory
	// workflow run holds a merge before the gate proceeds on the required
	// checks (30m).
	DefaultCIAwarenessMaxAdvisoryHoldMinutes = 30
	// maxCIAwarenessLookbackRuns is GitHub's page-size ceiling.
	maxCIAwarenessLookbackRuns = 100
)

// DefaultCIAwarenessHoldLabels are the labels that hold a pull request at the
// merge step when auto_merge.ci_awareness.hold_labels is unset. `needs-e2e`
// is the label a maintainer puts on a change whose proof is an end-to-end run
// no required check covers.
var DefaultCIAwarenessHoldLabels = []string{"needs-e2e"}

// DefaultCIAwarenessHoldTitleMarkers are the title phrases that hold a pull
// request at the merge step when auto_merge.ci_awareness.hold_title_markers is
// unset. Matching is case-insensitive, so "DO NOT MERGE" and "[do not merge]"
// both hold.
var DefaultCIAwarenessHoldTitleMarkers = []string{"do not merge", "do-not-merge"}

// IsEnabled reports whether the gate runs (default on).
func (c CIAwarenessConfig) IsEnabled() bool {
	return c.Enabled == nil || *c.Enabled
}

// BlocksOnFailedRuns reports whether a failed run on the head holds the
// merge (default on).
func (c CIAwarenessConfig) BlocksOnFailedRuns() bool {
	return c.BlockOnFailedRuns == nil || *c.BlockOnFailedRuns
}

// EffectiveLookbackRuns resolves LookbackRuns, capped at GitHub's page size.
func (c CIAwarenessConfig) EffectiveLookbackRuns() int {
	switch {
	case c.LookbackRuns <= 0:
		return DefaultCIAwarenessLookbackRuns
	case c.LookbackRuns > maxCIAwarenessLookbackRuns:
		return maxCIAwarenessLookbackRuns
	}
	return c.LookbackRuns
}

// EffectivePercentile resolves Percentile.
func (c CIAwarenessConfig) EffectivePercentile() int {
	if c.Percentile <= 0 {
		return DefaultCIAwarenessPercentile
	}
	return c.Percentile
}

// EffectiveMarginMinutes resolves MarginMinutes.
func (c CIAwarenessConfig) EffectiveMarginMinutes() int {
	if c.MarginMinutes == nil {
		return DefaultCIAwarenessMarginMinutes
	}
	return *c.MarginMinutes
}

// EffectiveMaxSoakMinutes resolves MaxSoakMinutes.
func (c CIAwarenessConfig) EffectiveMaxSoakMinutes() int {
	if c.MaxSoakMinutes <= 0 {
		return DefaultCIAwarenessMaxSoakMinutes
	}
	return c.MaxSoakMinutes
}

// EffectiveMaxAdvisoryHoldMinutes resolves MaxAdvisoryHoldMinutes.
func (c CIAwarenessConfig) EffectiveMaxAdvisoryHoldMinutes() int {
	if c.MaxAdvisoryHoldMinutes <= 0 {
		return DefaultCIAwarenessMaxAdvisoryHoldMinutes
	}
	return c.MaxAdvisoryHoldMinutes
}

// EffectiveHoldLabels resolves nil to DefaultCIAwarenessHoldLabels, lower-cased
// and trimmed. It returns a copy.
func (c CIAwarenessConfig) EffectiveHoldLabels() []string {
	src := c.HoldLabels
	if src == nil {
		src = DefaultCIAwarenessHoldLabels
	}
	return normalizedNonEmpty(src)
}

// EffectiveHoldTitleMarkers resolves nil to DefaultCIAwarenessHoldTitleMarkers,
// lower-cased and trimmed. It returns a copy.
func (c CIAwarenessConfig) EffectiveHoldTitleMarkers() []string {
	src := c.HoldTitleMarkers
	if src == nil {
		src = DefaultCIAwarenessHoldTitleMarkers
	}
	return normalizedNonEmpty(src)
}

// EffectiveIgnoreWorkflows returns IgnoreWorkflows lower-cased and trimmed.
func (c CIAwarenessConfig) EffectiveIgnoreWorkflows() []string {
	return normalizedNonEmpty(c.IgnoreWorkflows)
}

func normalizedNonEmpty(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s = strings.ToLower(strings.TrimSpace(s)); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// Validate rejects values that cannot mean anything.
func (c CIAwarenessConfig) Validate() error {
	if c.LookbackRuns < 0 {
		return fmt.Errorf("auto_merge.ci_awareness.lookback_runs must be 0 (default %d) or greater, got %d", DefaultCIAwarenessLookbackRuns, c.LookbackRuns)
	}
	if c.Percentile < 0 || c.Percentile > 100 {
		return fmt.Errorf("auto_merge.ci_awareness.percentile must be between 1 and 100 (0 means %d), got %d", DefaultCIAwarenessPercentile, c.Percentile)
	}
	if c.MarginMinutes != nil && *c.MarginMinutes < 0 {
		return fmt.Errorf("auto_merge.ci_awareness.margin_minutes must be 0 or greater, got %d", *c.MarginMinutes)
	}
	if c.MaxSoakMinutes < 0 {
		return fmt.Errorf("auto_merge.ci_awareness.max_soak_minutes must be 0 (default %d) or greater, got %d", DefaultCIAwarenessMaxSoakMinutes, c.MaxSoakMinutes)
	}
	if c.MaxAdvisoryHoldMinutes < 0 {
		return fmt.Errorf("auto_merge.ci_awareness.max_advisory_hold_minutes must be 0 (default %d) or greater, got %d", DefaultCIAwarenessMaxAdvisoryHoldMinutes, c.MaxAdvisoryHoldMinutes)
	}
	return nil
}
