package dashboard

import (
	"slices"
	"strings"

	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// An issue blocked on the pull request that covers it is waiting for its own
// work, not stuck (hivecommons/hive#29404).
//
// The `blocked` label with a `<!-- hive:blocked-on pr=... -->` marker is how
// the hive keeps an issue from every worker while its covering pull request
// is in review. The issue's row read "PR in progress · blocked" for all of
// that time, healthy review and autonomous merge included, so an operator
// could not tell a pull request in its normal cycle from one that cannot move.
// Such an issue now rides its covering pull request, as a linked issue does:
// its row says what the pull request says, and "blocked" is left for a pull
// request that is itself in the way, or for an issue that waits on something
// else.
//
// stageTrackerRidePR, which gives an issue the state of the pull request it
// rides, moved here from stage_tracker_consistency.go so that file stays
// inside its .go-file-size-ratchet.txt baseline (hivecommons/hive#29404):
// the ride is what a covering block feeds, so the two belong together.

// stageTrackerBlockedOnCoveringPR is the number of the open pull request an
// issue is blocked on when that pull request is the one covering it, and 0
// otherwise: blocked on anything besides it, blocked on a pull request in
// another repository or one that is merged or closed, or blocked on a pull
// request nothing says covers the issue.
func stageTrackerBlockedOnCoveringPR(it StageTrackerItem) int {
	on := it.BlockedOnPR
	if it.Kind != "issue" || on == nil || on.Number <= 0 || !strings.EqualFold(strings.TrimSpace(on.Repo), it.Repo) ||
		on.State == blockedOnPRStateMerged || on.State == blockedOnPRStateClosed ||
		len(it.BlockedOn) > 0 || strings.TrimSpace(it.BlockedOwnerReason) != "" || strings.TrimSpace(it.BlockedOutsideReason) != "" {
		return 0
	}
	if it.Stage == stagelabels.CoveredByPR.Number() || it.LinkedPR == on.Number || stageengine.ReasonCoveringPR(it.Reason) == on.Number {
		return on.Number
	}
	return 0
}

// stageTrackerRidePR gives an issue the state of its covering pull request:
// one drawn on this row before one drawn under another issue, then one that
// needs a decision, then the furthest along. A hold on the issue itself holds
// the row, a PR drawn under another issue is decided on that issue's row, and
// a PR the issue is only blocked on is not its work: the issue stays blocked.
// A PR the issue is blocked on because it covers the issue is its work: the
// issue rides it, listed under the issue or not (hivecommons/hive#29404).
// It also copies each listed PR's `work` to its nested mirror, and the lead
// PR's to the issue. An issue that reads "checking" stays so in its pull
// request's column: a current pull request does not make the issue's own facts
// current (hivecommons/hive#27710).
func stageTrackerRidePR(it *StageTrackerItem, listed func(number int) *StageTrackerItem) {
	order := []string{simpleStageMerge, simpleStageReview, simpleStageCI, simpleStagePR}
	var lead *StageTrackerSimple
	var leadWork *StageTrackerWork
	leadOwn := false
	covering := stageTrackerBlockedOnCoveringPR(*it)
	for i := range it.LinkedPRs {
		if row := listed(it.LinkedPRs[i].Number); row != nil {
			it.LinkedPRs[i].Work = row.Work
		}
		lp := it.LinkedPRs[i]
		if !stageTrackerHumanGateOpenLinkedPR(lp) {
			continue
		}
		own := lp.DrawnUnder == 0 || lp.DrawnUnder == it.Number
		if !own && it.BlockedOnPR != nil && it.BlockedOnPR.Number == lp.Number && lp.Number != covering {
			continue
		}
		var state StageTrackerSimple
		if row := listed(lp.Number); row != nil && row.Simple != nil {
			state = *row.Simple
		} else {
			pr := stageTrackerLinkedPRRow(it.Repo, lp)
			state, _ = stageTrackerResolveRow(pr)
			stageTrackerReviewIdle(pr, state)
		}
		state.PR = lp.Number
		if !own {
			state.NeedsDecision = false
		}
		better := lead == nil
		switch {
		case better:
		case own != leadOwn:
			better = own
		case state.NeedsDecision != lead.NeedsDecision:
			better = state.NeedsDecision
		default:
			better = slices.Index(order, state.Stage) < slices.Index(order, lead.Stage)
		}
		if better {
			lead, leadOwn, leadWork = &state, own, lp.Work
		}
	}
	if row := listed(covering); lead == nil && covering > 0 && row != nil && row.Simple != nil &&
		row.Stage < stageTrackerHumanGateTerminal && !slices.Contains(row.Modifiers, "merged") {
		// The covering PR is not among the issue's links (no closing
		// keyword, or the links are not read yet): its listed row is. One
		// drawn under another issue is decided on that issue's row.
		state := *row.Simple
		state.PR = covering
		if row.NestedUnder != 0 && row.NestedUnder != it.Number {
			state.NeedsDecision = false
		}
		lead, leadWork = &state, row.Work
	}
	if lead == nil {
		return
	}
	if own := it.Simple; own != nil && own.Marker == simpleMarkerHold {
		lead.NeedsDecision, lead.Marker, lead.Why, lead.Fact, lead.Own = false, simpleMarkerHold, own.Why, simpleFactHold, true
	}
	checking := lead.Checking || it.Simple != nil && it.Simple.Checking
	it.Simple = lead
	if checking {
		stageTrackerMarkChecking(it)
	}
	if leadWork != nil {
		it.Work = leadWork
	}
}
