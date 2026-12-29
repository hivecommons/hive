package dashboard

import (
	"context"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
)

// A commit a worker reported blocked stays off every fix lane until it moves.
// Observed 2026-12-29 on hivecommons/hive#27847 (hive v6): a worker answered
// blocked at 04:42:37, a check then finished red, and the contributor nudge
// handed the same commit out again at 04:44:23.
func TestNudgeDoesNotHandOutABlockedHeadAgain(t *testing.T) {
	hub, srv := covK2Hub(t)
	fixPRStates(hub, nil)
	got := captureFixDispatch(hub)
	blocked := clankerLaneNoWork{HeadSHA: "abc123", Outcome: clankerLaneOutcomeBlocked, Reason: "the base branch fails the same test", Holder: "alice"}
	for _, n := range []int{1, 2} {
		if !srv.clankerLaneClaims().recordNoWork("org/r", n, blocked) {
			t.Fatal("setup: record refused")
		}
	}
	fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())

	hub.Nudge(context.Background(), fixNudge("r", 1, "coverage"))
	if len(*got) != 0 {
		t.Fatalf("dispatches = %d, want none on a head a worker reported blocked", len(*got))
	}
	if q := hub.FixQueueItems("alice"); len(q) != 0 {
		t.Fatalf("queued = %+v, want the item dropped", q)
	}

	// A person releasing the pull request to the queue outranks the report.
	released := fixqueue.Item{Repo: "org/r", Number: 2, HeadSHA: "abc123", ReleasedToQueue: true}
	if dropped, hold := hub.dropClosedFixes("", []fixqueue.Item{released}); dropped || hold {
		t.Fatalf("a released item was held back: dropped=%v hold=%v", dropped, hold)
	}

	// A new commit is handed out as before.
	moved := fixNudge("r", 1, "coverage")
	moved.HeadSHA = "def456"
	hub.Nudge(context.Background(), moved)
	if len(*got) != 1 {
		t.Fatalf("dispatches = %d, want 1 once the head moved", len(*got))
	}
}
