package dashboard

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#26254. An owner released a fork PR to the fix queue; a
// relay took it six seconds later, ran for four minutes and pushed nothing.
// The row went on reading "waiting for the hive to pick it up" for hours and
// offered the same button with no reason. The release and its follow-through
// are now on the stage record, and the row says what became of it.

// releaseView is the row view of an applied release pressed `ago` ago.
func releaseView(f operatorActionReleaseFacts, ago time.Duration) *StageTrackerOperatorAction {
	now := time.Now()
	actions := []OperatorAction{{Action: operatorActionReleaseQueue, Actor: "writer", At: now.Add(-ago), Outcome: operatorActionOutcomeApplied, Detail: rowActionReleasedToQueue, Stage: 72}}
	return stageTrackerOperatorActionFull(actions, 72, nil, nil, now, operatorActionStuckAfterDefault, operatorActionExecution{}, &f)
}

func TestReleaseQueueFollowThroughRunThatPushedNothing(t *testing.T) {
	mock := &repoItemDecisionMock{prForeign: true}
	srv, store := takeoverServer(t, mock)
	hub := srv.contributeHub
	hub.stageStore = store
	key := stagelabels.Key("testorg/testrepo", 8)
	store.Observe(key, stagelabels.ReturnedToContributor, "check-failing:lint")
	bee2 := fixConn(hub, "bee2", fixCaps(capFixPRInterrupt), time.Now())
	got := captureFixDispatch(hub)
	// GitHub's answer for the run: no commit from it on the PR.
	hub.fixPushCheckHook = func(string, []WSFixPR, time.Time) (string, bool) { return fixPushNone, true }

	if w := postRepoItemDecision(t, srv, 8, "writer", `{"decision":"release-queue","type":"pr"}`); w.Code != http.StatusOK {
		t.Fatalf("release: code=%d body=%s", w.Code, w.Body.String())
	}
	rec, _ := store.Get(key)
	rel, ok := rec.QueueReleased("")
	if !ok || rel.By != "writer" || !rel.TakenAt.IsZero() || rel.Reason == "" {
		t.Fatalf("release on the stage record = %+v ok=%v, want it standing and not yet taken", rel, ok)
	}
	// Queued: the row names the queue, not a bare "released".
	item := StageTrackerItem{Repo: "testorg/testrepo", Number: 8, Kind: "pr", Stage: 72, Head: rel.Head}
	actions := []OperatorAction{{Action: operatorActionReleaseQueue, Actor: "writer", At: time.Now(), Outcome: operatorActionOutcomeApplied, Detail: rowActionReleasedToQueue, Stage: 72}}
	facts, ok := srv.operatorActionReleaseFactsFor(item, actions)
	if !ok || !facts.Standing || !facts.Work.Queued {
		t.Fatalf("facts while queued = %+v ok=%v", facts, ok)
	}

	// A relay takes it: the hand-out is on the record, and the row reads as
	// work in progress by that relay.
	hub.dispatchFixes([]*ContributorConnection{bee2}, false)
	if len(*got) != 1 || len((*got)[0].FixPRs) != 1 {
		t.Fatalf("dispatched = %+v", *got)
	}
	task := (*got)[0].TaskID
	rec, _ = store.Get(key)
	if rel, _ = rec.QueueReleased(""); rel.TakenBy != "bee2" || rel.Task != task || rel.TakenAt.IsZero() {
		t.Fatalf("release after the hand-out = %+v, want taken by bee2 as %s", rel, task)
	}
	facts, _ = srv.operatorActionReleaseFactsFor(item, actions)
	if v := releaseView(facts, time.Minute); v.State != operatorActionStateExecuting || !strings.Contains(v.Progress, "@bee2's relay") {
		t.Fatalf("view in flight = state %q progress %q", v.State, v.Progress)
	}

	// The run ends without a push. Nothing is queued and nothing is in
	// flight: the row must say so and say what to press.
	if !hub.completeFixTask(bee2, task, "") {
		t.Fatal("completion not settled")
	}
	hub.fixPushChecks.Wait()
	rec, _ = store.Get(key)
	if rel, _ = rec.QueueReleased(""); rel.Outcome != stagelabels.QueueReleaseNotPushed || rel.EndedAt.IsZero() {
		t.Fatalf("release after the run = %+v, want ended not_pushed", rel)
	}
	if hub.fixQueue().Pending("") || len(hub.fixQueue().InFlight("")) != 0 {
		t.Fatalf("queue after the run: queued=%+v in flight=%+v", hub.fixQueue().Queued(""), hub.fixQueue().InFlight(""))
	}
	facts, _ = srv.operatorActionReleaseFactsFor(item, actions)
	v := releaseView(facts, 5*time.Minute)
	if v.State != operatorActionStateStuck {
		t.Fatalf("state after a run that pushed nothing = %q, want stuck at once (not after the 30 min window)", v.State)
	}
	for _, want := range []string{"@bee2's relay took it and ended its run", "no commit from that run", "Nothing is queued now"} {
		if !strings.Contains(v.Progress, want) {
			t.Fatalf("progress = %q, want it to contain %q", v.Progress, want)
		}
	}
	if !strings.Contains(v.Human, "elease it again") || v.ProgressAt == nil {
		t.Fatalf("human = %q progress_at = %v, want what to press and when the run ended", v.Human, v.ProgressAt)
	}
	// With Adopt now on offer the row points at it.
	facts.AdoptNow = true
	if v := releaseView(facts, 5*time.Minute); !strings.HasPrefix(v.Human, "Press Adopt now") {
		t.Fatalf("human with Adopt now offered = %q", v.Human)
	}

	// A second release starts over: the earlier run's end is not carried.
	if w := postRepoItemDecision(t, srv, 8, "writer", `{"decision":"release-queue","type":"pr"}`); w.Code != http.StatusOK {
		t.Fatalf("second release: code=%d body=%s", w.Code, w.Body.String())
	}
	rec, _ = store.Get(key)
	if rel, _ = rec.QueueReleased(""); rel.TakenBy != "" || rel.Outcome != "" {
		t.Fatalf("second release kept the first run's follow-through: %+v", rel)
	}
}

