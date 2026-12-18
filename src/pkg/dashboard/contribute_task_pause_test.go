package dashboard

import (
	"slices"
	"testing"
	"time"
)

// contribute_task_pause_test.go covers hivecommons/hive#24537: the paused task
// state (task_pause_v1) with the hive's maximum hold, and the explicit
// hand-back (task_release_v1).

func pauseTestConn(user, taskID string, number int, gen uint64) *ContributorConnection {
	return &ContributorConnection{
		profile:        &ContributorProfile{GitHubUsername: user, ContributorID: "c-" + user, TrustTier: "contributor"},
		currentTask:    &WSTaskAssign{TaskID: taskID, Repo: "myorg/repo1", Number: number},
		currentTaskGen: gen,
		lastLeaseRenew: time.Now(),
		lastPong:       time.Now(),
	}
}

func pauseTestLease(t *testing.T, hub *ContributeWSHub, c *ContributorConnection) {
	t.Helper()
	if err := hub.recordLease(identityOf(c), c.currentTask.TaskID, c.currentTask.Repo, c.currentTask.Number, "contributor", c.currentTaskGen, time.Now()); err != nil {
		t.Fatalf("recordLease: %v", err)
	}
}

func pauseTestLeaseOf(hub *ContributeWSHub, c *ContributorConnection, taskID string) (taskLease, bool) {
	hub.leaseMu.Lock()
	defer hub.leaseMu.Unlock()
	l := hub.leaseForLocked(identityOf(c), taskID)
	if l == nil {
		return taskLease{}, false
	}
	return *l, true
}

func setPauseMaxHold(t *testing.T, hub *ContributeWSHub, seconds int) {
	t.Helper()
	if hub.server == nil || hub.server.deps == nil || hub.server.deps.Config == nil {
		t.Fatal("test hub has no config")
	}
	hub.server.deps.Config.Contribute.PauseMaxHoldS = &seconds
}

func TestTaskPause_CapabilitiesAdvertised(t *testing.T) {
	hub, _ := covK2Hub(t)
	caps := hub.advertisedServerCapabilities()
	if !slices.Contains(caps, capTaskPauseV1) || !slices.Contains(caps, capTaskReleaseV1) {
		t.Fatalf("default hub must advertise %s and %s, got %v", capTaskPauseV1, capTaskReleaseV1, caps)
	}
	if got := hub.taskPauseMaxHold(); got != time.Hour {
		t.Fatalf("default maximum hold = %v, want 1h", got)
	}

	setPauseMaxHold(t, hub, 0)
	caps = hub.advertisedServerCapabilities()
	if slices.Contains(caps, capTaskPauseV1) {
		t.Fatalf("a hive that refuses pauses must not advertise %s: %v", capTaskPauseV1, caps)
	}
	if !slices.Contains(caps, capTaskReleaseV1) {
		t.Fatalf("hand-back stays advertised when pauses are refused: %v", caps)
	}
}

func TestTaskPause_HoldsLeaseAndSkipsBackstop(t *testing.T) {
	hub, _ := covK2Hub(t)
	c := pauseTestConn("pauser", "t-pause", 42, 7)
	pauseTestLease(t, hub, c)
	hub.mu.Lock()
	hub.connections["conn-pause"] = c
	hub.mu.Unlock()

	(&wsSession{h: hub, contributor: c}).handleTaskPaused(WSMessage{Type: "task_paused", TaskID: "t-pause", TaskGen: 7})

	c.mu.Lock()
	paused := c.pausedLocked()
	pausedAt := c.pausedAt
	c.mu.Unlock()
	if !paused {
		t.Fatal("task_paused for the held task must pause it")
	}
	l, ok := pauseTestLeaseOf(hub, c, "t-pause")
	if !ok || l.pausedAt.IsZero() || !l.expiresAt.Equal(l.pausedAt.Add(time.Hour)) {
		t.Fatalf("paused lease must run to paused_at+max hold, got %+v (ok=%v)", l, ok)
	}

	// Past the progress lease but inside the hold: the backstop leaves it alone.
	later := pausedAt.Add(wsTaskTimeout + 5*time.Minute)
	if n := hub.reclaimExpiredLeases(later); n != 0 {
		t.Fatalf("the wedged-task backstop must skip a paused task, reclaimed %d", n)
	}
	if n := hub.sweepPausedTasks(later); n != 0 {
		t.Fatalf("a pause inside its hold must not be released, released %d", n)
	}
	hub.pruneExpiredLeases(later)
	if _, ok := pauseTestLeaseOf(hub, c, "t-pause"); !ok {
		t.Fatal("a paused lease inside its hold must survive the prune")
	}
	c.mu.Lock()
	still := c.currentTask
	c.mu.Unlock()
	if still == nil {
		t.Fatal("a paused task inside its hold must stay held")
	}
	if hub.isTaskInFailureCooldown("myorg/repo1", 42) {
		t.Fatal("pausing must book no failure")
	}
}

