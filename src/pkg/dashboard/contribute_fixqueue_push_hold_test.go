package dashboard

import (
	"context"
	"path/filepath"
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

func TestFixPushHold_GitHubWriteDenialBlocksOnlyTheRefusedPR(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		failed       bool
	}{
		{"permission", "GitHub refused push: Permission to org/r.git denied to alice.", false},
		{"403", "remote: Write access to repository not granted.\nfatal: unable to access 'https://github.com/org/r.git/': The requested URL returned error: 403", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub, _ := covK2Hub(t)
			hub.taskRunLogFile = filepath.Join(t.TempDir(), taskRunLogFileName)
			got := captureFixDispatch(hub)
			hub.fixAckGrace = time.Millisecond
			alice := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
			s := &wsSession{h: hub, contributor: alice}
			n := fixNudge("r", 1, "build")
			if out := hub.Nudge(context.Background(), n); out.Mode != string(fixqueue.ModeBoundary) {
				t.Fatalf("setup: nudge = %+v, want a boundary dispatch", out)
			}
			taskID := (*got)[0].TaskID
			if tc.failed {
				s.handleTaskFailed(WSMessage{Type: "task_failed", TaskID: taskID, Reason: tc.reason})
			} else {
				s.handleTaskComplete(WSMessage{Type: "task_complete", TaskID: taskID, VerdictReason: tc.reason})
			}
			runs, _, err := readEffectiveModelRunsWithRework(hub.taskRunLogFile, 0)
			if err != nil || len(runs) != 1 || runs[0].Outcome != "blocked" || runs[0].FixPush != "refused" || reworkPushKnown(runs[0]) {
				t.Fatalf("runs = %+v, err = %v; want one blocked run outside the push rate", runs, err)
			}
			n.HeadSHA = "new-red-head"
			if out := hub.Nudge(context.Background(), n); !out.PRPushHeld {
				t.Fatalf("nudge for Alice's refused PR = %+v, want a push hold", out)
			}
			// A shared item can still enter the queue through another contributor.
			bob := fixConn(hub, "bob", fixCaps(capFixPRInterrupt), time.Now().Add(-2*hub.presenceWindow()))
			n.Author = "bob"
			hub.Nudge(context.Background(), n)
			if msg := hub.selectFixTask(alice); msg != nil {
				t.Fatalf("Alice's next ready got the refused PR: %+v", msg)
			}
			if msg := hub.selectFixTask(bob); msg == nil || msg.Number != 1 {
				t.Fatalf("Bob's ready = %+v, want the PR Alice cannot push", msg)
			}
			if out := hub.Nudge(context.Background(), fixNudge("r", 2, "lint")); out.Mode != string(fixqueue.ModeBoundary) {
				t.Fatalf("Alice's other PR in the same repository = %+v, want a boundary dispatch", out)
			}
		})
	}
}

// A verified pull request in the repository clears the contributor's per-PR
// holds there as well as the repository-wide one, so a PR refused before the
// contributor fixed their access is handed back to them at once. Another
// contributor's PR hold and another repository's PR hold stay.
func TestFixPushHold_VerifiedPRClearsPRHolds(t *testing.T) {
	hub, _ := covK2Hub(t)
	alice := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	bob := fixConn(hub, "bob", fixCaps(capFixPRInterrupt), time.Now())
	now := time.Now()
	const reason = "Permission to org/r.git denied to alice."
	for _, b := range []struct {
		c    *ContributorConnection
		repo string
		pr   int
	}{{alice, "org/r", 1}, {alice, "org/r", 2}, {alice, "org/r", 0}, {alice, "org/q", 3}, {bob, "org/r", 4}} {
		if _, out := hub.recordContributorPushFailure(b.c, b.repo, b.pr, reason, true, now); out != repoPushHoldBooked {
			t.Fatalf("setup: %s %s#%d outcome = %v", b.c.profile.GitHubUsername, b.repo, b.pr, out)
		}
	}

	if !hub.clearContributorRepoPushHold(contributorFlapIdentity(alice), "Org/R") {
		t.Fatal("the clear must report the holds it removed")
	}
	at := now.Add(time.Minute)
	for _, pr := range []int{0, 1, 2} {
		if _, held := hub.contributorPushHeldLogin("alice", "org/r", pr, at); held {
			t.Errorf("alice's org/r hold #%d survived a verified PR", pr)
		}
	}
	if _, held := hub.contributorPushHeldLogin("alice", "org/q", 3, at); !held {
		t.Error("another repository's PR hold must stay")
	}
	if _, held := hub.contributorPushHeldLogin("bob", "org/r", 4, at); !held {
		t.Error("another contributor's PR hold must stay")
	}

	// Only per-PR holds left: the clear still finds and reports them.
	if _, out := hub.recordContributorPushFailure(alice, "org/r", 5, reason, true, now); out != repoPushHoldBooked {
		t.Fatalf("setup: re-book outcome = %v", out)
	}
	if !hub.clearContributorRepoPushHold(contributorFlapIdentity(alice), "org/r") {
		t.Fatal("a clear that removes only a PR hold must report it")
	}
	if hub.clearContributorRepoPushHold(contributorFlapIdentity(alice), "org/r") {
		t.Fatal("a clear with nothing left must report false")
	}
}

