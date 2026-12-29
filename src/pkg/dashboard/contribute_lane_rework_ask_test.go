package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A row's ask names the defects on its current head, with the reviewers' words.
func TestLaneReworkAskNamesTheDefect(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*StageTrackerItem)
		want string
	}{
		{"changes requested", func(it *StageTrackerItem) {
			it.ReviewActivity = &StageTrackerActivity{Head: it.Head, State: "changes_requested", Perspectives: []StageTrackerPerspective{
				{Name: "correctness", Verdict: "approve", Summary: "looks right"},
				{Name: "docs-currency", Verdict: "changes_requested", Summary: "step 8 is stale"},
			}}
		}, "the hive's reviewers requested changes on this head (their review may not be posted on the pull request yet); review finding (docs-currency): step 8 is stale"},
		{"failing checks", func(it *StageTrackerItem) {
			it.CIActivity = &StageTrackerActivity{Head: it.Head, State: "failing", ChecksFailed: 2, ChecksFailing: []string{"unit", "lint"}}
		}, "failing checks: unit, lint"},
		{"conflict", func(it *StageTrackerItem) { it.Modifiers = []string{modNeedsRebase} },
			"the branch conflicts with its base: merge the base in and resolve the conflicts"},
		{"changes requested on an older head", func(it *StageTrackerItem) {
			it.ReviewActivity = &StageTrackerActivity{Head: "older", State: "changes_requested"}
		}, ""},
	} {
		it := simplePR(func(it *StageTrackerItem) { it.Reason = "check-pending" })
		tc.edit(&it)
		if got := laneReworkAsk(it); got != tc.want {
			t.Errorf("%s: ask = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// Only a reason that names a wait is replaced by the row's own defects.
func TestLaneReworkReasonIsWait(t *testing.T) {
	for reason, want := range map[string]bool{
		"check-pending":                        true,
		"required-check-pending:build":         true,
		"review-gate:awaiting-review-approval": true,
		"contributor-lane:no-verdict":          true,
		"check-failing:unit":                   false,
		"check-failure":                        false,
		stagelabels.LaneReasonChangesRequested: false,
		stagelabels.LaneReasonConflicting:      false,
		stagelabels.LaneReasonDCOMissing:       false,
		"":                                     false,
	} {
		if got := laneReworkReasonIsWait(reason); got != want {
			t.Errorf("laneReworkReasonIsWait(%q) = %v, want %v", reason, got, want)
		}
	}
}

// The hand-out itself: a pull request whose stage record still says
// check-pending is handed out for its conflict, not for the wait.
func TestLaneReworkHandsOutTheDefectNotTheWait(t *testing.T) {
	s, hub := hiveReworkTestServer(t, nil)
	simpleMode(s, true)
	s.stageStore.Observe(stagelabels.Key(oneFixerRepo, hiveReworkConflict), stagelabels.Fixing, "check-pending")
	hiveReworkRefreshBoard(s)
	// Conflict-only rework is offered last, so relays ask until it goes out.
	for range 10 {
		msg, filtered := hub.selectLaneReworkTask(laneReworkScanner(hub, laneReworkOther), laneReworkLate)
		if msg == nil {
			t.Fatalf("no relay was handed #%d (filtered %v)", hiveReworkConflict, filtered)
		}
		if msg.Number != hiveReworkConflict {
			continue
		}
		asks := strings.Join(msg.FixPRs[0].ReviewAsks, "; ")
		if !strings.Contains(asks, "the branch conflicts with its base") || strings.Contains(asks, "check-pending") {
			t.Fatalf("handed out with the ask %q, want the conflict named and no check-pending", asks)
		}
		return
	}
	t.Fatalf("#%d was not handed out in 10 asks", hiveReworkConflict)
}

// The merge lane's own waits end without a push, so none of them is a worker's
// job. Observed 2026-12-29 on hivecommons/hive#27943 (hive v6): a relay was
// handed that pull request with "base-refresh:refresh-slots-in-use" as its only
// review ask.
func TestLaneReworkReasonIsWaitForTheMergeLane(t *testing.T) {
	for reason, want := range map[string]bool{
		"base-refresh:refresh-slots-in-use":           true,
		"release-in-progress":                         true,
		"contributor-lane:soaking":                    true,
		"merge-train:queued-behind#27900:2/3":         true,
		"base-refresh:github-requires-current-branch": false,
	} {
		if got := laneReworkReasonIsWait(reason); got != want {
			t.Errorf("laneReworkReasonIsWait(%q) = %v, want %v", reason, got, want)
		}
	}
}

// The hand-out itself: a pull request whose stage record says it waits for a
// base-refresh slot is handed out for its conflict, not for the wait.
func TestLaneReworkHandsOutTheDefectNotTheMergeLaneWait(t *testing.T) {
	s, hub := hiveReworkTestServer(t, nil)
	simpleMode(s, true)
	s.stageStore.Observe(stagelabels.Key(oneFixerRepo, hiveReworkConflict), stagelabels.Fixing, "base-refresh:refresh-slots-in-use")
	hiveReworkRefreshBoard(s)
	// Conflict-only rework is offered last, so relays ask until it goes out.
	for range 10 {
		msg, filtered := hub.selectLaneReworkTask(laneReworkScanner(hub, laneReworkOther), laneReworkLate)
		if msg == nil {
			t.Fatalf("no relay was handed #%d (filtered %v)", hiveReworkConflict, filtered)
		}
		if msg.Number != hiveReworkConflict {
			continue
		}
		asks := strings.Join(msg.FixPRs[0].ReviewAsks, "; ")
		if !strings.Contains(asks, "the branch conflicts with its base") || strings.Contains(asks, "refresh-slots-in-use") {
			t.Fatalf("handed out with the ask %q, want the conflict named and no merge-lane wait", asks)
		}
		return
	}
	t.Fatalf("#%d was not handed out in 10 asks", hiveReworkConflict)
}

// A trust gate is a maintainer's to clear, so it is never a worker's ask: a
// gated pull request is handed out for its defect, and one with none is handed
// to nobody (hivecommons/hive#28149).
func TestLaneReworkNeverAsksAWorkerToClearATrustGate(t *testing.T) {
	s, hub := hiveReworkTestServer(t, nil)
	simpleMode(s, true)
	for _, n := range []int{hiveReworkConflict, hiveReworkHealthy} {
		s.stageStore.Observe(stagelabels.Key(oneFixerRepo, n), stagelabels.Fixing, "author-permission-missing")
	}
	hiveReworkRefreshBoard(s)
	handed := false
	for range 10 {
		msg, _ := hub.selectLaneReworkTask(laneReworkScanner(hub, laneReworkOther), laneReworkLate)
		if msg == nil {
			break
		}
		switch msg.Number {
		case hiveReworkHealthy:
			t.Fatalf("#%d has nothing to fix and was handed out with %q", msg.Number, msg.FixPRs[0].ReviewAsks)
		case hiveReworkConflict:
			handed = true
			if asks := strings.Join(msg.FixPRs[0].ReviewAsks, "; "); asks != laneReworkConflictAsk {
				t.Fatalf("handed out with the ask %q, want only the conflict", asks)
			}
		}
	}
	if !handed {
		t.Fatalf("#%d was not handed out in 10 asks", hiveReworkConflict)
	}
}

// A queued or returned fix keeps the text it was built with, so it is read
// again when it is sent.
func TestQueuedTrustGateFixIsSentForItsDefect(t *testing.T) {
	s, hub := hiveReworkTestServer(t, nil)
	simpleMode(s, true)
	hiveReworkRefreshBoard(s)
	sent := captureFixDispatch(hub)
	for i, n := range []int{hiveReworkHealthy, hiveReworkConflict} {
		if !hub.fixQueue().Enqueue("", fixqueue.Item{
			Repo: oneFixerRepo, Number: n, HeadSHA: hiveReworkHead(n),
			OpenedAt: time.Now().Add(time.Duration(i-2) * time.Hour),
			Cause:    fixqueue.Cause{Signature: "author-permission-missing"},
			Summary:  "author-permission-missing",
		}) {
			t.Fatalf("fix item #%d was not enqueued", n)
		}
	}

	hub.dispatchFixes([]*ContributorConnection{laneReworkScanner(hub, laneReworkOther)}, false)

	if len(*sent) != 1 || len((*sent)[0].FixPRs) != 1 || (*sent)[0].FixPRs[0].Number != hiveReworkConflict {
		t.Fatalf("sent %+v, want one task for #%d alone", *sent, hiveReworkConflict)
	}
	if asks := strings.Join((*sent)[0].FixPRs[0].ReviewAsks, "; "); asks != laneReworkConflictAsk {
		t.Fatalf("sent with the ask %q, want only the conflict", asks)
	}
	if hub.fixQueueHolds(fixqueue.Key(oneFixerRepo, hiveReworkHealthy)) {
		t.Fatalf("#%d has nothing to fix and is still queued", hiveReworkHealthy)
	}
}
