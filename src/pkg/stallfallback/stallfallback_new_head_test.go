package stallfallback

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// newHeadHistory is the stage history of projectbluefin/utah-packages#1533 on
// knuckle at 2026-12-23 00:33Z. The first five hops were recorded on
// 2026-12-18 and 2026-12-19, before Hop.Head existed, so they carry no head.
// The bot force-pushed a new head at 00:25:57Z; the sixth hop is the first one
// recorded on it.
func newHeadHistory(reason, head string) []stagelabels.Hop {
	return []stagelabels.Hop{
		hop(stagelabels.None, stagelabels.ReviewPending, reason, "", time.Date(2026, 12, 18, 6, 21, 37, 0, time.UTC)),
		hop(stagelabels.ReviewPending, stagelabels.Reviewed, reason, "", time.Date(2026, 12, 18, 6, 53, 35, 0, time.UTC)),
		hop(stagelabels.Reviewed, stagelabels.ReadyForHumanMerge, reason, "", time.Date(2026, 12, 18, 8, 50, 1, 0, time.UTC)),
		hop(stagelabels.ReadyForHumanMerge, stagelabels.Reviewed, reason, "", time.Date(2026, 12, 19, 19, 18, 33, 0, time.UTC)),
		hop(stagelabels.Reviewed, stagelabels.ReadyForHumanMerge, reason, "", time.Date(2026, 12, 19, 19, 35, 12, 0, time.UTC)),
		hop(stagelabels.ReadyForHumanMerge, stagelabels.ReviewPending, reason, head, time.Date(2026, 12, 23, 0, 31, 33, 0, time.UTC)),
	}
}

// TestCyclesStartAtTheFirstHopOnTheCurrentHead: on a pull request, hops with
// no head recorded that come before the first hop recorded on the current
// head are not that head's loop. Counting them asked a person about a commit
// that was eight minutes old.
func TestCyclesStartAtTheFirstHopOnTheCurrentHead(t *testing.T) {
	reason := "human-merge-required"
	head := "bef97969d27fe617dd2a5064f5dac06bba555025"
	history := newHeadHistory(reason, head)

	if got := Cycles(history, reason, head); got != 0 {
		t.Fatalf("Cycles on a head first recorded at the last hop = %d, want 0 (the five earlier hops have no head and were made before this head existed)", got)
	}
	if action, stall, ok := Next(stagelabels.Record{History: history}, reason, head); ok {
		t.Fatalf("Next = (%q, cycles=%d, ok=true), want no action for a head that has made one stage move", action, stall.Cycles)
	}

	// No hop is recorded on this head at all: nothing can be counted for it.
	if got := Cycles(history[:5], reason, head); got != 0 {
		t.Fatalf("Cycles with no hop recorded on the head = %d, want 0", got)
	}

	// A loop on the new head itself is still counted, from that head's
	// first hop: 050 -> 060 -> 050 -> 060 re-enters 050 once and 060 once.
	at := time.Date(2026, 12, 23, 0, 48, 30, 0, time.UTC)
	history = append(history,
		hop(stagelabels.ReviewPending, stagelabels.Reviewed, reason, head, at),
		hop(stagelabels.Reviewed, stagelabels.ReviewPending, reason, head, at.Add(10*time.Minute)),
		hop(stagelabels.ReviewPending, stagelabels.Reviewed, reason, head, at.Add(20*time.Minute)),
	)
	if got := Cycles(history, reason, head); got != 2 {
		t.Fatalf("Cycles after a real loop on the new head = %d, want 2", got)
	}
	action, _, ok := Next(stagelabels.Record{History: history}, reason, head)
	if !ok || action != NeedsHuman {
		t.Fatalf("Next = (%q, ok=%v), want needs-human once the new head itself has spent the budget", action, ok)
	}
}

// TestCyclesKeepHeadlessHopsAfterTheHeadAndOnIssues guards the two cases the
// fix must leave alone: a hop with no head recorded after the current head
// was first seen still counts (a few callers record a move without a head),
// and an issue, which has no head, counts its whole history.
func TestCyclesKeepHeadlessHopsAfterTheHeadAndOnIssues(t *testing.T) {
	reason, head := ReasonAuthorPermissionMissing, "abc123"
	at := time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC)
	mixed := []stagelabels.Hop{
		hop(stagelabels.None, stagelabels.NeedsDecision, reason, head, at),
		hop(stagelabels.NeedsDecision, stagelabels.ReturnedToContributor, reason, "", at.Add(time.Hour)),
		hop(stagelabels.ReturnedToContributor, stagelabels.NeedsDecision, reason, head, at.Add(2*time.Hour)),
		hop(stagelabels.NeedsDecision, stagelabels.ReturnedToContributor, reason, "", at.Add(3*time.Hour)),
	}
	if got := Cycles(mixed, reason, head); got != 2 {
		t.Fatalf("Cycles with headless hops after the head's first hop = %d, want 2", got)
	}

	issue := newHeadHistory("human-merge-required", "")
	if got := Cycles(issue, "human-merge-required", ""); got != 3 {
		t.Fatalf("Cycles on an item with no head = %d, want 3 (the whole history counts)", got)
	}
}
