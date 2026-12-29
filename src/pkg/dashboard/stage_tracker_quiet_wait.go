package dashboard

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// A wait that ends by itself asks nobody (hivecommons/hive#27312).
//
// The early-stage rule (stage_tracker_next_step.go) asks for a decision on
// every issue whose next step nobody is taking. An issue that waits for
// another open issue or pull request, for an outside event, or for its own
// open child issues has nothing to decide: the hive moves it when what it
// waits for is done. Such a row wears the blocked marker and its one plain
// line, and asks only when the wait is not healthy:
//
//   - the blocker is closed or merged and the block is still on,
//   - the issues wait for each other in a circle,
//   - the wait is older than blockedWaitAskAfter (an issue or pull request)
//     or blockedOutsideWaitAskAfter (an outside event),
//   - nothing recorded says what it waits for, unless the hive restarted and
//     has not read the issue's comments again yet
//     (stage_tracker_blocked_reason.go), or
//   - it waits for the owner (the owner-action marker).
//
// A blocker that itself needs a decision is named on the waiting row; the
// question stays on the blocker's own row (stageTrackerPointAtAskingBlocker).

// blockedWaitAskAfter is how long an issue waits for another issue or pull
// request before the owner is asked anyway: the limit a worker-named blocker
// already has (laneBlockerWaitLimit, hivecommons/hive#26991), so both kinds
// of wait come back to the owner after the same time.
const blockedWaitAskAfter = laneBlockerWaitLimit

// blockedOutsideWaitAskAfter is the same for an outside event. Nobody in the
// project can bring such an event about and it often takes months, so the
// owner is asked much later than for an issue: only whether to keep waiting.
const blockedOutsideWaitAskAfter = 60 * 24 * time.Hour

// stageTrackerOutsideWaitOverdue reports a wait for an outside event that is
// older than blockedOutsideWaitAskAfter.
func stageTrackerOutsideWaitOverdue(it StageTrackerItem, now time.Time) bool {
	return it.StageSince != nil && !it.StageSince.IsZero() && now.Sub(*it.StageSince) >= blockedOutsideWaitAskAfter
}

// stageTrackerTracksOpenChildren reports a parent or tracker issue with a
// child issue still open: it moves when they close.
func stageTrackerTracksOpenChildren(it StageTrackerItem) bool {
	if it.Kind != "issue" {
		return false
	}
	if it.OpenChildren > 0 {
		return true
	}
	return nextStepTrackerRefusal(it.Withheld) && it.Children != nil && it.Children.Open() > 0
}

// stageTrackerOpenChildrenWhy is the row's line for such a parent.
func stageTrackerOpenChildrenWhy(it StageTrackerItem) string {
	open := it.OpenChildren
	if c := it.Children; c != nil && c.Open() > 0 {
		open = c.Open()
		if open == 1 {
			return "Waiting for its last open child issue (" + strconv.Itoa(c.Completed) + " of " + strconv.Itoa(c.Total) + " done)."
		}
		return "Waiting for its " + strconv.Itoa(open) + " open child issues (" + strconv.Itoa(c.Completed) + " of " + strconv.Itoa(c.Total) + " done)."
	}
	if open == 1 {
		return "Waiting for its last open child issue."
	}
	return "Waiting for its " + strconv.Itoa(open) + " open child issues."
}

// stageTrackerBlockedOnOpenItem reports an issue that waits for an issue or
// pull request the board still counts as open.
func stageTrackerBlockedOnOpenItem(it StageTrackerItem) bool {
	if it.Kind != "issue" || it.blockedCycle {
		return false
	}
	if pr := it.BlockedOnPR; pr != nil && (pr.State == blockedOnPRStateMerged || pr.State == blockedOnPRStateClosed) {
		return false // done: the block should be off by now
	}
	return it.blockedOpenRefs > 0 || len(stageTrackerBlockedRefs(it)) > 0
}

// stageTrackerBlockedWaitOverdue reports a wait for an issue or pull request
// that is older than blockedWaitAskAfter.
func stageTrackerBlockedWaitOverdue(it StageTrackerItem, now time.Time) bool {
	return it.StageSince != nil && !it.StageSince.IsZero() && now.Sub(*it.StageSince) >= blockedWaitAskAfter
}