// A hub restart empties the fix queue. A released PR no relay had taken is
// put back as the same released item when the next relay asks for work,
// even for a relay whose contributor cannot push to the branch (the released
// prompt tells it to open a replacement PR), and with no requeue budget
// spent. A release a relay already took is not handed out a second time.
func TestReleaseQueueSurvivesHubRestart(t *testing.T) {
	const head = "feedfacefeedfacefeedfacefeedfacefeedface"
	key := stagelabels.Key("org/r", 222)
	newHub := func(store *stagelabels.Store) (*ContributeWSHub, *ContributorConnection) {
		hub, _, _ := reworkHub(t)
		hub.stageStore = store
		hub.prOpenFn = func(string, int) (bool, bool) { return true, true }
		fixPRStates(hub, nil)
		// Nobody connected can push to the fork's branch.
		hub.fixPushAccessHook = func(string, string, int) fixAccess { return fixAccessDenied }
		return hub, fixConn(hub, "bee2", fixCaps(capFixPRInterrupt), time.Now())
	}
	reloaded := restartedReworkStore(t, func(store *stagelabels.Store, _ func(time.Time)) {
		noteRework(store, "org/r", 222, stagelabels.ReturnedToContributor, "alice")
		before, _ := newHub(store)
		before.ReleaseToQueue(RerouteRequest{Repo: "org/r", Number: 222, HeadSHA: head, Author: "alice", By: "writer", Reason: "conflicting"})
		if !before.fixQueue().Pending("") {
			t.Fatal("the release queued nothing")
		}
	})

	after, c := newHub(reloaded)
	if after.fixQueue().Pending("") {
		t.Fatal("a fresh hub starts with an empty queue; the test would prove nothing")
	}
	msg := after.selectFixTask(c)
	if msg == nil || msg.Kind != taskKindFixPR || len(msg.FixPRs) != 1 {
		t.Fatalf("after the restart selectFixTask = %+v, want the released PR", msg)
	}
	fp := msg.FixPRs[0]
	if fp.Number != 222 || !fp.ReleasedToQueue || fp.RerouteFrom != "alice" || fp.RerouteBy != "writer" || fp.HeadSHA != head {
		t.Fatalf("restored fix-pr = %+v, want the released item (author alice, released by writer)", fp)
	}
	rec, _ := reloaded.Get(key)
	if rec.ReworkRequeue.Count != 0 {
		t.Fatalf("restoring a release spent the rework requeue budget: %+v", rec.ReworkRequeue)
	}
	rel, _ := rec.QueueReleased(head)
	if rel.TakenBy != "bee2" || rel.Task != msg.TaskID {
		t.Fatalf("release after the restored hand-out = %+v", rel)
	}

	// A release older than releaseRestoreMaxAge is not put back by itself.
	stale := rec
	stale.QueueRelease = stagelabels.QueueRelease{Head: head, By: "writer", At: time.Now().Add(-2 * releaseRestoreMaxAge), Reason: "conflicting"}
	if after.restoreReleasedFix(fixqueue.New(fixqueue.Options{}), "org/r", 222, stale) {
		t.Fatal("a release older than the restore bound was put back in the queue")
	}

	// A second restart, mid-run: the hand-out happened, so the release is
	// not handed out again. The row reports the run that never reported.
	again, c2 := newHub(reloaded)
	if msg := again.selectFixTask(c2); msg != nil && msg.Kind == taskKindFixPR {
		t.Fatalf("a taken release was handed out again after a restart: %+v", msg)
	}
	v := releaseView(operatorActionReleaseFacts{Release: rel, Standing: true}, 40*time.Minute)
	if v.State != operatorActionStateStuck || !strings.Contains(v.Progress, "ended without a report") || v.Human == "" {
		t.Fatalf("view of a hand-out that never reported = state %q progress %q human %q", v.State, v.Progress, v.Human)
	}
}

