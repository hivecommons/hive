package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// runningFailedCheckFix is org/r#7 waiting on its other checks at
// review-pending on head "abc", with a fix task running for a check that
// already failed on that head, described by summary and cause.
func runningFailedCheckFix(t *testing.T, summary string, cause fixqueue.Cause) (*lentPushHub, string) {
	t.Helper()
	lp := newLentPushHub(t, config.FixLentPushAlways)
	lp.hub.fixQueue().Enqueue("", fixqueue.Item{
		Repo: "org/r", Number: 7, HeadSHA: "abc", OpenedAt: time.Now().Add(-time.Hour),
		Summary: summary, Cause: cause,
	})
	lp.hub.rememberFixOwner("alice", fixqueue.Key("org/r", 7))
	msg := lp.hub.selectFixTask(lp.reader)
	if msg == nil {
		t.Fatal("setup: no fix task handed out")
	}
	lp.hub.deliverFixPushKey(lp.reader, msg.TaskID)
	lp.leaveRework("abc", stagelabels.ReviewPending, "check-pending")
	lp.store.NoteActivity(stagelabels.Key("org/r", 7), stagelabels.Activity{Head: "abc"})
	if _, live := lp.hub.liveFixDispatchFor("org/r", 7, time.Now()); !live || !lp.hub.fixTaskLent(msg.TaskID) {
		t.Fatal("setup: the fix task is not running with its push key")
	}
	return lp, msg.TaskID
}

// The reviewers approve the head while a worker repairs its failed check and
// other checks still run. Observed 2026-12-28 on hivecommons/hive#27766
// (hive v6): the running task was dropped and a second worker got the same
// head 9 seconds later.
func TestFixTaskForAFailedCheckSurvivesTheApproval(t *testing.T) {
	for _, tc := range []struct {
		name, summary string
		cause         fixqueue.Cause
	}{
		{"lane ask", laneReworkChecksLead + "test (rest 3/4)", fixqueue.Cause{}},
		{"diagnosis", "test (rest 3/4)", fixqueue.Cause{Check: "test (rest 3/4)"}},
	} {
		lp, task := runningFailedCheckFix(t, tc.summary, tc.cause)
		lp.leaveRework("abc", stagelabels.Reviewed, "check-pending")
		if _, live := lp.hub.liveFixDispatchFor("org/r", 7, time.Now()); !live {
			t.Errorf("%s: the approval dropped a fix task that works on a failed check", tc.name)
		}
		if !lp.hub.fixTaskLent(task) || len(lp.revokedKeys()) != 0 {
			t.Errorf("%s: the approval revoked the push key of a fix task that works on a failed check", tc.name)
		}
	}
}

// A new head, or checks that finished, still end such a task. In production
// the stage pass reports from the reviewed record on every pass while its
// reason still waits on a check (resolveNudge's reviewedWaitsOnCheck,
// pkg/github/automerge — TestResolveNudgeReportsFromReviewedOnEveryPass
// drives it); leaveRework stands in for that report here.
func TestFixTaskForAFailedCheckEndsWhenTheWaitIsOver(t *testing.T) {
	for _, tc := range []struct{ name, head, reason string }{
		{"new head", "def", "check-pending"},
		{"checks finished", "abc", "contributor-lane:soaking"},
	} {
		lp, task := runningFailedCheckFix(t, laneReworkChecksLead+"test (rest 3/4)", fixqueue.Cause{})
		lp.store.NoteActivity(stagelabels.Key("org/r", 7), stagelabels.Activity{Head: tc.head})
		lp.leaveRework(tc.head, stagelabels.Reviewed, tc.reason)
		if _, live := lp.hub.liveFixDispatchFor("org/r", 7, time.Now()); live {
			t.Errorf("%s: the fix task still runs", tc.name)
		}
		if lp.hub.fixTaskLent(task) || len(lp.revokedKeys()) != 1 {
			t.Errorf("%s: the push key was not revoked", tc.name)
		}
	}
}
