package dashboard

import (
	"strconv"
	"strings"
	"time"
)

// Who is on the thing a blocked row waits for (hivecommons/hive#27736).
//
// #27736 read "Open · blocked" for three hours while nobody touched the pull
// request its blocker waited for, and "Let hive decide" on it could only
// answer that it was blocked. A blocked row now says who works on its blocker,
// or since when nobody has, and does not offer a decision that cannot be made.

// blockerStalledAfter is how long a blocker nobody works on may be without any
// progress before the rows behind it call it stalled.
const blockerStalledAfter = time.Hour

// blockerCannotDelegate is why "Let hive decide" is off on a row that waits
// for something still open.
const blockerCannotDelegate = "It waits for something that is not done; there is nothing for the hive to decide until then"

// stageTrackerSetBlockerWork records, on each issue row that waits for one
// open item with a row of its own, who is on that item, and adds it to the
// line of a row that waits quietly. It runs on resolved rows.
func stageTrackerSetBlockerWork(items []StageTrackerItem, now time.Time) {
	key := func(repo string, number int) string { return strings.ToLower(repo) + "#" + strconv.Itoa(number) }
	rows := map[string]*StageTrackerItem{}
	for i := range items {
		rows[key(items[i].Repo, items[i].Number)] = &items[i]
	}
	for i := range items {
		it := &items[i]
		if it.Kind != "issue" || it.Simple == nil || it.Simple.Checking || !it.Simple.Blocked && it.Simple.Marker != simpleMarkerBlocked {
			continue
		}
		refs := stageTrackerBlockedRefs(*it)
		if len(refs) != 1 {
			continue
		}
		ref := refs[0].In(it.Repo)
		blocker := rows[key(ref.Repo, ref.Number)]
		if blocker == nil {
			continue
		}
		it.Simple.blockerWork = stageTrackerBlockerWork(ref.From(it.Repo), *blocker, now)
		if it.Simple.blockerWork != "" && !it.Simple.NeedsDecision && !strings.Contains(it.Simple.Why, blockerAsksFirst) {
			it.Simple.Why = strings.TrimSpace(it.Simple.Why + " " + it.Simple.blockerWork)
		}
	}
}

// stageTrackerBlockerWork says who works on the blocker, or since when nobody
// has: "" when the board has no reading of it.
func stageTrackerBlockerWork(ref string, blocker StageTrackerItem, now time.Time) string {
	if blocker.OnHold {
		return ref + " is on hold, and stays there until a person releases it."
	}
	w := blocker.Work
	if w == nil {
		return ""
	}
	in := ""
	if blocker.Simple != nil && blocker.Simple.PR != 0 {
		in = " (pull request #" + strconv.Itoa(blocker.Simple.PR) + ")"
	}
	if w.Active {
		who := strings.TrimPrefix(strings.TrimSpace(w.Login), "@")
		if who == "" {
			who = "The hive"
		}
		return who + " is working on " + ref + in + "."
	}
	var last time.Time
	for _, at := range []*time.Time{w.Since, w.LastPushAt, w.LastProgressAt} {
		if at != nil && at.After(last) {
			last = *at
		}
	}
	switch {
	case last.IsZero():
		return "Nobody is working on " + ref + in + "."
	case now.Sub(last) >= blockerStalledAfter:
		return "Nobody has worked on " + ref + in + " for " + formatSinceWords(now.Sub(last)) + ": it is stalled."
	}
	return "Nobody is on " + ref + in + " right now; the last work on it was " + formatSinceWords(now.Sub(last)) + " ago."
}

// stageTrackerBlockedUndecidable reports a blocked issue on which "Let hive
// decide" could only answer that it is blocked: what it waits for is on record
// and not done. A merged pull request may lift the block, and a block that
// names nothing is read again from GitHub, so both can still be decided.
func stageTrackerBlockedUndecidable(it StageTrackerItem) bool {
	if it.Kind != "issue" || !stageTrackerIssueBlocked(it) {
		return false
	}
	if on := it.BlockedOnPR; on != nil && on.State == blockedOnPRStateMerged {
		return false
	}
	return it.blockedCycle || it.blockedOpenRefs > 0 || it.BlockedOnPR != nil || it.BlockedOutsideReason != ""
}

// stageTrackerBlockedNoDelegate takes "Let hive decide" off such a row, off
// its buttons and its menus alike.
func stageTrackerBlockedNoDelegate(it *StageTrackerItem, row *StageTrackerSimple) {
	if !stageTrackerBlockedUndecidable(*it) || row.NeedsDecision && (row.nextStep == nil || row.nextStep.Kind != nextStepBlocked) {
		return
	}
	row.NoDelegate = true
	if it.DecisionNeeded == nil {
		return
	}
	d := *it.DecisionNeeded
	d.Options = append([]StageTrackerDecisionOption(nil), d.Options...)
	for i := range d.Options {
		if d.Options[i].Action == decisionActionDelegate {
			d.Options[i] = decisionOption(decisionActionDelegate, d.Options[i].Label, false, blockerCannotDelegate)
		}
	}
	it.DecisionNeeded = &d
}