func TestOperatorActionReleaseViewNeverSilent(t *testing.T) {
	now := time.Now()
	taken := stagelabels.QueueRelease{Head: "aaa", By: "writer", At: now.Add(-time.Hour), TakenBy: "bee2", TakenAt: now.Add(-50 * time.Minute), Task: "fix-1"}
	ended := taken
	ended.EndedAt, ended.Outcome = now.Add(-46*time.Minute), stagelabels.QueueReleaseNotPushed
	unknown := ended
	unknown.Outcome = stagelabels.QueueReleaseUnknown
	pushed := ended
	pushed.Outcome = stagelabels.QueueReleasePushed
	fresh := stagelabels.QueueRelease{Head: "aaa", By: "writer", At: now.Add(-time.Hour)}
	dropped := fresh
	dropped.EndedAt, dropped.Outcome, dropped.Why = now.Add(-30*time.Minute), stagelabels.QueueReleaseDropped, "conflict-cleared"
	cases := []struct {
		name      string
		facts     operatorActionReleaseFacts
		ago       time.Duration
		state     string
		progress  string
		wantHuman bool
	}{
		{"queued, just pressed", operatorActionReleaseFacts{Release: fresh, Standing: true, Work: StageTrackerFixWork{Queued: true, Ahead: 2}}, time.Minute, operatorActionStateWaiting, "in the fix queue with 2 ahead", false},
		{"queued past the window", operatorActionReleaseFacts{Release: fresh, Standing: true, Work: StageTrackerFixWork{Queued: true}}, time.Hour, operatorActionStateStuck, "no relay has taken it yet", true},
		{"queued, nobody can push", operatorActionReleaseFacts{Release: fresh, Standing: true, Work: StageTrackerFixWork{Queued: true, NoPusher: true}}, time.Minute, operatorActionStateWaiting, "nobody connected can push to its branch", false},
		{"returned to the queue", operatorActionReleaseFacts{Release: taken, Standing: true, Work: StageTrackerFixWork{Queued: true, Ahead: 1}}, time.Minute, operatorActionStateWaiting, "back in the fix queue with 1 ahead: @bee2's relay was handed it and returned it", false},
		{"in flight", operatorActionReleaseFacts{Release: taken, Standing: true, Work: StageTrackerFixWork{InFlight: true, DispatchedAt: now.Add(-3 * time.Minute)}}, time.Hour, operatorActionStateExecuting, "@bee2's relay took it from the fix queue and is working on it (3 min so far)", false},
		{"run ended, nothing pushed", operatorActionReleaseFacts{Release: ended, Standing: true}, time.Hour, operatorActionStateStuck, "GitHub shows no commit from that run on the PR", true},
		{"run ended, push unconfirmed", operatorActionReleaseFacts{Release: unknown, Standing: true}, time.Hour, operatorActionStateStuck, "could not confirm a push", true},
		{"run ended, pushed", operatorActionReleaseFacts{Release: pushed, Standing: true}, time.Hour, operatorActionStateAddressed, "took it and pushed", false},
		{"lost with the queue, recently", operatorActionReleaseFacts{Release: fresh, Standing: true}, 5 * time.Minute, operatorActionStateWaiting, "rejoins the queue when the next relay asks for work", false},
		{"lost with the queue, long ago", operatorActionReleaseFacts{Release: fresh, Standing: true}, 2 * time.Hour, operatorActionStateStuck, "the fix queue no longer holds it", true},
		{"lost with the queue, too old to restore", operatorActionReleaseFacts{Release: stagelabels.QueueRelease{Head: "aaa", By: "writer", At: now.Add(-2 * releaseRestoreMaxAge)}, Standing: true}, 2 * releaseRestoreMaxAge, operatorActionStateStuck, "too old to be put back by itself", true},
		{"dropped, conflict cleared", operatorActionReleaseFacts{Release: dropped, Standing: true}, time.Hour, operatorActionStateAddressed, "left the fix queue before a relay took it: the conflict it was released for has cleared", false},
		{"head moved", operatorActionReleaseFacts{HeadMoved: true}, time.Hour, operatorActionStateAddressed, "a new commit landed", false},
		{"no record of the release", operatorActionReleaseFacts{}, time.Minute, operatorActionStateStuck, "no record of what became of this release", true},
	}
	for _, tc := range cases {
		v := releaseView(tc.facts, tc.ago)
		if v.State != tc.state || !strings.Contains(v.Progress, tc.progress) || (v.Human != "") != tc.wantHuman {
			t.Errorf("%s: state %q progress %q human %q; want state %q, progress containing %q, human=%v", tc.name, v.State, v.Progress, v.Human, tc.state, tc.progress, tc.wantHuman)
		}
		if v.Progress == "" {
			t.Errorf("%s: the row says nothing about what became of the release", tc.name)
		}
	}

	// The release's view is for the release only, and only while the PR is
	// where it was: any other action, and a PR that left its stage, read as
	// before.
	facts := operatorActionReleaseFacts{}
	other := []OperatorAction{{Action: operatorActionApprove, Actor: "writer", At: now.Add(-time.Minute), Outcome: operatorActionOutcomeApplied, Stage: 72}}
	if v := stageTrackerOperatorActionFull(other, 72, nil, nil, now, operatorActionStuckAfterDefault, operatorActionExecution{}, &facts); v.State != operatorActionStateWaiting || v.Progress != "" {
		t.Errorf("another action read the release view: state %q progress %q", v.State, v.Progress)
	}
	moved := []OperatorAction{{Action: operatorActionReleaseQueue, Actor: "writer", At: now.Add(-time.Minute), Outcome: operatorActionOutcomeApplied, Stage: 72}}
	if v := stageTrackerOperatorActionFull(moved, 50, nil, nil, now, operatorActionStuckAfterDefault, operatorActionExecution{}, &facts); v.State != operatorActionStateAddressed {
		t.Errorf("a released PR that left its stage = %q, want addressed", v.State)
	}
	// Without facts (no queue on this hive) the old reading stands.
	if v := stageTrackerOperatorActionFull(moved, 72, nil, nil, now, operatorActionStuckAfterDefault, operatorActionExecution{}, nil); v.State != operatorActionStateWaiting {
		t.Errorf("no facts: state %q, want waiting", v.State)
	}
}