// stageTrackerWaitEndsByItself reports an issue row whose wait needs no
// person: see the rules at the top of this file.
func stageTrackerWaitEndsByItself(it StageTrackerItem, now time.Time) bool {
	if it.Kind != "issue" || it.blockedCycle || it.BlockedOwnerReason != "" {
		return false
	}
	switch {
	case stageTrackerBlockedOnOpenItem(it):
		return !stageTrackerBlockedWaitOverdue(it, now)
	case it.BlockedOnPR != nil || len(it.BlockedOn) > 0:
		return false
	case it.BlockedOutsideReason != "":
		return !stageTrackerOutsideWaitOverdue(it, now)
	case stageTrackerIssueBlocked(it):
		// The `blocked` label and nothing that says why. Right after a
		// restart that only means the hive has not read the issue's comments
		// again: it waits for that read and asks nobody.
		return it.blockedReasonUnread
	}
	return stageTrackerTracksOpenChildren(it)
}

// stageTrackerUnhealthyWaitWhy words the question of a blocked row that asks
// although it names what it waits for: why is what it waits for.
func stageTrackerUnhealthyWaitWhy(it StageTrackerItem, why string, now time.Time) string {
	switch {
	case it.blockedCycle:
		return why // stageTrackerSetBlockedWhy already says they wait for each other
	case it.BlockedOnPR != nil && it.BlockedOnPR.State == blockedOnPRStateMerged:
		return why + " That pull request is merged and this issue is still blocked."
	case it.BlockedOnPR != nil && it.BlockedOnPR.State == blockedOnPRStateClosed:
		return why + " That pull request was closed without merging."
	case stageTrackerBlockedOnOpenItem(it) && stageTrackerBlockedWaitOverdue(it, now):
		return why + fmt.Sprintf(" It has waited %d days.", int(now.Sub(*it.StageSince)/(24*time.Hour)))
	case it.BlockedOnPR == nil && len(it.BlockedOn) == 0 && it.BlockedOutsideReason != "" && stageTrackerOutsideWaitOverdue(it, now):
		return why + fmt.Sprintf(" It has waited %d days.", int(now.Sub(*it.StageSince)/(24*time.Hour)))
	}
	return why
}

// blockedCycleSentence says that an issue and what it waits for wait for each
// other. repo is the issue's own; ref the item its wait leads back from.
func blockedCycleSentence(repo string, ref github.BlockedRef) string {
	return "Waiting for " + ref.From(repo) + ", which waits for this issue. Neither moves until one is unblocked."
}

// blockerAsksFirst ends the line of a row whose blocker waits for a decision.
const blockerAsksFirst = " needs a decision first."

// stageTrackerPointAtAskingBlocker names, on a row that waits quietly, the
// item in front of it that needs a decision: the wait cannot end before that
// answer, and the answer is given on that item's row, not on every issue
// behind it. It runs on resolved rows.
func stageTrackerPointAtAskingBlocker(items []StageTrackerItem) {
	key := func(repo string, number int) string { return strings.ToLower(repo) + "#" + strconv.Itoa(number) }
	rows := map[string]*StageTrackerItem{}
	for i := range items {
		rows[key(items[i].Repo, items[i].Number)] = &items[i]
	}
	for i := range items {
		it := &items[i]
		s := it.Simple
		if it.Kind != "issue" || s == nil || s.Checking || s.NeedsDecision || s.Marker != simpleMarkerBlocked || s.PR != 0 {
			continue
		}
		// Along the chain, nearest first; a circle or a long chain ends it.
		at, seen := it, []string{key(it.Repo, it.Number)}
		for len(seen) <= blockedChainMax {
			refs := stageTrackerBlockedRefs(*at)
			if len(refs) == 0 {
				break
			}
			var next *StageTrackerItem
			asking := ""
			for _, r := range refs {
				row := rows[key(r.In(at.Repo).Repo, r.Number)]
				if row == nil {
					continue
				}
				if row.Simple != nil && row.Simple.NeedsDecision {
					asking = r.In(at.Repo).From(it.Repo)
					break
				}
				if next == nil {
					next = row
				}
			}
			if asking != "" {
				s.Why = strings.TrimSpace(s.Why + " " + asking + blockerAsksFirst)
				break
			}
			if next == nil || len(refs) != 1 {
				break
			}
			k := key(next.Repo, next.Number)
			if slices.Contains(seen, k) {
				break
			}
			seen, at = append(seen, k), next
		}
	}
}
