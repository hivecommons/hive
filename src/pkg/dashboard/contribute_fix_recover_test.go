package dashboard

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Observed 2026-12-06 on hivecommons/hive#21833: a fix-pr delivery was lost
// on a reconnect, and the open needs-rebase PR stayed on the fleet card as
// pending rework, "not in this hub's fix queue", while the relay sat idle
// for hours waiting for the stage engine's 72h re-nudge
// (hivecommons/hive#21890). The relay's next ready requeues it; a merged PR
// is never requeued; once the relay gives up the card names the re-nudge.
func TestFixRecoverRequeuesLostReworkAtReady(t *testing.T) {
	hub, _, store := reworkHub(t)
	got := captureFixDispatch(hub)
	now := time.Now()
	nudgedAt := now.Add(-time.Hour)

	// #1 is open and needs a rebase; #3 merged after it was returned.
	noteRework(store, "org/r", 1, stagelabels.ReturnedToContributor, "alice")
	store.MarkNudged(stagelabels.Key("org/r", 1), "abc123", 1, true, nudgedAt)
	noteRework(store, "org/r", 3, stagelabels.ReturnedToContributor, "alice")
	hub.prOpenFn = func(_ string, n int) (bool, bool) { return n != 3, true }
	fixPRStates(hub, nil)
	c := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), now)

	fc := snapshotFor(t, hub, "alice")
	if fc.PendingRework != 1 || fc.PendingReworkPRs[0].Number != 1 {
		t.Fatalf("pending: %+v", fc.FleetRework)
	}
	if fc.PendingReworkBlocked != FleetReworkBlockedLostDelivery {
		t.Fatalf("block reason = %q, want %q", fc.PendingReworkBlocked, FleetReworkBlockedLostDelivery)
	}

	// The relay asks for work: the lost rework goes out as a boundary fix.
	msg := hub.selectFixTask(c)
	if msg == nil || msg.Kind != taskKindFixPR || len(msg.FixPRs) != 1 || msg.FixPRs[0].Number != 1 || msg.FixPRs[0].HeadSHA != "abc123" {
		t.Fatalf("selectFixTask = %+v, want the lost fix for org/r#1", msg)
	}
	// Asking again while it runs requeues nothing twice.
	if again := hub.selectFixTask(c); again != nil && again.Kind == taskKindFixPR {
		t.Fatalf("duplicate fix dispatched: %+v", again)
	}
	if q := hub.fixQueue().Queued("alice"); len(q) != 0 {
		t.Fatalf("queued = %+v, want none beside the in-flight fix", q)
	}

	// The relay fails it until it gives up: the PR is left to the stage
	// engine, not requeued again.
	for i := 0; i < fixTaskMaxAttempts; i++ {
		hub.failFixTask(c, WSMessage{Type: "task_failed", TaskID: msg.TaskID, Message: "session crashed"})
		if i == fixTaskMaxAttempts-1 {
			break
		}
		if msg = hub.selectFixTask(c); msg == nil || msg.Kind != taskKindFixPR {
			t.Fatalf("retry %d: selectFixTask = %+v, want the fix again", i+1, msg)
		}
	}
	if again := hub.selectFixTask(c); again != nil && again.Kind == taskKindFixPR {
		t.Fatalf("requeued after the relay gave up: %+v", again)
	}
	for _, m := range *got {
		for _, pr := range m.FixPRs {
			if pr.Number != 1 {
				t.Fatalf("dispatched a merged PR: %+v", m)
			}
		}
	}

	fc = snapshotFor(t, hub, "alice")
	want := fmt.Sprintf(FleetReworkBlockedNotQueuedDue, nudgedAt.Add(hub.contributorRenudgeInterval()).UTC().Format(time.RFC3339))
	if !strings.HasPrefix(fc.PendingReworkBlocked, want) {
		t.Fatalf("block reason:\n got %q\nwant %q", fc.PendingReworkBlocked, want)
	}
}

// The requeue budget is bounded per head and spaced by fixRecoverInterval;
// a new head starts a fresh budget.
func TestFixRecoverBudget(t *testing.T) {
	hub, _ := covK2Hub(t)
	at := time.Now()
	for i := 0; i < fixRecoverMaxRequeues; i++ {
		if !hub.takeFixRecovery("alice", "org/r#1", "h1", at) {
			t.Fatalf("requeue %d refused", i+1)
		}
		if hub.takeFixRecovery("alice", "org/r#1", "h1", at.Add(time.Minute)) {
			t.Fatalf("requeue %d allowed inside the interval", i+2)
		}
		at = at.Add(fixRecoverInterval)
	}
	if hub.takeFixRecovery("alice", "org/r#1", "h1", at) {
		t.Fatal("requeue allowed past the budget")
	}
	if !hub.fixRecoveryExhausted("alice", "org/r#1", "h1") {
		t.Fatal("budget not reported exhausted")
	}
	if !hub.takeFixRecovery("alice", "org/r#1", "h2", at.Add(fixRecoverInterval)) {
		t.Fatal("a new head must get a fresh budget")
	}
}
