package dashboard

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
)

// hivecommons/hive#23927: a contributor whose token lacked the workflow
// scope was handed fix-pr tasks on their own PR for seven hours. Every run
// reported GitHub's refusal, no push hold was booked, and the agent finally
// reverted 22 upstream workflow files to get a push through. These tests pin
// the fix-pr side of the push hold.

// fixPushRefusal is the verdict a fix-pr run reports when GitHub refuses its
// push: git's own output, with no "push ... rejected" sentence of the
// agent's around GitHub's refusal.
const fixPushRefusal = "! [remote rejected] fix/563 -> fix/563 (refusing to allow a Personal Access Token to create or update workflow `.github/workflows/actionlint.yml` without `workflow` scope)"

// A primary fix-pr run whose verdict reason carries GitHub's workflow-scope
// refusal books the push hold for the PR's repository, so the next red head
// of that PR is not handed back to the same relay.
func TestFixPushHold_CompletionWithRefusalBooksHold(t *testing.T) {
	hub, _ := covK2Hub(t)
	got := captureFixDispatch(hub)
	hub.fixAckGrace = time.Millisecond
	c := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	s := &wsSession{h: hub, contributor: c}

	if out := hub.Nudge(context.Background(), fixNudge("r", 1, "coverage")); out.Mode != string(fixqueue.ModeBoundary) {
		t.Fatalf("idle relay nudge = %+v, want a boundary dispatch", out)
	}
	taskID := (*got)[0].TaskID
	s.handleTaskComplete(WSMessage{Type: "task_complete", TaskID: taskID, VerdictReason: "push refused, a maintainer push is needed: " + fixPushRefusal})

	hold, held := hub.contributorRepoPushHeldLogin("alice", "org/r", time.Now())
	if !held || hold.Count != 1 || hold.Until.Sub(hold.HeldAt) != contributorRepoPushHoldFirst {
		t.Fatalf("want a first push hold on org/r, got held=%v %+v", held, hold)
	}
	if !hub.PushHeld(context.Background(), "alice", "org/r") {
		t.Fatal("the stage engine's PushHeld must report the hold")
	}
	if hub.PushHeld(context.Background(), "alice", "org/other") || hub.PushHeld(context.Background(), "bob", "org/r") {
		t.Fatal("the hold covers one contributor and one repository only")
	}

	// A completion that pushed (no reason) books nothing.
	other := fixConn(hub, "bob", fixCaps(capFixPRInterrupt), time.Now())
	n := fixNudge("r", 2, "build")
	n.Author = "bob"
	hub.Nudge(context.Background(), n)
	(&wsSession{h: hub, contributor: other}).handleTaskComplete(WSMessage{Type: "task_complete", TaskID: (*got)[len(*got)-1].TaskID})
	if _, held := hub.contributorRepoPushHeldLogin("bob", "org/r", time.Now()); held {
		t.Fatal("a fix completion without a refused push must not book a hold")
	}
}

// A preempted fix that fails with GitHub's refusal books the hold. The
// contributor's fixes in that repository stay queued for a relay that can
// push them (hivecommons/hive#25016: one contributor's refused push must not
// take the PR away from everyone else): the refused one returns without
// counting an attempt, the held relay is not offered the repository's fixes,
// and another relay is. A fix in another repository still goes to the held
// relay.
func TestFixPushHold_FailureWithRefusalKeepsRepoFixes(t *testing.T) {
	hub, _ := covK2Hub(t)
	got := captureFixDispatch(hub)
	hub.fixAckGrace = time.Millisecond
	c := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	c.currentTask = &WSTaskAssign{TaskID: "alice-primary", Kind: "issue", Repo: "org/elsewhere", Number: 100}
	s := &wsSession{h: hub, contributor: c}

	hub.Nudge(context.Background(), fixNudge("r", 1, "coverage"))
	second := fixNudge("r", 2, "lint")
	second.Reason = "check-failing:lint"
	hub.Nudge(context.Background(), second)
	other := fixNudge("q", 3, "build")
	other.Reason = "check-failing:build-q"
	hub.Nudge(context.Background(), other)
	if st := hub.FixQueueStatus("alice"); st.InFlight != 1 || st.Queued != 2 {
		t.Fatalf("setup: status = %+v, want one in flight and two queued", st)
	}

	s.handleTaskFailed(WSMessage{Type: "task_failed", TaskID: (*got)[0].TaskID, Reason: fixPushRefusal})

	if _, held := hub.contributorRepoPushHeldLogin("alice", "org/r", time.Now()); !held {
		t.Fatal("a fix failure carrying GitHub's refusal must book the push hold")
	}
	// The refused fix returned to the queue and the second org/r fix stayed:
	// both wait for a relay that can push them, and so does the org/q fix.
	queued := hub.FixQueueItems("alice")
	if len(queued) != 3 {
		t.Fatalf("queued = %+v, want all three fixes still queued", queued)
	}
	hub.fixQueueMu.Lock()
	owned := hub.fixOwners["alice"] // Nudge records ownership under the author
	hub.fixQueueMu.Unlock()
	if !owned[fixqueue.Key("org/r", 1)] || !owned[fixqueue.Key("org/r", 2)] {
		t.Fatalf("the org/r fixes must keep their owner entries so Resolve still finds them, got %v", owned)
	}
	// The returned fix counts no attempt.
	for _, it := range queued {
		if it.Number == 1 && it.Attempts != 0 {
			t.Fatalf("a refused push must not count an attempt: %+v", it)
		}
	}

	// The held relay is offered no org/r fix, but another repository's fix
	// still goes to it.
	c.currentTask = nil
	msg := hub.selectFixTask(c)
	if msg != nil && msg.Kind == taskKindFixPR {
		for _, pr := range msg.FixPRs {
			if pr.Repo == "org/r" {
				t.Fatalf("a fix in the held repository was offered to the held relay: %+v", msg)
			}
		}
	}
	// Another relay's ready still takes the org/r fixes (the queue is
	// global).
	bob := fixConn(hub, "bob", fixCaps(capFixPRInterrupt), time.Now().Add(time.Second))
	msg = hub.selectFixTask(bob)
	if msg == nil || msg.Kind != taskKindFixPR || msg.Repo != "org/r" {
		t.Fatalf("another relay's ready = %+v, want an org/r fix served", msg)
	}
}

