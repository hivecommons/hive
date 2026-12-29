package config

import (
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
)

// The values of decisions.one_rule.mode.
const (
	// OneRuleModeEnforce: the rule decides. A park label that did not come
	// through the rule is not written, and the tracker row asks only what the
	// rule allows.
	OneRuleModeEnforce = "enforce"
	// OneRuleModeReport: nothing on GitHub is refused or rewritten; every park
	// the rule would have refused is logged and counted. The tracker's rows say
	// what the rule says, except that an item GitHub still parks keeps its ask.
	// The default.
	OneRuleModeReport = "report"
	// OneRuleModeOff: the rule is not consulted.
	OneRuleModeOff = "off"
)

// The values of decisions.one_rule.upgrade_sweep.
const (
	// OneRuleSweepOn: once per data directory, every item that wears a park
	// label is re-evaluated and the hive's own parks that no longer qualify
	// are released, with an audit record.
	OneRuleSweepOn = "on"
	// OneRuleSweepDryRun: the same pass writes only its audit lines
	// ("would-release") and leaves no marker, so `on` still runs it later.
	// The default: an operator reads what it would release, then sets `on`.
	OneRuleSweepDryRun = "dry-run"
	// OneRuleSweepOff: no sweep.
	OneRuleSweepOff = "off"
)

// OneRuleConfig (`decisions.one_rule:`) tunes the one rule that says when the
// hive asks a person (hivecommons/hive#27691, pkg/askpolicy). Unset, every
// field has the default its comment names: the rule reports and its sweep is
// a dry run, so nothing changes until an operator sets mode: enforce.
type OneRuleConfig struct {
	// Mode is report (default), enforce or off.
	Mode string `yaml:"mode,omitempty" json:"mode,omitempty"`
	// SecurityReviewAsks: the hive's security review perspective returning
	// "requires a person" counts as a security flag. Default true.
	SecurityReviewAsks *bool `yaml:"security_review_asks,omitempty" json:"security_review_asks,omitempty"`
	// SendBackNonSecurityVerdict: a review perspective other than security
	// that returns "requires a person" is treated as changes requested and
	// goes back to be fixed. Default true.
	SendBackNonSecurityVerdict *bool `yaml:"send_back_non_security_verdict,omitempty" json:"send_back_non_security_verdict,omitempty"`
	// DismissStaleChangeRequest: dismiss a person's stale change request on a
	// trusted author's pull request once every requested point is checked as
	// done. Default false. Only enforce mode permits the write.
	DismissStaleChangeRequest *bool `yaml:"dismiss_stale_change_request,omitempty" json:"dismiss_stale_change_request,omitempty"`
	// PassedNeedsGreenCI: a tracker row reads "Review, passed" and offers an
	// approval only with positive knowledge that the checks on the pull
	// request's current head are green; running checks read CI, and missing,
	// stale or another head's checks read "checking". A head read and found
	// to have no CI, where none is required, counts as green. It corrects a
	// row in report mode too. Default true.
	PassedNeedsGreenCI *bool `yaml:"passed_needs_green_ci,omitempty" json:"passed_needs_green_ci,omitempty"`
	// UpgradeSweep is dry-run (default), on or off.
	UpgradeSweep string `yaml:"upgrade_sweep,omitempty" json:"upgrade_sweep,omitempty"`
	// Limits bounds the automatic steps.
	Limits *OneRuleLimitsConfig `yaml:"limits,omitempty" json:"limits,omitempty"`
}

// OneRuleLimitsConfig (`decisions.one_rule.limits:`) bounds each automatic
// step before the item counts as stuck. Zero or unset means the default.
type OneRuleLimitsConfig struct {
	// RerunCI is how many times the hive re-runs failed checks on one head.
	// Default 3.
	RerunCI int `yaml:"rerun_ci,omitempty" json:"rerun_ci,omitempty"`
	// Rebase is how many times it updates one head onto its base. Default 2.
	Rebase int `yaml:"rebase,omitempty" json:"rebase,omitempty"`
	// FixRounds is how many times it sends one pull request to the fix lane.
	// Default 3.
	FixRounds int `yaml:"fix_rounds,omitempty" json:"fix_rounds,omitempty"`
	// Redispatch is how many times it offers one issue to a worker again.
	// Default 2.
	Redispatch int `yaml:"redispatch,omitempty" json:"redispatch,omitempty"`
	// SharedCIFailureMinPRs is how many open pull requests must fail the same
	// check on their current heads before the failure is treated as one
	// shared problem the hive waits on, not one stuck item each. Default 3.
	SharedCIFailureMinPRs int `yaml:"shared_ci_failure_min_prs,omitempty" json:"shared_ci_failure_min_prs,omitempty"`
	// BlockerWait is how long an item waits on a blocker in the tracker
	// before the dependency is re-checked. A Go duration; default 336h (14 days).
	BlockerWait string `yaml:"blocker_wait,omitempty" json:"blocker_wait,omitempty"`
	// OutsideEventWait is the same for an event outside the tracker. A Go
	// duration; default 1440h (60 days).
	OutsideEventWait string `yaml:"outside_event_wait,omitempty" json:"outside_event_wait,omitempty"`
}

