package dashboard

import (
	"context"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// runningLentFix is org/r#7 in stage 072 on head "abc" with its fix task
// handed to a relay and the push key delivered.
func runningLentFix(t *testing.T) (*lentPushHub, string) {
	t.Helper()
	lp := newLentPushHub(t, config.FixLentPushAlways)
	lp.enqueue()
	lp.hub.rememberFixOwner("alice", fixqueue.Key("org/r", 7))
	msg := lp.hub.selectFixTask(lp.reader)
	if msg == nil {
		t.Fatal("setup: no fix task handed out")
	}
	lp.hub.deliverFixPushKey(lp.reader, msg.TaskID)
	if _, live := lp.hub.liveFixDispatchFor("org/r", 7, time.Now()); !live || !lp.hub.fixTaskLent(msg.TaskID) {
		t.Fatal("setup: the fix task is not running with its push key")
	}
	return lp, msg.TaskID
}

// leaveRework records the stage the pass moved org/r#7 to and tells the hub,
// in the order the stage pass does it.
func (lp *lentPushHub) leaveRework(head string, stage stagelabels.Stage, reason string) {
	lp.store.ObserveHead(stagelabels.Key("org/r", 7), head, stage, reason)
	lp.hub.Resolve(context.Background(), "org", "r", 7)
	lp.hub.endStaleFixPushKeys(lp.hub.fixQueue())
}

// Observed 2026-12-26 on hivecommons/hive#27100 (hive v6): a label started a
// short check on the same head, so the PR read check-pending for two minutes.
// The running fix task was dropped and its push key revoked 12 seconds after
// delivery, and the loop guard then parked the PR under the worker.
func TestFixTaskSurvivesAPendingCheckOnTheSameHead(t *testing.T) {
	for _, reason := range []string{"check-pending", "required-check-pending:build", "status-pending",
		`ci-reporting-unverified:check="build" head-read: api-http-502 (permission/rate-limit/unavailable; not a CI verdict) owner-action-required`} {
		lp, task := runningLentFix(t)
		lp.leaveRework("abc", stagelabels.ReviewPending, reason)
		if _, live := lp.hub.liveFixDispatchFor("org/r", 7, time.Now()); !live {
			t.Fatalf("%s on the same head dropped the running fix task", reason)
		}
		if !lp.hub.fixTaskLent(task) || len(lp.revokedKeys()) != 0 {
			t.Fatalf("%s on the same head revoked the running task's push key", reason)
		}
	}
}

// A pending reason can be rewritten while the check still runs: an API read
// error on the head or workflow run replaces it with
// ci-reporting-unverified:… (commit_ci.go), which says nothing about whether
// the check finished. The keep must read it as still waiting — dropping the
// running task and revoking its key mid-check is the hivecommons/hive#27136
// drop again (review of hivecommons/hive#27141).
func TestFixTaskSurvivesAnUnverifiedReadOfThePendingCheck(t *testing.T) {
	lp, task := runningLentFix(t)
	lp.leaveRework("abc", stagelabels.ReviewPending, "check-pending")
	if _, live := lp.hub.liveFixDispatchFor("org/r", 7, time.Now()); !live {
		t.Fatal("setup: the pending check dropped the running fix task")
	}
	// Same stage, so no hop is appended: only the record's reason flips.
	lp.leaveRework("abc", stagelabels.ReviewPending,
		`ci-reporting-unverified:check="build" workflow-runs: api-http-502 (permission/rate-limit/unavailable; not a CI verdict) owner-action-required`)
	if _, live := lp.hub.liveFixDispatchFor("org/r", 7, time.Now()); !live {
		t.Error("an unverified read of the still-running check dropped the fix task")
	}
	if !lp.hub.fixTaskLent(task) || len(lp.revokedKeys()) != 0 {
		t.Error("an unverified read of the still-running check revoked the push key")
	}
}

// The explicit counter-case: a confirmed reporting stall
// (ci-reporting-stalled:…) is a terminal workflow still reporting an
// unfinished blocking check, past the propagation grace. The check has
// provably stopped and cannot finish without an owner-authorized rerun, so
// the wait is over — the task ends and the key is revoked instead of riding
// the worker's lease on a head whose CI is wedged (review of
// hivecommons/hive#27141).
func TestFixTaskEndsWhenThePendingCheckStalledOut(t *testing.T) {
	lp, task := runningLentFix(t)
	lp.leaveRework("abc", stagelabels.ReviewPending, "check-pending")
	if _, live := lp.hub.liveFixDispatchFor("org/r", 7, time.Now()); !live {
		t.Fatal("setup: the pending check dropped the running fix task")
	}
	// Same stage, so no hop is appended: only the record's reason flips.
	lp.leaveRework("abc", stagelabels.ReviewPending,
		`ci-reporting-stalled:check="build" check-id=42 run=9 attempt=1 job=7 check-state=in_progress job-state=completed job-result="" workflow="build.yml" owner-action-required`)
	if _, live := lp.hub.liveFixDispatchFor("org/r", 7, time.Now()); live {
		t.Error("the fix task still runs after the check stalled out")
	}
	if lp.hub.fixTaskLent(task) || len(lp.revokedKeys()) != 1 {
		t.Error("the push key was not revoked after the check stalled out")
	}
}

// A new head, or a head that no longer needs the fix, still ends the task.
func TestFixTaskEndsWhenThePullRequestLeftRework(t *testing.T) {
	for _, tc := range []struct {
		name, head string
		stage      stagelabels.Stage
		reason     string
	}{
		{"new head", "def", stagelabels.ReviewPending, "check-pending"},
		{"reviewed", "abc", stagelabels.Reviewed, "contributor-lane:soaking"},
		{"waiting for review", "abc", stagelabels.ReviewPending, "review-gate:awaiting-review-approval"},
	} {
		lp, task := runningLentFix(t)
		lp.leaveRework(tc.head, tc.stage, tc.reason)
		if _, live := lp.hub.liveFixDispatchFor("org/r", 7, time.Now()); live {
			t.Errorf("%s: the fix task still runs", tc.name)
		}
		if lp.hub.fixTaskLent(task) || len(lp.revokedKeys()) != 1 {
			t.Errorf("%s: the push key was not revoked", tc.name)
		}
	}
}

// The task a pending check kept ends when the checks finish and the PR
// moves on from review-pending: the stage pass reports that move too
// (resolveNudge), so the worker cannot push a new head over a green or
// reviewed one while its lease runs out (review of hivecommons/hive#27141).
func TestFixTaskEndsWhenThePendingCheckFinished(t *testing.T) {
	lp, task := runningLentFix(t)
	lp.leaveRework("abc", stagelabels.ReviewPending, "check-pending")
	if _, live := lp.hub.liveFixDispatchFor("org/r", 7, time.Now()); !live {
		t.Fatal("setup: the pending check dropped the running fix task")
	}
	lp.leaveRework("abc", stagelabels.Reviewed, "contributor-lane:soaking")
	if _, live := lp.hub.liveFixDispatchFor("org/r", 7, time.Now()); live {
		t.Error("the fix task still runs after the PR left review-pending")
	}
	if lp.hub.fixTaskLent(task) || len(lp.revokedKeys()) != 1 {
		t.Error("the push key was not revoked after the PR left review-pending")
	}
}

// The task a pending check kept also ends when the check finished green and
// the PR stays at 050 waiting only on review: the reason flips to
// review-gate:… at the same stage, which appends no hop, so the sink must
// read the record's current reason and not just the hop (review of
// hivecommons/hive#27141).
func TestFixTaskEndsWhenAPendingCheckWentGreenAtReviewPending(t *testing.T) {
	lp, task := runningLentFix(t)
	lp.leaveRework("abc", stagelabels.ReviewPending, "check-pending")
	if _, live := lp.hub.liveFixDispatchFor("org/r", 7, time.Now()); !live {
		t.Fatal("setup: the pending check dropped the running fix task")
	}
	lp.leaveRework("abc", stagelabels.ReviewPending, "review-gate:awaiting-review-approval")
	if _, live := lp.hub.liveFixDispatchFor("org/r", 7, time.Now()); live {
		t.Error("the fix task still runs after the check finished green and only review is owed")
	}
	if lp.hub.fixTaskLent(task) || len(lp.revokedKeys()) != 1 {
		t.Error("the push key was not revoked after the check finished green and only review is owed")
	}
}

// The task a pending check kept ends when the PR moved to a newer head: the
// dispatch works on the head the keep was granted for, and a check running
// on another head says nothing about it (review of hivecommons/hive#27141).
func TestFixTaskEndsWhenTheHeadMovedUnderAPendingCheck(t *testing.T) {
	lp, task := runningLentFix(t)
	lp.leaveRework("abc", stagelabels.ReviewPending, "check-pending")
	if _, live := lp.hub.liveFixDispatchFor("org/r", 7, time.Now()); !live {
		t.Fatal("setup: the pending check dropped the running fix task")
	}
	// A later pass sees the new head with its own check pending: same stage,
	// so no hop is appended, and the activity note records the PR's head.
	lp.store.ObserveHead(stagelabels.Key("org/r", 7), "def", stagelabels.ReviewPending, "check-pending")
	lp.store.NoteActivity(stagelabels.Key("org/r", 7), stagelabels.Activity{Head: "def"})
	lp.hub.Resolve(context.Background(), "org", "r", 7)
	lp.hub.endStaleFixPushKeys(lp.hub.fixQueue())
	if _, live := lp.hub.liveFixDispatchFor("org/r", 7, time.Now()); live {
		t.Error("the fix task still runs after the PR moved to a newer head")
	}
	if lp.hub.fixTaskLent(task) || len(lp.revokedKeys()) != 1 {
		t.Error("the push key was not revoked after the PR moved to a newer head")
	}
}

// A fix handed out while the PR already waits on a check, on a head newer
// than the one it left 072 on, works on the PR's own head: a stage pass that
// sees the check still running must not drop it. Observed 2026-12-28 on
// hivecommons/hive#27688 (hive v6): the dropped task's worker kept going and
// a second relay got the same head 12 seconds later.
func TestFixTaskOnANewerHeadSurvivesItsPendingCheck(t *testing.T) {
	lp, task := runningLentFix(t)
	key := stagelabels.Key("org/r", 7)
	// The PR left 072 on an older head; the running task's head "abc" came
	// later, at the same stage, so the last hop still names the older head.
	lp.store.ObserveHead(key, "old", stagelabels.ReviewPending, "check-pending")
	lp.store.NoteActivity(key, stagelabels.Activity{Head: "abc"})
	lp.leaveRework("abc", stagelabels.ReviewPending, "check-pending")
	if _, live := lp.hub.liveFixDispatchFor("org/r", 7, time.Now()); !live {
		t.Fatal("a pending check on the running task's own head dropped the task")
	}
	if !lp.hub.fixTaskLent(task) || len(lp.revokedKeys()) != 0 {
		t.Fatal("a pending check on the running task's own head revoked its push key")
	}
}
