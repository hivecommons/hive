package autobalance

import (
	"fmt"
	"time"
)

// The one sentence at the top of the Flow panel (hivecommons/hive#28692). A
// person who reads nothing else must know from it whether to do anything, so
// it names one problem only: the first that holds, in the order of SayFlow.
// It reads the same whichever forge the work is on, so it says "change" for a
// pull request or a merge request.

// What the sentence is about, in the order they are looked at.
const (
	FlowSayBase      = "base"       // the base branch fails its checks
	FlowSayBudget    = "budget"     // the forge request budget is used up
	FlowSaySettling  = "settling"   // a restart, or the board is still being read
	FlowSayUpgrade   = "upgrade"    // the hive's own upgrade is being applied
	FlowSayPerson    = "person"     // too much waits for a person
	FlowSayMerging   = "merging"    // merges are under target, and this stage holds the most
	FlowSayReview    = "review"     // the same, for review
	FlowSayChecks    = "checks"     // the same, for the checks on a change
	FlowSayTooMuch   = "too-much"   // more open work than the limit
	FlowSayTooLittle = "too-little" // the workers run out of work
	FlowSayUnder     = "under"      // merges are under target for another reason
	FlowSayOver      = "over"       // merges are over target
	FlowSayOnTarget  = "on-target"

	flowSuggestSlower = " Suggest running producers less often."
	flowSuggestFaster = " Suggest running producers more often."
)

// FlowSentence is that sentence. About is one of the FlowSay constants.
type FlowSentence struct {
	About string `json:"about"`
	Line  string `json:"line"`
}

// SayFlow picks the sentence. advise is false while the owner has the panel
// off: it then says how things are and suggests nothing.
func SayFlow(r FlowReadings, t FlowTargets, advise bool) FlowSentence {
	under := t.MergesMin > 0 && r.MergedLastHour < t.MergesMin
	limit := ""
	if l := flowLimit(r, t); l != nil && under {
		limit = l.Stage
	}
	s := r.Stages
	switch {
	case r.BaseRed:
		return FlowSentence{FlowSayBase, "The base branch is failing its checks, so nothing can merge until that is fixed."}
	case r.Budget.UsedUp(r.Now):
		return FlowSentence{FlowSayBudget, flowBudgetLine(r.Budget, r.Now)}
	case !r.StartedAt.IsZero() && r.Now.Before(r.StartedAt.Add(FlowRestartHold)):
		return FlowSentence{FlowSaySettling, "The hive restarted a short while ago. The numbers settle within 20 minutes."}
	case r.Restoring || r.Stale:
		return FlowSentence{FlowSaySettling, "The hive is still reading the repositories, so these numbers may be out of date."}
	case r.Upgrading:
		return FlowSentence{FlowSayUpgrade, "An upgrade of the hive is being applied. It restarts when it lands, and the numbers settle within 20 minutes."}
	case t.PersonMax > 0 && s.Person > t.PersonMax:
		return FlowSentence{FlowSayPerson, flowCount(s.Person, "item waits", "items wait") + " for you."}
	case limit == FlowLimitReadyNotMerging:
		return FlowSentence{FlowSayMerging, "Merging is the limit: " + flowCount(r.NotMoving.ReadyNotMerging, "change is", "changes are") + " approved but not merging."}
	case limit == FlowLimitMerge:
		return FlowSentence{FlowSayMerging, "Merging is the limit: " + flowCount(s.Merging, "change is", "changes are") + " ready but not merged yet."}
	case limit == FlowLimitReview:
		return FlowSentence{FlowSayReview, "Review is the limit: " + flowCount(s.Review, "change is", "changes are") + " in review."}
	case limit == FlowLimitCI:
		return FlowSentence{FlowSayChecks, "Checks are the limit: " + flowCount(s.CI, "change waits", "changes wait") + " for them."}
	case t.OpenMax > 0 && r.Open > t.OpenMax:
		return FlowSentence{FlowSayTooMuch, fmt.Sprintf("Too much open work: %d items against a limit of %d.", r.Open, t.OpenMax) + flowNext(r, t, advise)}
	case flowTooLittle(r, t) != "":
		return FlowSentence{FlowSayTooLittle, "Too little open work: " + flowCount(r.Open, "item", "items") + "." + flowNext(r, t, advise)}
	case under:
		return FlowSentence{FlowSayUnder, fmt.Sprintf("Under target: %d merged in the last hour, the target is at least %d.", r.MergedLastHour, t.MergesMin)}
	case t.MergesMax > 0 && r.MergedLastHour > t.MergesMax:
		return FlowSentence{FlowSayOver, fmt.Sprintf("More than the target: %d merged in the last hour. Nothing needs doing.", r.MergedLastHour)}
	case s.Person > 0:
		return FlowSentence{FlowSayOnTarget, "On target. " + flowCount(s.Person, "item waits", "items wait") + " for you."}
	}
	return FlowSentence{FlowSayOnTarget, "On target. Nothing needs you."}
}

// flowBudgetLine is the sentence about a used-up forge request budget
// (hivecommons/hive#28747). The clock is UTC and says so, as the repo's other
// copy about a forge reset does, so it is not read as the reader's own;
// without a known reset the sentence stops at the problem.
func flowBudgetLine(b *FlowBudget, now time.Time) string {
	line := "The hive has used up its requests to the forge."
	if b != nil && b.ResetAt != nil && now.Before(*b.ResetAt) {
		line += " It goes on at " + b.ResetAt.UTC().Format("15:04Z") + "."
	}
	return line
}

// flowNext ends the sentence about open work: the suggestion, or why there is
// none right now.
func flowNext(r FlowReadings, t FlowTargets, advise bool) string {
	switch {
	case r.Drain:
		return " Producers are paused."
	case !advise:
		return ""
	case !r.LastChange.IsZero() && r.Now.Before(r.LastChange.Add(FlowCooldown)):
		return " How often producers run changed less than an hour ago, so wait for the effect."
	}
	switch AdviseFlow(r, t).State {
	case FlowSlower:
		return flowSuggestSlower
	case FlowFaster:
		return flowSuggestFaster
	}
	if r.Open > t.OpenMax && r.OpenHourAgo != nil && r.Open < *r.OpenHourAgo {
		return " It is coming down."
	}
	return ""
}
