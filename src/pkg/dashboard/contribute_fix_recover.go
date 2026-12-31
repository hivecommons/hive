package dashboard

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/review"
	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Requeueing stage-072 rework that lost its fix-queue delivery
// (hivecommons/hive#21890).
//
// The fix queue lives in memory, and a delivery can leave it while the PR
// stays in stage/072-returned-to-contributor: a hub restart empties the
// queue, a reconnect revoked an in-flight fix-pr before #21868, a relay that
// failed the fix fixTaskMaxAttempts times hands it to the stage engine. Only
// the engine's re-nudge (renudge_interval, else auto_merge.nudge_repeat_after,
// 72h by default) put such a PR back, so an open needs-rebase PR stayed on
// the fleet card as pending rework while its author's relay sat idle for
// days. At each task boundary the hub now requeues the author's open 072 PRs
// that are neither queued nor in flight, at most fixRecoverMaxRequeues times
// per head and no sooner than fixRecoverInterval apart. A PR the relay gave
// up on is left to the stage engine, and the fleet card says when that
// re-nudge is due. The budget is kept on the PR's stage record
// (stagelabels.ReworkRequeue), so a hub restart continues the count for an
// unchanged head rather than re-dispatching it another
// fixRecoverMaxRequeues times (hivecommons/hive#24092).

const (
	// fixRecoverMaxRequeues bounds how often one PR head is put back in the
	// fix queue after losing its delivery. It is the default of
	// contribute.rework_requeue_max (reworkRequeueMax reads the setting).
	fixRecoverMaxRequeues = config.DefaultReworkRequeueMax
	// fixRecoverInterval spaces those requeues, and keeps a PR whose fix
	// just finished out of the queue until the stage pass has seen the push.
	// It is the default of contribute.rework_requeue_interval
	// (reworkRequeueInterval reads the setting).
	fixRecoverInterval = config.DefaultReworkRequeueInterval
)

// reworkRequeueMax is contribute.rework_requeue_max: how many times one PR
// head is put back in the fix queue after a lost delivery
// (hivecommons/hive#26249). A hub with no config keeps the default.
func (h *ContributeWSHub) reworkRequeueMax() int {
	if h != nil && h.server != nil && h.server.deps != nil && h.server.deps.Config != nil {
		return h.server.deps.Config.Contribute.EffectiveReworkRequeueMax()
	}
	return fixRecoverMaxRequeues
}

// reworkRequeueInterval is contribute.rework_requeue_interval: the least time
// between two hand-outs of one PR head.
func (h *ContributeWSHub) reworkRequeueInterval() time.Duration {
	if h != nil && h.server != nil && h.server.deps != nil && h.server.deps.Config != nil {
		return h.server.deps.Config.Contribute.EffectiveReworkRequeueInterval()
	}
	return fixRecoverInterval
}

// takeFixRecovery books one requeue of key for head when the budget allows
// it: never within fixRecoverInterval of the last one, and at most
// fixRecoverMaxRequeues per head. A count booked before the push-access
// check (no PushChecked flag) was spent on relays that could not push, so it
// is forgiven once: the count starts over (hivecommons/hive#25016). A PR
// with no stage record has no budget to book and is refused. fixQueueMu
// serialises the read-modify-write against the hub's other budget updates.
func (h *ContributeWSHub) takeFixRecovery(key, head string, now time.Time) bool {
	h.fixQueueMu.Lock()
	defer h.fixQueueMu.Unlock()
	store := h.stageStoreOrShared()
	rec, ok := store.Get(key)
	if !ok {
		return false
	}
	st := rec.ReworkRequeue
	if !st.At.IsZero() && now.Sub(st.At) < h.reworkRequeueInterval() {
		return false
	}
	if st.Head != head || !st.PushChecked {
		st = stagelabels.ReworkRequeue{Head: head, PushChecked: true}
	}
	if st.Count >= h.reworkRequeueMax() {
		return false
	}
	st.Count++
	st.At = now
	return store.SetReworkRequeue(key, st)
}

