package dashboard

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
)

// The quota-as-wait rule on the fix-pr path (#26175, the hive-lite candidate
// the fork proved in tuna-os/hive-lite#213: "a usage limit used up tries").
// The issue path already books the provider-quota hold and counts nothing
// (contribute_quota_hold.go); these tests pin the fix-pr side: a task_failed
// whose reason is the provider refusing the contributor's account holds the
// contributor out of fix dispatch too, and the PRs return without counting a
// relay-delivery attempt, so one exhausted plan cannot burn a PR's three
// attempts in seconds and push it to the adoption path.

// fixQuotaReasons are refusal wordings a headless CLI puts in a task_failed
// reason: a quota that expires, and a CLI that cannot run at all.
var fixQuotaReasons = []struct{ name, reason string }{
	{"quota exhausted", quotaReasonNoReset},
	{"cli cannot run", "headless CLI exited with error: code 127: claude: command not found"},
}

func TestFixQuotaHold_RefusalReturnsPRsWithoutCountingAttempts(t *testing.T) {
	for _, tc := range fixQuotaReasons {
		t.Run(tc.name, func(t *testing.T) {
			hub, _ := covK2Hub(t)
			hub.taskRunLogFile = filepath.Join(t.TempDir(), taskRunLogFileName)
			got := captureFixDispatch(hub)
			hub.fixAckGrace = time.Millisecond
			alice := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
			s := &wsSession{h: hub, contributor: alice}

			if out := hub.Nudge(context.Background(), fixNudge("r", 1, "build")); out.Mode != string(fixqueue.ModeBoundary) {
				t.Fatalf("setup: nudge = %+v, want a boundary dispatch", out)
			}
			taskID := (*got)[0].TaskID
			s.handleTaskFailed(WSMessage{Type: "task_failed", TaskID: taskID, Reason: tc.reason})

			// The contributor is held out of all work, as the issue path
			// holds them.
			if _, held := hub.contributorQuotaHoldActive(identityOf(alice), time.Now()); !held {
				t.Fatal("a fix failure that is the provider refusing the account must book the quota hold")
			}
			// The PR went back without counting an attempt.
			queued := hub.FixQueueItems("alice")
			if len(queued) != 1 || queued[0].Attempts != 0 {
				t.Fatalf("queued = %+v, want the PR returned without counting an attempt", queued)
			}
			// The account's refusal is not charged to the model (#21751).
			hub.fixPushChecks.Wait()
			runs, _, err := readEffectiveModelRunsWithRework(hub.taskRunLogFile, 0)
			if err != nil || len(runs) != 1 || runs[0].FailureKind != TaskFailureKindEnvironment {
				t.Fatalf("runs = %+v, err = %v; want one run recorded as an environment failure", runs, err)
			}
			// The held relay is offered no fix...
			if msg := hub.selectFixTask(alice); msg != nil {
				t.Fatalf("a quota-held relay was offered a fix: %+v", msg)
			}
			// ...but another relay's ready still takes it (the queue is global).
			bob := fixConn(hub, "bob", fixCaps(capFixPRInterrupt), time.Now().Add(time.Second))
			msg := hub.selectFixTask(bob)
			if msg == nil || msg.Kind != taskKindFixPR || msg.Repo != "org/r" {
				t.Fatalf("another relay's ready = %+v, want the returned PR served", msg)
			}
		})
	}
}

// While the hold stands the contributor gets no fix-pr from any path: a
// nudge for their PR queues it (nothing was queued before), the held relay is
// sent nothing, and another relay takes it.
func TestFixQuotaHold_HeldContributorGetsNoFixDispatch(t *testing.T) {
	hub, _ := covK2Hub(t)
	got := captureFixDispatch(hub)
	hub.fixAckGrace = time.Millisecond
	alice := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	if _, booked := hub.bookContributorQuotaHold(alice, quotaReasonNoReset, time.Now()); !booked {
		t.Fatal("setup: hold not booked")
	}

	out := hub.Nudge(context.Background(), fixNudge("r", 1, "build"))
	if out.Mode != "queued" || out.QueueDepth == 0 {
		t.Fatalf("nudge while held = %+v, want the PR queued for another relay", out)
	}
	if len(*got) != 0 {
		t.Fatalf("a nudge while quota-held dispatched a fix-pr: %+v", *got)
	}
	if msg := hub.selectFixTask(alice); msg != nil {
		t.Fatalf("a quota-held relay was offered a fix: %+v", msg)
	}
	bob := fixConn(hub, "bob", fixCaps(capFixPRInterrupt), time.Now().Add(time.Second))
	if msg := hub.selectFixTask(bob); msg == nil || msg.Repo != "org/r" {
		t.Fatalf("another relay's ready = %+v, want the queued PR served", msg)
	}
}

// A fix failure on its merits still counts an attempt toward
// fixTaskMaxAttempts: the quota return is the exception, not a new default.
func TestFixQuotaHold_OrdinaryFailureStillCountsAttempts(t *testing.T) {
	hub, _ := covK2Hub(t)
	got := captureFixDispatch(hub)
	hub.fixAckGrace = time.Millisecond
	alice := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	s := &wsSession{h: hub, contributor: alice}

	if out := hub.Nudge(context.Background(), fixNudge("r", 1, "build")); out.Mode != string(fixqueue.ModeBoundary) {
		t.Fatalf("setup: nudge = %+v, want a boundary dispatch", out)
	}
	s.handleTaskFailed(WSMessage{Type: "task_failed", TaskID: (*got)[0].TaskID, Reason: "tests failed"})

	queued := hub.FixQueueItems("alice")
	if len(queued) != 1 || queued[0].Attempts != 1 {
		t.Fatalf("queued = %+v, want an ordinary failure to count an attempt", queued)
	}
	if _, held := hub.contributorQuotaHoldActive(identityOf(alice), time.Now()); held {
		t.Fatal("a failure on its merits must not book a quota hold")
	}
}
