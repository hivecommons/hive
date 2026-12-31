package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

func TestStageTrackerNudgerCoalescesWithinInterval(t *testing.T) {
	now := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)
	timers := &fakeTimers{}
	n := &stageTrackerNudger{now: func() time.Time { return now }, newTimer: timers.newTimer}
	var sent []uint64
	send := func(seq uint64) { sent = append(sent, seq) }

	n.nudge(1, send)
	if len(sent) != 1 || sent[0] != 1 {
		t.Fatalf("first nudge should send immediately, sent=%v", sent)
	}

	now = now.Add(500 * time.Millisecond)
	n.nudge(2, send)
	n.nudge(3, send)
	n.nudge(4, send)
	if len(sent) != 1 || timers.count() != 1 {
		t.Fatalf("burst must collapse into one pending frame: sent=%v timers=%d", sent, timers.count())
	}
	if d := timers.last().d; d != stageTrackerNudgeInterval-500*time.Millisecond {
		t.Fatalf("trailing frame delay = %v", d)
	}

	now = now.Add(1500 * time.Millisecond)
	timers.last().fire()
	if len(sent) != 2 || sent[1] != 4 {
		t.Fatalf("trailing frame must carry newest seq, sent=%v", sent)
	}

	// A nudge right after the trailing send is inside a new window.
	now = now.Add(100 * time.Millisecond)
	n.nudge(5, send)
	if len(sent) != 2 || timers.count() != 2 {
		t.Fatalf("expected deferral after trailing send: sent=%v timers=%d", sent, timers.count())
	}

	// Once the window has passed, the next nudge sends immediately again.
	now = now.Add(1900 * time.Millisecond)
	timers.last().fire()
	now = now.Add(stageTrackerNudgeInterval + time.Second)
	n.nudge(6, send)
	if len(sent) != 4 || sent[3] != 6 {
		t.Fatalf("sent=%v", sent)
	}
}

func TestStageTrackerETagIgnoresGeneratedAt(t *testing.T) {
	now := time.Date(2026, 10, 17, 9, 0, 0, 0, time.UTC)
	s, _ := stageTrackerFixture(t, now)
	status := s.status
	// The board keeps its soaking rows (PR 102 at 095 and issue 7, which
	// mirrors it): nothing they ship is derived from now while the window
	// runs, so generated_at is the only thing that could move the ETag
	// (TestStageTrackerETagIgnoresSoakCountdown rebuilds them across the
	// window's minute boundaries).
	_, etag1, at1, fresh1 := s.stageTrackerPayload(status, now)
	s.invalidateStageTrackerCache()
	later := now.Add(7 * time.Second)
	_, etag2, at2, fresh2 := s.stageTrackerPayload(status, later)
	if !fresh1 || !fresh2 || at1.Equal(at2) {
		t.Fatalf("both calls must rebuild at different times: %v %v %v %v", fresh1, fresh2, at1, at2)
	}
	if etag1 != etag2 {
		t.Fatalf("ETag changed with only generated_at moving: %q vs %q", etag1, etag2)
	}
}

// TestStageTrackerETagIgnoresSoakCountdown: the board's soak rows (PR 102
// at 095 and issue 7, which mirrors it) must not move the ETag while their
// window runs. The payload ships the soak's end (soak.until /
// merge_gate.soak_until), no seconds-left field, and a caption with no
// countdown in it — so rebuilds that cross the window's minute boundaries,
// and sit inside its final minute where a seconds-precision word would
// move every rebuild, still answer 304 to the poll that revalidates, not
// the whole board again (hivecommons/hive#28840).
func TestStageTrackerETagIgnoresSoakCountdown(t *testing.T) {
	now := time.Date(2026, 10, 17, 9, 0, 0, 0, time.UTC)
	s, store := stageTrackerFixture(t, now)
	status := s.status
	// The fixture's 095 rows (PR 102 and issue 7) entered the stage 40m
	// ago and carry no person activity, so their quiet clock reaches
	// PreMergeSoakDwell (45m) at now+5m: the last rebuild below (+6m58s)
	// would legitimately gain the stalled pill and move the ETag for a
	// reason that is not the countdown this test isolates. A person
	// touching both rows now restarts that clock (QuietSince), keeping the
	// dwell crossing out of the window the rebuilds walk.
	for _, key := range []string{
		stagelabels.Key("acme/console", 102),
		stagelabels.Key("acme/console", 7),
	} {
		store.NoteActivity(key, stagelabels.Activity{At: now, Comments: -1, Reviews: -1})
	}
	// The fixture's clock: PR 102 went green 23m ago under a 30m window, so
	// the deadline sits at now+7m — the rebuilds below cross the minute the
	// caption's old " — Xm left" word would have rolled on, and the last
	// one lands inside the final minute, where the word had seconds
	// precision and moved on every rebuild.
	_, etag1, _, fresh1 := s.stageTrackerPayload(status, now)
	if !fresh1 {
		t.Fatal("first call must rebuild")
	}
	pr := trackerItem(t, StageTrackerResponse{Items: s.stageTrackerCache.items}, "pr", 102)
	if pr.Soak == nil || !pr.Soak.Until.Equal(now.Add(7*time.Minute)) {
		t.Fatalf("fixture must carry a soaking PR 102 with a live deadline: %+v", pr.Soak)
	}
	if pr.Caption != stageTrackerSoakCaptionSoaking {
		t.Fatalf("PR 102 caption = %q, want the countdown-free soaking sentence", pr.Caption)
	}
	rebuilds := []time.Duration{45 * time.Second, 6*time.Minute + 58*time.Second}
	etags := []string{etag1}
	for _, d := range rebuilds {
		at := now.Add(d)
		if !pr.Soak.Until.After(at) {
			t.Fatalf("rebuild at +%v must sit inside the soak window (deadline %v)", d, pr.Soak.Until)
		}
		s.invalidateStageTrackerCache()
		_, etag, _, fresh := s.stageTrackerPayload(status, at)
		if !fresh {
			t.Fatalf("rebuild at +%v must rebuild", d)
		}
		etags = append(etags, etag)
	}
	if etags[0] != etags[1] || etags[1] != etags[2] {
		t.Fatalf("ETag moved while the soak counted down: %q vs %q vs %q", etags[0], etags[1], etags[2])
	}
}

