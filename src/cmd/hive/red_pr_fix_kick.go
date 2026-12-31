package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/hivecommons/hive/pkg/escalation"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The targeted FIX-BEFORE-NEW kick a red-PR re-engagement renders. Kept apart
// from main_sweeps.go only to hold the Go file-size ratchet; the moved kick
// renderers are unchanged, and redPRFixKickRefused (#29094) is new.

// redPRFixOwnSignoffExec is the `git rebase --exec` step the no-dco repair
// advice names (stagelabels.OwnSignoffRebaseExec): it signs off only the
// agent's own commits, never a person's (hivecommons/hive#19102).
const redPRFixOwnSignoffExec = stagelabels.OwnSignoffRebaseExec

// redPRFixKick renders the targeted FIX-BEFORE-NEW kick a re-engagement
// delivers. It names ONE PR — the stuck one — with its evidence, so the kick is
// answerable on its own rather than relying on the owner's next cadence kick
// happening to carry the ci-failing.json block.
//
// held says whether the hive's ACMM gate holds the PR for a maintainer
// (shouldHoldAgentPR): then green CI does not merge it, and the kick must not
// promise that it will (hivecommons/hive#20044).
func redPRFixKick(o escalation.Observation, rerouted, held bool) string {
	return redPRFixKickFor(o, rerouted, false, held)
}

// redPRFixKickFor is redPRFixKick with the reason a rerouted repair left its
// owner: ownerCannotPush says the owner's mode cannot push to the branch
// (hivecommons/hive#20677), so the owner's findings on the PR are input to
// this repair rather than the repair itself.
func redPRFixKickFor(o escalation.Observation, rerouted, ownerCannotPush, held bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "🔴 FIX-BEFORE-NEW — %s#%d is red and has not moved\n\n", o.Repo, o.Number)
	switch {
	case rerouted && ownerCannotPush:
		fmt.Fprintf(&b, "Its owning agent (%s) cannot push to this branch in its current mode, so this repair is routed to you. Treat any findings it left on the PR as advisory input.\n\n", redPRFixOwner(o.Agent))
	case rerouted:
		fmt.Fprintf(&b, "Its owning agent (%s) is not reachable right now, so this repair is routed to you.\n\n", redPRFixOwner(o.Agent))
	}
	b.WriteString("Repair it BEFORE claiming new issues or opening any new PR:\n")
	// `no-dco` is written on every managed repo but gates only where DCO is
	// enforced (hivecommons/hive#12544): a re-sign is the first repair only
	// when a DCO check is among the failures. Elsewhere — a Renovate-style
	// bot branch in a repo with no DCO gate — demanding a force-pushed
	// re-sign would rewrite a branch nothing asked to change.
	if slices.Contains(o.Labels, stagelabels.NoDCOLabel) {
		if slices.ContainsFunc(o.FailingChecks, github.IsDCOContext) {
			fmt.Fprintf(&b, "  FIRST (required): the PR is %s, a commit is missing its Signed-off-by. Sign off ONLY the commits you authored: gh pr checkout %d --repo %s → git rebase <base> --exec %s → git push --force-with-lease\n", stagelabels.NoDCOLabel, o.Number, o.Repo, redPRFixOwnSignoffExec)
			b.WriteString("  NEVER add your Signed-off-by to a commit someone else wrote (git rebase --signoff signs every commit in the range, theirs too): leave their commits as they are and comment on the PR asking the author to sign them off.\n")
			b.WriteString("  THEN fix any failing CI the same way.\n")
		} else {
			fmt.Fprintf(&b, "  Note: the PR carries %s, but no DCO check is failing here; re-sign its commits only if this repository asks for it. Fix the failing CI first.\n", stagelabels.NoDCOLabel)
		}
	}
	fmt.Fprintf(&b, "  gh pr checkout %d --repo %s → fix → git commit -s → git push\n", o.Number, o.Repo)
	// The merge-request re-engagement path reaches this kick for a person's
	// PR too (hivecommons/hive#19110: a coverage fix pushed as the lane
	// failed the squash sign-off check), and the hook knows no author.
	b.WriteString("  If the PR's author is a person, not the hive App or a bot: " + stagelabels.PersonPRAgentCommitRule + "\n")
	b.WriteString("Push to the SAME branch. Do NOT open a replacement PR.\n")
	b.WriteString("After the push, STOP: do not watch, poll, or sleep on CI (no gh run watch/view loops).\n")
	if held {
		fmt.Fprintf(&b, "At this level the PR carries `%s`, so green CI does not merge it: it merges after a maintainer reviews it and removes that label; if checks are still queued, end the turn.\n", github.ReadyForReviewLabelName())
	} else {
		b.WriteString("The automerge sweep merges the PR once it is green; if checks are still queued, end the turn.\n")
	}
	// An infra verdict must reach the hive as a marker, not prose: four
	// "infrastructure, not this change" comments on projectbluefin/common#1647
	// were invisible to the fix loop, which kicked again until the PR
	// escalated, and a lane then pushed an empty "retrigger CI" commit.
	b.WriteString("If the failure is infrastructure, not this change (runner lost, no space left, a package\n")
	b.WriteString("mirror or download dropping the connection): do NOT push anything — no empty, no-op or\n")
	b.WriteString("\"retrigger CI\" commit; a push re-arms review fences and can dismiss approvals. Leave ONE\n")
	fmt.Fprintf(&b, "comment with the evidence that ends with the transient_marker printed by\n  hive-baseline-check.sh %s '<failing check>' %d --json\n", o.Repo, o.Number)
	b.WriteString("(one per failing check), then end the turn. Once every failing check carries one, Hive\n")
	b.WriteString("re-runs the failed jobs itself, once.\n")
	b.WriteString("If the fix needs something only a person can decide (an instruction on the PR rules it out), push nothing: leave one comment that names the decision and ends with \"Reply `/hive decision …` to unblock it.\" (the exact reply), then end the turn. While the PR is parked for that decision, this head is not re-dispatched.\n")
	if o.HeadSHA != "" {
		fmt.Fprintf(&b, "\nhead: %s\n", o.HeadSHA)
	}
	if len(o.FailingChecks) > 0 {
		fmt.Fprintf(&b, "failing: %s\n", strings.Join(o.FailingChecks, ", "))
	}
	if excerpt := strings.TrimSpace(o.Excerpt); excerpt != "" {
		if runes := []rune(excerpt); len(runes) > redPRFixKickExcerptRunes {
			excerpt = string(runes[:redPRFixKickExcerptRunes]) + "…"
		}
		fmt.Fprintf(&b, "\nevidence:\n%s\n", excerpt)
	}
	return b.String()
}

