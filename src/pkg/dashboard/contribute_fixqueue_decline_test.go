package dashboard

import (
	"context"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
)

// hivecommons/hive#22629: a relay that declines a spawned fix-pr task sends
// task_declined with the fix's id and generation. The hub used to log it as a
// non-preflight decline and ignore it, so the fix stayed booked in flight on
// the connection and in the scheduler with nothing running it.

// spawnedFixForDecline dispatches one spawned fix beside a running primary
// task on a parallel-capable relay and returns the relay and the fix's
// task_assign.
func spawnedFixForDecline(t *testing.T) (*ContributeWSHub, *ContributorConnection, WSMessage, *[]time.Duration) {
	t.Helper()
	hub, srv := covK2Hub(t)
	srv.deps.Config.Contribute.MaxParallelFixes = 4
	hub.fixSched = fixqueue.New(fixqueue.Options{Now: time.Now})
	hub.fixPRStateHook = func(context.Context, string, int) (fixPRState, string, error) {
		return fixPRStateOpen, "", nil
	}
	var waits []time.Duration
	hub.fixRetryAfter = func(d time.Duration, _ func()) { waits = append(waits, d) }
	c := fixConn(hub, "bob", &ContributorCapabilities{RelayCapabilities: []string{capFixPRInterrupt, capParallelSessions}, MaxParallelFixes: 2}, time.Now())
	c.currentTask = &WSTaskAssign{TaskID: "issue-1", Kind: "issue", Repo: "org/r", Number: 1}
	c.currentTaskGen = 41
	c.pendingToken = "tok"
	got := captureFixDispatch(hub)
	hub.fixQueue().Enqueue("bob", fixqueue.Item{Repo: "org/r", Number: 7, Title: "red"})
	hub.rememberFixOwner("bob", "org/r#7")
	hub.dispatchFixes("bob", []*ContributorConnection{c}, false)
	if len(*got) != 1 || (*got)[0].Mode != string(fixqueue.ModeSpawn) || (*got)[0].TaskGen == 0 {
		t.Fatalf("dispatches = %+v, want one spawned fix with a generation", *got)
	}
	return hub, c, (*got)[0], &waits
}

func TestTaskDeclinedSpawnedFixReleasesSlot(t *testing.T) {
	hub, c, fix, waits := spawnedFixForDecline(t)
	(&wsSession{h: hub, contributor: c}).handleTaskDeclined(WSMessage{Type: "task_declined", TaskID: fix.TaskID, TaskGen: fix.TaskGen, Reason: "out_of_contributor_scope\n<!-- x -->"})

	c.mu.Lock()
	_, held := c.fixTasks[fix.TaskID]
	_, gen := c.fixTaskGens[fix.TaskID]
	_, at := c.fixTasksAt[fix.TaskID]
	primary, primaryGen, token := c.currentTask, c.currentTaskGen, c.pendingToken
	c.mu.Unlock()
	if held || gen || at {
		t.Fatalf("declined fix still booked on the connection: held=%v gen=%v at=%v", held, gen, at)
	}
	if st := hub.FixQueueStatus("bob"); st.InFlight != 0 {
		t.Fatalf("declined fix still in flight in the scheduler: %+v", st)
	}
	q := hub.FixQueueItems("bob")
	if len(q) != 1 || q[0].Number != 7 || q[0].Attempts != 0 || !q[0].NotBefore.After(time.Now()) {
		t.Fatalf("queued = %+v, want the fix back with no attempt and a backoff", q)
	}
	if len(*waits) != 1 || (*waits)[0] != fixTaskRetryBackoff {
		t.Fatalf("retry armed = %v, want one after %s", *waits, fixTaskRetryBackoff)
	}
	if primary == nil || primary.TaskID != "issue-1" || primaryGen != 41 || token != "tok" {
		t.Fatalf("primary task disturbed: task=%+v gen=%d token=%q", primary, primaryGen, token)
	}
}

func TestTaskDeclinedStaleOrUnknownFixReleasesNothing(t *testing.T) {
	hub, c, fix, waits := spawnedFixForDecline(t)
	sess := &wsSession{h: hub, contributor: c}
	for _, msg := range []WSMessage{
		{Type: "task_declined", TaskID: fix.TaskID, TaskGen: fix.TaskGen + 1, Reason: "quota_preflight"},
		{Type: "task_declined", TaskID: fix.TaskID, TaskGen: 0, Reason: "quota_preflight"},
		{Type: "task_declined", TaskID: "fix-unknown", TaskGen: fix.TaskGen, Reason: "quota_preflight"},
	} {
		sess.handleTaskDeclined(msg)
	}

	c.mu.Lock()
	_, held := c.fixTasks[fix.TaskID]
	gen := c.fixTaskGens[fix.TaskID]
	primary, primaryGen := c.currentTask, c.currentTaskGen
	c.mu.Unlock()
	if !held || gen != fix.TaskGen {
		t.Fatalf("stale decline released the fix: held=%v gen=%d", held, gen)
	}
	if st := hub.FixQueueStatus("bob"); st.InFlight != 1 {
		t.Fatalf("stale decline freed the scheduler slot: %+v", st)
	}
	if q := hub.FixQueueItems("bob"); len(q) != 0 {
		t.Fatalf("stale decline requeued the fix: %+v", q)
	}
	if len(*waits) != 0 {
		t.Fatalf("stale decline armed a retry: %v", *waits)
	}
	if primary == nil || primary.TaskID != "issue-1" || primaryGen != 41 {
		t.Fatalf("primary task disturbed: task=%+v gen=%d", primary, primaryGen)
	}
}
