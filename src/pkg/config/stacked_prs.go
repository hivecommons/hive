package config

import (
	"fmt"
	"strings"
)

// StackedPRsConfig is governor.stacked_prs (hivecommons/hive#22615).
//
// A repository can land work through a stack PR: one open PR that carries
// several other open PRs (its constituents), so they go through CI and the
// merge queue together. While a constituent is carried the governor leaves it
// alone: no fix-pr dispatch, no CI repair or re-run, no automerge and no
// stale-draft or empty-diff handling. A red constituent's work is the stack
// PR's work, which stays in the ordinary lanes, so one fix goes to the stack
// instead of one per constituent.
//
// Everything is optional: an omitted block means detection on (head
// containment and the body convention) and the landed action off. PerRepo
// overrides the hive-wide value for one full owner/name repository; a field
// a repo leaves unset inherits the hive-wide value.
type StackedPRsConfig struct {
	StackedPRsRepo `yaml:",inline"`
	// PerRepo is keyed by full owner/name, matched case-insensitively.
	PerRepo map[string]StackedPRsRepo `yaml:"per_repo,omitempty" json:"per_repo,omitempty"`
}

// StackedPRsRepo is the set of knobs both scopes share. Pointers so an
// omitted key inherits (nil).
type StackedPRsRepo struct {
	// Enabled (default true) turns stacked-PR detection on for the scope:
	// which open PRs are carried by a stack PR, and the landed action.
	// False treats every PR as standalone for detection, exactly as before
	// #22615. It does not gate active stacking: Mode still asks the hive to
	// build stacks when Enabled is false.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// HeadContainment (default true) treats a PR as carried when another
	// open PR to the same base lists the PR's head commit among its own
	// commits. It needs no convention.
	HeadContainment *bool `yaml:"head_containment,omitempty" json:"head_containment,omitempty"`
	// BodyConvention (default true) treats a PR as carried when another
	// open PR to the same base names it on a `Carries #N, #M` or
	// `Stack: #N` line of its body.
	BodyConvention *bool `yaml:"body_convention,omitempty" json:"body_convention,omitempty"`
	// OnStackMerged is what the hive does to a constituent that was still
	// carried, at an unchanged head, when its stack PR merges: "off" (the
	// default) leaves it for a person, "label" adds StackLandedLabel and a
	// "Landed via #N" comment, "close" does that and closes it. A stack
	// closed without merging always hands its constituents back to the
	// ordinary lanes.
	OnStackMerged string `yaml:"on_stack_merged,omitempty" json:"on_stack_merged,omitempty"`
	// Mode is how the hive builds stacks itself (hivecommons/hive#22840):
	// "off" (the default), "dependent" or "family". dependent (and family)
	// dispatch a blocked issue whose blocker is in an open hive PR as the
	// next native-stack layer (pkg/scheduler/stack_dependent.go, #22846),
	// and while main is red they stack new work on the hive's open fix-main
	// PR (pkg/scheduler/stack_redmain.go, #22889). family also dispatches
	// the siblings of one decomposed root that the work bundler did not
	// group into one PR as consecutive layers of one native stack, one
	// layer at a time in dependency then issue-number order; a family past
	// max_layers starts a new stack (pkg/scheduler/stack_family.go, #22848).
	Mode string `yaml:"mode,omitempty" json:"mode,omitempty"`
	// MaxLayers (default DefaultStackMaxLayers) caps how many layers an
	// active stack may have, the new layer included. Values below 1 are a
	// load error.
	MaxLayers *int `yaml:"max_layers,omitempty" json:"max_layers,omitempty"`
}

// Values of StackedPRsRepo.OnStackMerged.
const (
	StackMergedOff   = "off"
	StackMergedLabel = "label"
	StackMergedClose = "close"
)

// Values of StackedPRsRepo.Mode.
const (
	StackModeOff       = "off"
	StackModeDependent = "dependent"
	StackModeFamily    = "family"
)

// DefaultStackMaxLayers is StackedPRsPolicy.MaxLayers when no scope sets
// max_layers.
const DefaultStackMaxLayers = 4

// StackedPRsPolicy is the resolved governor.stacked_prs for one repository.
type StackedPRsPolicy struct {
	Enabled         bool
	HeadContainment bool
	BodyConvention  bool
	OnStackMerged   string
	Mode            string
	MaxLayers       int
}

// Detects reports whether any carried signal is on.
func (p StackedPRsPolicy) Detects() bool {
	return p.Enabled && (p.HeadContainment || p.BodyConvention)
}

