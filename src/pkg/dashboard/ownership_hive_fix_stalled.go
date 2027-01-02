package dashboard

import (
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A hive-authored pull request at stage/070-fixing is the hive's own to
// repair, so the your-turn decision leaves it with the hive. The hive moves
// such a head through a failing required check (the stuck-PR reaper
// re-dispatches the author and escalates to needs-human), a conflict (the
// fix lane rebases it), a fix the review planner dispatched, a lane's claim,
// or an agent working on it. A 070 head red only on checks the base branch
// does not require, or one the hive's reviewer left findings on while review
// dispatch is off (review.require_approval or review.fan_out unset: the
// planner then kicks a fix only for a head a maintainer answered), may have
// none of them moving it. Where auto_merge.required_checks is not declared
// for the repo, the merge classifier cannot tell an advisory check from a
// required one, so such a PR is in ci-failing.json and its author agent is
// shown it in every kick, and may decline it as advisory. Such a PR sat at
// 070 under "Agents are working it" with stage/stalled on it for hours, and
// only someone opening GitHub found it.
//
// stage/stalled on a hive PR at 070 is the stage engine saying nothing
// worked it for the stage's dwell and the hive was not the one it waited
// on. This rule puts that PR on the owner's turn when none of the paths
// above is moving its current head. It is display only: no stage, gate,
// verdict, review plan or agent pass reads it, and it writes nothing. The
// decision clears by itself once the stalled label goes (a new head, a
// person's answer, a comment or review), CI starts, a fix is dispatched or
// an agent picks it up.
//
// Not read: unresolved review-bot threads (review-threads.json) and
// turn.pr_follow_up, which also feed the author agent's kick. Neither is in
// the dashboard's snapshot; an agent acting on either is busy on the PR
// (workers) or resets the stall with its push or reply. The stalled label is
// read from GitHub, which the write-back gate never keeps off the hive's own
// PRs except on a repository whose write-back mode is off or that is
// paused; there the rule does not fire.
//
// A head whose red the hive deferred to an open [shared-ci] incident (the
// `<!-- hive-shared-ci-<n> -->` marker, github.PullRequest.SharedCIIncident)
// or to external CI (github.PullRequest.ExternalCIDeferred) is not the
// owner's either: the kick builders keep it out of their repair lists until
// the deferral lifts, and the shared-CI rerun sweep re-runs it once the
// incident closes. Where the rule would fire on such a head it decides
// waiting elsewhere instead, naming the incident, as the other rules that
// read these fields leave it out (overview_card_rules.go,
// cmd/hive/dependency_bot_handoffs.go). An external-CI deferral lifts only
// on a push, a newly failing check or a re-run, and nothing in the hive
// re-runs the check, so on a PR past the stale period it keeps the stale
// safety net rather than waiting with no end.

// OwnershipReasonHivePRFixStalled: a hive-authored PR stalled at 070 that
// nothing in the hive is moving.
const OwnershipReasonHivePRFixStalled = "hive_pr_fix_stalled"

func init() {
	ownershipReasonVerbs[OwnershipReasonHivePRFixStalled] = OwnershipVerbDecide
}

// hivePRFixStalledReason is the decision's reason. A changes-requested
// review or `/hive decision <instruction>` on the head reaches the author
// agent as a fix kick whatever review dispatch is set to.
const hivePRFixStalledReason = "Stalled at 070 fixing, and nothing in the hive is moving it: request changes or reply /hive decision <instruction> to send it to its author agent, or fix, merge or close it yourself"

// hivePRFixStalledUndeclaredReason is the reason when the head is red only
// on non-required checks and auto_merge.required_checks names no set for
// the repo: the merge classifier then reads every red check as failing.
const hivePRFixStalledUndeclaredReason = "Stalled at 070 fixing, and nothing in the hive is moving it: auto_merge.required_checks is not declared for this repo, so its red advisory checks block it; declare them, or request changes or reply /hive decision <instruction> to send it to its author agent, or fix, merge or close it yourself"

// hivePRFixExternalCIReason is the waiting reason of a head whose every
// failing check run an agent traced to an upstream repository.
const hivePRFixExternalCIReason = "Red on checks an agent traced to an upstream repository; it waits on the upstream fix, and a re-run of the check or a new head clears the deferral"

// Waiting kinds of hivePRFixDeferredKind.
const (
	hivePRFixDeferredSharedCI   = "shared_ci"
	hivePRFixDeferredExternalCI = "external_ci"
)

// sharedCIIncidentWaitPrefix leads the wait reason of a PR red because of
// a numbered shared-CI incident.
const sharedCIIncidentWaitPrefix = "Red because of shared-CI incident #"

// sharedCIIncidentWaitReason says that a PR red because of shared-CI
// incident ("" when unknown) waits for the incident to close. The
// 050 / 060 finisher and the stalled 070 rule share this reason.
func sharedCIIncidentWaitReason(incident string) string {
	if incident == "" {
		return "Red because of a shared-CI incident; it moves on once the incident closes"
	}
	return sharedCIIncidentWaitPrefix + incident + "; it moves on once the incident closes"
}

// hivePRFixDeferredReason is the waiting reason of a PR whose red is
// deferred to an open shared-CI incident or to external CI; "" when it is
// deferred to neither.
func hivePRFixDeferredReason(pr github.PullRequest) string {
	switch {
	case pr.SharedCIIncident > 0:
		return sharedCIIncidentWaitReason(strconv.Itoa(pr.SharedCIIncident))
	case pr.ExternalCIDeferred:
		return hivePRFixExternalCIReason
	}
	return ""
}

// hivePRFixDeferredKind tells a waiting reason hivePRFixDeferredReason
// wrote apart: hivePRFixDeferredSharedCI or hivePRFixDeferredExternalCI.
func hivePRFixDeferredKind(reason string) (string, bool) {
	switch {
	case strings.HasPrefix(reason, sharedCIIncidentWaitPrefix):
		return hivePRFixDeferredSharedCI, true
	case reason == hivePRFixExternalCIReason:
		return hivePRFixDeferredExternalCI, true
	}
	return "", false
}

// hivePRFixDeferredWaiting reports a waiting decision this rule made for a
// deferred red, and its kind. The card and the Activity monitor read it
// from the stored decision.
func hivePRFixDeferredWaiting(o *Ownership) (string, bool) {
	if o == nil || o.YourTurn || !o.WaitingElsewhere {
		return "", false
	}
	return hivePRFixDeferredKind(o.Reason)
}

// hivePRFixStalledOwnership is the your-turn decision for a non-draft
// hive-authored PR that wears stage/070-fixing and stage/stalled while
// nothing in the hive is moving its head: no failing required check, no
// check still running, no conflict, no claim or task lease, no agent busy
// on it, and no pending fix for the head in a dispatch state that was read.
// A head whose red is deferred to an open shared-CI incident or to external
// CI waits on that instead, except that an external-CI one keeps out, the
// decision before this rule, when that is the stale safety net.
func (e ownershipEnv) hivePRFixStalledOwnership(pr github.PullRequest, out Ownership) (Ownership, bool) {
	if pr.Draft || prAgentRole(pr) == "" {
		return Ownership{}, false
	}
	labels := labelSet(pr.Labels)
	if !labels[strings.ToLower(stagelabels.Fixing.Label())] || !labels[strings.ToLower(stagelabels.StalledLabel)] {
		return Ownership{}, false
	}
	if pr.HasFailingRequiredCheck() || pr.CIChecksRunning || prFixStalledConflicting(pr) || prClaimed(pr, e) {
		return Ownership{}, false
	}
	if _, busy := stageTrackerWorkerOn(e.workers, pr.Repo, pr.Number); busy {
		return Ownership{}, false
	}
	// An unreadable dispatch state may be hiding a pending fix.
	if !e.reviewSwarm.dispatchLoaded || review.FixDispatchStatusFor(e.reviewSwarm.dispatch, pr.Repo, pr.Number, pr.HeadSHA).Active {
		return Ownership{}, false
	}
	if reason := hivePRFixDeferredReason(pr); reason != "" {
		if pr.SharedCIIncident == 0 && out.YourTurn && out.ReasonCode == OwnershipReasonStaleSafetyNet {
			return Ownership{}, false
		}
		return waitingElsewhereFor(reason), true
	}
	reason := hivePRFixStalledReason
	if pr.HasFailingCheck() && e.requiredChecksDeclared != nil && !e.requiredChecksDeclared(pr.Repo) {
		reason = hivePRFixStalledUndeclaredReason
	}
	return yourTurn(OwnershipReasonHivePRFixStalled, reason), true
}

// prFixStalledConflicting reports a PR the fix lane would rebase: a
// needs-rebase label, or GitHub's merge state dirty or conflicting. It
// mirrors the card's conflict test without reading the card, which only
// the card and its serving files may do.
func prFixStalledConflicting(pr github.PullRequest) bool {
	if labelSet(pr.Labels)["needs-rebase"] {
		return true
	}
	state := strings.ToLower(strings.TrimSpace(pr.MergeableState))
	return state == "dirty" || state == "conflicting"
}
