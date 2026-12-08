package config

import (
	"fmt"
	"strings"

	"github.com/hivecommons/hive/pkg/sentinel"
)

// Sentinel defaults. The label is deliberately descriptive rather than
// accusatory: a finding is a reason for a person to look, not a verdict.
const (
	DefaultSentinelLabel      = "sentinel-alert"
	DefaultSentinelLabelColor = "b60205"
	// DefaultSentinelLabelDescription must stay within GitHub's 100-character
	// label description cap (GitHubLabelDescriptionMax) and use no em or en
	// dash; label_sync rejects an over-long description.
	DefaultSentinelLabelDescription = "Hive sentinel: possible security override or privilege escalation; maintainer review before merge"
	// LegacySentinelLabelDescription is the pre-fix default (124 bytes, over
	// the cap). Repos that already carry it are re-synced to the default.
	LegacySentinelLabelDescription = "Hive sentinel: possible security override, privilege escalation or codebase damage \u2014 a maintainer must review before merge"
	// DefaultSentinelMaxActions caps PRs labelled per sweep pass so a burst
	// of matching PRs cannot flood a repo with comments in one tick.
	DefaultSentinelMaxActions = 20
)

// SentinelConfig (top-level `sentinel:`) flags open PRs — from anyone — that
// look like attempts to override security controls, escalate privileges or
// damage the codebase (hivecommons/hive: OWNERS self-nomination, workflow
// permission widening, secret exfiltration, CI-gate softening, test deletion,
// curl|sh payloads, …). On a match the sweep ensures and applies Label, posts
// one marker-stamped comment naming the finding(s), and records an audit
// entry. The alert label is also a hard block for Hive approval and every
// auto-merge lane until a maintainer removes it. Trusted authors default to
// notice-only unless TrustedAuthorsBlock is explicitly enabled.
//
// Default ON: an unset block evaluates every watched repo with
// sentinel.DefaultSensitivePaths and all behaviors enabled.
type SentinelConfig struct {
	// Enabled turns the sweep off when explicitly false. nil means on.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// Label is the GitHub label applied on a finding. Empty means
	// DefaultSentinelLabel.
	Label string `yaml:"label,omitempty" json:"label,omitempty"`
	// SensitivePaths are glob patterns (same syntax as
	// intent.guardrail_path_patterns) whose modification always raises the
	// sensitive_path finding. nil means sentinel.DefaultSensitivePaths; an
	// explicit empty list matches nothing.
	SensitivePaths []string `yaml:"sensitive_paths,omitempty" json:"sensitive_paths,omitempty"`
	// DisabledBehaviors lists sentinel rule names switched off, e.g.
	// ["test_removal"]. Unknown names are rejected on save.
	DisabledBehaviors []string `yaml:"disabled_behaviors,omitempty" json:"disabled_behaviors,omitempty"`
	// ExemptLogins are PR authors never flagged (case-insensitive exact
	// login match, e.g. "dependabot[bot]").
	ExemptLogins []string `yaml:"exempt_logins,omitempty" json:"exempt_logins,omitempty"`
	// TrustedAuthorsBlock opts trusted authors (Hive App, configured trusted
	// bots and authorized owners) into the blocking label. The default false
	// still evaluates and comments, but only as an informational notice.
	TrustedAuthorsBlock bool `yaml:"trusted_authors_block,omitempty" json:"trusted_authors_block,omitempty"`
	// Repos optionally restricts the sweep to these owner/repo slugs. Empty
	// means every watched repo.
	Repos []string `yaml:"repos,omitempty" json:"repos,omitempty"`
	// MaxActions caps PRs labelled per pass. Zero means
	// DefaultSentinelMaxActions.
	MaxActions int `yaml:"max_actions,omitempty" json:"max_actions,omitempty"`
	// Refinements are (path, shape) pairs a maintainer confirmed on the
	// dashboard Security tab from releases of sentinel holds
	// (hivecommons/hive#22246, #22247). A confirmed refinement stops the
	// sensitive_path behavior firing on that exact path when the change's
	// normalized shape matches; behavior-class detections are never
	// refined. Reverting an entry (Security tab or hive.yaml) restores the
	// alert on the next sweep.
	Refinements []SentinelRefinement `yaml:"refinements,omitempty" json:"refinements,omitempty"`
}

// SentinelRefinement is one maintainer-confirmed rule refinement from the
// sentinel release-feedback loop: "do not alert on Shape changes to Path".
type SentinelRefinement struct {
	Path  string `yaml:"path" json:"path"`
	Shape string `yaml:"shape" json:"shape"`
}

