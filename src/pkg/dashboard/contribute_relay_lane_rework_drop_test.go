package dashboard

import (
	"context"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A rework row the fix queue drops before any worker is assigned is not a
// worker turn. On the reporting hive a rebase had just landed, the lane still
// offered the pull request for its old conflict, five idle relays asked within
// two minutes, each hand-out was dropped as "conflict-cleared", and the simple
// workflow's loop guard parked the pull request as "workers could not move
// this".
func TestLaneReworkDroppedHandoutIsNotAWorkerTurn(t *testing.T) {
	s, hub := laneReworkTestServer(t, nil)
	heads := map[int]string{oneFixerPR: "aaa", oneFixerOther: "bbb"}
	for number := range heads {
		s.stageStore.Observe(stagelabels.Key(oneFixerRepo, number), stagelabels.ReturnedToContributor, "label:needs-rebase")
	}
	// The fixture's other rows stay out of this test.
	s.deps.Config.Hub.ContributeQueueHold = []string{
		"hivecommons/hive#25460", "hivecommons/hive#25500", "hivecommons/hive#25600",
	}
	simpleMode(s, true)

	fixPRStates(hub, nil) // the PR state read is the stubbed one: open
	mergeable := "clean"  // GitHub reads the same head as no longer conflicting
	reads := map[int]int{}
	hub.fixPRReadHook = func(_ context.Context, _ string, number int) (*gh.PullRequest, error) {
		reads[number]++
		return &gh.PullRequest{Head: &gh.PullRequestBranch{SHA: gh.Ptr(heads[number])}, MergeableState: gh.Ptr(mergeable)}, nil
	}
	relay := laneReworkScanner(hub, laneReworkAuthor)

	now := laneReworkLate
	for range 6 {
		now = now.Add(3 * time.Minute)
		if msg, filtered := hub.selectLaneReworkTask(relay, now); msg != nil {
			t.Fatalf("handed #%d although its conflict cleared (filtered %v)", msg.Number, filtered)
		}
	}
	for _, number := range []int{oneFixerPR, oneFixerOther} {
		if got := laneReworkRecord(t, s, number).ReworkRequeue.Count; got != 0 {
			t.Fatalf("#%d has %d worker turns booked, want 0: the fix queue dropped it before any worker was assigned", number, got)
		}
		if reads[number] != 6 {
			t.Fatalf("#%d was re-checked %d times, want 6: it must stay on offer after a drop", number, reads[number])
		}
	}

	// A dropped row waits a moment, so it does not take the next relay's
	// hand-outs from the rows behind it.
	if msg, _ := hub.selectLaneReworkTask(relay, now.Add(time.Minute)); msg != nil || reads[oneFixerPR] != 6 {
		t.Fatalf("one minute after a drop: message %+v, %d re-checks, want no message and still 6", msg, reads[oneFixerPR])
	}

	// A hand-out that reaches a worker is still one turn.
	mergeable = "dirty"
	msg, filtered := hub.selectLaneReworkTask(relay, now.Add(3*time.Minute))
	if msg == nil {
		t.Fatalf("a row that conflicts was not handed out (filtered %v)", filtered)
	}
	if got := laneReworkRecord(t, s, msg.Number).ReworkRequeue.Count; got != 1 {
		t.Fatalf("#%d has %d worker turns booked, want 1: a worker was assigned", msg.Number, got)
	}
}