func TestTaskPause_ExpiryReleasesWithoutFailure(t *testing.T) {
	hub, _ := covK2Hub(t)
	c := pauseTestConn("expirer", "t-exp", 43, 4)
	pauseTestLease(t, hub, c)
	hub.mu.Lock()
	hub.connections["conn-exp"] = c
	hub.mu.Unlock()
	(&wsSession{h: hub, contributor: c}).handleTaskPaused(WSMessage{Type: "task_paused", TaskID: "t-exp", TaskGen: 4})
	c.mu.Lock()
	pausedAt := c.pausedAt
	c.mu.Unlock()

	if n := hub.sweepPausedTasks(pausedAt.Add(time.Hour + time.Second)); n != 1 {
		t.Fatalf("a pause past the maximum hold must be released, released %d", n)
	}
	c.mu.Lock()
	task, gen, paused := c.currentTask, c.currentTaskGen, c.pausedLocked()
	c.mu.Unlock()
	if task != nil || paused {
		t.Fatalf("expired pause must clear the task, got task=%+v paused=%v", task, paused)
	}
	if gen == 4 {
		t.Fatal("expired pause must bump the generation")
	}
	if _, ok := pauseTestLeaseOf(hub, c, "t-exp"); ok {
		t.Fatal("expired pause must revoke the lease")
	}
	if hub.isTaskInFailureCooldown("myorg/repo1", 43) {
		t.Fatal("expired pause must book no failure cooldown")
	}
	if hub.inReclaimCooldown(identityOf(c), "myorg/repo1#43") {
		t.Fatal("expired pause must book no reclaim cooldown")
	}
}

func TestTaskPause_ResumeRestoresProgressLease(t *testing.T) {
	hub, _ := covK2Hub(t)
	c := pauseTestConn("resumer", "t-res", 44, 2)
	pauseTestLease(t, hub, c)
	s := &wsSession{h: hub, contributor: c}
	s.handleTaskPaused(WSMessage{Type: "task_paused", TaskID: "t-res", TaskGen: 2})
	s.handleTaskResumed(WSMessage{Type: "task_resumed", TaskID: "t-res", TaskGen: 2})

	c.mu.Lock()
	paused := c.pausedLocked()
	renewed := c.lastLeaseRenew
	c.mu.Unlock()
	if paused {
		t.Fatal("task_resumed must end the pause")
	}
	l, ok := pauseTestLeaseOf(hub, c, "t-res")
	if !ok || !l.pausedAt.IsZero() {
		t.Fatalf("resumed lease must drop its pause clock, got %+v (ok=%v)", l, ok)
	}
	if l.expiresAt.After(renewed.Add(leaseTTL + time.Second)) {
		t.Fatalf("resumed lease must go back on leaseTTL, expires %v", l.expiresAt)
	}
	hub.mu.Lock()
	hub.connections["conn-res"] = c
	hub.mu.Unlock()
	if n := hub.reclaimExpiredLeases(renewed.Add(wsTaskTimeout + time.Minute)); n != 1 {
		t.Fatalf("after resume the backstop watches the task again, reclaimed %d", n)
	}
}

func TestTaskPause_SurvivesReconnectWithoutResettingHold(t *testing.T) {
	hub, _ := covK2Hub(t)
	first := pauseTestConn("flapper", "t-flap", 45, 9)
	pauseTestLease(t, hub, first)
	(&wsSession{h: hub, contributor: first}).handleTaskPaused(WSMessage{Type: "task_paused", TaskID: "t-flap", TaskGen: 9})
	first.mu.Lock()
	original := first.pausedAt
	first.mu.Unlock()

	// The relay reconnects, re-adopts the task on the same lease, and
	// re-states the pause.
	time.Sleep(10 * time.Millisecond)
	second := pauseTestConn("flapper", "t-flap", 45, 9)
	if err := hub.renewLease(identityOf(second), "t-flap", time.Now()); err != nil {
		t.Fatalf("renewLease: %v", err)
	}
	(&wsSession{h: hub, contributor: second}).handleTaskPaused(WSMessage{Type: "task_paused", TaskID: "t-flap", TaskGen: 9})
	second.mu.Lock()
	restated := second.pausedAt
	second.mu.Unlock()
	if !restated.Equal(original) {
		t.Fatalf("a re-stated pause must keep the original paused_at %v, got %v", original, restated)
	}
	l, ok := pauseTestLeaseOf(hub, second, "t-flap")
	if !ok || !l.expiresAt.Equal(original.Add(time.Hour)) {
		t.Fatalf("reconnect must not extend the hold, lease %+v (ok=%v)", l, ok)
	}
}

