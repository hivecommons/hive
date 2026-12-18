package dashboard

import (
	"slices"
	"testing"
	"time"
)

// contribute_task_park_test.go covers hivecommons/hive#24846 H14: task_park
// frees the connection's task slot while the lease stays on the pause clock.

func TestTaskPark_CapabilityFollowsPauseHold(t *testing.T) {
	hub, _ := covK2Hub(t)
	if caps := hub.advertisedServerCapabilities(); !slices.Contains(caps, capTaskParkV1) {
		t.Fatalf("default hub must advertise %s, got %v", capTaskParkV1, caps)
	}
	setPauseMaxHold(t, hub, 0)
	if caps := hub.advertisedServerCapabilities(); slices.Contains(caps, capTaskParkV1) {
		t.Fatalf("a hive that refuses pauses must not advertise %s: %v", capTaskParkV1, caps)
	}
}

func TestTaskPark_FreesTheSlotAndHoldsTheLease(t *testing.T) {
	hub, _ := covK2Hub(t)
	c := pauseTestConn("parker", "t-park", 60, 5)
	c.currentPrompt = "do the thing"
	pauseTestLease(t, hub, c)
	hub.mu.Lock()
	hub.connections["conn-park"] = c
	hub.mu.Unlock()
	s := &wsSession{h: hub, contributor: c}

	s.handleTaskPark(WSMessage{Type: "task_park", TaskID: "t-park", TaskGen: 5})

	c.mu.Lock()
	task, slot := c.currentTask, c.parked["t-park"]
	c.mu.Unlock()
	if task != nil {
		t.Fatal("task_park must free the connection's task slot")
	}
	if slot == nil || slot.gen != 5 || slot.prompt != "do the thing" || slot.task.Number != 60 {
		t.Fatalf("parked slot = %+v, want the task's state kept", slot)
	}
	l, ok := pauseTestLeaseOf(hub, c, "t-park")
	if !ok || l.pausedAt.IsZero() || !l.expiresAt.Equal(l.pausedAt.Add(time.Hour)) {
		t.Fatalf("a parked lease must run to paused_at+max hold, got %+v (ok=%v)", l, ok)
	}

	later := l.pausedAt.Add(wsTaskTimeout + 5*time.Minute)
	if n := hub.reclaimExpiredLeases(later); n != 0 {
		t.Fatalf("the backstop must not reclaim a parked task, reclaimed %d", n)
	}
	if n := hub.sweepParkedTasks(later); n != 0 {
		t.Fatalf("a parked task inside its hold must stay, released %d", n)
	}
	if _, ok := pauseTestLeaseOf(hub, c, "t-park"); !ok {
		t.Fatal("a parked lease inside its hold must survive the sweep")
	}
	if hub.isTaskInFailureCooldown("myorg/repo1", 60) {
		t.Fatal("parking must book no failure")
	}
}

func TestTaskPark_RefusesATaskTheConnectionDoesNotHold(t *testing.T) {
	hub, _ := covK2Hub(t)
	c := pauseTestConn("parker", "t-held", 61, 3)
	s := &wsSession{h: hub, contributor: c}
	s.handleTaskPark(WSMessage{Type: "task_park", TaskID: "t-other", TaskGen: 3})
	c.mu.Lock()
	task, n := c.currentTask, len(c.parked)
	c.mu.Unlock()
	if task == nil || n != 0 {
		t.Fatalf("a park for another task must change nothing, got task=%v parked=%d", task, n)
	}

	setPauseMaxHold(t, hub, 0)
	s.handleTaskPark(WSMessage{Type: "task_park", TaskID: "t-held", TaskGen: 3})
	c.mu.Lock()
	task, n = c.currentTask, len(c.parked)
	c.mu.Unlock()
	if task == nil || n != 0 {
		t.Fatalf("a hive that refuses pauses must refuse a park, got task=%v parked=%d", task, n)
	}
}