// The facts are gathered only for a row whose newest action is an applied
// release, and a release pressed on an earlier head reads as addressed.
func TestOperatorActionReleaseFactsFor(t *testing.T) {
	hub, srv, store := reworkHub(t)
	srv.stageStore = store
	key := stagelabels.Key("org/r", 5)
	noteRework(store, "org/r", 5, stagelabels.ReturnedToContributor, "alice")
	item := StageTrackerItem{Repo: "org/r", Number: 5, Kind: "pr", Stage: 72, Head: "aaa"}
	release := OperatorAction{Action: operatorActionReleaseQueue, Outcome: operatorActionOutcomeApplied, At: time.Now()}

	if _, ok := srv.operatorActionReleaseFactsFor(item, nil); ok {
		t.Fatal("facts gathered with no action on the row")
	}
	if _, ok := srv.operatorActionReleaseFactsFor(item, []OperatorAction{release, {Action: operatorActionHold, Outcome: operatorActionOutcomeApplied}}); ok {
		t.Fatal("facts gathered although the newest action is not the release")
	}
	failed := release
	failed.Outcome = operatorActionOutcomeFailed
	if _, ok := srv.operatorActionReleaseFactsFor(item, []OperatorAction{failed}); ok {
		t.Fatal("facts gathered for a release that failed")
	}

	hub.ReleaseToQueue(RerouteRequest{Repo: "org/r", Number: 5, HeadSHA: "aaa", Author: "alice", By: "writer", Reason: "conflicting"})
	f, ok := srv.operatorActionReleaseFactsFor(item, []OperatorAction{release})
	if !ok || !f.Standing || f.HeadMoved || !f.Work.Queued {
		t.Fatalf("facts for a queued release = %+v ok=%v", f, ok)
	}
	// The head moved: somebody pushed, which is what the release asked for.
	item.Head = "bbb"
	hub.fixQueue().RemoveFor("", "org/r", 5, fixRemoveReasonCleared)
	f, _ = srv.operatorActionReleaseFactsFor(item, []OperatorAction{release})
	if f.Standing || !f.HeadMoved {
		t.Fatalf("facts after the head moved = %+v", f)
	}
	if rec, _ := store.Get(key); rec.QueueRelease.Head != "aaa" {
		t.Fatalf("record = %+v", rec.QueueRelease)
	}
}