// OneRuleMode is the effective decisions.one_rule.mode. Unset, the rule
// reports: for the first deploy an operator reads what it would change (the
// audit lines and the consistency count) before setting `enforce`.
func (c DecisionsConfig) OneRuleMode() string {
	if c.OneRule == nil {
		return OneRuleModeReport
	}
	switch mode := strings.ToLower(strings.TrimSpace(c.OneRule.Mode)); mode {
	case OneRuleModeEnforce, OneRuleModeOff:
		return mode
	}
	return OneRuleModeReport
}

// OneRuleUpgradeSweep is the effective decisions.one_rule.upgrade_sweep. With
// the rule off there is no sweep.
func (c DecisionsConfig) OneRuleUpgradeSweep() string {
	if c.OneRuleMode() == OneRuleModeOff {
		return OneRuleSweepOff
	}
	if c.OneRule == nil {
		return OneRuleSweepDryRun
	}
	switch sweep := strings.ToLower(strings.TrimSpace(c.OneRule.UpgradeSweep)); sweep {
	case OneRuleSweepDryRun, OneRuleSweepOff:
		return sweep
	case OneRuleSweepOn:
		if c.OneRuleMode() == OneRuleModeReport {
			// Reporting changes nothing, so its sweep only reports too.
			return OneRuleSweepDryRun
		}
		return OneRuleSweepOn
	}
	return OneRuleSweepDryRun
}

// OneRuleSendBackNonSecurityVerdict is the effective
// decisions.one_rule.send_back_non_security_verdict.
func (c DecisionsConfig) OneRuleSendBackNonSecurityVerdict() bool {
	if c.OneRuleMode() != OneRuleModeEnforce {
		return false
	}
	if c.OneRule == nil || c.OneRule.SendBackNonSecurityVerdict == nil {
		return true
	}
	return *c.OneRule.SendBackNonSecurityVerdict
}

// OneRulePassedNeedsGreenCI is the effective
// decisions.one_rule.passed_needs_green_ci: on unless the rule is off or the
// setting says no.
func (c DecisionsConfig) OneRulePassedNeedsGreenCI() bool {
	if c.OneRuleMode() == OneRuleModeOff {
		return false
	}
	if c.OneRule == nil || c.OneRule.PassedNeedsGreenCI == nil {
		return true
	}
	return *c.OneRule.PassedNeedsGreenCI
}

// OneRuleSettings is the rule's settings as pkg/askpolicy reads them.
func (c DecisionsConfig) OneRuleSettings() askpolicy.Settings {
	s := askpolicy.DefaultSettings()
	if c.OneRule == nil {
		return s
	}
	if v := c.OneRule.SecurityReviewAsks; v != nil {
		s.SecurityReviewAsks = *v
	}
	if v := c.OneRule.DismissStaleChangeRequest; v != nil {
		s.DismissStaleChangeRequest = *v
	}
	if l := c.OneRule.Limits; l != nil {
		if l.RerunCI > 0 {
			s.Limits.RerunCI = l.RerunCI
		}
		if l.Rebase > 0 {
			s.Limits.Rebase = l.Rebase
		}
		if l.FixRounds > 0 {
			s.Limits.FixRounds = l.FixRounds
		}
		if l.Redispatch > 0 {
			s.Limits.Redispatch = l.Redispatch
		}
		if l.SharedCIFailureMinPRs > 1 {
			s.Limits.SharedCIFailureMinPRs = l.SharedCIFailureMinPRs
		}
		if d, err := time.ParseDuration(strings.TrimSpace(l.BlockerWait)); err == nil && d > 0 {
			s.Limits.BlockerWait = d
		}
		if d, err := time.ParseDuration(strings.TrimSpace(l.OutsideEventWait)); err == nil && d > 0 {
			s.Limits.OutsideEventWait = d
		}
	}
	return s
}
