package dashboard

import (
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/agentaudit"
	"github.com/hivecommons/hive/pkg/config"
)

// Paused tasks and explicit hand-back (hivecommons/hive#24537).
//
// A relay that advertises nothing and sends neither frame behaves exactly as
// before: every pause check below reads false for a connection that never
// sent task_paused, and task_release is a frame an older relay never sends.
//
//   - task_paused / task_resumed (capability task_pause_v1): while a task is
//     paused the hub keeps its lease, claim and issue hold, and the wedged-task
//     backstop (reclaimExpiredLeases) leaves it alone. The lease runs to
//     paused_at + contribute.pause_max_hold_s instead of the progress-renewed
//     leaseTTL. paused_at lives on the lease, so a reconnect or a hub restart
//     does not restart the hold; the relay re-states task_paused after it
//     re-adopts the task. When the hold passes, sweepPausedTasks releases the
//     task exactly as a hand-back and sends task_revoke pause_hold_expired.
//   - task_release (capability task_release_v1): the relay gives the task back
//     on purpose. The hub revokes the lease, releases the claim (with the
//     forge release marker, through revokeLease) and the issue hold at once,
//     and books no failure, no quarantine step and no reclaim cooldown, so
//     the issue can go to another contributor on the next selection. It
//     answers task_released.
const (
	capTaskPauseV1   = "task_pause_v1"
	capTaskReleaseV1 = "task_release_v1"

	// pauseHoldExpiredReason is task_revoke's reason when a paused task
	// outlived the hive's maximum hold.
	pauseHoldExpiredReason = "pause_hold_expired"

	// Closed task_release reasons. Anything else reads as a plain hand-back,
	// so no client free text reaches the activity rail or the claim ledger.
	taskReleaseReasonPausedTooLong = "contributor_paused_too_long"
	taskReleaseReasonQuit          = "contributor_quit"
	taskReleaseReasonHandBack      = "contributor_hand_back"

	// pauseClaimRenewEvery is how often the pause sweep renews a paused
	// task's issue claim, standing in for the task_progress renewals a
	// frozen agent no longer sends. Well inside the 30m claim TTL.
	pauseClaimRenewEvery = 10 * time.Minute
)

// normalizeTaskReleaseReason maps a relay's task_release reason onto the
// closed vocabulary.
func normalizeTaskReleaseReason(reason string) string {
	switch r := strings.ToLower(strings.TrimSpace(reason)); r {
	case taskReleaseReasonPausedTooLong, taskReleaseReasonQuit, taskReleaseReasonHandBack:
		return r
	default:
		return taskReleaseReasonHandBack
	}
}

// taskPauseMaxHold is the hive's contribute.pause_max_hold_s, or 0 when the
// hive refuses pauses.
func (h *ContributeWSHub) taskPauseMaxHold() time.Duration {
	if h != nil && h.server != nil && h.server.deps != nil && h.server.deps.Config != nil {
		return h.server.deps.Config.Contribute.EffectivePauseMaxHold()
	}
	return config.ContributeConfig{}.EffectivePauseMaxHold()
}

// advertisedServerCapabilities is serverCapabilities() as this hub advertises
// it on auth_ok: task_pause_v1 only while the hive allows pauses.
func (h *ContributeWSHub) advertisedServerCapabilities() []string {
	caps := serverCapabilities()
	if h.taskPauseMaxHold() > 0 {
		caps = append(caps, capTaskPauseV1, capTaskParkV1)
	}
	return caps
}

// pausedLocked reports whether the relay has paused the task this connection
// holds. The caller holds c.mu.
func (c *ContributorConnection) pausedLocked() bool {
	return c.currentTask != nil && c.pausedTaskID != "" &&
		c.pausedTaskID == c.currentTask.TaskID && !c.pausedAt.IsZero()
}

// clearPauseLocked ends the pause. The caller holds c.mu.
func (c *ContributorConnection) clearPauseLocked() {
	c.pausedTaskID = ""
	c.pausedAt = time.Time{}
	c.pauseClaimRenewedAt = time.Time{}
}

