package dashboard

import (
	"time"

	"github.com/hivecommons/hive/pkg/agentaudit"
)

// Parked tasks (hivecommons/hive#24846 H14).
//
// A relay that froze its task (task_pause_v1) may park it: task_park moves the
// task out of the connection's one task slot and keeps it on the pause clock,
// so the same relay can be handed new work while the parked agent stays frozen
// on the contributor's machine. A parked task reports nothing; the lease and
// the issue claim are held exactly as for a paused task, to the hive's maximum
// hold, and a double assignment of the same item stays refused because the
// lease stands.
//
//   - task_park (capability task_park_v1): the hub answers task_parked, or
//     task_park_refused with a reason, and the relay keeps the task paused and
//     current until it hears task_parked.
//   - task_unpark: the task goes back into the slot when the slot is free. The
//     hub answers task_unparked, or task_unpark_refused (busy, not_parked) and
//     the relay leaves the task parked. A fresh credential is pushed on the
//     next heartbeat because the parked one was not renewed.
//   - task_release on a parked task hands it back as for a held task.
//   - A parked task past the hive's maximum hold is released as a hand-back and
//     the relay is told with task_revoke pause_hold_expired.
//
// A relay that never sends task_park sees none of this, and an older hub that
// does not advertise task_park_v1 is never sent one.
const (
	capTaskParkV1 = "task_park_v1"

	parkRefusedNotHeld     = "not_held"
	parkRefusedUnsupported = "unsupported"
	parkRefusedNotParked   = "not_parked"
	parkRefusedBusy        = "busy"

	taskParkedFrame        = "task_parked"
	taskParkRefusedFrame   = "task_park_refused"
	taskUnparkedFrame      = "task_unparked"
	taskUnparkRefusedFrame = "task_unpark_refused"

	parkedActivityParked   = "parked"
	parkedActivityUnparked = "unparked"
	parkedReleaseActivity  = "released: handed the parked task back"
	parkedExpiredActivity  = "released: parked past the maximum hold"
	parkedExpiredDetail    = "parked past the hive's maximum hold; released with no failure or cooldown booked"
)

// parkedSlot is the connection state of one task the relay has parked: the
// fields the single task slot held, taken out of it while the task waits.
type parkedSlot struct {
	task              WSTaskAssign
	gen               uint64
	prompt            string
	labels            []string
	assignedAt        time.Time
	issuedAt          time.Time
	adoptedOnResume   bool
	resumedAssignedAt time.Time
	pausedAt          time.Time
	claimRenewedAt    time.Time
}

// runStart is the duration anchor the run log reads, as runStartLocked gives it.
func (p *parkedSlot) runStart() time.Time {
	if p.adoptedOnResume {
		return p.resumedAssignedAt
	}
	return p.assignedAt
}

func (c *ContributorConnection) sendParkFrame(frame, taskID string, gen uint64, reason string, seq int) {
	if c.ws == nil {
		return
	}
	_ = c.send(WSMessage{Type: frame, Seq: seq, TaskID: taskID, TaskGen: gen, Reason: reason})
}

// handleTaskPark moves the connection's task into a parked slot.
func (s *wsSession) handleTaskPark(msg WSMessage) {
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
		reason := parkRefusedNotHeld
		if task != nil {
			reason = parkRefusedUnsupported
		}
		h.logger.Info("[contribute-ws] task_park refused", "username", contributorUsername(c), "task", msg.TaskID, "reason", reason)
		c.sendParkFrame(taskParkRefusedFrame, msg.TaskID, msg.TaskGen, reason, msg.Seq)
		return
	}
	now := time.Now()
	identity := identityOf(c)
	pausedAt, leased := h.pauseLease(identity, held.TaskID, now, maxHold)
	c.mu.Lock()
	if c.currentTask == nil || c.currentTask.TaskID != held.TaskID {
		c.mu.Unlock()
		c.sendParkFrame(taskParkRefusedFrame, msg.TaskID, msg.TaskGen, parkRefusedNotHeld, msg.Seq)
		return
	}
	if !leased {
		pausedAt = now
	}
	slot := &parkedSlot{
		task: *c.currentTask, gen: c.currentTaskGen, prompt: c.currentPrompt, labels: c.currentLabels,
		assignedAt: c.taskAssignedAt, issuedAt: c.taskIssuedAt,
		adoptedOnResume: c.adoptedOnResume, resumedAssignedAt: c.resumedAssignedAt,
		pausedAt: pausedAt, claimRenewedAt: now,
	}
	if c.parked == nil {
		c.parked = map[string]*parkedSlot{}
	}
	c.parked[held.TaskID] = slot
	c.currentTask = nil
	c.currentPrompt = ""
	c.currentLabels = nil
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
	if held.Number > 0 {
		h.renewClaimForLease(identity, held.Repo, held.Number)
	}
	h.logger.Info("[contribute-ws] task parked",
		"username", contributorUsername(c), "task", held.TaskID,
		"hold_deadline", pausedAt.Add(maxHold).UTC().Format(time.RFC3339))
	h.addActivity(contributorUsername(c), parkedActivityParked, c.role, c.cliBackend, c.model,
		c.reasoningEffort, c.reasoningEffortSource, taskDescOf(&held), c.modelSourceInfo())
	c.sendParkFrame(taskParkedFrame, held.TaskID, slot.gen, "", msg.Seq)
}

