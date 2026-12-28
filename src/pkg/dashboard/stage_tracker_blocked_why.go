package dashboard

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Why an issue is blocked, in one sentence (github.BlockedSentence). The row,
// its hover and "Let hive decide" show the same text.

// The word a parked row's lit chevron says after its stage: "Open · hold",
// "Open · blocked". Hold is a person's decision, so it outranks blocked.
const (
	simpleFactHold    = "hold"
	simpleFactBlocked = "blocked"
	// simpleFactFiledForHelp is a PR parked at 085 on the filed-for-help
	// issue its own agent filed (StageTrackerItem.FiledForHelpIssue).
	simpleFactFiledForHelp = "filed for help"
)

// blockedChainMax bounds how far back a chain of blocked issues is followed.
const blockedChainMax = 5

// stageTrackerSetBlockedWhy fills blockedWhy on every issue row that is
// blocked. A blocker that is itself blocked on one issue is named with it, in
// the order they have to be done.
func stageTrackerSetBlockedWhy(items []StageTrackerItem, now time.Time) {
	key := func(repo string, number int) string { return strings.ToLower(repo) + "#" + strconv.Itoa(number) }
	open := map[string]*StageTrackerItem{}
	for i := range items {
		open[key(items[i].Repo, items[i].Number)] = &items[i]
	}
	waits := func(it *StageTrackerItem) github.BlockedWait {
		w := it.blockedWait
		// What the board's own links say is open replaces what the text names:
		// a number in the text may be done by now.
		if refs := stageTrackerBlockedRefs(*it); len(refs) > 0 {
			w.Refs = refs
			return w
		}
		w.Refs = slices.DeleteFunc(slices.Clone(w.Refs), func(r github.BlockedRef) bool { return open[key(r.Repo, r.Number)] == nil })
		return w
	}
	for i := range items {
		it := &items[i]
		if it.Kind != "issue" || !stageTrackerIssueBlocked(*it) {
			continue
		}
		w := waits(it)
		direct := w.Refs
		it.blockedOpenRefs, it.blockedCycle = len(w.Refs), false
		for seen := []string{key(it.Repo, it.Number)}; len(w.Refs) > 0 && len(seen) <= blockedChainMax; {
			first := key(w.Refs[0].Repo, w.Refs[0].Number)
			before := open[first]
			if before == nil || slices.Contains(seen, first) || (len(w.Refs) > 1 && !w.Chain) || !stageTrackerIssueBlocked(*before) {
				break
			}
			seen = append(seen, first)
			earlier := waits(before).Refs
			if len(earlier) == 1 && slices.Contains(seen, key(earlier[0].Repo, earlier[0].Number)) {
				// The chain leads back to an issue already on it: a circle
				// nothing ends (hivecommons/hive#26991).
				it.blockedCycle = true
			}
			if len(earlier) != 1 || it.blockedCycle {
				break
			}
			w.Refs, w.Chain = append(earlier, w.Refs...), true
		}
		it.blockedWhy = github.BlockedSentence(it.Repo, w, now)
		if it.blockedCycle {
			it.blockedWhy = blockedCycleSentence(it.Repo, direct[len(direct)-1])
		}
		if it.blockedReasonUnread && github.BlockedReasonMissing(it.blockedWhy) {
			it.blockedWhy = simpleBlockedUnreadWhy
		}
	}
}

// stageTrackerBlockedRefs are the open issues and the pull request the row's
// own blocked fields name.
func stageTrackerBlockedRefs(it StageTrackerItem) []github.BlockedRef {
	var out github.BlockedWait
	if on := it.BlockedOnPR; on != nil {
		out.AddRef(it.Repo, github.BlockedRef{Repo: on.Repo, Number: on.Number})
	}
	for _, on := range it.BlockedOn {
		repo, number, _ := strings.Cut(on, "#")
		if n, err := strconv.Atoi(number); err == nil && n > 0 {
			out.AddRef(it.Repo, github.BlockedRef{Repo: repo, Number: n})
		}
	}
	return out.Refs
}

// stageTrackerIssueBlocked reports an issue row that waits on something: the
// `blocked` label, a recorded blocker, or a GitHub "blocked by" link.
func stageTrackerIssueBlocked(it StageTrackerItem) bool {
	return slices.Contains(it.Modifiers, modBlocked) || it.BlockedOnPR != nil || len(it.BlockedOn) > 0 || it.BlockedOwnerReason != "" || it.BlockedOutsideReason != ""
}

// stageTrackerParkedFact puts "hold", "blocked" or the park's own short
// reason in a resolved row's lit chevron, in place of the column's own fact.
func stageTrackerParkedFact(it StageTrackerItem, out *StageTrackerSimple) {
	switch {
	case out.Marker == simpleMarkerHold:
		out.Fact = simpleFactHold
	case out.Marker == simpleMarkerBlocked, out.NeedsDecision && out.nextStep != nil && out.nextStep.Kind == nextStepBlocked:
		out.Fact, out.Blocked = simpleFactBlocked, true
	case it.Kind == "pr" && it.FiledForHelpIssue > 0 && (it.Stage == stagelabels.NeedsDecision.Number() || slices.Contains(it.Modifiers, modNeedsDecision)):
		// A PR parked at 085 because its agent filed the issue it works on
		// for outside help used to read only "Review" with Needs decision,
		// the why hidden behind the pill's tooltip; the chevron now names
		// the park's own reason (hivecommons/hive#26992).
		out.Fact = simpleFactFiledForHelp
	}
}

// parked reports a row nobody is meant to be on: held, or blocked. It carries
// neither work mark, and no rule counts it as unattended.
func (s StageTrackerSimple) parked() bool { return s.Marker != "" || s.Blocked }