// PauseState is a connection's pause, for status surfaces: when the relay
// paused its task and when the hive's maximum hold releases it. ok is false
// when the task is not paused.
func (c *ContributorConnection) PauseState(maxHold time.Duration) (pausedAt, holdDeadline time.Time, ok bool) {
	if c == nil {
		return time.Time{}, time.Time{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.pausedLocked() {
		return time.Time{}, time.Time{}, false
	}
	return c.pausedAt, c.pausedAt.Add(maxHold), true
}

// heldTaskForFrameLocked returns the connection's task when a pause, resume or
// release frame names it under an accepted generation, and nil otherwise. The
// caller holds c.mu.
func heldTaskForFrameLocked(c *ContributorConnection, msg WSMessage) *WSTaskAssign {
	if c.currentTask == nil || msg.TaskID == "" || c.currentTask.TaskID != msg.TaskID {
		return nil
	}
	if msg.TaskGen != 0 {
		c.sawTaskGen = true
	}
	if !generationAccepted(msg.TaskGen, c.currentTaskGen, c.sawTaskGen) {
		return nil
	}
	return c.currentTask
}

// pauseLease moves a lease onto its pause clock: the first pause stamps
// pausedAt, a re-stated pause (after a reconnect) keeps it, and the lease runs
// to pausedAt+maxHold. It returns the pause start, or (zero, false) when the
// identity holds no lease for the task.
func (h *ContributeWSHub) pauseLease(identity, taskID string, now time.Time, maxHold time.Duration) (time.Time, bool) {
	h.leaseMu.Lock()
	defer h.leaseMu.Unlock()
	l := h.leaseForLocked(identity, taskID)
	if l == nil {
		return time.Time{}, false
	}
	if l.pausedAt.IsZero() {
		l.pausedAt = now
	}
	l.expiresAt = l.pausedAt.Add(maxHold)
	if err := h.saveLeasesLocked(); err != nil {
		h.logger.Warn("[contribute-ws] paused lease not persisted", "task", taskID, "error", err)
	}
	return l.pausedAt, true
}

// holdPausedLease keeps a paused lease's expiry on its deadline, for a hive
// whose maximum hold changed while the task was paused.
func (h *ContributeWSHub) holdPausedLease(identity, taskID string, deadline time.Time) {
	h.leaseMu.Lock()
	defer h.leaseMu.Unlock()
	l := h.leaseForLocked(identity, taskID)
	if l == nil || l.pausedAt.IsZero() || l.expiresAt.Equal(deadline) {
		return
	}
	l.expiresAt = deadline
	if err := h.saveLeasesLocked(); err != nil {
		h.logger.Warn("[contribute-ws] paused lease deadline not persisted", "task", taskID, "error", err)
	}
}

// unpauseLease clears a lease's pause clock. renewLease then puts it back on
// the progress-renewed leaseTTL.
func (h *ContributeWSHub) unpauseLease(identity, taskID string) {
	h.leaseMu.Lock()
	defer h.leaseMu.Unlock()
	if l := h.leaseForLocked(identity, taskID); l != nil && !l.pausedAt.IsZero() {
		l.pausedAt = time.Time{}
		if err := h.saveLeasesLocked(); err != nil {
			h.logger.Warn("[contribute-ws] resumed lease not persisted", "task", taskID, "error", err)
		}
	}
}

// handleTaskPaused records the relay's report that it froze its task
// (task_pause_v1). A hive that refuses pauses, or a frame for a task this
// connection does not hold, changes nothing: the task stays on the ordinary
// progress lease, exactly as for a hub that never heard of pauses.
func (s *wsSession) handleTaskPaused(msg WSMessage) {
	h, c := s.h, s.contributor
	if c == nil {
		return
	}
	maxHold := h.taskPauseMaxHold()
	c.mu.Lock()
	task := heldTaskForFrameLocked(c, msg)
	var held WSTaskAssign
	if task != nil {
		held = *task
	}
	c.mu.Unlock()
	if task == nil || maxHold <= 0 {
		detail := "task_paused ignored: this connection does not hold that task"
		if task != nil {
			detail = "task_paused ignored: this hive refuses pauses (contribute.pause_max_hold_s is 0)"
		}
		h.recordDecision(contributorUsername(c), decisionUnassignedIgnored, msg.TaskID, "", 0, detail)
		h.logger.Info("[contribute-ws] "+detail, "username", contributorUsername(c), "task", msg.TaskID)
		return
	}
	now := time.Now()
	identity := identityOf(c)
	pausedAt, leased := h.pauseLease(identity, held.TaskID, now, maxHold)
	c.mu.Lock()
	if c.currentTask == nil || c.currentTask.TaskID != held.TaskID {
		c.mu.Unlock()
		return
	}
	if !leased {
		// No server lease to carry the clock (none was issued for this
		// task): the connection's own pause, or a new one, is the clock.
		pausedAt = now
		if c.pausedTaskID == held.TaskID && !c.pausedAt.IsZero() {
			pausedAt = c.pausedAt
		}
	}
	restated := c.pausedTaskID == held.TaskID
	c.pausedTaskID = held.TaskID
	c.pausedAt = pausedAt
	c.pauseClaimRenewedAt = now
	c.mu.Unlock()
	if held.Number > 0 {
		h.renewClaimForLease(identity, held.Repo, held.Number)
	}
	h.logger.Info("[contribute-ws] task paused",
		"username", contributorUsername(c),
		"task", held.TaskID,
		"paused_at", pausedAt.UTC().Format(time.RFC3339),
		"hold_deadline", pausedAt.Add(maxHold).UTC().Format(time.RFC3339),
		"restated", restated)
	if !restated {
		h.addActivity(contributorUsername(c), "paused", c.role, c.cliBackend, c.model,
			c.reasoningEffort, c.reasoningEffortSource, taskDescOf(&held), c.modelSourceInfo())
	}
}

// handleTaskResumed ends a pause: the lease goes back to the progress-renewed
// leaseTTL and the wedged-task backstop watches the task again from now.
func (s *wsSession) handleTaskResumed(msg WSMessage) {
	h, c := s.h, s.contributor
	if c == nil {
		return
	}
	now := time.Now()
	c.mu.Lock()
	task := heldTaskForFrameLocked(c, msg)
	if task == nil {
		c.mu.Unlock()
		h.logger.Info("[contribute-ws] task_resumed ignored: this connection does not hold that task",
			"username", contributorUsername(c), "task", msg.TaskID)
		return
	}
	held := *task
	wasPaused := c.pausedLocked()
	c.clearPauseLocked()
	c.lastLeaseRenew = now
	c.mu.Unlock()
	identity := identityOf(c)
	h.unpauseLease(identity, held.TaskID)
	if err := h.renewLease(identity, held.TaskID, now); err != nil {
		h.logger.Warn("[contribute-ws] resumed lease renewal not persisted", "task", held.TaskID, "error", err)
	}
	h.logger.Info("[contribute-ws] task resumed",
		"username", contributorUsername(c), "task", held.TaskID, "was_paused", wasPaused)
	if wasPaused {
		h.addActivity(contributorUsername(c), "resumed", c.role, c.cliBackend, c.model,
			c.reasoningEffort, c.reasoningEffortSource, taskDescOf(&held), c.modelSourceInfo())
	}
}

// handleTaskRelease is the explicit hand-back (task_release_v1). It always
// answers task_released for the named task, so a relay that is stopping is
// never left waiting: a frame for a task this connection no longer holds has
// nothing left to release.
func (s *wsSession) handleTaskRelease(msg WSMessage) {
	h, c := s.h, s.contributor
	if c == nil {
		return
	}
	reason := normalizeTaskReleaseReason(msg.Reason)
	c.mu.Lock()
	task := heldTaskForFrameLocked(c, msg)
	_, parked := c.parked[msg.TaskID]
	c.mu.Unlock()
	if task == nil && parked {
		h.releaseParkedTask(c, msg.TaskID, reason, false)
	} else if task == nil {
		h.logger.Info("[contribute-ws] task_release for a task this connection does not hold",
			"username", contributorUsername(c), "task", msg.TaskID, "task_gen", msg.TaskGen)
	} else {
		h.handBackTask(c, msg.TaskID, reason, false)
	}
	if c.ws != nil {
		_ = c.send(WSMessage{Type: "task_released", Seq: msg.Seq, TaskID: msg.TaskID})
	}
}

// handBackTask releases the connection's current task without booking a
// failure: lease, claim and issue hold go at once, and no cooldown keeps the
// issue from the next contributor. expired marks the pause sweep's release,
// which also tells the relay with task_revoke pause_hold_expired. It returns
// whether the task was still held.
func (h *ContributeWSHub) handBackTask(c *ContributorConnection, taskID, reason string, expired bool) bool {
	c.mu.Lock()
	if c.currentTask == nil || c.currentTask.TaskID != taskID {
		c.mu.Unlock()
		return false
	}
	released := *c.currentTask
	startedAt := c.runStartLocked()
	c.currentTask = nil
	c.currentPrompt = ""
	c.currentLabels = nil
	// #2568: fence any later frame that echoes the released generation.
	c.currentTaskGen = h.nextTaskGen()
	c.lastLeaseRenew = time.Time{}
	c.tokenMintedAt = time.Time{}
	c.taskAssignedAt = time.Time{}
	c.clearResumeAnchorLocked()
	c.taskIssuedAt = time.Time{}
	c.pendingToken = ""
	c.credentialDelivered = false
	c.pendingExternalTask = nil
	c.clearPauseLocked()
	c.mu.Unlock()

	identity := identityOf(c)
	username := contributorUsername(c)
	// Revoking the lease also releases the issue claim with the forge
	// release marker (releaseClaimForLease), as for every other release.
	h.revokeLeaseWithReason(identity, released.TaskID, "handed back: "+reason)
	detail := "relay handed the task back (" + reason + "); no failure or cooldown booked"
	activity := "released: handed the task back"
	if expired {
		detail = "paused past the hive's maximum hold; released with no failure or cooldown booked"
		activity = "released: pause hold expired"
	}
	h.recordTaskDecision(username, decisionHandedBack, &released, detail)
	h.addActivity(username, activity, c.role, c.cliBackend, c.model,
		c.reasoningEffort, c.reasoningEffortSource, taskDescOf(&released), c.modelSourceInfo())
	h.auditRelay(c, agentaudit.AuditRelayTaskAbandoned, &released, "reason", auditRelayText(reason))
	h.appendAbandonedRun(c, &released, abandonCauseRelease, startedAt)
	h.logger.Info("[contribute-ws] task handed back",
		"username", username,
		"task", released.TaskID,
		"repo", released.Repo,
		"number", released.Number,
		"reason", reason,
		"pause_hold_expired", expired)
	if expired && c.ws != nil {
		_ = c.send(WSMessage{
			Type:   "task_revoke",
			Seq:    h.nextSeq(),
			TaskID: released.TaskID,
			Reason: pauseHoldExpiredReason,
		})
	}
	return true
}

// sweepPausedTasks is the pause half of the lease lifecycle tick. A paused
// task past the hive's maximum hold is released as a hand-back; one still
// inside it keeps its lease on the deadline and its claim renewed.
func (h *ContributeWSHub) sweepPausedTasks(now time.Time) int {
	maxHold := h.taskPauseMaxHold()
	type pausedTarget struct {
		conn     *ContributorConnection
		task     WSTaskAssign
		deadline time.Time
		renew    bool
	}
	var expired, live []pausedTarget
	h.mu.RLock()
	for _, c := range h.connections {
		c.mu.Lock()
		if c.pausedLocked() {
			t := pausedTarget{conn: c, task: *c.currentTask, deadline: c.pausedAt.Add(maxHold)}
			if !now.Before(t.deadline) {
				expired = append(expired, t)
			} else {
				if now.Sub(c.pauseClaimRenewedAt) >= pauseClaimRenewEvery {
					c.pauseClaimRenewedAt = now
					t.renew = true
				}
				live = append(live, t)
			}
		}
		c.mu.Unlock()
	}
	h.mu.RUnlock()
	for _, t := range live {
		identity := identityOf(t.conn)
		h.holdPausedLease(identity, t.task.TaskID, t.deadline)
		if t.renew && t.task.Number > 0 {
			h.renewClaimForLease(identity, t.task.Repo, t.task.Number)
		}
	}
	n := 0
	for _, t := range expired {
		if h.handBackTask(t.conn, t.task.TaskID, pauseHoldExpiredReason, true) {
			n++
		}
	}
	return n
}
