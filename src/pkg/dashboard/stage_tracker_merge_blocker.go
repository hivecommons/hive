package dashboard

import (
	"slices"
	"strconv"
	"strings"

	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Why a reviewed PR is not in the merge queue (hivecommons/hive#26485).
//
// A row could read "Review 5/5 approved" and stand still with nothing saying
// why: the needs-human label that held it was in the reason field only. Once
// the review of the current head is complete and the PR is not merging, the
// row names the one thing that holds it, and what clears it.

// StageTrackerMergeBlocker is that one thing.
type StageTrackerMergeBlocker struct {
	// Kind is one of the mergeBlocker* constants.
	Kind string `json:"kind"`
	// Text is the pill: what holds the PR, then what clears it.
	Text string `json:"text"`
	// Detail is the longer sentence for the hover; absent when Text says it all.
	Detail string `json:"detail,omitempty"`
}

const (
	mergeBlockerSentinel   = "sentinel"
	mergeBlockerHold       = "hold"
	mergeBlockerNeedsHuman = "needs-human"
	mergeBlockerPermission = "permission"
	mergeBlockerBlocked    = "blocked"
	mergeBlockerConflict   = "conflict"
	mergeBlockerSignOff    = "sign-off"
	mergeBlockerChanges    = "change-request"
	mergeBlockerHumanMerge = "human-merge"
	mergeBlockerDecision   = "decision"
	mergeBlockerTrain      = "merge-train"
	mergeBlockerWaiting    = "waiting"
)

// mergeBlockerNextPass is the last resort: nothing the hive recorded holds
// the PR, so its next merge pass is what it waits for.
const mergeBlockerNextPass = "waiting for the hive's next merge pass"

// stageTrackerReviewComplete reports a finished review of the row's current
// head: approved, or every reviewer done and only a person's word missing.
func stageTrackerReviewComplete(it StageTrackerItem) bool {
	a := it.ReviewActivity
	if !stageTrackerActivityOnHead(&it, a) {
		return false
	}
	switch a.State {
	case "approved":
		return true
	case "human_decision":
		return a.PerspectivesTotal > 0 && a.PerspectivesDone >= a.PerspectivesTotal
	}
	return false
}

// stageTrackerInMergeQueue reports the stages the Merge queue column means:
// waiting for admission, soaking and merging. A row there needs no reason
// unless something concrete stops it.
func stageTrackerInMergeQueue(stage int) bool {
	switch stageByNumber(stage) {
	case stagelabels.AwaitingMergeAdmission, stagelabels.PreMergeSoak, stagelabels.MergeQueue:
		return true
	}
	return false
}

// stageTrackerMergeBlockerFor names what keeps a fully reviewed PR out of the
// merge queue, the first that applies; nil when the review is not complete,
// the row is finished, or nothing holds it. It reads the finished row, so it
// runs after the human gate is resolved.
func stageTrackerMergeBlockerFor(it StageTrackerItem) *StageTrackerMergeBlocker {
	if it.Kind != "pr" || stageTrackerHumanGateInert(it) || !stageTrackerReviewComplete(it) || stageByNumber(it.Stage) == stagelabels.MergeQueue {
		return nil
	}
	if b := stageTrackerStandingBlocker(it); b != nil {
		return b
	}
	// A recorded decision already says on the row what happens next, and the
	// gate pill of a head still being checked says so itself.
	gated := it.HumanGate != nil && len(it.HumanGate.Reasons) > 0
	if it.Decided != nil || (gated && it.MidFlight != nil) || stageTrackerInMergeQueue(it.Stage) {
		return nil
	}
	return stageTrackerPendingBlocker(it)
}

// stageTrackerStandingBlocker is a label, an alert or a conflict: a fact that
// stops the merge at any stage until somebody clears it.
func stageTrackerStandingBlocker(it StageTrackerItem) *StageTrackerMergeBlocker {
	mods := append(slices.Clone(it.Modifiers), it.DeferredModifiers...)
	switch {
	case stageTrackerSentinelHeld(it):
		return &StageTrackerMergeBlocker{Kind: mergeBlockerSentinel, Text: "held by the sentinel alert · a person must press Confirm safe", Detail: strings.TrimSpace(it.SentinelReason)}
	case it.Hold != nil || slices.Contains(mods, modHold):
		b := &StageTrackerMergeBlocker{Kind: mergeBlockerHold, Text: "held by the " + stageTrackerHoldLabelWord(it) + " label · release the hold to merge"}
		if it.Hold != nil {
			b.Detail = strings.TrimSpace(it.Hold.Pill)
		}
		return b
	case labelSet(it.Labels)[modNeedsHuman]:
		return &StageTrackerMergeBlocker{Kind: mergeBlockerNeedsHuman, Text: "held by the needs-human label · remove it to merge",
			Detail: "The hive's merge lane skips a pull request wearing needs-human, whatever its review says."}
	case slices.Contains(mods, modUnauthorized):
		step := strings.TrimSpace(it.UnauthorizedStep)
		if step == "" {
			step = "take the next step"
		}
		return &StageTrackerMergeBlocker{Kind: mergeBlockerPermission, Text: "the hive may not " + step + " · a maintainer must do it on GitHub", Detail: strings.TrimSpace(it.Unauthorized)}
	case slices.Contains(mods, modBlocked):
		return &StageTrackerMergeBlocker{Kind: mergeBlockerBlocked, Text: "held by the blocked label · it lifts when its blocker is done", Detail: strings.TrimSpace(it.Caption)}
	case it.baseConflict && it.MergeTrain == nil, slices.Contains(it.Modifiers, modNeedsRebase):
		state, release := "conflicts with ", "rebase it to merge"
		if !it.baseConflict {
			state = "behind "
		}
		if stageTrackerConflictMover(&it) == StageActorHive {
			release = "the hive rebases it"
		}
		return &StageTrackerMergeBlocker{Kind: mergeBlockerConflict, Text: state + nonEmpty(strings.TrimSpace(it.BaseRef), "its base branch") + " · " + release}
	case len(it.ChangesRequestedBy) > 0:
		return &StageTrackerMergeBlocker{Kind: mergeBlockerChanges, Text: "held by the change request from " + decisionReReviewNames(it.ChangesRequestedBy) + " · they re-review or it is dismissed",
			Detail: "GitHub keeps a change request in force across pushes until its reviewer re-reviews or a maintainer dismisses it."}
	}
	return nil
}

// stageTrackerPendingBlocker is what a PR with no standing blocker waits for:
// a person's answer, its place in a merge train, or the wait the human gate
// already worked out (checks, the author, the fixer).
func stageTrackerPendingBlocker(it StageTrackerItem) *StageTrackerMergeBlocker {
	if it.HumanGate != nil && slices.Contains(it.HumanGate.Reasons, gateReasonReview) {
		b := &StageTrackerMergeBlocker{Kind: mergeBlockerSignOff, Text: "the review asks for a person's sign-off · approve it to merge"}
		if it.DecisionNeeded != nil {
			b.Detail = strings.TrimSpace(it.DecisionNeeded.Question)
		}
		return b
	}
	if stageByNumber(it.Stage) == stagelabels.ReadyForHumanMerge {
		if login := stagelabels.AdmissionLogin(it.AdmittedBy); login != "" && it.HumanMergeReason != stageengineprstage.HumanMergeReasonBreakingChange {
			return &StageTrackerMergeBlocker{Kind: mergeBlockerWaiting, Text: "approved by " + login + " · the hive merges it on its next pass"}
		}
		text, release := "a person must merge it", "approve it and the hive merges"
		if it.HumanMergeReason == stageengineprstage.HumanMergeReasonBreakingChange {
			release = "the hive never merges a breaking change"
		}
		if _, word, _ := stageTrackerHumanMergeReason(it.Reason); word != "" {
			text += ": " + word
		}
		return &StageTrackerMergeBlocker{Kind: mergeBlockerHumanMerge, Text: text + " · " + release, Detail: strings.TrimSpace(it.HumanMergeReasonText)}
	}
	if stageByNumber(it.Stage) == stagelabels.NeedsDecision || (it.HumanGate != nil && slices.Contains(it.HumanGate.Reasons, gateReasonDecision)) {
		text := "waiting for a person's decision"
		if clause := stageTrackerBlockerClause(it); clause != "" {
			text += ": " + clause
		}
		b := &StageTrackerMergeBlocker{Kind: mergeBlockerDecision, Text: text}
		if it.DecisionNeeded != nil {
			b.Detail = strings.TrimSpace(it.DecisionNeeded.Question)
		}
		return b
	}
	if it.MergeTrain != nil {
		b := &StageTrackerMergeBlocker{Kind: mergeBlockerTrain, Text: "waiting for its turn in the merge train"}
		if it.MergeGate != nil {
			b.Detail = strings.TrimSpace(it.MergeGate.Reason)
		}
		return b
	}
	if g := it.HumanGate; g != nil && g.WaitingOn != nil && g.WaitingOn.Kind != gateWaitMergeQueue {
		return &StageTrackerMergeBlocker{Kind: g.WaitingOn.Kind, Text: "waiting on " + g.WaitingOn.Text}
	}
	if clause := stageTrackerBlockerClause(it); clause != "" {
		return &StageTrackerMergeBlocker{Kind: mergeBlockerWaiting, Text: "not in the merge queue yet: " + clause, Detail: strings.TrimSpace(it.Caption)}
	}
	return &StageTrackerMergeBlocker{Kind: mergeBlockerWaiting, Text: mergeBlockerNextPass, Detail: strings.TrimSpace(it.Caption)}
}

// stageTrackerBlockerClause words the lane's reason, "" when it says nothing
// about this head: it was recorded for an older commit, or it still claims the
// review is missing although the review is complete.
func stageTrackerBlockerClause(it StageTrackerItem) string {
	if it.reasonOnOtherHead || stageTrackerReviewGateOwedOutcome(it.Reason) {
		return ""
	}
	if clause := humanizeStageReason(it.Reason); clause != noVerdictClause {
		return clause
	}
	return ""
}

// stageTrackerHoldLabelWord is the hold label the row wears, else "hold".
func stageTrackerHoldLabelWord(it StageTrackerItem) string {
	for _, l := range holdLabels(it.Labels, "") {
		if !strings.EqualFold(strings.TrimSpace(l), prowWIPLabel) {
			return strings.TrimSpace(l)
		}
	}
	return modHold
}

// stageTrackerResolveMergeBlockers names the blocker of every PR row and
// mirrors it onto the links that draw the PR under its issues.
func stageTrackerResolveMergeBlockers(items []StageTrackerItem) {
	prs := map[string]*StageTrackerItem{}
	for i := range items {
		it := &items[i]
		if it.Kind != "pr" {
			continue
		}
		it.MergeBlocker = stageTrackerMergeBlockerFor(*it)
		prs[it.Repo+"#"+strconv.Itoa(it.Number)] = it
	}
	for i := range items {
		it := &items[i]
		for j := range it.LinkedPRs {
			lp := &it.LinkedPRs[j]
			lp.MergeBlocker = nil
			if pr := prs[it.Repo+"#"+strconv.Itoa(lp.Number)]; pr != nil && pr.Head == lp.Head && stageTrackerHumanGateOpenLinkedPR(*lp) {
				lp.MergeBlocker = pr.MergeBlocker
			}
		}
	}
}