// exhaustFixRecovery spends key's whole budget for head: the relay gave up
// on it, so the stage engine's re-nudge or adoption takes it from here.
func (h *ContributeWSHub) exhaustFixRecovery(key, head string, now time.Time) {
	h.fixQueueMu.Lock()
	defer h.fixQueueMu.Unlock()
	h.stageStoreOrShared().SetReworkRequeue(key, stagelabels.ReworkRequeue{Head: head, Count: h.reworkRequeueMax(), At: now, PushChecked: true})
}

// holdFixRecovery restarts key's requeue interval: its fix just finished,
// and the stage pass has yet to see the push move it out of 072.
func (h *ContributeWSHub) holdFixRecovery(key string, now time.Time) {
	h.fixQueueMu.Lock()
	defer h.fixQueueMu.Unlock()
	store := h.stageStoreOrShared()
	rec, ok := store.Get(key)
	if !ok {
		return
	}
	st := rec.ReworkRequeue
	st.At = now
	store.SetReworkRequeue(key, st)
}

// forgetFixRecoveryLocked drops key's requeue budget: the PR closed or
// merged. Leaving 072 alone keeps it (hivecommons/hive#25169).
// Call with fixQueueMu held.
func (h *ContributeWSHub) forgetFixRecoveryLocked(key string) {
	h.stageStoreOrShared().SetReworkRequeue(key, stagelabels.ReworkRequeue{})
}

// fixRecoveryExhausted reports whether rq has no requeue left for head. A
// count booked before the push-access check (no PushChecked flag) does not
// hold the PR back (hivecommons/hive#25016).
func fixRecoveryExhausted(rq stagelabels.ReworkRequeue, head string) bool {
	return fixRecoveryExhaustedAt(rq, head, fixRecoverMaxRequeues)
}

// fixRecoveryExhaustedAt is fixRecoveryExhausted against a given budget, for
// callers that read contribute.rework_requeue_max (reworkRequeueMax).
func fixRecoveryExhaustedAt(rq stagelabels.ReworkRequeue, head string, budget int) bool {
	return rq.PushChecked && rq.Head == head && rq.Count >= budget
}

// contributorRenudgeInterval is the stage engine's contributor re-nudge
// delay: governor.labels.stage.contributor_nudge.renudge_interval when set,
// else auto_merge.nudge_repeat_after (cmd/hive nudgeRepeatAfter).
func (h *ContributeWSHub) contributorRenudgeInterval() time.Duration {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.Config == nil {
		return config.DefaultNudgeRepeatAfter
	}
	cfg := h.server.deps.Config
	if d := cfg.Governor.Labels.Stage.ContributorNudge.EffectiveRenudgeInterval(); d > 0 {
		return d
	}
	return cfg.AutoMerge.EffectiveNudgeRepeatAfter()
}

// requeueLostRework puts back in the global fix queue every open PR
// the stage store holds in 072 that is neither queued nor in flight, within
// the requeue budget. A PR that merged or closed is never requeued, and the
// dispatch check (dropClosedFixes) reads the PR again before any relay gets
// it. login is the relay asking (selectFixTask): its requeue spends the
// budget only on PRs that login's contributor can push to, so a relay that
// cannot push a PR costs it nothing, however often it asks and however often
// the hive restarts (hivecommons/hive#25016). An empty login skips that
// check. It returns how many PRs were requeued.
func (h *ContributeWSHub) requeueLostRework(login string, sched *fixqueue.Scheduler) int {
	return h.requeueLostReworkFor(nil, login, sched)
}

