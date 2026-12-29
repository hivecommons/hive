package dashboard

import (
	"fmt"
	"testing"

	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Several relays ask for work at the same moment and all see the same rework
// row before any of them has queued it. One queues it. The others find it
// queued: no worker had a turn through them, so they book none. Observed
// 2026-12-29 on hivecommons/hive#27826 (hive v6): one worker got the pull
// request, all five turns of the loop guard were gone in the same second, and
// the red pull request was offered to nobody again.
func TestLaneReworkQueuedByAnotherRelayIsNotAWorkerTurn(t *testing.T) {
	s, hub := laneReworkTestServer(t, nil)
	// The fixture's other rows stay out of this test.
	s.deps.Config.Hub.ContributeQueueHold = []string{
		"hivecommons/hive#25460", "hivecommons/hive#25500", "hivecommons/hive#25600",
		fmt.Sprintf("%s#%d", oneFixerRepo, oneFixerOther),
	}
	simpleMode(s, true)
	fixPRStates(hub, nil)

	// The push-access read runs after the relay looked at the queue and before
	// it books its turn. The other relay books and queues the row in between.
	raced := false
	hub.fixPushAccessHook = func(_, repo string, number int) fixAccess {
		if number == oneFixerPR && !raced {
			raced = true
			if why := hub.takeLaneReworkHandout(stagelabels.Key(repo, number), "aaa", laneReworkLate); why != "" {
				t.Errorf("setup: the other relay could not book its turn: %s", why)
			}
			if !hub.fixQueue().Enqueue("", fixqueue.Item{Repo: repo, Number: number, HeadSHA: "aaa"}) {
				t.Error("setup: the other relay could not queue the row")
			}
		}
		return fixAccessAllowed
	}

	if msg, _ := hub.selectLaneReworkTask(laneReworkScanner(hub, laneReworkAuthor), laneReworkLate); msg != nil {
		t.Fatalf("handed #%d although another relay had queued it", msg.Number)
	}
	if !raced {
		t.Fatal("setup: the row was never looked at")
	}
	if got := laneReworkRecord(t, s, oneFixerPR).ReworkRequeue.Count; got != 1 {
		t.Fatalf("%d worker turns booked, want 1: only the relay that queued the row had a turn", got)
	}
}
