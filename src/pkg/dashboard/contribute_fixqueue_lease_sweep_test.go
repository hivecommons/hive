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
	// A live relay for the holder: the sweep now reads presence, so an active
	// lease only reads as work in progress while its holder is actually there,
	// and only while that relay lane owns the dispatch.
	alice := fixConn(hub, "alice", nil, at)

	item := fixqueue.Item{Repo: "org/r", Number: 7, HeadSHA: "abc", Title: "fix thing", OpenedAt: at.Add(-time.Hour)}
	sched.Enqueue("alice", item)
	d := sched.DispatchAtBoundary("any", fixqueue.Capacity{Parallel: true, Max: 2})
	if d == nil {
		t.Fatal("dispatch should not be nil")
	}
	if !sched.SetLease("", d.ID, "alice", alice.connID, fixqueue.DefaultLeaseTTL) {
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
		t.Fatalf("expired lease should have been released: %d in flight", len(inFlight))
	}
	queued := sched.Queued("")
	if len(queued) != 1 || queued[0].Key() != item.Key() {
		t.Fatalf("expired dispatch should be requeued to the global queue: %+v", queued)
	}
	if queued[0].Attempts != 1 {
		t.Fatalf("requeued item should count the attempt: %+v", queued[0])
	}
}

// hivecommons/hive#24852: a live relay that holds a fix dispatch but has
// reported no task_progress since the lease was armed loses it when the
// lease expires. A live connection alone is not proof of life: before this,
// every expiry re-armed the lease, so a quiet relay held its rework (and,
// with every relay's in-flight fixes counting against every other relay's
// slots, every other relay's slot too) until its socket dropped. The sweep
// now revokes the task on that connection (task_revoke) and releases the
// dispatch the way a dropped socket does — reason relay-never-reported, no
// attempt counted — so the PR is requeued.
func TestFixQueueLeaseExpirySweepRevokesQuietLiveHolder(t *testing.T) {
	hub, _ := covK2Hub(t)

	at := time.Now()
	sched := fixqueue.New(fixqueue.Options{Now: func() time.Time { return at }})
	hub.fixQueueMu.Lock()
	hub.fixSched = sched
	hub.fixQueueMu.Unlock()

	relay := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), at)
	server, client := wsPipe(t)
	relay.ws = server
	sched.Enqueue("alice", fixqueue.Item{
		Repo: "org/r", Number: 7, HeadSHA: "abc", Title: "fix thing", OpenedAt: at.Add(-time.Hour),
		Cause: fixqueue.Cause{Signature: "check-failing:build", Check: "build"},
	})
	task := hub.selectFixTask(relay)
	if task == nil || task.Kind != taskKindFixPR || task.TaskID == "" {
		t.Fatalf("selectFixTask = %+v, want a fix-pr task", task)
	}

	// The relay stays connected but never reports task_progress. The lease
	// expires with no progress since it was armed.
	at = at.Add(fixqueue.DefaultLeaseTTL + time.Minute)
	hub.tickLeaseLifecycle(at)

	// The dispatch is revoked, not re-armed: nothing is in flight and the PR
	// is back in the global queue without counting an attempt.
	if inFlight := sched.InFlight(""); len(inFlight) != 0 {
		t.Fatalf("a quiet holder's expired lease must not be re-armed: %d in flight", len(inFlight))
	}
	queued := sched.Queued("")
	if len(queued) != 1 || queued[0].Number != 7 {
		t.Fatalf("the quiet holder's dispatch should be requeued to the global queue: %+v", queued)
	}
	if queued[0].Attempts != 0 {
		t.Fatalf("a revoked quiet holder must not count an attempt, like a dropped socket: %+v", queued[0])
	}
	if sched.RenewLease("alice", task.TaskID, fixqueue.DefaultLeaseTTL) {
		t.Fatal("a revoked dispatch must not be renewable")
	}

	// The connection no longer holds the fix task, and the relay was told
	// to stop through a task_revoke naming it.
	relay.mu.Lock()
	_, held := relay.fixTasks[task.TaskID]
	relay.mu.Unlock()
	if held {
		t.Fatalf("the revoked fix task %s must leave the quiet holder's connection", task.TaskID)
	}
	if revoked := revokedTaskIDs(readFixFrames(t, client, time.Second)); len(revoked) != 1 || revoked[0] != task.TaskID {
		t.Fatalf("task_revoke frames for %v, want exactly [%s]", revoked, task.TaskID)
	}
}