// requeueLostReworkFor is requeueLostRework for the asking relay's
// connection: a PR its contributor cannot push to is also requeued when the
// hive would lend the relay a push key for it (hivecommons/hive#25022). A
// lent hand-out counts toward the requeue budget like any other. A nil c is
// requeueLostRework.
func (h *ContributeWSHub) requeueLostReworkFor(c *ContributorConnection, login string, sched *fixqueue.Scheduler) int {
	store := h.stageStoreOrShared()
	if store == nil || sched == nil {
		return 0
	}
	// Get all owed PRs from all authors in stage 072.
	owed := store.ByStage(stagelabels.ReturnedToContributor)
	// A release is offered at 071 too: a released 071 PR is owed its place
	// back in the queue, and nothing else here applies to it.
	for _, ai := range store.ByStage(stagelabels.NeedsAuthor) {
		if _, released := ai.Record.QueueReleased(""); released {
			owed = append(owed, ai)
		}
	}
	if len(owed) == 0 {
		return 0
	}
	held := map[string]bool{}
	for _, it := range sched.Queued("") {
		held[it.Key()] = true
	}
	for _, d := range sched.InFlight("") {
		for _, it := range d.Items {
			held[it.Key()] = true
		}
	}
	earlier, _ := h.earlierHubFixTasks(time.Now(), 0)
	for _, rec := range earlier {
		if c.isRecordedHolder(rec) {
			continue
		}
		for _, it := range rec.Items {
			held[it.Key()] = true
		}
	}
	open := h.openPRIndex()
	h.warmReworkPRStatesForUsers(nil, open)
	// One deadline for the whole pass: a PR not read in time counts as
	// unknown and is skipped, with nothing booked.
	ctx, cancel := context.WithTimeout(context.Background(), fixPRStateTimeout)
	defer cancel()
	now := time.Now()
	n := 0
	for _, ai := range owed {
		if held[ai.Key] {
			continue
		}
		repo, number := splitStageKey(ai.Key)
		if repo == "" || number == 0 {
			continue
		}
		if gone := h.reworkCandidateGone(open, repo, number, ai.Record, true, time.Time{}, now); gone != "" {
			if gone == fleetReworkGoneForgeClosed || gone == fleetReworkGoneLookupClosed {
				h.forgetClosedStageRecord(repo, number)
			}
			continue
		}
		if h.repoArchived(repo) {
			// An archived repository is read-only: no relay can push the
			// rework (hivecommons/hive#24291).
			h.logArchivedSkipOnce(repo, "pr", ai.Key)
			continue
		}
		if h.restoreReleasedFix(sched, repo, number, ai.Record) {
			// An operator's release that left the queue before any relay
			// took it (a restart): back as the same released item, with no
			// budget spent and no push check, as a release is offered to
			// any relay (hivecommons/hive#26254).
			n++
			continue
		}
		if rel, standing := ai.Record.QueueReleased(ai.Record.TakeoverClock().Head); standing && !rel.TakenAt.IsZero() {
			// A release a relay already took is never handed out twice, to
			// any relay: this branch once re-offered it as ordinary rework,
			// which left the row naming the earlier relay from the stale
			// record while another relay worked the item, and that run's
			// end never reached the record. The row says how the taken run
			// ended and what to press (Adopt now, or a second release)
			// (hivecommons/hive#26254).
			continue
		}
		if ai.Record.Stage != stagelabels.ReturnedToContributor {
			continue
		}
		if recorded := ai.Record.TakeoverClock().Head; recorded != "" && ai.Record.Reason == stageengineprstage.AutoMergeReasonForkWorkflowUpdate {
			// The branch update is owed by the recorded head alone: once the
			// PR moved, the stage pass judges the new head and nudges it if
			// the update is still owed (hivecommons/hive#28237).
			if _, _, live := h.fixPRMeta(ctx, repo, number); live != "" && !strings.EqualFold(live, recorded) {
				continue
			}
		}
		_, baseMerge := h.baseMergeFor(login, repo, number, ai.Record.TakeoverClock().Head)
		if !baseMerge && h.reworkNeedsOnlyRerun(repo, number, ai.Record) {
			// The hive's own triage says a re-run fixes this head, not a
			// commit: no hand-out, and nothing booked
			// (hivecommons/hive#26841).
			continue
		}
		if h.server != nil && !baseMerge {
			// The stage record can hold an older head than the PR's. Asking
			// about that one would make noWorkAtHead drop a worker's answer
			// on the current head as if a new push had ended it
			// (hivecommons/hive#28565), so ask about the live head.
			askHead := ai.Record.TakeoverClock().Head
			if _, _, live := h.fixPRMeta(ctx, repo, number); live != "" {
				askHead = live
			}
			if rec, standing := h.server.standingNoWork(h.server.clankerLaneClaims(), repo, number, askHead); standing && !notWritableByAnother(rec, login) {
				// A worker already reported that this head needs no push.
				continue
			}
		}
		if reasonIsReviewerVerdict(ai.Record.Reason) &&
			review.HumanApprovalFor(h.directionRequestsStore(), h.canonicalRepoKey(repo), number, ai.Record.TakeoverClock().Head) != nil {
			// A person approved this head over the reviewer's verdict, so
			// nobody owes a push. The record stays at 072 until the next
			// stage pass reads the approval. A person's standing GitHub
			// review still blocks the merge, so that ask is requeued.
			continue
		}
		if login != "" && h.fixTakeFor(ctx, c, login, h.canonicalRepoKey(repo), number, ai.Record.Author) == fixTakeNo {
			// This relay's contributor cannot push the PR's branch: asking
			// again must not spend its hand-outs. A relay that can push
			// requeues it when it asks.
			continue
		}
		// In the global queue model, push-held checks are done at dispatch time.
		head := ai.Record.TakeoverClock().Head
		// A trust gate is no work of a worker's: only a defect on the head
		// is, and without one nothing is booked (hivecommons/hive#28149).
		// A base merge is work of its own.
		defects := ""
		if !baseMerge && fixReasonIsTrustGate(ai.Record.Reason) {
			if defects, _ = h.fixHeadDefects(repo, number); defects == "" {
				continue
			}
		}
		if !baseMerge && !h.takeFixRecovery(ai.Key, head, now) { // a base merge has its own bound
			continue
		}
		// The reason in words, as the nudge path lists it: the bare code
		// ("fork-workflow-update") reached the prompt as a review ask
		// (hivecommons/hive#22742). Title, URL and a missing head are filled
		// at dispatch (sendFixTask).
		checks, asks := automerge.ReasonDiagnosis(ai.Record.Reason)
		item := fixqueue.Item{
			Repo: h.canonicalRepoKey(repo), Number: number, HeadSHA: head, OpenedAt: ai.Record.EnteredAt,
			Cause:   fixqueue.Cause{Check: firstOf(checks), Signature: ai.Record.Reason},
			Summary: strings.Join(append(checks, asks...), "; "),
			// The stage record keeps the PR's author (#24967).
			Author: ai.Record.Author,
		}
		if defects != "" {
			item.Cause.Check, item.Summary = "", defects
		}
		if !sched.Enqueue("", item) {
			continue
		}
		h.rememberFixOwner("", item.Key())
		h.logger.Info("[contribute-ws] fix queue: requeued stage-072 rework that lost its delivery", "pr", item.Key(), "head", shortSHA(head), "reason", ai.Record.Reason)
		n++
	}
	return n
}