// IsEnabled reports whether the sweep runs (default on).
func (s SentinelConfig) IsEnabled() bool {
	return s.Enabled == nil || *s.Enabled
}

// LabelOrDefault resolves the alert label.
func (s SentinelConfig) LabelOrDefault() string {
	if l := strings.TrimSpace(s.Label); l != "" {
		return l
	}
	return DefaultSentinelLabel
}

// MaxActionsOrDefault resolves the per-pass action cap.
func (s SentinelConfig) MaxActionsOrDefault() int {
	if s.MaxActions > 0 {
		return s.MaxActions
	}
	return DefaultSentinelMaxActions
}

// EffectiveSensitivePaths resolves nil to the shipped defaults.
func (s SentinelConfig) EffectiveSensitivePaths() []string {
	if s.SensitivePaths == nil {
		return sentinel.DefaultSensitivePaths
	}
	return s.SensitivePaths
}

// RepoAllowed reports whether repo (owner/repo) is in scope.
func (s SentinelConfig) RepoAllowed(repo string) bool {
	if len(s.Repos) == 0 {
		return true
	}
	repo = strings.TrimSpace(repo)
	for _, r := range s.Repos {
		if strings.EqualFold(strings.TrimSpace(r), repo) {
			return true
		}
	}
	return false
}

// EvaluatorConfig converts the operator block into the pure evaluator's
// config.
func (s SentinelConfig) EvaluatorConfig() sentinel.Config {
	var refinements []sentinel.Refinement
	for _, r := range s.Refinements {
		refinements = append(refinements, sentinel.Refinement{Path: r.Path, Shape: r.Shape})
	}
	return sentinel.Config{
		SensitivePaths: s.SensitivePaths,
		Disabled:       s.DisabledBehaviors,
		ExemptLogins:   s.ExemptLogins,
		Refinements:    refinements,
	}
}

// ValidateSentinel rejects unknown behavior names and blank patterns so a
// typo in the dashboard cannot silently disable nothing (or everything).
func ValidateSentinel(s SentinelConfig) error {
	known := map[string]bool{}
	for _, r := range sentinel.AllRules {
		known[r] = true
	}
	for _, d := range s.DisabledBehaviors {
		if !known[strings.ToLower(strings.TrimSpace(d))] {
			return fmt.Errorf("sentinel: unknown behavior %q (known: %s)", d, strings.Join(sentinel.AllRules, ", "))
		}
	}
	for _, p := range s.SensitivePaths {
		if strings.TrimSpace(p) == "" {
			return fmt.Errorf("sentinel: sensitive_paths must not contain blank patterns")
		}
	}
	if s.MaxActions < 0 {
		return fmt.Errorf("sentinel: max_actions must not be negative")
	}
	shapes := map[string]bool{}
	for _, shape := range sentinel.RefinableShapes {
		shapes[shape] = true
	}
	seen := map[string]bool{}
	for _, r := range s.Refinements {
		path := strings.TrimSpace(r.Path)
		shape := strings.TrimSpace(r.Shape)
		if path == "" || shape == "" {
			return fmt.Errorf("sentinel: refinements must name both a path and a shape")
		}
		if !shapes[shape] {
			return fmt.Errorf("sentinel: unknown refinement shape %q (known: %s)", r.Shape, strings.Join(sentinel.RefinableShapes, ", "))
		}
		key := path + "\x00" + shape
		if seen[key] {
			return fmt.Errorf("sentinel: duplicate refinement for %s (%s)", path, shape)
		}
		seen[key] = true
	}
	return nil
}

// SentinelRefinableShapes lists the change shapes a refinement may name, so
// the dashboard can validate a confirmed or dismissed proposal without
// importing pkg/sentinel.
func SentinelRefinableShapes() []string {
	return append([]string(nil), sentinel.RefinableShapes...)
}

// SentinelBehavior is one detection rule as the dashboard presents it.
type SentinelBehavior struct {
	Name        string
	Description string
}

// SentinelBehaviors lists every rule with its description, in evaluation
// order. Exposed here so the dashboard can render the Suspicious Activity
// section without importing pkg/sentinel directly (import-count ratchet).
func SentinelBehaviors() []SentinelBehavior {
	out := make([]SentinelBehavior, 0, len(sentinel.AllRules))
	for _, r := range sentinel.AllRules {
		out = append(out, SentinelBehavior{Name: r, Description: sentinel.RuleDescriptions[r]})
	}
	return out
}

// DefaultSentinelSensitivePaths returns a copy of the shipped sensitive-path
// globs.
func DefaultSentinelSensitivePaths() []string {
	return append([]string(nil), sentinel.DefaultSensitivePaths...)
}
