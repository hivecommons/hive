package dashboard

import (
	"context"
	"testing"
	"time"
)

// hivecommons/hive#22181: a fix completes, the hub refills the freed slot
// with the next queued fix, and the relay — now running that fix as its
// primary task — has a `ready` (sent after the completion) still in flight.
// That `ready` must not hand the busy relay an issue; an issue the relay
// refuses anyway is released once the refusal carries its generation; and
// the running fix's progress is checked against its own generation, never
// fenced by a separate primary issue's.
func TestFixRefillCrossingReadyDoesNotRevokePrimaryFix(t *testing.T) {
	hub, _ := covK2Hub(t)
	hub.fixAckGrace = time.Millisecond
	got := captureFixDispatch(hub)
	relay := fixConn(hub, "alice", &ContributorCapabilities{RelayCapabilities: []string{capFixPRInterrupt, capParallelSessions}, MaxParallelFixes: 1}, time.Now())
	server, client := wsPipe(t)
	relay.ws = server
	sess := &wsSession{h: hub, conn: server, contributor: relay}

	for i := 1; i <= 2; i++ {
		n := fixNudge("r", i, "build")
		n.Reason = "cause-" + string(rune('0'+i))
		hub.Nudge(context.Background(), n)
	}
	if len(*got) != 1 {
		t.Fatalf("dispatches = %d, want the first fix only", len(*got))
	}
	first := (*got)[0]

	// The first fix completes; the hub refills the slot immediately.
	sess.handleTaskComplete(WSMessage{Type: "task_complete", TaskID: first.TaskID, TaskGen: first.TaskGen})
	if len(*got) != 2 {
		t.Fatalf("dispatches = %d, want the refill", len(*got))
	}
	refill := (*got)[1]

	// The `ready` the relay sent after that completion arrives now. The relay
	// is running the refilled fix: answer fix_pr_in_flight, assign no issue.
	msg := hub.selectTask(relay)
	if msg == nil || msg.Type != "task_unavailable" || msg.Reason != taskUnavailableFixInFlight {
		t.Fatalf("crossing ready answered %+v, want task_unavailable %s", msg, taskUnavailableFixInFlight)
	}
	relay.mu.Lock()
	issueHeld := relay.currentTask != nil
	_, fixHeld := relay.fixTasks[refill.TaskID]
	relay.mu.Unlock()
	if issueHeld || !fixHeld {
		t.Fatalf("after crossing ready: issue held=%v fix held=%v, want no issue and the refilled fix", issueHeld, fixHeld)
	}

	// The guard is one-shot: the relay's next `ready` follows a report.
	relay.mu.Lock()
	unseen := relay.unseenPrimaryFix
	relay.mu.Unlock()
	if unseen != "" {
		t.Fatalf("unseenPrimaryFix = %q after the crossing ready, want cleared", unseen)
	}

	// Defence in depth: suppose an issue still reached the busy relay (the
	// pre-fix race). The hub books it as the primary task.
	const issueGen = 900001
	relay.mu.Lock()
	relay.currentTask = &WSTaskAssign{TaskID: "issue-22178", Kind: "issue", Repo: "org/r", Number: 22178}
	relay.currentTaskGen = issueGen
	relay.sawTaskGen = true
	relay.taskAssignedAt = time.Now()
	relay.mu.Unlock()

	// The fix's own progress — its id, its generation — is not fenced by
	// the issue's generation.
	sess.handleTaskProgress(WSMessage{Type: "task_progress", TaskID: refill.TaskID, TaskGen: refill.TaskGen})

	// A generation-less refusal stays fenced (the #2568 gate is kept)...
	sess.handleTaskFailed(WSMessage{Type: "task_failed", TaskID: "issue-22178", Reason: "Already has active task"})
	relay.mu.Lock()
	stillHeld := relay.currentTask != nil
	relay.mu.Unlock()
	if !stillHeld {
		t.Fatal("a generation-less refusal must stay fenced")
	}
	// ...and the refusal carrying the refused assignment's generation
	// releases the unwanted issue.
	sess.handleTaskFailed(WSMessage{Type: "task_failed", TaskID: "issue-22178", TaskGen: issueGen, Reason: "Already has active task"})
	relay.mu.Lock()
	released := relay.currentTask == nil
	_, fixHeld = relay.fixTasks[refill.TaskID]
	relay.mu.Unlock()
	if !released || !fixHeld {
		t.Fatalf("after generation-carrying refusal: issue released=%v fix held=%v", released, fixHeld)
	}

	// A fix progress with a generation that is not its own is still fenced,
	// and the revoked fix is settled: no phantom in-flight slot.
	relay.mu.Lock()
	relay.currentTask = &WSTaskAssign{TaskID: "issue-other", Kind: "issue", Repo: "org/r", Number: 3}
	relay.currentTaskGen = issueGen + 1
	relay.mu.Unlock()
	sess.handleTaskProgress(WSMessage{Type: "task_progress", TaskID: refill.TaskID, TaskGen: refill.TaskGen + 12345})

	revoked := revokedTaskIDs(readFixFrames(t, client, time.Second))
	if len(revoked) != 1 || revoked[0] != refill.TaskID {
		t.Fatalf("task_revoke frames for %v, want only the stale-generation report for %s", revoked, refill.TaskID)
	}
	relay.mu.Lock()
	_, fixHeld = relay.fixTasks[refill.TaskID]
	relay.mu.Unlock()
	if fixHeld {
		t.Fatal("a revoked fix must leave the connection")
	}
	if st := hub.FixQueueStatus("alice"); st.InFlight != 0 || st.Queued != 1 {
		t.Fatalf("after revoke: %+v, want the fix requeued and nothing in flight", st)
	}
}

