package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// runningReviewAskFix is org/r#7 waiting on a check at review-pending on head
// "abc", with a fix task running for what a reviewer asked on that head.
func runningReviewAskFix(t *testing.T) (*lentPushHub, string) {
	t.Helper()
	lp := newLentPushHub(t, config.FixLentPushAlways)
	lp.hub.fixQueue().Enqueue("", fixqueue.Item{
		Repo: "org/r", Number: 7, HeadSHA: "abc", OpenedAt: time.Now().Add(-time.Hour),
		Summary: laneReworkReviewLead + "; review finding (correctness): the toggle is not checked",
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

// The checks finish while the worker repairs what a reviewer asked for on the
// same head, and the stage pass has not read that review yet. Observed
// 2026-12-28 on hivecommons/hive#27688 (hive v6): the running task was dropped
// and a second worker got the same head and the same ask 6 seconds later.
func TestFixTaskForAReviewAskSurvivesTheChecksFinishing(t *testing.T) {
	lp, task := runningReviewAskFix(t)
	lp.leaveRework("abc", stagelabels.ReviewPending, "contributor-lane:no-verdict")
	if _, live := lp.hub.liveFixDispatchFor("org/r", 7, time.Now()); !live {
		t.Fatal("the finished checks dropped a fix task that works on a review finding")
	}
	if !lp.hub.fixTaskLent(task) || len(lp.revokedKeys()) != 0 {
		t.Fatal("the finished checks revoked the push key of a fix task that works on a review finding")
	}
}

// A new head, or a head the reviewers let through, still ends such a task.
func TestFixTaskForAReviewAskEndsWhenTheAskIsOver(t *testing.T) {
	for _, tc := range []struct {
		name, head string
		stage      stagelabels.Stage
		reason     string
	}{
		{"new head", "def", stagelabels.ReviewPending, "contributor-lane:no-verdict"},
		{"reviewed", "abc", stagelabels.Reviewed, "contributor-lane:soaking"},
	} {
		lp, task := runningReviewAskFix(t)
		lp.store.NoteActivity(stagelabels.Key("org/r", 7), stagelabels.Activity{Head: tc.head})
		lp.leaveRework(tc.head, tc.stage, tc.reason)
		if _, live := lp.hub.liveFixDispatchFor("org/r", 7, time.Now()); live {
			t.Errorf("%s: the fix task still runs", tc.name)
		}
		if lp.hub.fixTaskLent(task) || len(lp.revokedKeys()) != 1 {
			t.Errorf("%s: the push key was not revoked", tc.name)
		}
	}
}
