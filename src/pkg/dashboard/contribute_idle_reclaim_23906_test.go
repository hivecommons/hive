package dashboard

import (
	"testing"
	"time"
)

// hivecommons/hive#23906: one relay's quick no-PR drop used to hold a fresh
// issue from EVERY contributor for four hours. A known contributor's idle
// drop now keeps that contributor off the issue (the reclaim cooldown) and
// holds it from everyone else only for the short failure window; the
// escalating global hold waits until several different contributors have
// dropped it.

const idleReclaimRepo = "myorg/repo"

func completeIdleNoSignal(hub *ContributeWSHub, c *ContributorConnection, task *WSTaskAssign) {
	(&wsSession{h: hub, contributor: c}).handleTaskComplete(WSMessage{
		Type: "task_complete", TaskID: task.TaskID, Result: "completed",
	})
}

func ageCompletion(hub *ContributeWSHub, key string, by time.Duration) {
	hub.completedMu.Lock()
	hub.completedTasks[key] = time.Now().Add(-by)
	hub.completedMu.Unlock()
}

func TestIdleNoPRDropHoldsOnlyTheDropper(t *testing.T) {
	hub, s := covK2Hub(t)
	pushHoldRepos(s, []int{601}, nil)
	a := streakConn("ct-idle-a")
	key := noPRKey(idleReclaimRepo, 601)

	completeIdleNoSignal(hub, a, pushHoldAssign(a, idleReclaimRepo, 601))

	if got, want := recordedCooldown(t, hub, key), failedTaskCooldownMinutes*time.Minute; got != want {
		t.Fatalf("one contributor's idle drop booked a %v hold for everyone, want %v", got, want)
	}
	if !hub.inReclaimCooldown(identityOf(a), key) {
		t.Fatal("the contributor that dropped the issue must be kept off it")
	}

	ageCompletion(hub, key, (failedTaskCooldownMinutes+1)*time.Minute)
	if msg := hub.selectTask(a); msg != nil && msg.Type == "task_assign" && msg.Number == 601 {
		t.Fatalf("the dropping contributor was handed the issue straight back: %+v", msg)
	}
	assignedIssue(t, hub, streakConn("ct-idle-b"), idleReclaimRepo, 601)
}

func TestIdleNoPRLadderCountsDistinctContributors(t *testing.T) {
	hub, _ := covK2Hub(t)
	key := noPRKey(idleReclaimRepo, 602)
	short := failedTaskCooldownMinutes * time.Minute
	base := completedNoPRCooldownHours * time.Hour

	drop := func(account string) time.Duration {
		hub.markIdleNoPRCompletionFor(account, account, key, account, "", "")
		return recordedCooldown(t, hub, key)
	}
	for i := 0; i < 3; i++ {
		if got := drop("ct-same"); got != short {
			t.Fatalf("repeat drop %d by one contributor booked %v, want %v: one account must not climb the ladder", i+1, got, short)
		}
	}
	if got := drop("ct-second"); got != base {
		t.Fatalf("a second contributor's drop booked %v, want the ladder's first rung %v", got, base)
	}
	if got := drop("ct-third"); got != 2*base {
		t.Fatalf("a third contributor's drop booked %v, want %v", got, 2*base)
	}
	if got := drop("ct-second"); got != 2*base {
		t.Fatalf("a repeat drop by a counted contributor booked %v, want %v unchanged", got, 2*base)
	}
}

func TestEvidenceLessIdleDropIsBookedLikeAFailure(t *testing.T) {
	hub, _ := covK2Hub(t)
	key := noPRKey(idleReclaimRepo, 603)

	for i, account := range []string{"ct-crash-a", "ct-crash-b", "ct-crash-c"} {
		hub.markIdleNoPRCompletionFor(account, account, key, account, "", completionSignalChromeIdle)
		if got, want := recordedCooldown(t, hub, key), failedTaskCooldownMinutes*time.Minute; got != want {
			t.Fatalf("drop %d: an exit without a conclusion booked %v, want %v", i+1, got, want)
		}
		if got := hub.recentFailureCountKey(key); got != i+1 {
			t.Fatalf("drop %d: failure count %d, want %d", i+1, got, i+1)
		}
		if !hub.inReclaimCooldown(account, key) {
			t.Fatalf("drop %d: the contributor must be kept off the issue", i+1)
		}
	}
	hub.completedMu.Lock()
	_, streak := hub.noPRStreaks[key]
	hub.completedMu.Unlock()
	if streak {
		t.Fatal("an exit without a conclusion must not step the no-PR ladder")
	}
	hub.completedMu.Lock()
	hub.failedTasks[key] = time.Now().Add(-(failedTaskCooldownMinutes + 1) * time.Minute)
	hub.completedMu.Unlock()
	if !hub.isTaskInFailureCooldownKey(key) {
		t.Fatal("repeated exits without a conclusion must reach quarantine, as task_failed does")
	}
}

func TestIdleNoPRDropWithReclaimOffKeepsGlobalHold(t *testing.T) {
	hub, s := covK2Hub(t)
	s.deps.Config.Governor.Claims.ReclaimCooldownS = -1
	key := noPRKey(idleReclaimRepo, 604)

	hub.markIdleNoPRCompletionFor("ct-a", "ct-a", key, "ct-a", "", "")
	if got, want := recordedCooldown(t, hub, key), completedNoPRCooldownHours*time.Hour; got != want {
		t.Fatalf("with no reclaim cooldown to lean on, the drop booked %v, want the global %v", got, want)
	}
}
