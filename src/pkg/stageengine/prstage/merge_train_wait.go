package prstage

import (
	"strconv"
	"strings"
)

// A merge-train member waiting its turn (hivecommons/hive#26263).
//
// The train merges one front at a time; every other member waits. While it
// waits, nothing is owed on the member itself: when the front merges, the
// train updates the members behind it (behind) or rebases them (dirty), and
// a member whose only problem is its base is repaired by that machinery, at
// the moment it reaches the front — not by a worker handed the rebase as
// ordinary rework, which the next sibling merge makes stale again. The
// hand-out paths (the role-work lanes, the fix queue and the hive's fixer)
// ask the train first through WaitingTrainMember.

// TrainEjectConflicting is the ejection reason the merge train writes on a
// member it seated and then lost to a conflict with the base
// (automerge.mergeTrainEjectConflicting): the member's problem is its base,
// not its own head, so it still waits for the train.
const TrainEjectConflicting = "conflicting"

// TrainWait is a pull request's standing as a merge-train member waiting
// its turn behind a front.
type TrainWait struct {
	// Front is the PR the train merges first; Position this PR's 1-based
	// slot of Size. All three are 0 when only the ejection is known — the
	// train records why the member left, not the slot it held.
	Front    int
	Position int
	Size     int
	// Ejected is true when the train seated this head and then lost it to
	// a conflict with the base: the member waits to rejoin when green.
	Ejected bool
}

// WaitingTrainMember reads a stage record's standing as a merge-train
// member waiting its turn behind a front: seated as queued-behind (or
// admitted to join at the back on the next pass), or ejected on this head
// because it conflicted with the base. reason is the record's current lane
// reason, head its current head SHA, and ejectedWhy / ejectedHead the
// record's merge-train ejection (Record.TrainEjected; empty when none).
//
// The front itself does not wait: a seat the train is rebasing (rebasing,
// rebase-exhausted) or a front state is the train's next action, and a
// duplicate-of / claim-conflict hold is a person's call, not a wait. An
// ejection recorded for another head is stale — the pushed head is new
// work, not the waiting member.
func WaitingTrainMember(reason, head, ejectedWhy, ejectedHead string) (TrainWait, bool) {
	if mt, ok := ParseMergeTrain(reason); ok {
		switch mt.State {
		case MergeTrainStateQueuedBehind:
			return TrainWait{Front: mt.Front, Position: mt.Position, Size: mt.Size}, true
		case MergeTrainStateAdmitted:
			return TrainWait{Front: mt.Front, Size: mt.Size}, true
		}
		return TrainWait{}, false
	}
	if strings.TrimSpace(ejectedWhy) == TrainEjectConflicting {
		if ejectedHead = strings.TrimSpace(ejectedHead); ejectedHead == "" || head == "" ||
			strings.EqualFold(ejectedHead, strings.TrimSpace(head)) {
			return TrainWait{Ejected: true}, true
		}
	}
	return TrainWait{}, false
}

// BaseOnlyReworkReason reports whether a lane reason parks a pull request
// for its base alone — behind or in conflict with what merged ahead of it —
// rather than for a problem of its own head. Such rework on a waiting
// merge-train member is the train's (it rebases the member when the member
// reaches the front), so no other hand-out path may offer it
// (hivecommons/hive#26263).
func BaseOnlyReworkReason(reason string) bool {
	switch reason {
	case "conflicting", "not-mergeable", "label:needs-rebase":
		return true
	}
	return false
}

// Sentence is the one-scan reason a withheld row shows: "merge train · 3rd
// of 5 · rebased when it reaches the front". A member whose slot is unknown
// (the train ejected it) reads without the ordinal.
func (w TrainWait) Sentence() string {
	if w.Position > 0 && w.Size > 0 {
		return "merge train · " + Ordinal(w.Position) + " of " + strconv.Itoa(w.Size) + " · rebased when it reaches the front"
	}
	return "merge train · rebased when it reaches the front"
}
