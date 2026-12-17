package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
)

// hivecommons/hive#24607: the cleanup loop must release a fix dispatch lease
// that expired while its contributor lane was absent (offline, no live
// connection with fix-pr capability), so the PR returns to the global queue —
// offerable to another relay or the hive adoption lane — without waiting for
// any relay's task boundary to run releaseOrphanedFixes.
func TestFixQueueLeaseExpirySweptByCleanupLoop(t *testing.T) {
	hub, _ := covK2Hub(t)

	// A scheduler whose clock the test drives, so lease expiry is
	// deterministic (the hub's own scheduler reads the wall clock).
	at := time.Now()
	sched := fixqueue.New(fixqueue.Options{Now: func() time.Time { return at }})
	hub.fixQueueMu.Lock()
	hub.fixSched = sched
	hub.fixQueueMu.Unlock()

	item := fixqueue.Item{Repo: "org/r", Number: 7, HeadSHA: "abc", Title: "fix thing", OpenedAt: at.Add(-time.Hour)}
	sched.Enqueue("alice", item)
	d := sched.DispatchAtBoundary("any", fixqueue.Capacity{Parallel: true, Max: 2})
	if d == nil {
		t.Fatal("dispatch should not be nil")
	}
	if !sched.SetLease("", d.ID, "alice", "relay-1", fixqueue.DefaultLeaseTTL) {
		t.Fatal("SetLease failed")
	}

	// Before expiry the cleanup tick leaves the dispatch alone: a live lease
	// is only renewed by task_progress, never reclaimed.
	hub.tickLeaseLifecycle(at)
	if inFlight := sched.InFlight(""); len(inFlight) != 1 {
		t.Fatalf("active lease must not be released: %d in flight", len(inFlight))
	}
	if queued := sched.Queued(""); len(queued) != 0 {
		t.Fatalf("nothing should be queued before expiry: %v", queued)
	}

	// The contributor lane goes absent; the lease expires. No relay sends a
	// task boundary — only the cleanup tick runs.
	at = at.Add(fixqueue.DefaultLeaseTTL + time.Minute)
	hub.tickLeaseLifecycle(at)

	if inFlight := sched.InFlight(""); len(inFlight) != 0 {
		t.Fatalf("expired lease should have been released: %d still in flight", len(inFlight))
	}
	queued := sched.Queued("")
	if len(queued) != 1 || queued[0].Key() != item.Key() {
		t.Fatalf("expired dispatch should be requeued to the global queue: %+v", queued)
	}
	if queued[0].Attempts != 1 {
		t.Fatalf("requeued item should count the attempt: %+v", queued[0])
	}
}