func TestFixPushHold_Unrelated403DoesNotBlockRework(t *testing.T) {
	hub, _ := covK2Hub(t)
	alice := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	prs := []WSFixPR{{Repo: "org/r", Number: 1}}
	for _, reason := range []string{
		"Permission to org/other.git denied to alice.",
		"git fetch failed: fatal: unable to access 'https://github.com/org/r.git/': The requested URL returned error: 403",
	} {
		if hub.recordFixPRPushDenials(alice, "fix-test", prs, reason) {
			t.Errorf("unrelated denial treated as a blocked push: %s", reason)
		}
	}
}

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

// A preempted fix that fails with GitHub's refusal books the hold, and the
// contributor's fixes in that repository leave the queue instead of being
// requeued for the relay that cannot push them; a fix in another repository
// stays.
func TestFixPushHold_FailureWithRefusalWithdrawsRepoFixes(t *testing.T) {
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
	queued := hub.FixQueueItems("alice")
	if len(queued) != 1 || queued[0].Repo != "org/q" {
		t.Fatalf("queued = %+v, want only the org/q fix left", queued)
	}
	hub.fixQueueMu.Lock()
	owned := hub.fixOwners[""]
	hub.fixQueueMu.Unlock()
	if owned[fixqueue.Key("org/r", 1)] || owned[fixqueue.Key("org/r", 2)] {
		t.Fatalf("withdrawn fixes must leave the owner index, got %v", owned)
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

func TestFixPushHold_Bare403NeedsTwoReports(t *testing.T) {
	hub, _ := covK2Hub(t)
	alice := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	prs := []WSFixPR{{Repo: "org/r", Number: 1}}
	const reason = "git push failed: unable to access 'https://github.com/org/r.git/': The requested URL returned error: 403"
	if hub.recordFixPRPushDenials(alice, "first", prs, reason) {
		t.Fatal("a bare 403 must not book a hold immediately")
	}
	if !hub.recordFixPRPushDenials(alice, "second", prs, reason) {
		t.Fatal("a second bare 403 should book a hold")
	}
}

func TestFixPushHold_CoalescedWriteDenial(t *testing.T) {
	hub, _ := covK2Hub(t)
	alice := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	alice.profile.ContributorID = "alice-id"
	prs := []WSFixPR{{Repo: "org/r", Number: 1}, {Repo: "org/r", Number: 2}}
	if !hub.recordFixPRPushDenials(alice, "coalesced", prs, "remote: Write access to repository not granted.") {
		t.Fatal("explicit denial must book holds")
	}
	for _, pr := range prs {
		if _, held := hub.contributorPushHeldLogin("alice", pr.Repo, pr.Number, time.Now()); !held {
			t.Errorf("PR %d was not held", pr.Number)
		}
	}
	views := hub.RepoPushHolds(time.Now())[alice.profile.ContributorID]
	if len(views) != 2 || views[0].PRNumber != 1 || views[1].PRNumber != 2 {
		t.Fatalf("operator view = %+v; want both PR holds", views)
	}
}