// handleTaskUnpark puts a parked task back into the connection's slot when the
// slot is free.
func (s *wsSession) handleTaskUnpark(msg WSMessage) {
	h, c := s.h, s.contributor
	if c == nil {
		return
	}
	now := time.Now()
	c.mu.Lock()
	slot := c.parked[msg.TaskID]
	switch {
	case slot == nil:
		c.mu.Unlock()
		c.sendParkFrame(taskUnparkRefusedFrame, msg.TaskID, msg.TaskGen, parkRefusedNotParked, msg.Seq)
		return
	case c.currentTask != nil:
		c.mu.Unlock()
		c.sendParkFrame(taskUnparkRefusedFrame, msg.TaskID, msg.TaskGen, parkRefusedBusy, msg.Seq)
		return
	}
	delete(c.parked, msg.TaskID)
	restored := slot.task
	c.currentTask = &restored
	c.currentPrompt = slot.prompt
	c.currentLabels = slot.labels
	c.currentTaskGen = slot.gen
	c.lastLeaseRenew = now
	c.taskAssignedAt = slot.assignedAt
	c.taskIssuedAt = slot.issuedAt
	c.adoptedOnResume = slot.adoptedOnResume
	c.resumedAssignedAt = slot.resumedAssignedAt
	// The credential the parked task held was not renewed; the heartbeat
	// re-mints and pushes one on its next pass.
	c.tokenMintedAt = now.Add(-wsTokenRefreshPeriod)
	c.mu.Unlock()
	identity := identityOf(c)
	h.unpauseLease(identity, restored.TaskID)
	if err := h.renewLease(identity, restored.TaskID, now); err != nil {
		h.logger.Warn("[contribute-ws] unparked lease renewal not persisted", "task", restored.TaskID, "error", err)
	}
	h.logger.Info("[contribute-ws] task unparked", "username", contributorUsername(c), "task", restored.TaskID)
	h.addActivity(contributorUsername(c), parkedActivityUnparked, c.role, c.cliBackend, c.model,
		c.reasoningEffort, c.reasoningEffortSource, taskDescOf(&restored), c.modelSourceInfo())
	c.sendParkFrame(taskUnparkedFrame, restored.TaskID, slot.gen, "", msg.Seq)
}

// releaseParkedTask hands a parked task back without booking a failure: lease,
// claim and issue hold go at once. expired marks the sweep's release, which
// also tells the relay with task_revoke pause_hold_expired. It reports whether
// the task was parked here.
func (h *ContributeWSHub) releaseParkedTask(c *ContributorConnection, taskID, reason string, expired bool) bool {
	c.mu.Lock()
	slot := c.parked[taskID]
	if slot == nil {
		c.mu.Unlock()
		return false
	}
	delete(c.parked, taskID)
	c.mu.Unlock()

	released := slot.task
	identity := identityOf(c)
	username := contributorUsername(c)
	h.revokeLeaseWithReason(identity, released.TaskID, "handed back: "+reason)
	detail := "relay handed a parked task back (" + reason + "); no failure or cooldown booked"
	activity := parkedReleaseActivity
	if expired {
		detail = parkedExpiredDetail
		activity = parkedExpiredActivity
	}
	h.recordTaskDecision(username, decisionHandedBack, &released, detail)
	h.addActivity(username, activity, c.role, c.cliBackend, c.model,
		c.reasoningEffort, c.reasoningEffortSource, taskDescOf(&released), c.modelSourceInfo())
	h.auditRelay(c, agentaudit.AuditRelayTaskAbandoned, &released, "reason", auditRelayText(reason))
	h.appendAbandonedRun(c, &released, abandonCauseRelease, slot.runStart())
	h.logger.Info("[contribute-ws] parked task handed back",
		"username", username, "task", released.TaskID, "reason", reason, "pause_hold_expired", expired)
	if expired && c.ws != nil {
		_ = c.send(WSMessage{Type: "task_revoke", Seq: h.nextSeq(), TaskID: released.TaskID, Reason: pauseHoldExpiredReason})
	}
	return true
}

// sweepParkedTasks is the park half of the lease lifecycle tick: a parked task
// past the hive's maximum hold is released as a hand-back, and one still inside
// it keeps its lease on the deadline and its claim renewed.
func (h *ContributeWSHub) sweepParkedTasks(now time.Time) int {
	maxHold := h.taskPauseMaxHold()
	type parkedTarget struct {
		conn     *ContributorConnection
		task     WSTaskAssign
		deadline time.Time
		renew    bool
	}
	var expired, live []parkedTarget
	h.mu.RLock()
	for _, c := range h.connections {
		c.mu.Lock()
		for _, slot := range c.parked {
			t := parkedTarget{conn: c, task: slot.task, deadline: slot.pausedAt.Add(maxHold)}
			if !now.Before(t.deadline) {
				expired = append(expired, t)
				continue
			}
			if now.Sub(slot.claimRenewedAt) >= pauseClaimRenewEvery {
				slot.claimRenewedAt = now
				t.renew = true
			}
			live = append(live, t)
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
		if h.releaseParkedTask(t.conn, t.task.TaskID, pauseHoldExpiredReason, true) {
			n++
		}
	}
	return n
}
