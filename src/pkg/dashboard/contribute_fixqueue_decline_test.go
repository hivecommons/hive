package dashboard

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
)

// hivecommons/hive#22629: a relay that declines a spawned fix-pr task (its
// out_of_contributor_scope check runs before fix-interrupt handling) sends
// task_declined with the fix's id and generation. The hub logged it as a
// non-preflight decline and ignored it, so the fix stayed booked in flight on
// the connection and in the scheduler until an unrelated stage change freed it.

// spawnedFixForDecline dispatches one spawned fix beside a running primary
// task on a parallel-capable relay and returns the relay and the fix's
// task_assign.
func spawnedFixForDecline(t *testing.T) (*ContributeWSHub, *ContributorConnection, WSMessage, *[]WSMessage, *[]time.Duration) {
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
	fix := (*got)[0]
	*got = nil
	return hub, c, fix, got, &waits
}

func fixOwned(hub *ContributeWSHub, user, key string) bool {
	hub.fixQueueMu.Lock()
	defer hub.fixQueueMu.Unlock()
	return hub.fixOwners[user][key]
}

func TestTaskDeclinedSpawnedFixReleasesSlot(t *testing.T) {
	hub, c, fix, dispatched, waits := spawnedFixForDecline(t)
	(&wsSession{h: hub, contributor: c}).handleTaskDeclined(WSMessage{
		Type: "task_declined", TaskID: fix.TaskID, TaskGen: fix.TaskGen,
		Reason: taskDeclinedOutOfScope,
	})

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
	// Out-of-scope work must not go straight back to the same relay.
	if q := hub.FixQueueItems("bob"); len(q) != 0 {
		t.Fatalf("declined fix requeued for the same contributor: %+v", q)
	}
	if len(*dispatched) != 0 {
		t.Fatalf("declined fix re-dispatched: %+v", *dispatched)
	}
	if len(*waits) != 0 {
		t.Fatalf("decline armed a retry: %v", *waits)
	}
	if fixOwned(hub, "bob", "org/r#7") {
		t.Fatal("declined fix still recorded as owned by the contributor")
	}
	if primary == nil || primary.TaskID != "issue-1" || primaryGen != 41 || token != "tok" {
		t.Fatalf("primary task disturbed: task=%+v gen=%d token=%q", primary, primaryGen, token)
	}
}

func TestTaskDeclinedSpawnedFixRefillsWithOtherQueuedFix(t *testing.T) {
	hub, c, fix, dispatched, _ := spawnedFixForDecline(t)
	// The relay has two spawn slots: #7 and one of #9/#11 fill them, and the
	// other waits behind them.
	for _, n := range []int{9, 11} {
		hub.fixQueue().Enqueue("bob", fixqueue.Item{Repo: "org/r", Number: n, Title: "red"})
		hub.rememberFixOwner("bob", "org/r#"+strconv.Itoa(n))
	}
	hub.dispatchFixes("bob", []*ContributorConnection{c}, false)
	st := hub.FixQueueStatus("bob")
	if st.InFlight != st.Slots || st.Queued != 1 {
		t.Fatalf("setup: %+v, want every slot in flight and 1 queued", st)
	}
	waiting := hub.FixQueueItems("bob")
	if len(waiting) != 1 {
		t.Fatalf("setup queue = %+v, want one waiting fix", waiting)
	}
	*dispatched = nil

	(&wsSession{h: hub, contributor: c}).handleTaskDeclined(WSMessage{
		Type: "task_declined", TaskID: fix.TaskID, TaskGen: fix.TaskGen, Reason: taskDeclinedOutOfScope,
	})
	if len(*dispatched) != 1 || (*dispatched)[0].Number != waiting[0].Number {
		t.Fatalf("refill = %+v, want the queued #%d", *dispatched, waiting[0].Number)
	}
	if after := hub.FixQueueStatus("bob"); after.InFlight != st.Slots || after.Queued != 0 {
		t.Fatalf("after refill: %+v, want every slot in flight and none queued", after)
	}
}

func TestTaskDeclinedStaleOrUnknownFixReleasesNothing(t *testing.T) {
	hub, c, fix, dispatched, waits := spawnedFixForDecline(t)
	sess := &wsSession{h: hub, contributor: c}
	for _, msg := range []WSMessage{
		{Type: "task_declined", TaskID: fix.TaskID, TaskGen: fix.TaskGen + 1, Reason: taskDeclinedOutOfScope},
		{Type: "task_declined", TaskID: fix.TaskID, TaskGen: 0, Reason: taskDeclinedOutOfScope},
		{Type: "task_declined", TaskID: "fix-unknown", TaskGen: fix.TaskGen, Reason: taskDeclinedOutOfScope},
		{Type: "task_declined", TaskID: "", TaskGen: fix.TaskGen, Reason: taskDeclinedOutOfScope},
	} {
		sess.handleTaskDeclined(msg)
	}

	c.mu.Lock()
	_, held := c.fixTasks[fix.TaskID]
	gen := c.fixTaskGens[fix.TaskID]
	primary, primaryGen, token := c.currentTask, c.currentTaskGen, c.pendingToken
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
	if len(*dispatched) != 0 || len(*waits) != 0 {
		t.Fatalf("stale decline dispatched %+v / armed %v", *dispatched, *waits)
	}
	if !fixOwned(hub, "bob", "org/r#7") {
		t.Fatal("stale decline forgot the fix owner")
	}
	if primary == nil || primary.TaskID != "issue-1" || primaryGen != 41 || token != "tok" {
		t.Fatalf("primary task disturbed: task=%+v gen=%d token=%q", primary, primaryGen, token)
	}
}

// The primary-task quota preflight decline still settles the primary task and
// leaves the spawned fix booked.
func TestTaskDeclinedPrimaryPreflightLeavesFixBooked(t *testing.T) {
	hub, c, fix, _, _ := spawnedFixForDecline(t)
	(&wsSession{h: hub, contributor: c}).handleTaskDeclined(WSMessage{
		Type: "task_declined", TaskID: "issue-1", TaskGen: 41, Reason: "quota_preflight",
	})

	c.mu.Lock()
	primary := c.currentTask
	_, held := c.fixTasks[fix.TaskID]
	c.mu.Unlock()
	if primary != nil {
		t.Fatalf("preflight decline left the primary task: %+v", primary)
	}
	if !held {
		t.Fatal("primary preflight decline released the spawned fix")
	}
	if st := hub.FixQueueStatus("bob"); st.InFlight != 1 {
		t.Fatalf("primary preflight decline freed the fix slot: %+v", st)
	}
}