// hivecommons/hive#22181 follow-up: on a parallel-capable relay one refill
// may dispatch several fixes. The relay runs the first as its primary and the
// rest beside it, so only the first may become the unseen primary fix.
// Otherwise the marker outlives the primary fix's completion and the relay's
// next `ready` is wrongly answered fix_pr_in_flight.
func TestFixMultiRefillMarksFirstFixAsPrimary(t *testing.T) {
	hub, srv := covK2Hub(t)
	srv.deps.Config.Contribute.MaxParallelFixes = 4
	hub.fixAckGrace = time.Millisecond
	got := captureFixDispatch(hub)
	relay := fixConn(hub, "alice", &ContributorCapabilities{RelayCapabilities: []string{capFixPRInterrupt, capParallelSessions}, MaxParallelFixes: 2}, time.Now())
	server, _ := wsPipe(t)
	relay.ws = server
	sess := &wsSession{h: hub, conn: server, contributor: relay}

	for i := 1; i <= 2; i++ {
		n := fixNudge("r", i, "build")
		n.Reason = "cause-" + string(rune('0'+i))
		hub.Nudge(context.Background(), n)
	}
	if len(*got) != 2 {
		t.Fatalf("dispatches = %d, want both fixes on a parallel-capable relay", len(*got))
	}
	first := (*got)[0]

	relay.mu.Lock()
	unseen := relay.unseenPrimaryFix
	relay.mu.Unlock()
	if unseen != first.TaskID {
		t.Fatalf("unseenPrimaryFix = %q, want the first fix %q (the relay's primary)", unseen, first.TaskID)
	}

	// The primary fix completes while the parallel fix still runs: the relay
	// is idle for primary work, so its next `ready` is not fix_pr_in_flight.
	sess.handleTaskComplete(WSMessage{Type: "task_complete", TaskID: first.TaskID, TaskGen: first.TaskGen})
	relay.mu.Lock()
	unseen = relay.unseenPrimaryFix
	relay.mu.Unlock()
	if unseen != "" {
		t.Fatalf("unseenPrimaryFix = %q after the primary fix completed, want cleared", unseen)
	}
	if msg := hub.selectTask(relay); msg != nil && msg.Reason == taskUnavailableFixInFlight {
		t.Fatalf("ready after the primary fix completed answered %+v, want no fix_pr_in_flight", msg)
	}
}

// hivecommons/hive#22181 follow-up: on a parallel-capable relay the primary
// fix completes while a parallel fix still runs. The refill takes the freed
// primary slot, so it must be marked even though another fix is held, and
// the relay's crossing `ready` must be answered fix_pr_in_flight.
func TestFixRefillBesideParallelFixMarksPrimary(t *testing.T) {
	// MaxParallelFixes 2 (capacity 3): a refill or nudge outside a task
	// boundary may keep Max−1 = 2 fixes in flight, the primary and one
	// beside it. A relay declaring 1 would hold only one.
	hub, srv := covK2Hub(t)
	srv.deps.Config.Contribute.MaxParallelFixes = 4
	hub.fixAckGrace = time.Millisecond
	got := captureFixDispatch(hub)
	relay := fixConn(hub, "alice", &ContributorCapabilities{RelayCapabilities: []string{capFixPRInterrupt, capParallelSessions}, MaxParallelFixes: 2}, time.Now())
	server, _ := wsPipe(t)
	relay.ws = server
	sess := &wsSession{h: hub, conn: server, contributor: relay}

	for i := 1; i <= 3; i++ {
		n := fixNudge("r", i, "build")
		n.Reason = "cause-" + string(rune('0'+i))
		hub.Nudge(context.Background(), n)
	}
	if len(*got) != 2 {
		t.Fatalf("dispatches = %d, want the primary and one parallel fix", len(*got))
	}
	primary, parallel := (*got)[0], (*got)[1]

	sess.handleTaskComplete(WSMessage{Type: "task_complete", TaskID: primary.TaskID, TaskGen: primary.TaskGen})
	if len(*got) != 3 {
		t.Fatalf("dispatches = %d, want the refill", len(*got))
	}
	refill := (*got)[2]

	relay.mu.Lock()
	unseen := relay.unseenPrimaryFix
	_, parallelHeld := relay.fixTasks[parallel.TaskID]
	relay.mu.Unlock()
	if !parallelHeld {
		t.Fatalf("parallel fix %s no longer held", parallel.TaskID)
	}
	if unseen != refill.TaskID {
		t.Fatalf("unseenPrimaryFix = %q, want the refill %q (the relay's new primary)", unseen, refill.TaskID)
	}
	msg := hub.selectTask(relay)
	if msg == nil || msg.Type != "task_unavailable" || msg.Reason != taskUnavailableFixInFlight {
		t.Fatalf("crossing ready answered %+v, want task_unavailable %s", msg, taskUnavailableFixInFlight)
	}
	relay.mu.Lock()
	issueHeld := relay.currentTask != nil
	relay.mu.Unlock()
	if issueHeld {
		t.Fatal("crossing ready booked an issue on a relay running the refilled fix")
	}
}

func TestFixGenerationAccepted(t *testing.T) {
	for _, tc := range []struct {
		client, fix uint64
		want        bool
	}{
		{0, 7, true},  // unversioned relay
		{7, 0, true},  // fix adopted on a new socket
		{7, 7, true},  // the fix's own generation
		{8, 7, false}, // someone else's
	} {
		if got := fixGenerationAccepted(tc.client, tc.fix); got != tc.want {
			t.Errorf("fixGenerationAccepted(%d, %d) = %v, want %v", tc.client, tc.fix, got, tc.want)
		}
	}
}
