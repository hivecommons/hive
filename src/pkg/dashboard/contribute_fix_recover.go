package dashboard

import (
	"fmt"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/github/automerge"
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
// re-nudge is due.

const (
	// fixRecoverMaxRequeues bounds how often one PR head is put back in the
	// fix queue after losing its delivery.
	fixRecoverMaxRequeues = 3
	// fixRecoverInterval spaces those requeues, and keeps a PR whose fix
	// just finished out of the queue until the stage pass has seen the push.
	fixRecoverInterval = 15 * time.Minute
)

// fixRecoveryState is one contributor PR's requeue budget: the head it is
// counted for, how many requeues that head has had, and when the last
// requeue (or fix completion) happened.
type fixRecoveryState struct {
	head  string
	count int
	at    time.Time
}

func fixRecoveryKey(user, key string) string {
	return strings.ToLower(strings.TrimSpace(user)) + "|" + key
}

// takeFixRecovery books one requeue of key for head when the budget allows
// it: never within fixRecoverInterval of the last one, and at most
// fixRecoverMaxRequeues per head.
func (h *ContributeWSHub) takeFixRecovery(user, key, head string, now time.Time) bool {
	h.fixQueueMu.Lock()
	defer h.fixQueueMu.Unlock()
	if h.fixRecovery == nil {
		h.fixRecovery = map[string]fixRecoveryState{}
	}
	k := fixRecoveryKey(user, key)
	st, has := h.fixRecovery[k]
	if has && !st.at.IsZero() && now.Sub(st.at) < fixRecoverInterval {
		return false
	}
	if st.head != head {
		st = fixRecoveryState{head: head}
	}
	if st.count >= fixRecoverMaxRequeues {
		return false
	}
	st.count++
	st.at = now
	h.fixRecovery[k] = st
	return true
}

// exhaustFixRecovery spends key's whole budget for head: the relay gave up
// on it, so the stage engine's re-nudge or adoption takes it from here.
func (h *ContributeWSHub) exhaustFixRecovery(user, key, head string, now time.Time) {
	h.fixQueueMu.Lock()
	defer h.fixQueueMu.Unlock()
	if h.fixRecovery == nil {
		h.fixRecovery = map[string]fixRecoveryState{}
	}
	h.fixRecovery[fixRecoveryKey(user, key)] = fixRecoveryState{head: head, count: fixRecoverMaxRequeues, at: now}
}

// holdFixRecovery restarts key's requeue interval: its fix just finished,
// and the stage pass has yet to see the push move it out of 072.
func (h *ContributeWSHub) holdFixRecovery(user, key string, now time.Time) {
	h.fixQueueMu.Lock()
	defer h.fixQueueMu.Unlock()
	if h.fixRecovery == nil {
		h.fixRecovery = map[string]fixRecoveryState{}
	}
	k := fixRecoveryKey(user, key)
	st := h.fixRecovery[k]
	st.at = now
	h.fixRecovery[k] = st
}

// forgetFixRecoveryLocked drops every requeue budget for key: the PR left 072.
// Call with fixQueueMu held.
func (h *ContributeWSHub) forgetFixRecoveryLocked(key string) {
	for k := range h.fixRecovery {
		if strings.HasSuffix(k, "|"+key) {
			delete(h.fixRecovery, k)
		}
	}
}

// fixRecoveryExhausted reports whether key has no requeue left for head.
func (h *ContributeWSHub) fixRecoveryExhausted(user, key, head string) bool {
	h.fixQueueMu.Lock()
	defer h.fixQueueMu.Unlock()
	st, has := h.fixRecovery[fixRecoveryKey(user, key)]
	return has && st.head == head && st.count >= fixRecoverMaxRequeues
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

// requeueLostRework puts back in user's fix queue every open PR of theirs
// the stage store holds in 072 that is neither queued nor in flight, within
// the requeue budget. A PR that merged or closed is never requeued, and the
// dispatch check (dropClosedFixes) reads the PR again before any relay gets
// it. It returns how many PRs were requeued.
func (h *ContributeWSHub) requeueLostRework(user string, sched *fixqueue.Scheduler) int {
	store := h.stageStoreOrShared()
	if store == nil || sched == nil || strings.TrimSpace(user) == "" {
		return 0
	}
	owed := store.ByAuthor(user, stagelabels.ReturnedToContributor)
	if len(owed) == 0 {
		return 0
	}
	held := map[string]bool{}
	for _, it := range sched.Queued(user) {
		held[it.Key()] = true
	}
	for _, d := range sched.InFlight(user) {
		for _, it := range d.Items {
			held[it.Key()] = true
		}
	}
	open := h.openPRIndex()
	h.warmReworkPRStatesForUsers([]string{user}, open)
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
		if _, held := h.contributorRepoPushHeldLogin(user, h.canonicalRepoKey(repo), now); held {
			// The contributor cannot push there (hivecommons/hive#23927):
			// the stage engine adopts the PR or hands it to a person.
			continue
		}
		head := ai.Record.NudgeHead
		if !h.takeFixRecovery(user, ai.Key, head, now) {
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
		}
		if !sched.Enqueue(user, item) {
			continue
		}
		h.rememberFixOwner(user, item.Key())
		h.logger.Info("[contribute-ws] fix queue: requeued stage-072 rework that lost its delivery", "username", user, "pr", item.Key(), "head", shortSHA(head), "reason", ai.Record.Reason)
		n++
	}
	return n
}

// fleetReworkNotQueuedReason explains pending rework that is in no fix
// queue: requeued at the relay's next ready while the budget lasts, else
// waiting for the stage engine's re-nudge, due at the earliest time shown.
func (h *ContributeWSHub) fleetReworkNotQueuedReason(user string, pending []FleetReworkPR) string {
	store := h.stageStoreOrShared()
	interval := h.contributorRenudgeInterval()
	var due time.Time
	for _, pr := range pending {
		key := stagelabels.Key(pr.Repo, pr.Number)
		var rec stagelabels.Record
		if store != nil {
			rec, _ = store.Get(key)
		}
		if !h.fixRecoveryExhausted(user, key, rec.NudgeHead) {
			return FleetReworkBlockedLostDelivery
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
		return FleetReworkBlockedNotQueued
	}
	return fmt.Sprintf(FleetReworkBlockedNotQueuedDue, due.UTC().Format(time.RFC3339))
}