func TestTaskPause_RefusedWhenMaxHoldZero(t *testing.T) {
	hub, _ := covK2Hub(t)
	setPauseMaxHold(t, hub, 0)
	c := pauseTestConn("refused", "t-ref", 46, 3)
	pauseTestLease(t, hub, c)
	(&wsSession{h: hub, contributor: c}).handleTaskPaused(WSMessage{Type: "task_paused", TaskID: "t-ref", TaskGen: 3})
	c.mu.Lock()
	paused := c.pausedLocked()
	c.mu.Unlock()
	if paused {
		t.Fatal("a hive with pause_max_hold_s 0 must not pause the task")
	}
}

func TestTaskPause_OtherTaskIgnored(t *testing.T) {
	hub, _ := covK2Hub(t)
	c := pauseTestConn("other", "t-mine", 47, 3)
	pauseTestLease(t, hub, c)
	s := &wsSession{h: hub, contributor: c}
	s.handleTaskPaused(WSMessage{Type: "task_paused", TaskID: "t-not-mine", TaskGen: 3})
	s.handleTaskPaused(WSMessage{Type: "task_paused", TaskID: "t-mine", TaskGen: 2})
	c.mu.Lock()
	paused := c.pausedLocked()
	c.mu.Unlock()
	if paused {
		t.Fatal("a pause naming another task or a stale generation must be ignored")
	}
}

func TestTaskRelease_ReleasesWithoutFailureOrCooldown(t *testing.T) {
	hub, _ := covK2Hub(t)
	c := pauseTestConn("leaver", "t-rel", 48, 5)
	pauseTestLease(t, hub, c)
	(&wsSession{h: hub, contributor: c}).handleTaskRelease(WSMessage{Type: "task_release", TaskID: "t-rel", TaskGen: 5, Reason: "contributor_quit"})

	c.mu.Lock()
	task, gen := c.currentTask, c.currentTaskGen
	c.mu.Unlock()
	if task != nil {
		t.Fatalf("task_release must clear the task, got %+v", task)
	}
	if gen == 5 {
		t.Fatal("task_release must bump the generation")
	}
	if _, ok := pauseTestLeaseOf(hub, c, "t-rel"); ok {
		t.Fatal("task_release must revoke the lease")
	}
	if hub.isTaskInFailureCooldown("myorg/repo1", 48) {
		t.Fatal("task_release must book no failure cooldown")
	}
	if hub.inReclaimCooldown(identityOf(c), "myorg/repo1#48") {
		t.Fatal("task_release must book no reclaim cooldown")
	}
}

func TestTaskRelease_StaleGenerationIgnored(t *testing.T) {
	hub, _ := covK2Hub(t)
	c := pauseTestConn("stale", "t-stale", 49, 8)
	c.sawTaskGen = true
	pauseTestLease(t, hub, c)
	(&wsSession{h: hub, contributor: c}).handleTaskRelease(WSMessage{Type: "task_release", TaskID: "t-stale", TaskGen: 6})
	c.mu.Lock()
	task := c.currentTask
	c.mu.Unlock()
	if task == nil {
		t.Fatal("a task_release under a stale generation must not release the task")
	}
}

func TestTaskRelease_IssueReassignableAtOnce(t *testing.T) {
	hub, s := covK2Hub(t)
	setStatusIssues(s, intgIssue(400, "Only issue", "someone", nil))

	first := &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: "first", ContributorID: "c-first", TrustTier: "contributor"},
		lastPong: time.Now(),
	}
	second := &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: "second", ContributorID: "c-second", TrustTier: "contributor"},
		lastPong: time.Now(),
	}
	hub.mu.Lock()
	hub.connections["conn-first"] = first
	hub.connections["conn-second"] = second
	hub.mu.Unlock()

	assign := hub.selectTask(first)
	if assign == nil || assign.Type != "task_assign" {
		t.Fatalf("first connection should get the only issue, got %+v", assign)
	}
	(&wsSession{h: hub, contributor: first}).handleTaskRelease(WSMessage{Type: "task_release", TaskID: assign.TaskID, TaskGen: assign.TaskGen, Reason: "contributor_hand_back"})

	next := hub.selectTask(second)
	if next == nil || next.Type != "task_assign" || next.Number != 400 {
		t.Fatalf("a handed-back issue must be offered to another contributor at once, got %+v", next)
	}
}

func TestNormalizeTaskReleaseReason(t *testing.T) {
	for in, want := range map[string]string{
		"contributor_quit":              taskReleaseReasonQuit,
		" CONTRIBUTOR_PAUSED_TOO_LONG ": taskReleaseReasonPausedTooLong,
		"contributor_hand_back":         taskReleaseReasonHandBack,
		"<script>":                      taskReleaseReasonHandBack,
		"":                              taskReleaseReasonHandBack,
	} {
		if got := normalizeTaskReleaseReason(in); got != want {
			t.Errorf("normalizeTaskReleaseReason(%q) = %q, want %q", in, got, want)
		}
	}
}
