package dashboard

import (
	"strings"

	"github.com/hivecommons/hive/pkg/github"
)

// A `blocked` issue whose blocker is an event nobody in the project can
// bring about (a first outside usage report, an upstream change, a date —
// hivecommons/hive#26504) is nobody's turn: no agent can move it and no
// owner owes it. The blocked-on marker's kind=outside-event form says so,
// and the enumeration carries it as the filtered reason
// "blocked outside-event: <reason>". The row reads "Waiting on an outside
// event" with the reason, is never offered to agents and is NOT Needs
// human, so it stays out of the maintainer inbox; the blocked sweep
// re-triages it on the marker's recheck date, which the caption names.

// stageTrackerBlockedOutsideChip is the one phrase for a wait on an outside
// event.
const stageTrackerBlockedOutsideChip = "Waiting on an outside event"

// stageTrackerBlockedOutsidePrefix opens the reason line.
const stageTrackerBlockedOutsidePrefix = "waiting on an outside event"

// stageTrackerBlockedOutsideLine is the one-line reason: "waiting on an
// outside event: <reason>", or the bare phrase when the marker carries no
// reason.
func stageTrackerBlockedOutsideLine(reason string) string {
	if r := strings.TrimSpace(reason); r != "" {
		return stageTrackerBlockedOutsidePrefix + ": " + r
	}
	return stageTrackerBlockedOutsidePrefix
}

// stageTrackerBlockedOutside fills the row's BlockedOutsideReason and
// caption from an outside-event blocked reason; it reports whether the
// reason was one. body is the issue body: when it carries the marker, the
// caption also names the recheck date the hive re-triages the row on. The
// row is nobody's turn, so unlike the owner variant no actor is set and it
// never counts as Needs human.
func stageTrackerBlockedOutside(it *StageTrackerItem, body, filterReason string) bool {
	reason, ok := github.ParseBlockedOutsideEventReason(filterReason)
	if !ok {
		return false
	}
	it.BlockedOutsideReason = stageTrackerBlockedOutsideLine(reason)
	clause := stageTrackerBlockedOutsideChip
	if r := strings.TrimSpace(reason); r != "" {
		clause += ": " + r
	}
	if _, recheck, marked := github.ParseBlockedOutsideEventMarker(body); marked && !recheck.IsZero() && !strings.Contains(clause, "the hive checks again on") {
		clause += " — re-checked " + recheck.UTC().Format("2006-01-02")
	}
	if it.Stage == 0 {
		it.Caption = clause
		return true
	}
	it.Caption = joinClause(it.Caption, clause)
	return true
}
