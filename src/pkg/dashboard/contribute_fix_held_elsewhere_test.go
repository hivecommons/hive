package dashboard

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
)

// fixThatLeft072 is alice's first relay still holding the fix for org/r#5 after
// the pull request left stage 072, with a second relay of alice's connected and
// idle.
func fixThatLeft072(t *testing.T) (*ContributeWSHub, *ContributorConnection, *ContributorConnection, *[]WSMessage) {
	t.Helper()
	hub, _ := covK2Hub(t)
	got := captureFixDispatch(hub)
	first := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now().Add(-2*time.Second))
	hub.Nudge(context.Background(), fixNudge("r", 5, "build"))
	if len(*got) != 1 {
		t.Fatalf("setup: %d fix tasks handed out, want 1", len(*got))
	}
	// The first relay pushes, so the stage pass moves the PR out of 072.
	hub.Resolve(context.Background(), "org", "r", 5)
	second := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	return hub, first, second, got
}

// nudgeNewHead puts org/r#5 back in stage 072 on the head the push made.
func nudgeNewHead(hub *ContributeWSHub) {
	n := fixNudge("r", 5, "lint")
	n.HeadSHA = "def456"
	hub.Nudge(context.Background(), n)
}

// Observed 2026-12-29 on hivecommons/hive#27893 (hive v6): one relay was handed
// the pull request while another was still working it.
func TestFixIsNotHandedToASecondRelayWhileTheFirstStillHoldsIt(t *testing.T) {
	hub, first, second, got := fixThatLeft072(t)
	task := (*got)[0].TaskID
	nudgeNewHead(hub)
	if len(*got) != 1 {
		t.Fatalf("the pull request was handed to a second relay while the first still holds it: %d fix tasks handed out", len(*got))
	}
	// The first relay reports, and the pull request goes out again.
	if !hub.completeFixTask(first, task, "") {
		t.Fatal("completeFixTask should settle the first relay's fix")
	}
	hub.dispatchFixes([]*ContributorConnection{second}, true)
	if n := len(hub.fixQueue().InFlight("")); n != 1 {
		t.Fatalf("after the first relay reported: %d fix tasks in flight, want 1", n)
	}
}

// A relay that has stopped answering pings does not keep the pull request.
func TestFixHeldByADisconnectedRelayGoesOut(t *testing.T) {
	hub, first, _, got := fixThatLeft072(t)
	first.mu.Lock()
	first.lastPong = time.Now().Add(-2 * hub.presenceWindow())
	first.mu.Unlock()
	nudgeNewHead(hub)
	if len(*got) != 2 {
		t.Fatalf("with the holder gone quiet: %d fix tasks handed out, want 2", len(*got))
	}
}

// The hold keeps the pull request from other relays, not from its holder.
func TestFixHoldDoesNotApplyToTheHolder(t *testing.T) {
	hub, first, second, got := fixThatLeft072(t)
	pr := first.fixTasks[(*got)[0].TaskID].FixPRs[0]
	it := fixqueue.Item{Repo: pr.Repo, Number: pr.Number}
	for _, tc := range []struct {
		name   string
		target *ContributorConnection
		want   bool
	}{{"holder", first, true}, {"other relay", second, false}} {
		takeable := hub.withoutFixesHeldElsewhere(tc.target, map[string]fixTake{it.Key(): fixTakeOwn}, []fixqueue.Item{it}, time.Now())
		if _, ok := takeable[it.Key()]; ok != tc.want {
			t.Errorf("%s: takeable = %v, want %v", tc.name, ok, tc.want)
		}
	}
}

// A relay that never reports does not keep the pull request for good.
func TestFixHeldByAQuietRelayGoesOutAfterAnHour(t *testing.T) {
	hub, first, _, got := fixThatLeft072(t)
	first.mu.Lock()
	first.fixTasksAt[(*got)[0].TaskID] = time.Now().Add(-2 * time.Hour)
	first.mu.Unlock()
	nudgeNewHead(hub)
	if len(*got) != 2 {
		t.Fatalf("after an hour: %d fix tasks handed out, want 2", len(*got))
	}
}

// Observed 2026-12-29 on hivecommons/hive#27826 (hive v6): a scanner worker was
// given the pull request through the role-work lane while a relay still worked it
// (hivecommons/hive#28028).
func TestLaneClaimIsRefusedWhileARelayStillHoldsTheFix(t *testing.T) {
	s, hub := oneFixerTestServer(t)
	c := fixConn(hub, oneFixerRelay, fixCaps(capFixPRInterrupt), time.Now())
	oneFixerEnqueue(t, hub, oneFixerPR)
	msg := hub.dispatchFixes([]*ContributorConnection{c}, false)
	if msg == nil {
		t.Fatal("setup: the relay was given no fix task")
	}
	// The pull request leaves stage 072. The relay is not told.
	hub.fixQueue().RemoveFor("", oneFixerRepo, oneFixerPR, fixRemoveLeftStage072)

	relay := oneFixerRelay + "#" + c.connID
	code, body := oneFixerLaneClaim(t, s, oneFixerWorker, oneFixerPR)
	if code != http.StatusConflict || body["status"] != "held" {
		t.Fatalf("a lane worker was given the pull request while a relay still holds its fix task: status = %v", body["status"])
	}
	if body["held_by"] != relay {
		t.Fatalf("held_by = %v, want %q", body["held_by"], relay)
	}
	rows := []clankerRoleWorkItem{{Repo: oneFixerRepo, Number: oneFixerPR}}
	s.markFixQueueHolders(rows)
	if rows[0].ClaimedBy != relay {
		t.Fatalf("the lane row names %q, want the relay %q", rows[0].ClaimedBy, relay)
	}

	// The relay reports, and the lane may have the pull request.
	c.mu.Lock()
	c.dropFixTaskLocked(msg.TaskID)
	c.mu.Unlock()
	if code, body := oneFixerLaneClaim(t, s, oneFixerWorker, oneFixerPR); code != http.StatusOK || body["status"] != "claimed" {
		t.Fatalf("after the relay reported: lane claim = %d %v, want claimed", code, body)
	}
}