// ActiveStacking reports whether Mode asks the hive to build stacks itself
// (dependent or family). It is independent of Enabled, which gates carried-PR
// detection rather than stack building.
func (p StackedPRsPolicy) ActiveStacking() bool {
	return p.Mode == StackModeDependent || p.Mode == StackModeFamily
}

// StackedPRsPolicyFor resolves governor.stacked_prs for repo (full
// owner/name or bare name): defaults, then the hive-wide block, then the
// repo's per_repo override.
func (g GovernorConfig) StackedPRsPolicyFor(repo string) StackedPRsPolicy {
	return g.StackedPRs.PolicyFor(repo)
}

// PolicyFor is StackedPRsPolicyFor on the block itself.
func (s StackedPRsConfig) PolicyFor(repo string) StackedPRsPolicy {
	pol := StackedPRsPolicy{Enabled: true, HeadContainment: true, BodyConvention: true, OnStackMerged: StackMergedOff, Mode: StackModeOff, MaxLayers: DefaultStackMaxLayers}
	pol = s.StackedPRsRepo.apply(pol)
	if over, ok := s.repoOverride(repo); ok {
		pol = over.apply(pol)
	}
	return pol
}

func (r StackedPRsRepo) apply(p StackedPRsPolicy) StackedPRsPolicy {
	if r.Enabled != nil {
		p.Enabled = *r.Enabled
	}
	if r.HeadContainment != nil {
		p.HeadContainment = *r.HeadContainment
	}
	if r.BodyConvention != nil {
		p.BodyConvention = *r.BodyConvention
	}
	if v := NormalizeStackMergedAction(r.OnStackMerged); v != "" {
		p.OnStackMerged = v
	}
	if v := NormalizeStackMode(r.Mode); v != "" {
		p.Mode = v
	}
	if r.MaxLayers != nil && *r.MaxLayers >= 1 {
		p.MaxLayers = *r.MaxLayers
	}
	return p
}

// NormalizeStackMode maps a mode value to one of the StackMode* constants;
// "" for an unset or unknown value (which inherits).
func NormalizeStackMode(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case StackModeOff:
		return StackModeOff
	case StackModeDependent:
		return StackModeDependent
	case StackModeFamily:
		return StackModeFamily
	}
	return ""
}

// NormalizeStackMergedAction maps an on_stack_merged value to one of the
// StackMerged* constants; "" for an unset or unknown value (which inherits).
func NormalizeStackMergedAction(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case StackMergedOff, "none", "false":
		return StackMergedOff
	case StackMergedLabel:
		return StackMergedLabel
	case StackMergedClose:
		return StackMergedClose
	}
	return ""
}

// repoOverride finds repo's per_repo entry, case-insensitively. A bare
// configured name matches the name part of a full repo.
func (s StackedPRsConfig) repoOverride(repo string) (StackedPRsRepo, bool) {
	key := strings.ToLower(strings.TrimSpace(repo))
	if key == "" || len(s.PerRepo) == 0 {
		return StackedPRsRepo{}, false
	}
	_, bare, hasOwner := strings.Cut(key, "/")
	for configured, r := range s.PerRepo {
		c := strings.ToLower(strings.TrimSpace(configured))
		if c == key || (hasOwner && c == bare) {
			return r, true
		}
	}
	return StackedPRsRepo{}, false
}

// Validate refuses an on_stack_merged or mode value the hive does not know,
// and a max_layers below 1, so a typo is a load error instead of a silent
// default.
func (s StackedPRsConfig) Validate() error {
	check := func(scope string, r StackedPRsRepo) error {
		if v := r.OnStackMerged; strings.TrimSpace(v) != "" && NormalizeStackMergedAction(v) == "" {
			return fmt.Errorf("governor.stacked_prs%s.on_stack_merged: unknown value %q (want off, label or close)", scope, v)
		}
		if v := r.Mode; strings.TrimSpace(v) != "" && NormalizeStackMode(v) == "" {
			return fmt.Errorf("governor.stacked_prs%s.mode: unknown value %q (want off, dependent or family)", scope, v)
		}
		if r.MaxLayers != nil && *r.MaxLayers < 1 {
			return fmt.Errorf("governor.stacked_prs%s.max_layers: %d is below 1", scope, *r.MaxLayers)
		}
		return nil
	}
	if err := check("", s.StackedPRsRepo); err != nil {
		return err
	}
	for repo, r := range s.PerRepo {
		if err := check(".per_repo["+repo+"]", r); err != nil {
			return err
		}
	}
	return nil
}