// TestStageTrackerETagIgnoresMergeTrainEta: the merge train's estimate is
// recomputed from now on every rebuild (eta_s sums the head's soak left and
// the wait for the next sweep, the head reason carries the same countdown in
// words), so a board carrying a train would keep pulling the full payload on
// every poll however quiet it is. The ETag hash zeroes those fields the same
// way it zeroes generated_at; the served body keeps them and the SPA counts
// down from eta_at (hivecommons/hive#28840).
func TestStageTrackerETagIgnoresMergeTrainEta(t *testing.T) {
	now := time.Date(2026, 10, 17, 9, 0, 0, 0, time.UTC)
	s, store := stageTrackerFixture(t, now)
	status := s.status
	// A train whose estimate genuinely moves: a ready front at 080, one
	// member queued behind it, and the lane's next pass 90s out — the wait
	// for that pass is part of every member's estimate, so it shrinks with
	// the clock on every rebuild.
	store.Observe(stagelabels.Key("acme/console", 15074), stagelabels.AwaitingMergeAdmission, "")
	store.Observe(stagelabels.Key("acme/console", 15085), stagelabels.AwaitingMergeAdmission,
		prstage.MergeTrain{State: prstage.MergeTrainStateQueuedBehind, Front: 15074, Position: 2, Size: 2}.Reason())
	s.statusMu.Lock()
	s.status.Repos[0].OpenPrs = append(s.status.Repos[0].OpenPrs,
		FrontendPR{PullRequest: github.PullRequest{Number: 15074, Title: "Ready front", Author: "hive-app[bot]", AppAuthored: true, BaseRef: "v6",
			Labels: []string{"stage/080-awaiting-merge-admission", "author/hive"}}},
		FrontendPR{PullRequest: github.PullRequest{Number: 15085, Title: "Queued behind", Author: "hive-app[bot]", AppAuthored: true, BaseRef: "v6",
			Labels: []string{"stage/080-awaiting-merge-admission", "author/hive"}}})
	s.statusMu.Unlock()
	s.sweepState = func() automerge.SweepState { return automerge.SweepState{NextFloorAt: now.Add(90 * time.Second)} }

	body1, etag1, _, fresh1 := s.stageTrackerPayload(status, now)
	if !fresh1 {
		t.Fatal("first call must rebuild")
	}
	mt := trackerItem(t, StageTrackerResponse{Items: s.stageTrackerCache.items}, "pr", 15085).MergeTrain
	if mt == nil || mt.EtaS <= 0 || mt.EtaAt == nil || mt.HeadState != mergeTrainHeadReady {
		t.Fatalf("fixture must carry a queued member with a live estimate: %+v", mt)
	}
	// 40s on, nothing happened: the wait for the next pass shrank, so the
	// served estimate moves — and the ETag must not.
	s.invalidateStageTrackerCache()
	body2, etag2, _, fresh2 := s.stageTrackerPayload(status, now.Add(40*time.Second))
	if !fresh2 {
		t.Fatal("second call must rebuild")
	}
	if etag1 != etag2 {
		t.Fatalf("ETag moved with only the train's estimate moving: %q vs %q", etag1, etag2)
	}
	mt2 := trackerItem(t, StageTrackerResponse{Items: s.stageTrackerCache.items}, "pr", 15085).MergeTrain
	if mt2.EtaS >= mt.EtaS || mt2.EtaAt == nil {
		t.Fatalf("the served estimate must keep moving with the clock: %d then %d", mt.EtaS, mt2.EtaS)
	}
	if !strings.Contains(string(body1), `"eta_s"`) || !strings.Contains(string(body2), `"eta_s"`) {
		t.Fatal("the served body must keep shipping the estimate")
	}
}
