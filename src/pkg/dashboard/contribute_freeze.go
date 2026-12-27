package dashboard

import (
	"fmt"
	"strings"
)

// The v5 feature freeze on the dispatch lanes — the last unchecked box of the
// freeze tracker hivecommons/hive#26399, per the accepted v5 lifecycle policy
// (#26018, Option A: apply the v4 precedent #6346). From the freeze date v5
// accepts security and critical fixes only; ROADMAP.md's v5 section and
// .github/workflows/v5-freeze-gate.yml carry the same policy on the PR side.
//
// WHY THIS IS A CHECKED-IN DECLARATION AND NOT A READ OF V5_FEATURE_FREEZE.
// The workflow gate reads the repository variable because a workflow's `vars`
// context comes with the run and a PR cannot edit it away. The dispatch lanes
// are the hive binary: its GitHub App is not granted the Variables permission
// (github-app-setup.md's permission table has none; the REST endpoint answers
// 403 "Resource not accessible by integration"), so the hub cannot read the
// variable and must not guess at it. The lane-side switch is therefore this
// declaration, the same shape as .github/hive-pr-gate.json mirroring
// HIVE_PR_GATE_CREATOR_LOGIN for fork runs that cannot read variables
// (#21074): the freeze marshal who sets or deletes V5_FEATURE_FREEZE re-adds
// or reverts this constant in the same ceremony (v4-freeze-runbook.md, "The
// switch"). A hive binary only changes through a reviewed PR, so the lane
// gate cannot be flipped any more quietly than the code around it.
//
// SCOPE. While this declaration names v5, only this repository's own v5
// (isHiveOwnRepo) is frozen: the decision is the owners' lifecycle ruling on
// THIS repository (#26018). Another repository's `v5` branch — work a
// self-hosted hive dispatches for an unrelated org — keeps its declared
// routing; its lifecycle is its owners' decision, not this constant's.
const (
	// v5FeatureFreezeLine is the release line the accepted policy froze.
	v5FeatureFreezeLine = "v5"
	// v5FeatureFreezeSince records the date the freeze took effect: the date
	// of the owner decision on #26018. Documentation, not logic — a hive
	// built before that date does not carry this code at all, so no runtime
	// comparison could change behaviour. The constant is the dated statement
	// ROADMAP.md's v5 section and the gate variable's body also carry.
	v5FeatureFreezeSince = "2026-12-23"
)

// v5FreezeExemptLabels is the label set that marks a task a security or
// critical fix. It mirrors the PR-side gate (v5-freeze-gate.yml) exactly:
// "Critical" is a judgement the policy assigns to maintainers, and a label is
// that judgement recorded with an actor and a timestamp — the lane gate must
// not admit a set different from the one the check that judges the PR uses,
// or the lane would hand out work the gate then parks.
var v5FreezeExemptLabels = []string{
	"security",
	"agent/security",
	"priority/critical-urgent",
	"v5-freeze-exempt",
}

// v5FreezeExempt reports whether an issue's labels mark it a security or
// critical fix admitted to the frozen line. Unknown or absent labels read as
// NOT exempt: the safe direction is the one that stops dispatching feature
// work against v5, and a maintainer adding a label re-opens the line for that
// issue on the next dispatch.
func v5FreezeExempt(labels []string) bool {
	for _, have := range labels {
		have = strings.ToLower(strings.TrimSpace(have))
		for _, want := range v5FreezeExemptLabels {
			if have == want {
				return true
			}
		}
	}
	return false
}

// applyV5FeatureFreeze adjusts one resolved dispatch base off the frozen v5
// line. base is what the routing resolved to (release-line tag, body
// declaration, wrong-base override, or the hub-branch inheritance); it
// returns the base the task should be dispatched against and whether the
// freeze moved it.
//
// Non-exempt work routed at v5 falls back to the hive's own build branch —
// for this repository that is the development line where non-critical work
// lands now, the same disposition the gate's failure comment gives a human
// ("retarget it at v6 — that is where non-critical work lands now") and the
// v4 runbook's fleet row prescribes ("stop opening non-critical PRs against
// [the frozen line] and target [the next line] instead"). A hub branch that
// is itself the frozen line, or not a release line at all, leaves the base
// UNRESOLVED instead: the prompt's unresolved-base wording then asks the
// repository, which for this repository answers with its default branch.
// What the freeze must never do is silently leave feature work based on v5.
func applyV5FeatureFreeze(repoFull, base, hubBranch string, labels []string) (string, bool) {
	if !strings.EqualFold(strings.TrimSpace(base), v5FeatureFreezeLine) ||
		!isHiveOwnRepo(repoFull) || v5FreezeExempt(labels) {
		return base, false
	}
	if hb := strings.TrimSpace(hubBranch); isReleaseLine(strings.ToLower(hb)) &&
		!strings.EqualFold(hb, v5FeatureFreezeLine) {
		return hb, true
	}
	return "", true
}

// v5FreezeSupersedeHint is the sentence a task prompt carries when the freeze
// moved its base off v5. #5729's lesson is that an agent follows the plan it
// has already formed — and the issue's own `[v5]` title or "Target: v5"
// declaration IS part of that plan — so renaming the base in the prompt alone
// is not enough: the prompt has to say why the issue's routing was superseded
// and what to do when the freeze's judgement is wrong. Without it an agent
// that reads the issue text over the prompt (the exact failure #5729
// recorded) opens the PR against v5 anyway, where the gate fails it and
// labels it needs-human — the parked-PR pileup the runbook's fleet-retarget
// row exists to prevent.
func v5FreezeSupersedeHint(fallback string) string {
	where := fmt.Sprintf("the '%s' base named above", fallback)
	if strings.TrimSpace(fallback) == "" {
		where = "the base the repository itself requires, as instructed above"
	}
	return fmt.Sprintf(
		"The issue's text routes this work to the '%s' branch, but %s is feature-frozen since %s "+
			"(hivecommons/hive#26399): it accepts security and critical fixes only, and this task carries none of "+
			"the labels that mark one (%s). Work it on %s instead. Do not report wrong_base proposing '%s': "+
			"if you believe this work IS a security or critical fix that must land on %s, say so in the "+
			"maintainer decision form and stop, so a maintainer can label the issue and re-offer it there. ",
		v5FeatureFreezeLine, v5FeatureFreezeLine, v5FeatureFreezeSince,
		strings.Join(v5FreezeExemptLabels, ", "), where, v5FeatureFreezeLine, v5FeatureFreezeLine)
}

// wrongBaseFrozenLineReason is the park reason when a wrong_base verdict
// proposes the frozen line for a task whose labels mark neither a security
// nor a critical fix. Honouring the verdict would write routing memory that
// re-dispatches the next assignment straight back onto the line the freeze
// just moved the work off — and every following pass would bounce the same
// way, each cycle costing a dispatch. The policy assigns the security/critical
// judgement to maintainers, so the verdict parks for one instead.
const wrongBaseFrozenLineReason = "wrong_base: v5 is feature-frozen (hivecommons/hive#26399); " +
	"only security or critical fixes are re-dispatched there, and this task's labels mark neither"
