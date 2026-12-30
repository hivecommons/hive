package dashboard

import (
	"slices"
	"sort"
	"strconv"
	"time"

	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Waiting-on-you aggregation (hivecommons/hive#15638): the stage tracker
// payload names every open item that is parked on the signed-in operator
// (or any maintainer) so the SPA can wear a second sidebar badge, a topbar
// pill and fire a toast. Before this the operator learned that a dozen
// PRs had sat at 085 needs-decision for 3–21 hours only by reading each
// row. The aggregation reuses the per-item fields the tracker already
// computes (Stage, Modifiers, DecisionNeeded, Adoption, Takeover, Decided,
// Advisory) and invents no new state.

// Wait kinds carried in StageTrackerWaitingItem.Kind and
// StageTrackerItem.WaitKind.
const (
	// waitKindNeedsDecision: 085 PR needs-decision / 045 issue
	// needs-decision, or the needs-decision modifier.
	waitKindNeedsDecision = "needs-decision"
	// waitKindReadyForHumanMerge: 090, a trusted human must press merge.
	waitKindReadyForHumanMerge = "ready-for-human-merge"
	// waitKindReturnedOffline: 071 / 072 with the contributor offline (or
	// their presence unknown) past the grace, so the operator is the
	// fallback (adopt / reroute).
	waitKindReturnedOffline = "returned-to-contributor-offline"
	// waitKindReturned: 071 / 072 past the grace while the contributor is
	// online: the operator may adopt or reroute, but the contributor's
	// relay is up (hivecommons/hive#23945).
	waitKindReturned = "returned-to-contributor"
	// waitKindApproveNeeded: needs-human or unauthorized — the hive's App
	// lacks the permission or a lane rule wants a human approval.
	waitKindApproveNeeded = "approve-needed"
	// waitKindTriage: 015, waiting for a maintainer's triage. It has its
	// own kind so the "Your turn" list can offer a Triage sub-filter
	// (hivecommons/hive#24141 P0-3).
	waitKindTriage = "triage"
	// waitKindOther: any other stage only a person can advance.
	waitKindOther = "other-human-wait"
	// waitKindReReview: 085 because every change request standing on the
	// PR is on an older commit the author pushed past; Who is the first
	// reviewer, who re-reviews (or a maintainer dismisses the review).
	waitKindReReview = "re-review-requested"
)

// waitWhoOperator is the Who value for a wait that falls to the signed-in
// operator / maintainers rather than a named contributor.
const waitWhoOperator = "operator"

// StageTrackerWaitingOnHuman is the payload header's waiting_on_human block.
type StageTrackerWaitingOnHuman struct {
	// Count is len(Items): the number the badges show.
	Count int `json:"count"`
	// Items lists the waits, longest waiting first.
	Items []StageTrackerWaitingItem `json:"items"`
	// OwnerWaits is how many rows show a plain "Waiting for you" line that is
	// not a decision, and Stuck how many rows are stuck (the hive's own
	// failure). Neither is in Count; the header badge lists them beside it so
	// neither is ever silent (hivecommons/hive#27691).
	OwnerWaits int `json:"owner_waits,omitempty"`
	Stuck      int `json:"stuck,omitempty"`
}

// StageTrackerWaitingItem is one item parked on the operator.
type StageTrackerWaitingItem struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	// Type is pr or issue.
	Type string `json:"type"`
	// Kind is one of the waitKind* constants.
	Kind string `json:"kind"`
	// Since is when the wait began: the decision's asked time when one is
	// recorded, else when the item entered its stage.
	Since *time.Time `json:"since,omitempty"`
	// Who is the login the wait is attributed to: "operator" for the
	// signed-in operator / maintainers, the reviewer a re-review waits on,
	// else the contributor whose offline grace ran out (the operator is
	// their fallback).
	Who string `json:"who"`
}

// stageTrackerReturnedStages are the stages where the row waits on its
// author; the operator only inherits the wait once the author is offline
// past the grace.
var stageTrackerReturnedStages = []int{stagelabels.NeedsAuthor.Number(), stagelabels.ReturnedToContributor.Number()}

// stageTrackerWaitKind classifies the human wait on it, "" when the item
// waits on nobody the operator is answerable for. Hold, advisories,
// standing meta issues and already-decided rows never count: hold is the
// operator's own choice, an advisory asks for nothing, a bot Dependency
// Dashboard is a control panel whatever labels it wears, and a decided
// row is the hive's to act on next. A decision whose effect timed out is
// no longer the hive's: nothing re-runs it, so the row waits on a person
// again by its real stage (projectbluefin/bluefin-bling#128 sat five days
// as "no effect after 30m" and never reached Waiting on you). Nor is an
// approval on a repo whose auto-merge is off (decided.human_merges): its
// projected 090 row waits on a person's merge.
func stageTrackerWaitKind(it StageTrackerItem) (kind, who string) {
	decided := it.Decided != nil && it.Decided.Effect != decidedEffectTimedOut && !it.Decided.HumanMerges && !stageTrackerDecidedHeldByMergeGate(it)
	// An adoption queued or already recorded is the hive's work now, not a
	// person's wait: the item leaves the "waiting on you" count at once
	// (hivecommons/hive#24247).
	adopting := it.AdoptionQueued || it.Adopted || (it.Adoption != nil && it.Adoption.QueuedBy != "")
	if it.takeoverDue || stageTrackerOnHold(it) || it.Advisory != nil || decided || adopting || stageTrackerWaitStandingMeta(it) {
		return "", ""
	}
	// An issue riding its covering PR waits on that PR, whose own row names
	// the decision: listing the issue here too reported one blocker twice.
	if stageTrackerIssueWaitingOnCoveringPR(it) {
		return "", ""
	}
	switch {
	case it.Kind == "pr" && it.Stage == stagelabels.NeedsDecision.Number() && stageTrackerReReviewer(it) != "":
		return waitKindReReview, stageTrackerReReviewer(it)
	case it.Stage == stagelabels.NeedsDecision.Number(), it.Stage == stagelabels.IssueNeedsDecision.Number(), slices.Contains(it.Modifiers, modNeedsDecision):
		return waitKindNeedsDecision, waitWhoOperator
	case it.Stage == stagelabels.ReadyForHumanMerge.Number():
		return waitKindReadyForHumanMerge, waitWhoOperator
	case slices.Contains(it.Modifiers, modNeedsHuman), slices.Contains(it.Modifiers, modUnauthorized):
		return waitKindApproveNeeded, waitWhoOperator
	case slices.Contains(stageTrackerReturnedStages, it.Stage):
		if !stageTrackerContributorGraceElapsed(it) {
			return "", ""
		}
		who := it.Author
		if it.Adoption != nil && it.Adoption.Author != "" {
			who = it.Adoption.Author
		}
		if who == "" {
			who = waitWhoOperator
		}
		if stageTrackerAuthorOnline(it) {
			return waitKindReturned, who
		}
		return waitKindReturnedOffline, who
	case it.Stage == stagelabels.TriageNeeded.Number():
		return waitKindTriage, waitWhoOperator
	}
	return "", ""
}

// stageTrackerReReviewer is the first reviewer a re-review-requested row
// waits on, "" for any other row.
func stageTrackerReReviewer(it StageTrackerItem) string {
	base, _ := stagelabels.HumanApprovedReason(it.Reason)
	if reviewers, ok := stageengineprstage.ParseReReviewRequested(base); ok && len(reviewers) > 0 {
		return reviewers[0]
	}
	return ""
}

// stageTrackerWaitStandingMeta reports whether it is a standing meta
// issue: a bot Dependency Dashboard or the Hive Advisory Report, which the
// enumeration files under the dependency_dashboard / hive_advisory buckets
// (github.standingMetaIssueKindFor: bot author plus dashboard title, or
// the advisory title / label). The SPA never draws one
// (stageTrackerIsStandingMeta) and the stage engine derives no stage for
// it (hivecommons/hive#16833), but a needs-human label a triage bot or a
// maintainer sweep put on it still made it "approve-needed" here, so the
// badge, the topbar pill and the MCP's waiting_on_you counted rows the
// monitor does not show (projectbluefin/common#245).
func stageTrackerWaitStandingMeta(it StageTrackerItem) bool {
	return it.Kind == "issue" && (it.Bucket == repoWorkBucketDependencyDashboard || it.Bucket == repoWorkBucketHiveAdvisory)
}

// stageTrackerContributorGraceElapsed reports whether a row returned to
// its contributor has outlived their grace, so the operator is now the
// one the hive waits on (adopt / reroute / nudge by hand).
func stageTrackerContributorGraceElapsed(it StageTrackerItem) bool {
	// A person's PR offering Adopt now still waits on its author: the
	// operator's takeover is optional there (hivecommons/hive#19645).
	if it.Takeover != nil && (it.Takeover.GraceElapsed || (it.Takeover.AdoptNow && !it.Takeover.Person)) {
		return true
	}
	if it.Adoption != nil && it.Adoption.Due {
		return true
	}
	return it.Presence != nil && it.Presence.Next == presenceNextAdopt
}

// stageTrackerAuthorOnline reports whether the row's author is online by
// any of the live presence readouts the row carries (presence, adoption,
// takeover), so the wait kind never says offline beside an "online"
// caption (hivecommons/hive#23940 read returned-to-contributor-offline
// while presence.state was online).
func stageTrackerAuthorOnline(it StageTrackerItem) bool {
	return (it.Presence != nil && it.Presence.State == presenceStateOnline) ||
		(it.Adoption != nil && it.Adoption.AuthorOnline) ||
		(it.Takeover != nil && it.Takeover.AuthorOnline)
}

// stageTrackerWaitsOnAuthorOnly reports a row whose Needs human state is
// its author's (a 071 / 072 PR inside the author's grace, which
// stageTrackerWaitKind leaves off the operator) and that the your-turn
// decision does not put on the operator either (Finisher, from ownership:
// a sentinel flag or a stale close-or-take-over still is). Before this,
// projectbluefin/server#594 and #701 were listed as the operator's while
// ownership said not your turn.
func stageTrackerWaitsOnAuthorOnly(it StageTrackerItem) bool {
	return it.NeedsHumanWhy != nil && it.NeedsHumanWhy.Source == needsHumanSourceAuthor && it.Finisher != finisherPerson
}

// stageTrackerFallbackWait reports a row stageTrackerWaitKind did not
// classify that still waits on the operator: filed-for-help, level-gate and
// hive-hold waits, where a person owes the next move though no stage names
// it. A standing meta issue never waits on anyone
// (stageTrackerWaitStandingMeta), nor does a wait that is only the
// author's (stageTrackerWaitsOnAuthorOnly). A row the your-turn inbox
// counts (Finisher person, from the same ownership decision) always waits
// on the operator here too, so the two views cannot disagree: a bot PR
// returned for changes at 050 has no needs-human flag yet is the inbox's
// (hivecommons/hive#23669).
func stageTrackerFallbackWait(it StageTrackerItem) bool {
	if it.takeoverDue || it.Advisory != nil || (it.Decided != nil && !stageTrackerDecidedHeldByMergeGate(it)) || stageTrackerWaitStandingMeta(it) {
		return false
	}
	return it.Finisher == finisherPerson || (it.NeedsHumanWhy != nil && !stageTrackerWaitsOnAuthorOnly(it))
}

// stageTrackerWaitSince is when the wait on it began.
func stageTrackerWaitSince(it StageTrackerItem) *time.Time {
	if it.DecisionNeeded != nil && it.DecisionNeeded.Since != nil {
		return it.DecisionNeeded.Since
	}
	if it.Presence != nil && it.Presence.Since != nil {
		return it.Presence.Since
	}
	return it.StageSince
}

// stageTrackerWaitingOnHuman flags every item parked on the operator
// (WaitingOnYou / WaitKind) and returns the header block, longest wait
// first. A nested row (an issue's covering PR drawn under it) keeps its own
// flag but is left out of the block when the issue it is drawn under is
// counted itself: the list shows the pair as one entry, so the count does
// too. A waiting PR under an issue that is not waiting still counts
// (hivecommons/hive#24928). NestedUnder is set by
// stageTrackerResolveLinkedPRs, so the build path calls this after it.
func stageTrackerWaitingOnHuman(items []StageTrackerItem) StageTrackerWaitingOnHuman {
	out := StageTrackerWaitingOnHuman{Items: []StageTrackerWaitingItem{}}
	whos := make([]string, len(items))
	waitingIssues := map[string]bool{}
	for i := range items {
		it := &items[i]
		it.WaitingOnYou, it.WaitKind = false, ""
		kind, who := stageTrackerWaitKind(*it)
		if kind == "" && stageTrackerFallbackWait(*it) {
			kind, who = waitKindOther, waitWhoOperator
		}
		if kind == "" {
			continue
		}
		it.WaitingOnYou, it.WaitKind, whos[i] = true, kind, who
		if it.Kind == "issue" {
			waitingIssues[it.Repo+"#"+strconv.Itoa(it.Number)] = true
		}
	}
	for i := range items {
		it := &items[i]
		if !it.WaitingOnYou || (it.NestedUnder != 0 && waitingIssues[it.Repo+"#"+strconv.Itoa(it.NestedUnder)]) {
			continue
		}
		out.Items = append(out.Items, StageTrackerWaitingItem{Repo: it.Repo, Number: it.Number, Type: it.Kind, Kind: it.WaitKind, Since: stageTrackerWaitSince(*it), Who: whos[i]})
	}
	stageTrackerSortWaiting(out.Items)
	out.Count = len(out.Items)
	return out
}

// stageTrackerSortWaiting orders waits longest first, undated ones last.
func stageTrackerSortWaiting(items []StageTrackerWaitingItem) {
	sort.SliceStable(items, func(a, b int) bool {
		sa, sb := items[a].Since, items[b].Since
		switch {
		case sa == nil && sb == nil:
			return false
		case sa == nil:
			return false
		case sb == nil:
			return true
		}
		return sa.Before(*sb)
	})
}

// stageTrackerDecidedHeldByMergeGate reports a row whose recorded decision
// no longer speaks for it: the decision's effect landed, and the merge gate
// now holds the PR on a failed workflow run, which only a person can clear
// (ownership merge_gate_failed_run, hivecommons/hive#25791). The hive has
// done what was decided and will not act again, so the row waits on a
// person like any other your-turn row (Danathar/goodreads-mcp#557 sat 26
// hours as "Queued for merge · next pass", off Waiting on you).
func stageTrackerDecidedHeldByMergeGate(it StageTrackerItem) bool {
	return it.Decided != nil && it.Decided.Effect == decidedEffectLanded &&
		it.Finisher == finisherPerson && it.Ownership != nil &&
		it.Ownership.ReasonCode == OwnershipReasonMergeGateFailedRun
}
