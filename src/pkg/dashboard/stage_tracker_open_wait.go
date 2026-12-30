package dashboard

import (
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/github"
)

// What an early issue row waits for, said in one line.
//
// An issue nobody works on read a bare "Open" with no reason, or claimed to be
// on offer while its `blocked` label kept every worker from it. The one rule
// decides what stands in the issue's way; this puts that answer on the row:
//
//   - blocked: until when or for what, in the words on record;
//   - likely done: the merged pull request the hive checks it against;
//   - withheld: why no worker is offered it;
//   - on offer: for how long, and how many workers gave it back.
//
// The chevron gets no word for it beyond "blocked", which it already had: the
// line stands under the title and on the hover.

// stageTrackerSaysDone reports an issue the hive's own labels call done and
// (hive/verified-open takes a likely-done back).
func stageTrackerSaysDone(it StageTrackerItem) bool {
	return it.Kind == "issue" && (stageTrackerHasLabel(it.Labels, ownershipLabelAlreadyDone) || ownershipLikelyDone(labelSet(it.Labels)))
}

func stageTrackerSayOpenWait(it *StageTrackerItem, o askpolicy.Outcome, now time.Time) {
	row := it.Simple
	if it.Kind != "issue" || row.PR != 0 || row.NeedsDecision || row.Marker == simpleMarkerHold || o.Step == nil ||
		row.Stage != simpleStageOpen && row.Stage != simpleStageActionable {
		return
	}
	say := func(why string) {
		row.Why, row.WhyFull, row.Outcome.Line = why, "", why
	}
	switch {
	case o.State == askpolicy.StateOutsideWait:
		say(stageTrackerBlockedLine(*it, now))
		row.Marker, row.Blocked, row.Fact = simpleMarkerBlocked, true, simpleFactBlocked
	case o.Step.Kind == askpolicy.StepWait && stageTrackerSaysDone(*it):
		say(stageTrackerLikelyDoneLine(*it))
	case o.Step.Kind == askpolicy.StepWait && it.Withheld != nil:
		say(o.Line())
	case o.Step.Kind == askpolicy.StepDispatch:
		say(stageTrackerOnOfferLine(*it, now))
	case o.Step.Kind == askpolicy.StepRedispatch:
		say(o.Line())
	}
}

// stageTrackerBlockedLine is what a blocked issue waits for: the date on
// record with the reason, a worker's own report where that is all there is, or
// the sentence the row has, with who is on its blocker (blockedWhy where a
// worker's question stood in its place).
func stageTrackerBlockedLine(it StageTrackerItem, now time.Time) string {
	event := it.blockedWait.Event
	if len(it.blockedWait.Refs) == 0 && event == "" {
		event = it.workerBlocked
	}
	if len(stageTrackerBlockedRefs(it)) == 0 {
		if words, at, ok := github.BlockedEventDate(event, now); ok {
			return "Waiting until " + github.BlockedDate(at) + ": " + strings.TrimRight(words, ".") + "."
		}
	}
	why := strings.TrimSpace(it.Simple.Why)
	if it.Simple.Marker != simpleMarkerBlocked || why == "" {
		why = strings.TrimSpace(it.blockedWhy)
	}
	if (why == "" || github.BlockedReasonMissing(why) || why == simpleBlockedUnreadWhy) && it.workerBlocked != "" {
		return "A worker says this issue is blocked: " + strings.TrimRight(it.workerBlocked, ".") + "."
	}
	return why
}

func stageTrackerLikelyDoneLine(it StageTrackerItem) string {
	if it.mergedCover == "" {
		return "A merged pull request may have finished this. The hive is checking whether to close it."
	}
	return "Merged " + it.mergedCover + " covers this. The hive is checking whether to close it."
}

func stageTrackerOnOfferLine(it StageTrackerItem, now time.Time) string {
	line := "On offer to workers"
	if it.StageSince != nil && !it.StageSince.IsZero() && now.After(*it.StageSince) {
		line += " for " + formatSinceWords(now.Sub(*it.StageSince))
	}
	switch n := it.returnedTurns; {
	case n == 1:
		line += ". One worker gave it back"
	case n > 1:
		line += ". " + strconv.Itoa(n) + " workers gave it back"
	}
	return line + "."
}
