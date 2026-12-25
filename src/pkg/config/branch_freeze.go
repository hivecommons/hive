package config

import (
	"sort"
	"strings"
)

// Feature-frozen release lines (hivecommons/hive#26399). A frozen line takes
// security and critical fixes only; everything else belongs on the
// repository's open line. The freeze itself is declared repository-side — on
// hivecommons/hive by the V5_FEATURE_FREEZE variable arming the v5-freeze-gate
// workflow — and this config is the hive-side half of the same declaration:
// it records which branches the hive's own lanes must stop targeting with
// feature work. Set the entry when the repository declares the freeze and
// remove it when the freeze lifts, so the two halves never disagree for long.
//
// The exempt label set mirrors the repository's freeze gate exactly
// (.github/workflows/v5-freeze-gate.yml): security, agent/security,
// priority/critical-urgent, plus the per-branch <branch>-freeze-exempt label
// a maintainer applies to admit one otherwise-ordinary fix.

// freezeExemptSharedLabels are the labels that admit work against ANY frozen
// branch: the two security labels and the critical-priority label. They are
// matched case-insensitively, exactly like issue_filter's label matching.
var freezeExemptSharedLabels = []string{"security", "agent/security", "priority/critical-urgent"}

// BranchFreeze is one frozen release line and the labels that alone allow
// work against it while it stays frozen.
type BranchFreeze struct {
	// Branch is the frozen release-line name as the repository spells it
	// ("v5").
	Branch string
	// ExemptLabels are the labels that admit work against Branch: the shared
	// security/critical set plus Branch's own freeze-exempt label.
	ExemptLabels []string
}

// FreezeExemptLabels returns the labels that admit work against a frozen
// branch, in the same order and spelling the repository's own freeze gate
// accepts: the shared security/critical labels, then the per-branch
// <branch>-freeze-exempt label.
func FreezeExemptLabels(branch string) []string {
	branch = strings.TrimSpace(branch)
	out := make([]string, 0, len(freezeExemptSharedLabels)+1)
	out = append(out, freezeExemptSharedLabels...)
	if branch != "" {
		out = append(out, branch+"-freeze-exempt")
	}
	return out
}

// branchFreezeKey is the comparison key for a branch: trimmed and
// case-insensitive, the shape git refs are conventionally written in.
func branchFreezeKey(branch string) string {
	return strings.ToLower(strings.TrimSpace(branch))
}

// FrozenBranchesFor returns the repository's feature-frozen release lines as
// repo_policies spells them, in config order. Empty when the repository has
// no frozen branches, which is the state of every repo that never declared a
// freeze.
func (c *Config) FrozenBranchesFor(repo string) []string {
	if c == nil {
		return nil
	}
	rp, ok := c.RepoPolicyFor(repo)
	if !ok {
		return nil
	}
	var out []string
	for _, b := range rp.FrozenBranches {
		if name := strings.TrimSpace(b); name != "" {
			out = append(out, name)
		}
	}
	return out
}

// BranchFreezeFor reports the freeze covering one branch of one repository.
// repo may be bare or org-qualified; branch is matched trimmed and
// case-insensitively.
func (c *Config) BranchFreezeFor(repo, branch string) (BranchFreeze, bool) {
	if c == nil {
		return BranchFreeze{}, false
	}
	key := branchFreezeKey(branch)
	if key == "" {
		return BranchFreeze{}, false
	}
	for _, name := range c.FrozenBranchesFor(repo) {
		if branchFreezeKey(name) == key {
			return BranchFreeze{Branch: name, ExemptLabels: FreezeExemptLabels(name)}, true
		}
	}
	return BranchFreeze{}, false
}

// IsBranchFrozen reports whether repo's branch is feature-frozen.
func (c *Config) IsBranchFrozen(repo, branch string) bool {
	_, frozen := c.BranchFreezeFor(repo, branch)
	return frozen
}

// BranchFreezeExemptLabelsFor returns every label that admits work against
// any frozen branch of repo, de-duplicated and sorted. Empty when nothing is
// frozen.
func (c *Config) BranchFreezeExemptLabelsFor(repo string) []string {
	frozen := c.FrozenBranchesFor(repo)
	if len(frozen) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, branch := range frozen {
		for _, label := range FreezeExemptLabels(branch) {
			k := strings.ToLower(label)
			if !seen[k] {
				seen[k] = true
				out = append(out, label)
			}
		}
	}
	sort.Strings(out)
	return out
}

// LabelsFreezeExempt reports whether an issue's labels admit work against a
// frozen branch of repo: at least one label matches a frozen branch's exempt
// set. It is deliberately per-branch-agnostic — the caller knows which branch
// a task targets, but a security or critical label means the same thing on
// every line, and the per-branch freeze-exempt label is spelled for one line
// only. Empty labels or nothing frozen report false.
func (c *Config) LabelsFreezeExempt(repo string, labels []string) bool {
	if c == nil || len(labels) == 0 {
		return false
	}
	for _, branch := range c.FrozenBranchesFor(repo) {
		for _, label := range labels {
			for _, exempt := range FreezeExemptLabels(branch) {
				if strings.EqualFold(strings.TrimSpace(label), exempt) {
					return true
				}
			}
		}
	}
	return false
}