// fleetReworkNotQueuedReason explains pending rework that is in no fix
// queue: requeued at the relay's next ready while the budget lasts, else
// waiting for the stage engine's re-nudge, due at the earliest time shown
// and returned as due (zero unless the requeue budget is spent).
func (h *ContributeWSHub) fleetReworkNotQueuedReason(pending []FleetReworkPR) (string, time.Time) {
	store := h.stageStoreOrShared()
	interval := h.contributorRenudgeInterval()
	var due time.Time
	for _, pr := range pending {
		key := stagelabels.Key(pr.Repo, pr.Number)
		var rec stagelabels.Record
		if store != nil {
			rec, _ = store.Get(key)
		}
		if !fixRecoveryExhaustedAt(rec.ReworkRequeue, rec.TakeoverClock().Head, h.reworkRequeueMax()) {
			return FleetReworkBlockedLostDelivery, time.Time{}
		}
		base := rec.LastNudgeAt
		if base.IsZero() {
			base = rec.EnteredAt
		}
		if base.IsZero() {
			continue
		}
		if at := base.Add(interval); due.IsZero() || at.Before(due) {
			due = at
		}
	}
	if due.IsZero() {
		return FleetReworkBlockedNotQueued, time.Time{}
	}
	return fmt.Sprintf(FleetReworkBlockedNotQueuedDue, due.UTC().Format(time.RFC3339)), due
}