// redPRFixKickExcerptRunes bounds the CI evidence carried in a targeted fix
// kick, matching the FIX-BEFORE-NEW block's own budget.
const redPRFixKickExcerptRunes = 400

// redPRFixKickRefused reports whether the targeted repair kick must not be
// rendered for this observation at all: its head branch is a forward-merge
// sync branch (github.IsForwardMergeHead — sync/v5-to-v6, a namespaced
// scanner/sync-v5-to-v6-9919, topup/v6-into-v7-…). Such a branch is carried
// by its workflow and a maintainer, not the fix lane: an agent "repairing"
// one signs off other people's commits (hivecommons/hive#29094). Every
// delivery path — deliverReEngagement, deliverDiagnosedFix and the stuck-PR
// reaper behind them — refuses before resolving a fixer or spending budget.
// A head ref the observation does not know ("") never refuses.
func redPRFixKickRefused(o escalation.Observation) bool {
	return github.IsForwardMergeHead(o.HeadRef)
}

// diagnosedFixKickSection tells the fixer why an escalated PR is being
// dispatched and quotes the diagnosis it must apply.
func diagnosedFixKickSection(n escalation.AgentNote) string {
	var b strings.Builder
	who := "a hive agent"
	if n.Agent != "" {
		who = "`" + n.Agent + "`"
	}
	fmt.Fprintf(&b, "\nThis PR carries `%s`: the fix loop escalated it at its cap. After the escalation %s posted a FIX_DIFF diagnosis naming the fix, so the hive grants this ONE more fix pass. Apply the diagnosis below, push to the same branch, and leave the `%s` label in place: it comes off by itself once CI is green on the head. If the diagnosis does not hold, comment on the PR saying why and push nothing more; no further automated pass follows.\n\n", escalation.NeedsHumanLabel, who, escalation.NeedsHumanLabel)
	b.WriteString("Diagnosis:\n\n")
	for _, line := range strings.Split(n.Text, "\n") {
		if line == "" {
			b.WriteString(">\n")
			continue
		}
		b.WriteString("> " + line + "\n")
	}
	return b.String()
}