func TestTaskPark_UnparkNeedsAFreeSlot(t *testing.T) {
	hub, _ := covK2Hub(t)
	c := pauseTestConn("parker", "t-up", 62, 8)
	pauseTestLease(t, hub, c)
	s := &wsSession{h: hub, contributor: c}
	s.handleTaskPark(WSMessage{Type: "task_park", TaskID: "t-up", TaskGen: 8})

	s.handleTaskUnpark(WSMessage{Type: "task_unpark", TaskID: "t-nope"})
	c.mu.Lock()
	c.currentTask = &WSTaskAssign{TaskID: "t-new", Repo: "myorg/repo2", Number: 7}
	c.mu.Unlock()
	s.handleTaskUnpark(WSMessage{Type: "task_unpark", TaskID: "t-up"})
	c.mu.Lock()
	cur, parked := c.currentTask, c.parked["t-up"]
	c.mu.Unlock()
	if cur == nil || cur.TaskID != "t-new" || parked == nil {
		t.Fatalf("a busy slot must refuse the unpark, got current=%v parked=%v", cur, parked)
	}

	c.mu.Lock()
	c.currentTask = nil
	c.mu.Unlock()
	s.handleTaskUnpark(WSMessage{Type: "task_unpark", TaskID: "t-up"})
	c.mu.Lock()
	cur, gen, left := c.currentTask, c.currentTaskGen, len(c.parked)
	minted := c.tokenMintedAt
	c.mu.Unlock()
	if cur == nil || cur.TaskID != "t-up" || gen != 8 || left != 0 {
		t.Fatalf("unpark must restore the task and its generation, got task=%v gen=%d parked=%d", cur, gen, left)
	}
	if time.Since(minted) < wsTokenRefreshPeriod {
		t.Fatalf("unpark must make the credential due for a refresh, minted %v", minted)
	}
	l, ok := pauseTestLeaseOf(hub, c, "t-up")
	if !ok || !l.pausedAt.IsZero() {
		t.Fatalf("an unparked lease must drop its pause clock, got %+v (ok=%v)", l, ok)
	}
}

func TestTaskPark_ExpiryAndReleaseBookNoFailure(t *testing.T) {
	hub, _ := covK2Hub(t)
	c := pauseTestConn("parker", "t-exp", 63, 4)
	pauseTestLease(t, hub, c)
	hub.mu.Lock()
	hub.connections["conn-exp"] = c
	hub.mu.Unlock()
	s := &wsSession{h: hub, contributor: c}
	s.handleTaskPark(WSMessage{Type: "task_park", TaskID: "t-exp", TaskGen: 4})
	l, _ := pauseTestLeaseOf(hub, c, "t-exp")

	if n := hub.sweepParkedTasks(l.pausedAt.Add(time.Hour + time.Second)); n != 1 {
		t.Fatalf("a parked task past the maximum hold must be released, released %d", n)
	}
	c.mu.Lock()
	left := len(c.parked)
	c.mu.Unlock()
	if left != 0 {
		t.Fatal("an expired parked task must leave the slot table")
	}
	if _, ok := pauseTestLeaseOf(hub, c, "t-exp"); ok {
		t.Fatal("an expired parked task must lose its lease")
	}
	if hub.isTaskInFailureCooldown("myorg/repo1", 63) || hub.inReclaimCooldown(identityOf(c), "myorg/repo1#63") {
		t.Fatal("an expired parked task must book no cooldown")
	}

	c.mu.Lock()
	c.currentTask = &WSTaskAssign{TaskID: "t-rel", Repo: "myorg/repo1", Number: 64}
	c.currentTaskGen = 6
	c.mu.Unlock()
	pauseTestLease(t, hub, c)
	s.handleTaskPark(WSMessage{Type: "task_park", TaskID: "t-rel", TaskGen: 6})
	s.handleTaskRelease(WSMessage{Type: "task_release", TaskID: "t-rel", Reason: taskReleaseReasonHandBack})
	c.mu.Lock()
	left = len(c.parked)
	c.mu.Unlock()
	if left != 0 {
		t.Fatal("task_release on a parked task must release it")
	}
	if _, ok := pauseTestLeaseOf(hub, c, "t-rel"); ok {
		t.Fatal("a released parked task must lose its lease")
	}
	if hub.isTaskInFailureCooldown("myorg/repo1", 64) {
		t.Fatal("a parked hand-back must book no failure")
	}
}
