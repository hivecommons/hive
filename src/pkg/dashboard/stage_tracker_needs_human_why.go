package dashboard

import (
	"slices"
	"strings"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// One state for "blocked on a person, not on an agent". The tracker already
// had several pieces of it (the needs-human pill, 045/085 decisions, 015
// triage, 090 human merge, the unauthorized pill); a PR held by a hive
// gate label, for one, showed up as a plain hold instead. The payload now
// carries needs_human_why on every row a person must move, naming which
// kind of wait it is and the one-line reason, and sets needs_human, so the
// chip, the count, the filter and the waiting-on-you list all agree. The
// phrase is "Needs human" everywhere (hivecommons/hive: owner asked for one
// consistent wording). Nothing here is a setting or a label somebody has to
// apply: every source is read from data the hive already holds.

// Sources of a Needs human wait (StageTrackerNeedsHumanWhy.Source).
const (
	// needsHumanSourceDecision: a decision was requested and is unanswered.
	needsHumanSourceDecision = "decision-pending"
	// needsHumanSourceLevelGate: the PR is held for a maintainer by the
	// hive's ACMM level gate (the ready-for-review gate label).
	needsHumanSourceLevelGate = "level-gate"
	// needsHumanSourceHiveHold: the hive itself placed a hold that only a
	// person lifts (reporter trust and similar gates).
	needsHumanSourceHiveHold = "hive-hold"
	// needsHumanSourceApproval: a person's approval is the next step (the
	// App lacks a permission, a human must merge).
	needsHumanSourceApproval = "needs-approval"
	// needsHumanSourceTriage: waiting for a maintainer's triage.
	needsHumanSourceTriage = "triage"
	// needsHumanSourceAuthor: the PR waits on its human author.
	needsHumanSourceAuthor = "author"
	// needsHumanSourceMarker: the item wears the needs-human marker.
	needsHumanSourceMarker = "needs-human"
	// needsHumanSourceIssueChurn: the admission ladder withholds this
	// actionable issue for issue_churn — several pull requests already
	// merged or closed on it — so what is left is a maintainer's call
	// (hivecommons/hive#26501).
	needsHumanSourceIssueChurn = "issue-churn"
)

// StageTrackerNeedsHumanChip is the one phrase every surface uses for this
// state: the row badge, tooltips, the filter chip, docs and the API.
const StageTrackerNeedsHumanChip = "Needs human"

// StageTrackerNeedsHumanWhy is the payload block on a row that waits on a
// person: what kind of wait, and the reason in one short line.
type StageTrackerNeedsHumanWhy struct {
	Source string `json:"source"`
	Reason string `json:"reason"`
}

// Reason lines. Short, calm, no blame.
const (
	needsHumanReasonDecisionUnanswered = "decision requested, no answer yet"
	needsHumanReasonLevelGate          = "held for a maintainer by the level gate; review it, then remove the label"
	needsHumanReasonApprovalPerm       = "needs approval: the hive bot lacks permission for its next step"
	needsHumanReasonApprovalMerge      = "needs approval: a maintainer merges it"
	needsHumanReasonTriage             = "waiting for a maintainer's triage"
	needsHumanReasonAuthor             = "waiting on the PR author"
	needsHumanReasonMarker             = "marked needs-human; a person must act"
	needsHumanReasonHiveHold           = "held by the hive until a maintainer lifts it"
)

// stageTrackerGateLabel returns the hive gate label the item wears, "" when
// none, and whether it is the level gate's (ready-for-review) rather than a
// decision gate.
func stageTrackerGateLabel(labels []string) (label string, levelGate bool) {
	for _, l := range labels {
		if !github.IsHiveGateLabel(l) {
			continue
		}
		t := strings.TrimSpace(l)
		isLevel := strings.EqualFold(t, github.ReadyForReviewLabelName()) || strings.EqualFold(t, github.DefaultReadyForReviewLabel)
		if isLevel {
			return t, true
		}
		label = t
	}
	return label, false
}

// stageTrackerIssueWaitingOnCoveringPR reports whether an issue's only
// blocker is the open PR that covers it: the row rides its covering PR's
// stage (Mirrored), its recorded reason names that PR, and it wears no
// human-gate label or pill of its own. The PR row carries the gate, so the
// issue is reported in the waiting-on-PR bucket instead of counting as a
// second Needs human. A genuinely parked issue (its own needs-human /
// needs-decision label, with no covering PR) is never this.
func stageTrackerIssueWaitingOnCoveringPR(it StageTrackerItem) bool {
	if it.Kind != "issue" || !it.Mirrored || stageengine.ReasonCoveringPR(it.Reason) == 0 {
		return false
	}
	if hasOwnHumanGate(it) {
		return false
	}
	return true
}

func labelSetHasAny(labels map[string]bool, candidates []string) bool {
	for _, c := range candidates {
		if t := strings.ToLower(strings.TrimSpace(c)); t != "" && labels[t] {
			return true
		}
	}
	return false
}

// hasOwnHumanGate reports a human-gate label or pill the item itself wears,
// as opposed to one it inherits from the PR that covers it.
func hasOwnHumanGate(it StageTrackerItem) bool {
	labels := labelSet(it.Labels)
	if labelSetHasAny(labels, it.hardSuppressLabels.EffectiveNeedsHuman()) ||
		labelSetHasAny(labels, it.hardSuppressLabels.EffectiveNeedsDecision()) ||
		labelSetHasAny(labels, it.hardSuppressLabels.EffectiveNeedsDirection()) ||
		labelsNeedDecision(labels) {
		return true
	}
	return slices.Contains(it.Modifiers, modNeedsHuman) || slices.Contains(it.Modifiers, modNeedsDecision) || slices.Contains(it.Modifiers, modUnauthorized)
}

// stageTrackerNeedsHuman is the stage/modifier fallback for "Needs human" —
// the payload's per-item flag and count read it only for rows without an
// ownership decision (stageTrackerHumanCounts), as does the SPA's mirror
// (dashboard stageTrackerItemNeedsHuman): a human decision or action is the
// only thing that advances the item. A hold wins: a held item is paused, not
// waiting on a person (hivecommons/hive#15008). An author-stage row whose only
// named blocker is CI is work for the fix lane rather than a decision
// (stageTrackerAuthorWorkOnly). The SPA fallback
// (static-src/js/tracker-filter.js stageTrackerItemNeedsHuman) is
// intentionally not mirrored here: a row with an ownership decision reads
// your_turn instead, so only ownership-less rows can diverge.
func stageTrackerNeedsHuman(it StageTrackerItem) bool {
	// An advisory waits on nobody: reading and closing it is a courtesy,
	// not a decision the pipeline is parked on (hivecommons/hive#15381).
	if stageTrackerOnHold(it) || it.Advisory != nil {
		return false
	}
	// An issue whose only blocker is the PR covering it is waiting on that
	// PR, not on a person: the PR row is the one human gate
	// (stageTrackerIssueWaitingOnCoveringPR), reported in waiting_on_pr.
	if stageTrackerIssueWaitingOnCoveringPR(it) {
		return false
	}
	// A review question a person already answered on this head is not a
	// decision still owed (stageTrackerReviewDecisionAnsweredHere).
	if stageTrackerReviewDecisionAnsweredHere(it) {
		return false
	}
	// A mirrored issue wearing a human-gate label of its own is genuinely
	// parked on a person even while its covering PR carries the stage: the
	// mirror defers the needs-human pill to the PR's gate band
	// (stageTrackerPillsDeferred), so the gate is read from the labels, the
	// same predicate stageTrackerIssueWaitingOnCoveringPR used to keep the
	// row out of waiting_on_pr (hivecommons/hive#29241).
	if it.Kind == "issue" && it.Mirrored && hasOwnHumanGate(it) {
		return true
	}
	if it.BlockedOwnerReason != "" || stageTrackerFiledForHelpStuckReason(it) != "" {
		return true
	}
	if slices.ContainsFunc(it.Modifiers, func(m string) bool { return slices.Contains(stageTrackerNeedsHumanMods, m) }) {
		return true
	}
	if slices.Contains(stageTrackerNeedsHumanStages, it.Stage) {
		return true
	}
	humanOwner := it.AuthorKind == authorKindHuman || (it.Adoption != nil && it.Adoption.BlockedBy == stagelabels.AdoptBlockedAuthorPerson)
	if !slices.Contains(stageTrackerNeedsHumanAuthorStages, it.Stage) || !humanOwner || stageTrackerPushPending(it) {
		return false
	}
	// A row whose only named blocker is the head's own CI is work, not a
	// decision: the fix lane, or the author's own push, moves it
	// (stageTrackerAuthorWorkOnly). A fork the hive can supersede is the
	// ownership pass's call (ownership_fork_takeover.go): a human-authored row
	// never carries the fork-rehome refusal here.
	return !stageTrackerAuthorWorkOnly(it)
}

// stageTrackerNeedsHumanWhyFor derives the row's Needs human state from
// what the tracker already computed; nil means the row waits on an agent (or
// nobody). Pure: no I/O, so the derivation is table-testable.
func stageTrackerNeedsHumanWhyFor(it StageTrackerItem) *StageTrackerNeedsHumanWhy {
	// An advisory asks for nothing, a decided row is the hive's to act on
	// next, a draft is its author's and a merged row is done.
	if it.Advisory != nil || it.Decided != nil || slices.Contains(it.Modifiers, modDraft) || slices.Contains(it.Modifiers, "merged") {
		return nil
	}
	// An issue riding its covering PR waits on that PR, not on a person:
	// the PR's own row carries the gate and the reason stays on the issue.
	if stageTrackerIssueWaitingOnCoveringPR(it) {
		return nil
	}
	// A review question a person already answered on this head is not an
	// unanswered decision; the second-approver wait is its own state.
	if stageTrackerReviewDecisionAnsweredHere(it) {
		return nil
	}
	if gate, level := stageTrackerGateLabel(it.Labels); gate != "" {
		if level {
			return &StageTrackerNeedsHumanWhy{Source: needsHumanSourceLevelGate, Reason: needsHumanReasonLevelGate}
		}
		return &StageTrackerNeedsHumanWhy{Source: needsHumanSourceDecision, Reason: stageTrackerDecisionReason(it)}
	}
	held := stageTrackerOnHold(it)
	if it.BlockedOwnerReason != "" && !held {
		// A `blocked` issue whose blocker is a person's action (the
		// owner-action blocked-on marker): the reason line is already
		// "needs an owner action: ...".
		return &StageTrackerNeedsHumanWhy{Source: needsHumanSourceBlockedOnOwner, Reason: it.BlockedOwnerReason}
	}
	if reason := stageTrackerCIReportingStalledReason(it); reason != "" && !held {
		// GitHub still shows a required check unfinished though its job
		// finished; the stage stays CI-pending, a person re-runs the job
		// (stage_tracker_ci_reporting.go).
		return &StageTrackerNeedsHumanWhy{Source: needsHumanSourceCIReportingStalled, Reason: reason}
	}
	if reason := stageTrackerHiveFixStalledReason(it); reason != "" && !held {
		// A hive PR stalled at 070 that nothing in the hive will fix; the
		// stage stays 070 and a person answers or acts on it
		// (stage_tracker_hive_fix_stalled.go).
		return &StageTrackerNeedsHumanWhy{Source: needsHumanSourceHiveFixStalled, Reason: reason}
	}
	if reason := stageTrackerFiledForHelpStuckReason(it); reason != "" && !held {
		// An actionable issue carrying a filed-for-help marker that refuses
		// its filer when no release setting, contributor lane, or other
		// eligible agent can claim it (stage_tracker_filed_for_help.go).
		return &StageTrackerNeedsHumanWhy{Source: needsHumanSourceFiledForHelp, Reason: reason}
	}
	if it.issueChurnReason != "" && !held {
		// An issue the admission ladder withholds for issue_churn: the
		// maintainer's call the row's caption already names, so the chip,
		// the chevron word and the waiting-on-you list agree with it
		// (hivecommons/hive#26501).
		return &StageTrackerNeedsHumanWhy{Source: needsHumanSourceIssueChurn, Reason: it.issueChurnReason}
	}
	if held {
		// A hold a person set is their own pause and waits on nobody; one
		// the hive placed waits on a maintainer to lift it.
		if it.Hold != nil && strings.EqualFold(strings.TrimSpace(it.Hold.By), "hive") {
			reason := strings.TrimSpace(it.Hold.Pill)
			if reason == "" {
				reason = needsHumanReasonHiveHold
			}
			return &StageTrackerNeedsHumanWhy{Source: needsHumanSourceHiveHold, Reason: reason}
		}
		return nil
	}
	if !stageTrackerNeedsHuman(it) {
		return nil
	}
	switch {
	case it.Stage == stagelabels.NeedsDecision.Number(), it.Stage == stagelabels.IssueNeedsDecision.Number(), slices.Contains(it.Modifiers, modNeedsDecision):
		return &StageTrackerNeedsHumanWhy{Source: needsHumanSourceDecision, Reason: stageTrackerDecisionReason(it)}
	case slices.Contains(it.Modifiers, modUnauthorized):
		return &StageTrackerNeedsHumanWhy{Source: needsHumanSourceApproval, Reason: needsHumanReasonApprovalPerm}
	case it.Stage == stagelabels.ReadyForHumanMerge.Number():
		return &StageTrackerNeedsHumanWhy{Source: needsHumanSourceApproval, Reason: needsHumanReasonApprovalMerge}
	case it.Stage == stagelabels.TriageNeeded.Number():
		return &StageTrackerNeedsHumanWhy{Source: needsHumanSourceTriage, Reason: needsHumanReasonTriage}
	case slices.Contains(stageTrackerNeedsHumanAuthorStages, it.Stage):
		return &StageTrackerNeedsHumanWhy{Source: needsHumanSourceAuthor, Reason: needsHumanReasonAuthor}
	}
	return &StageTrackerNeedsHumanWhy{Source: needsHumanSourceMarker, Reason: needsHumanReasonMarker}
}

// stageTrackerDecisionReason is the question a pending decision asks, else
// the generic line.
func stageTrackerDecisionReason(it StageTrackerItem) string {
	if d := it.DecisionNeeded; d != nil {
		if q := strings.TrimSpace(d.Question); q != "" {
			return q
		}
	}
	return needsHumanReasonDecisionUnanswered
}