// While the hold stands the contributor gets no fix-pr for a PR in that
// repository, from any path: the nudge queues nothing and says so, and a fix
// queued before the hold is skipped for the held relay but stays queued for
// another relay that can push it. Another repository's fix is still served.
func TestFixPushHold_NoFixDispatchWhileHeld(t *testing.T) {
	hub, _ := covK2Hub(t)
	got := captureFixDispatch(hub)
	hub.fixAckGrace = time.Millisecond
	c := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	c.currentTask = &WSTaskAssign{TaskID: "alice-primary", Kind: "issue", Repo: "org/elsewhere", Number: 100}

	// Queued before the hold: the preemption slot holds org/q#9, org/r#2 waits.
	busy := fixNudge("q", 9, "build")
	busy.Reason = "check-failing:build-q"
	hub.Nudge(context.Background(), busy)
	queuedEarly := fixNudge("r", 2, "lint")
	queuedEarly.Reason = "check-failing:lint"
	hub.Nudge(context.Background(), queuedEarly)
	if _, booked := hub.bookContributorRepoPushHold(c, "org/r", fixPushRefusal, time.Now()); !booked {
		t.Fatal("setup: hold not booked")
	}

	dispatched := len(*got)
	out := hub.Nudge(context.Background(), fixNudge("r", 1, "coverage"))
	if !out.PushHeld || out.Mode != string(fixqueue.ModeComment) || out.QueueDepth != 0 {
		t.Fatalf("nudge while held = %+v, want push_held and nothing queued", out)
	}
	if len(*got) != dispatched {
		t.Fatalf("a nudge while held dispatched a fix-pr: %+v", (*got)[dispatched:])
	}
	if _, held := hub.FixWorkFor("alice", "org/r", 1); held {
		t.Fatal("a nudge while held must not queue the PR")
	}

	// The org/q fix finishes; the org/r fix queued before the hold is not
	// what refills the slot.
	c.currentTask = nil
	if !hub.completeFixTask(c, (*got)[0].TaskID, "") {
		t.Fatal("setup: org/q fix not settled")
	}
	for _, m := range (*got)[dispatched:] {
		if m.Repo == "org/r" {
			t.Fatalf("a fix in the held repository was dispatched: %+v", m)
		}
	}
	if msg := hub.selectFixTask(c); msg != nil {
		t.Fatalf("a held repository's fix was served at the boundary: %+v", msg)
	}
	if st := hub.FixQueueStatus("alice"); st.Queued != 1 || st.InFlight != 0 {
		t.Fatalf("status = %+v, want the held repository's fix kept queued for another relay", st)
	}

	// The held relay's skip must not drop the fix for everyone: another
	// relay's ready still takes it (the queue is global).
	bob := fixConn(hub, "bob", fixCaps(capFixPRInterrupt), time.Now().Add(time.Second))
	msg := hub.selectFixTask(bob)
	if msg == nil {
		t.Fatal("another relay's ready must still serve the held repository's fix")
	}
	if msg.Repo != "org/r" || msg.FixPRs[0].Number != 2 {
		t.Fatalf("another relay's boundary = %+v, want the org/r fix served", msg)
	}
	if !hub.completeFixTask(bob, msg.TaskID, "") {
		t.Fatal("setup: bob's fix not settled")
	}

	// Another repository is still served.
	n := fixNudge("q", 10, "build")
	n.Reason = "check-failing:build-q10"
	if out := hub.Nudge(context.Background(), n); out.PushHeld || out.Mode != string(fixqueue.ModeBoundary) {
		t.Fatalf("another repository's nudge = %+v, want a boundary dispatch", out)
	}
}

// The fix-pr prompt forbids working around a refused push by reverting or
// holding back files the base branch changed, and says to stop and report
// GitHub's refusal instead.
func TestFixPRInstructionForbidsRefusedPushWorkaround(t *testing.T) {
	prs := []WSFixPR{{Repo: "o/r", Number: 563, HeadSHA: "eebe39eb0000", FailingChecks: []string{"coverage"}}}
	for _, prompt := range []string{
		fixPRInstruction(prs, fixqueue.ModeBoundary),
		fixPRInstruction([]WSFixPR{{Repo: "o/r", Number: 563, RerouteFrom: "treyburn"}}, fixqueue.ModeSpawn),
	} {
		for _, want := range []string{
			"If GitHub refuses your push",
			"do NOT change the PR to get a push through",
			"never revert, drop or keep at an older version any file the base branch changed",
			"workflow files under .github/ included",
			"GitHub's refusal quoted word for word",
		} {
			if !strings.Contains(prompt, want) {
				t.Errorf("prompt is missing %q:\n%s", want, prompt)
			}
		}
	}
}
