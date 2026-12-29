package dashboard

import (
	"context"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// runningFix is a hub with a fix task handed to alice.
func runningFix(t *testing.T) (*ContributeWSHub, *ContributorConnection, WSMessage) {
	t.Helper()
	hub, _ := covK2Hub(t)
	hub.fixAckGrace = time.Millisecond
	fixPRStates(hub, nil)
	got := captureFixDispatch(hub)
	relay := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	hub.Nudge(context.Background(), fixNudge("hive", 21833, "build"))
	if len(*got) != 1 {
		t.Fatalf("setup: dispatches = %d, want 1", len(*got))
	}
	return hub, relay, (*got)[0]
}

// reportFix has a relay that just connected to hub report progress on task,
// and returns the relay's connection and whether the hub revoked the task.
func reportFix(t *testing.T, hub *ContributeWSHub, user string, task WSMessage) (*ContributorConnection, bool) {
	t.Helper()
	server, client := wsPipe(t)
	relay := fixConn(hub, user, fixCaps(capFixPRInterrupt, capFixLentPush), time.Now().Add(time.Second))
	relay.ws = server
	sess := &wsSession{h: hub, conn: server, contributor: relay}
	sess.handleTaskProgress(WSMessage{Type: "task_progress", TaskID: task.TaskID, Repo: task.Repo, Number: task.Number})
	for _, f := range readFrames(t, client, time.Second) {
		if f["type"] == "task_revoke" {
			return relay, true
		}
	}
	return relay, false
}

// A fix task runs on while the hive restarts, and its relay reports progress
// to the new hub. Observed 2026-12-28 on hivecommons/hive#27746 (hive v6): the
// new hub revoked the task 14 minutes in, and another worker got the same head.
func TestRunningFixTaskSurvivesAHubRestart(t *testing.T) {
	_, _, task := runningFix(t)
	next := restartedHub(t)
	relay, revoked := reportFix(t, next, "alice", task)
	if revoked {
		t.Fatal("the new hub revoked a fix task that was running when the hive restarted")
	}
	if !next.fixTaskOnConnection(relay, task.TaskID) {
		t.Fatal("the new hub did not give the fix task back to its relay")
	}
	if !next.completeFixTask(relay, task.TaskID, "") {
		t.Fatal("the new hub did not settle the fix task its relay finished")
	}
	if st := next.FixQueueStatus("alice"); st.InFlight != 0 || st.Queued != 0 {
		t.Fatalf("the finished fix task is still booked: %+v", st)
	}
}

// The push key the hive lent for the task was bookkept in memory only, so the
// new hub lends a new one.
func TestRunningLentFixTaskGetsANewPushKeyAfterARestart(t *testing.T) {
	lp := newLentPushHub(t, config.FixLentPushAlways)
	lp.enqueue()
	msg := lp.hub.selectFixTask(lp.reader)
	if msg == nil {
		t.Fatal("setup: no fix task handed out")
	}
	lp.hub.deliverFixPushKey(lp.reader, msg.TaskID)

	next := restartedHub(t)
	next.fixPushMintHook = func(string, string) (string, error) { return "ghs_after_restart", nil }
	next.fixPushRevokeHook = func(string) error { return nil }
	sent := captureFixDispatch(next)
	if _, revoked := reportFix(t, next, "reader", *msg); revoked {
		t.Fatal("the new hub revoked a lent fix task that was running when the hive restarted")
	}
	if !next.fixTaskLent(msg.TaskID) {
		t.Fatal("the new hub forgot that the task was lent a push key")
	}
	if len(*sent) != 1 || (*sent)[0].Type != "fix_push_credential" || (*sent)[0].TaskID != msg.TaskID {
		t.Fatalf("frames = %d, want one new push key for the task", len(*sent))
	}
}

// Between the restart and the old relay's first report, the PR is neither
// handed to another relay nor requeued, and its requeue budget is not spent.
func TestRunningFixTaskIsKeptForItsRelayAfterARestart(t *testing.T) {
	_, _, task := runningFix(t)
	next := restartedHub(t)
	fixPRStates(next, nil)
	next.prOpenFn = func(string, int) (bool, bool) { return true, true }
	got := captureFixDispatch(next)
	key := stagelabels.Key("org/hive", 21833)
	next.stageStore = stagelabels.NewStore("", nil)
	noteRework(next.stageStore, "org/hive", 21833, stagelabels.ReturnedToContributor, "alice")
	next.stageStore.MarkNudged(key, "abc123", 1, true, time.Now())

	other := fixConn(next, "alice", fixCaps(capFixPRInterrupt), time.Now())
	other.session = "other"
	if msg := next.selectFixTask(other); msg != nil && msg.Kind == taskKindFixPR {
		t.Fatal("a relay that asked first was handed the PR of a running fix task")
	}
	if rec, _ := next.stageStore.Get(key); rec.ReworkRequeue.Count != 0 {
		t.Fatalf("requeue budget spent on a running fix task: %+v", rec.ReworkRequeue)
	}
	next.Nudge(context.Background(), fixNudge("hive", 21833, "build"))
	if len(*got) != 0 {
		t.Fatal("a nudge handed the PR of a running fix task to another relay")
	}
	if _, revoked := reportFix(t, next, "alice", task); revoked {
		t.Fatal("the relay that was working on the PR lost its fix task")
	}
}

// A relay that never comes back holds its PR only for leaseHandoverWindow.
func TestRecordedFixPRIsOfferedAgainAfterTheHandover(t *testing.T) {
	runningFix(t)
	next := restartedHub(t)
	fixPRStates(next, nil)
	next.leaseMu.Lock()
	next.leasesLoadedAt = time.Now().Add(-leaseHandoverWindow)
	next.leaseMu.Unlock()
	got := captureFixDispatch(next)
	fixConn(next, "alice", fixCaps(capFixPRInterrupt), time.Now())
	next.Nudge(context.Background(), fixNudge("hive", 21833, "build"))
	if len(*got) != 1 {
		t.Fatalf("dispatches after the handover window = %d, want 1", len(*got))
	}
}

// Only the contributor the task was handed to gets it back.
func TestFixTaskOfAnotherContributorIsNotRestored(t *testing.T) {
	_, _, task := runningFix(t)
	next := restartedHub(t)
	if _, revoked := reportFix(t, next, "bob", task); !revoked {
		t.Fatal("the new hub gave alice's fix task to bob")
	}
}

// A task this hub settled does not come back, on this hub or on the next.
func TestFinishedFixTaskIsNotRestored(t *testing.T) {
	hub, relay, task := runningFix(t)
	if !hub.completeFixTask(relay, task.TaskID, "") {
		t.Fatal("setup: the completion was not settled")
	}
	if _, revoked := reportFix(t, hub, "alice", task); !revoked {
		t.Fatal("a finished fix task came back on the hub that settled it")
	}
	hub.releaseOrphanedFixes(hub.fixQueue(), time.Now())
	if _, revoked := reportFix(t, restartedHub(t), "alice", task); !revoked {
		t.Fatal("a finished fix task came back after a restart")
	}
}