// A released item the queue drops before any relay takes it, because what it
// was released for no longer applies, is recorded as such: it is not put
// back at every relay's next ask, and the row does not call it lost.
func TestReleaseQueueDroppedItemIsNotRestored(t *testing.T) {
	hub, _, store := reworkHub(t)
	hub.prOpenFn = func(string, int) (bool, bool) { return true, true }
	key := stagelabels.Key("org/r", 9)
	noteRework(store, "org/r", 9, stagelabels.ReturnedToContributor, "alice")
	// The released item carries a check failure on head aaa; the PR's head
	// has moved since.
	fixPRStates(hub, map[string]fixPRState{"org/r#9": fixPRStateHeadMoved})
	c := fixConn(hub, "bee2", fixCaps(capFixPRInterrupt), time.Now())
	got := captureFixDispatch(hub)
	hub.ReleaseToQueue(RerouteRequest{Repo: "org/r", Number: 9, HeadSHA: "aaa", Author: "alice", By: "writer", Reason: "check-failing:build", Check: "build"})

	if msg := hub.selectFixTask(c); (msg != nil && msg.Kind == taskKindFixPR) || len(*got) != 0 {
		t.Fatalf("a fix for a superseded head was handed out: %+v", msg)
	}
	rec, _ := store.Get(key)
	rel, ok := rec.QueueReleased("")
	if !ok || rel.Outcome != stagelabels.QueueReleaseDropped || rel.Why != releaseDroppedHeadMoved {
		t.Fatalf("release after the drop = %+v ok=%v", rel, ok)
	}
	// The next ask does not put it back.
	hub.selectFixTask(c)
	if hub.fixQueue().Pending("") {
		t.Fatalf("the dropped release was restored: %+v", hub.fixQueue().Queued(""))
	}
	v := releaseView(operatorActionReleaseFacts{Release: rel, Standing: true}, time.Hour)
	if v.State != operatorActionStateAddressed || !strings.Contains(v.Progress, "a new commit landed on the PR") {
		t.Fatalf("view = state %q progress %q", v.State, v.Progress)
	}
}