// hivecommons/hive#24787 (review) + hivecommons/hive#24852: a live relay that
// keeps reporting task_progress on its fix keeps the dispatch when the
// cleanup loop sweeps the expired lease — the lease is re-armed, not
// released, so the PRs are never offered to a second relay mid-run and the
// task_progress renewal path works again. Only once the holder's connection
// is gone does the sweep release the expired lease and requeue the PRs.
func TestFixQueueLeaseExpirySweepKeepsLiveHolderTask(t *testing.T) {
	hub, _ := covK2Hub(t)

	at := time.Now()
	sched := fixqueue.New(fixqueue.Options{Now: func() time.Time { return at }})
	hub.fixQueueMu.Lock()
	hub.fixSched = sched
	hub.fixQueueMu.Unlock()

	relay := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), at)
	server, client := wsPipe(t)
	relay.ws = server
	sess := &wsSession{h: hub, conn: server, contributor: relay}
	sched.Enqueue("alice", fixqueue.Item{
		Repo: "org/r", Number: 7, HeadSHA: "abc", Title: "fix thing", OpenedAt: at.Add(-time.Hour),
		Cause: fixqueue.Cause{Signature: "check-failing:build", Check: "build"},
	})
	task := hub.selectFixTask(relay)
	if task == nil || task.Kind != taskKindFixPR || task.TaskID == "" {
		t.Fatalf("selectFixTask = %+v, want a fix-pr task", task)
	}

	// The relay reports task_progress inside the lease window (a fix handed
	// out at a task boundary runs as the primary task and reports under the
	// fix's own id). That renews the lease...
	at = at.Add(5 * time.Minute)
	sess.handleTaskProgress(WSMessage{Type: "task_progress", TaskID: task.TaskID, TaskGen: task.TaskGen, Repo: task.Repo, Number: task.Number})
	if inFlight := sched.InFlight(""); len(inFlight) != 1 || !inFlight[0].Lease.IsActive(at) {
		t.Fatalf("task_progress must renew the fix lease: %+v", inFlight)
	}

	// ...then the relay goes quiet past the renewed expiry. The sweep must
	// re-arm the lease — progress was seen since the previous arm — not
	// release the dispatch: the fix is still running on a live relay.
	at = at.Add(fixqueue.DefaultLeaseTTL + time.Minute)
	// The relay is still there: its websocket heartbeat keeps ponging while
	// it reports progress. Presence (the source the sweep now reads) is fresh
	// at the sweep instant.
	relay.mu.Lock()
	relay.lastPong = at
	relay.mu.Unlock()
	hub.tickLeaseLifecycle(at)
	if inFlight := sched.InFlight(""); len(inFlight) != 1 {
		t.Fatalf("a reporting holder's expired lease must be re-armed, not released: %d in flight", len(inFlight))
	}
	if queued := sched.Queued(""); len(queued) != 0 {
		t.Fatalf("a reporting holder's dispatch must not be requeued mid-run: %v", queued)
	}
	// The re-armed lease is active again, so the task_progress renewal path
	// (RenewLease only extends an active lease) keeps it alive.
	if !sched.RenewLease("alice", task.TaskID, fixqueue.DefaultLeaseTTL) {
		t.Fatal("re-armed lease must be renewable by task_progress")
	}
	// A reporting holder is never told to stop.
	if revoked := revokedTaskIDs(readFixFrames(t, client, time.Second)); len(revoked) != 0 {
		t.Fatalf("task_revoke frames for %v, want none for a reporting holder", revoked)
	}

	// The holder's connection drops. The dispatch is held by nobody now, so
	// once the re-armed lease expires the sweep releases it and requeues
	// the PR to the global queue.
	hub.mu.Lock()
	delete(hub.connections, relay.connID)
	hub.mu.Unlock()
	at = at.Add(fixqueue.DefaultLeaseTTL + time.Minute)
	hub.tickLeaseLifecycle(at)
	if inFlight := sched.InFlight(""); len(inFlight) != 0 {
		t.Fatalf("expired lease with no live holder should have been released: %d still in flight", len(inFlight))
	}
	queued := sched.Queued("")
	if len(queued) != 1 || queued[0].Number != 7 {
		t.Fatalf("dropped holder's dispatch should be requeued to the global queue: %+v", queued)
	}
}

// hivecommons/hive#24852: the PR a revoked quiet holder returned is offered
// to a different idle relay on its next `ready`, instead of waiting for the
// quiet holder's socket to drop.
func TestFixQueueLeaseRevokedFromQuietHolderOfferedToNextRelay(t *testing.T) {
	hub, _ := covK2Hub(t)

	at := time.Now()
	sched := fixqueue.New(fixqueue.Options{Now: func() time.Time { return at }})
	hub.fixQueueMu.Lock()
	hub.fixSched = sched
	hub.fixQueueMu.Unlock()

	relay := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), at)
	sched.Enqueue("alice", fixqueue.Item{
		Repo: "org/r", Number: 7, HeadSHA: "abc", Title: "fix thing", OpenedAt: at.Add(-time.Hour),
		Cause: fixqueue.Cause{Signature: "check-failing:build", Check: "build"},
	})
	task := hub.selectFixTask(relay)
	if task == nil || task.Kind != taskKindFixPR || task.TaskID == "" {
		t.Fatalf("selectFixTask = %+v, want a fix-pr task", task)
	}

	// The holder goes quiet; the sweep revokes and requeues the PR.
	at = at.Add(fixqueue.DefaultLeaseTTL + time.Minute)
	hub.tickLeaseLifecycle(at)
	if queued := sched.Queued(""); len(queued) != 1 {
		t.Fatalf("the quiet holder's dispatch should be requeued: %+v", queued)
	}

	// A different idle relay goes ready: it is offered the requeued PR.
	bob := fixConn(hub, "bob", fixCaps(capFixPRInterrupt), at)
	msg := hub.selectFixTask(bob)
	if msg == nil || msg.Kind != taskKindFixPR || len(msg.FixPRs) != 1 || msg.FixPRs[0].Number != 7 {
		t.Fatalf("the next ready relay should be offered the requeued fix: %+v", msg)
	}
	if msg.TaskID == task.TaskID {
		t.Fatalf("the requeued fix must be re-dispatched under a new id, got %s", msg.TaskID)
	}
	bob.mu.Lock()
	_, held := bob.fixTasks[msg.TaskID]
	bob.mu.Unlock()
	if !held {
		t.Fatalf("the requeued fix must be tracked on the ready relay's connection: %s", msg.TaskID)
	}
}
