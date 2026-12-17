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

// hivecommons/hive#24787 (review): a live relay that runs a long fix without
// reporting progress keeps its dispatch when the cleanup loop sweeps expired
// leases — the lease is re-armed, not released, so the PRs are never offered
// to a second relay mid-run and the task_progress renewal path works again.
// Only once the holder's connection is gone does the sweep release the
// expired lease and requeue the PRs.
func TestFixQueueLeaseExpirySweepKeepsLiveHolderTask(t *testing.T) {
	hub, _ := covK2Hub(t)

	// A scheduler whose clock the test drives, so lease expiry is
	// deterministic (the hub's own scheduler reads the wall clock).
	at := time.Now()
	sched := fixqueue.New(fixqueue.Options{Now: func() time.Time { return at }})
	hub.fixQueueMu.Lock()
	hub.fixSched = sched
	hub.fixQueueMu.Unlock()

	relay := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), at)
	item := fixqueue.Item{Repo: "org/r", Number: 7, HeadSHA: "abc", Title: "fix thing", OpenedAt: at.Add(-time.Hour)}
	sched.Enqueue("alice", item)
	d := sched.DispatchAtBoundary("alice", fixqueue.Capacity{Parallel: true, Max: 2})
	if d == nil {
		t.Fatal("dispatch should not be nil")
	}
	// The connection holds the dispatched fix task, as sendFixTask records it.
	relay.mu.Lock()
	relay.fixTasks = map[string]*WSTaskAssign{d.ID: {TaskID: d.ID, Kind: taskKindFixPR, Repo: item.Repo, Number: item.Number, Title: item.Title}}
	relay.mu.Unlock()
	if !sched.SetLease("alice", d.ID, "alice", relay.connID, fixqueue.DefaultLeaseTTL) {
		t.Fatal("SetLease failed")
	}

	// The relay stays connected but goes quiet for longer than the lease
	// TTL. The sweep must re-arm the lease, not release the dispatch: the
	// fix is still running on a live relay.
	at = at.Add(fixqueue.DefaultLeaseTTL + time.Minute)
	hub.tickLeaseLifecycle(at)
	if inFlight := sched.InFlight(""); len(inFlight) != 1 {
		t.Fatalf("a live holder's expired lease must not release its dispatch: %d in flight", len(inFlight))
	}
	if queued := sched.Queued(""); len(queued) != 0 {
		t.Fatalf("a live holder's dispatch must not be requeued mid-run: %v", queued)
	}
	// The re-armed lease is active again, so the task_progress renewal path
	// (RenewLease only extends an active lease) keeps it alive.
	if !sched.RenewLease("alice", d.ID, fixqueue.DefaultLeaseTTL) {
		t.Fatal("re-armed lease must be renewable by task_progress")
	}

	// The holder's connection drops. The dispatch is held by nobody now, so
	// once the re-armed lease expires the sweep releases it and requeues the
	// PR to the global queue.
	hub.mu.Lock()
	delete(hub.connections, relay.connID)
	hub.mu.Unlock()
	at = at.Add(fixqueue.DefaultLeaseTTL + time.Minute)
	hub.tickLeaseLifecycle(at)
	if inFlight := sched.InFlight(""); len(inFlight) != 0 {
		t.Fatalf("expired lease with no live holder should have been released: %d still in flight", len(inFlight))
	}
	queued := sched.Queued("")
	if len(queued) != 1 || queued[0].Key() != item.Key() {
		t.Fatalf("dropped holder's dispatch should be requeued to the global queue: %+v", queued)
	}
}