// A release a relay already took is never handed out twice, whatever the
// asking relay's push access: the ordinary rework requeue once re-offered a
// taken release to a relay that could push the branch, which left the row
// naming the earlier relay from the stale record while another relay worked
// the item, and that run's end never reached the record. The row keeps
// reading the taken run's outcome, and no requeue budget is spent.
func TestReleaseQueueTakenReleaseIsNotRequeuedAsOrdinaryRework(t *testing.T) {
	const head = "feedfacefeedfacefeedfacefeedfacefeedface"
	hub, _, store := reworkHub(t)
	hub.prOpenFn = func(string, int) (bool, bool) { return true, true }
	fixPRStates(hub, nil)
	// This relay's contributor can push the branch, so the ordinary rework
	// branch (not just the push-access check) would requeue the PR for it.
	hub.fixPushAccessHook = fixAccessByLogin(nil, fixAccessAllowed)
	key := stagelabels.Key("org/r", 333)
	noteRework(store, "org/r", 333, stagelabels.ReturnedToContributor, "alice")
	store.MarkNudged(key, head, 1, true, time.Now())
	hub.ReleaseToQueue(RerouteRequest{Repo: "org/r", Number: 333, HeadSHA: head, Author: "alice", By: "writer", Reason: "conflicting"})
	// A relay took it and its run ended without a push; the completion took
	// the item out of the queue.
	store.NoteQueueReleaseTaken(key, "bee1", "fix-1", time.Now().Add(-time.Minute))
	store.NoteQueueReleaseEnded(key, "fix-1", stagelabels.QueueReleaseNotPushed, time.Now())
	hub.fixQueue().RemoveFor("", "org/r", 333, fixRemoveReasonCleared)

	c := fixConn(hub, "bee2", fixCaps(capFixPRInterrupt), time.Now())
	got := captureFixDispatch(hub)
	if msg := hub.selectFixTask(c); msg != nil && msg.Kind == taskKindFixPR {
		t.Fatalf("a taken release was handed out again: %+v", msg.FixPRs)
	}
	if len(*got) != 0 {
		t.Fatalf("a taken release was dispatched: %+v", *got)
	}
	if hub.fixQueue().Pending("") {
		t.Fatalf("a taken release was requeued as ordinary rework: %+v", hub.fixQueue().Queued(""))
	}
	rec, _ := store.Get(key)
	if rel, ok := rec.QueueReleased(head); !ok || rel.TakenBy != "bee1" || rel.Outcome != stagelabels.QueueReleaseNotPushed {
		t.Fatalf("release record = %+v ok=%v, want the taken run kept as it ended", rel, ok)
	}
	if rec.ReworkRequeue.Count != 0 {
		t.Fatalf("skipping a taken release spent the requeue budget: %+v", rec.ReworkRequeue)
	}
}

// When GitHub's push check cannot confirm a run's end, the relay's own
// report still reaches the run log (#25017) but never the release's record:
// a relay that claims a push it may not have made must not mark the
// operator's release as pushed. The outcome reads unknown.
func TestReleaseQueueUnconfirmedPushIsNotTakenAsPushed(t *testing.T) {
	mock := &repoItemDecisionMock{prForeign: true}
	srv, store := takeoverServer(t, mock)
	hub := srv.contributeHub
	hub.stageStore = store
	key := stagelabels.Key("testorg/testrepo", 8)
	store.Observe(key, stagelabels.ReturnedToContributor, "check-failing:lint")
	bee2 := fixConn(hub, "bee2", fixCaps(capFixPRInterrupt), time.Now())
	got := captureFixDispatch(hub)
	// GitHub gives no answer for the run.
	hub.fixPushCheckHook = func(string, []WSFixPR, time.Time) (string, bool) { return "", false }

	if w := postRepoItemDecision(t, srv, 8, "writer", `{"decision":"release-queue","type":"pr"}`); w.Code != http.StatusOK {
		t.Fatalf("release: code=%d body=%s", w.Code, w.Body.String())
	}
	hub.dispatchFixes([]*ContributorConnection{bee2}, false)
	if len(*got) != 1 || len((*got)[0].FixPRs) != 1 {
		t.Fatalf("dispatched = %+v, want the released PR", *got)
	}
	task := (*got)[0].TaskID
	item := StageTrackerItem{Repo: "testorg/testrepo", Number: 8, Kind: "pr", Stage: 72}
	actions := []OperatorAction{{Action: operatorActionReleaseQueue, Actor: "writer", At: time.Now(), Outcome: operatorActionOutcomeApplied, Detail: rowActionReleasedToQueue, Stage: 72}}

	// The relay's terminal frame names the PR, which reads as a push from
	// the frame alone. The record must not take that word for it.
	hub.completeFixTaskFrame(bee2, WSMessage{TaskID: task, PRURL: "https://github.com/testorg/testrepo/pull/8", VerdictReason: "done"})
	hub.fixPushChecks.Wait()
	rec, _ := store.Get(key)
	if rel, _ := rec.QueueReleased(""); rel.Outcome != stagelabels.QueueReleaseUnknown || rel.EndedAt.IsZero() {
		t.Fatalf("release after an unconfirmed run = %+v, want ended unknown (not the relay's claimed push)", rel)
	}
	facts, _ := srv.operatorActionReleaseFactsFor(item, actions)
	if v := releaseView(facts, time.Minute); v.State != operatorActionStateStuck || !strings.Contains(v.Progress, "could not confirm a push") {
		t.Fatalf("view of an unconfirmed run = state %q progress %q", v.State, v.Progress)
	}
}
