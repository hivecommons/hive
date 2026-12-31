package dashboard

import (
	"fmt"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// What became of a "Release to the fix queue" (hivecommons/hive#26254).
//
// The release used to be one in-memory queue item and one ledger line that
// read "applied". Everything after the click was invisible: a relay that
// took the item and ended its run without pushing left the row saying
// "waiting for the hive to pick it up", and a hub restart dropped the item
// with the queue. The release and its follow-through now live on the PR's
// stage record (stagelabels.QueueRelease): the hub writes the hand-out and
// how its run ended, requeueLostRework restores an item no relay had taken,
// and the tracker row reads the record together with the live queue.

// noteReleaseTaken records that the released item it went to login's relay
// as task.
func (h *ContributeWSHub) noteReleaseTaken(it fixqueue.Item, login, task string) {
	h.stageStoreOrShared().NoteQueueReleaseTaken(fixqueue.Key(h.canonicalRepoKey(it.Repo), it.Number), login, task, time.Now())
}

// noteReleaseEnded records how task's run ended for every released PR it
// carried. push is the rework run's push state (fixPushPushed, fixPushNone,
// or anything else for "could not be confirmed").
func (h *ContributeWSHub) noteReleaseEnded(prs []WSFixPR, task, push string) {
	outcome := stagelabels.QueueReleaseUnknown
	switch push {
	case fixPushPushed:
		outcome = stagelabels.QueueReleasePushed
	case fixPushNone:
		outcome = stagelabels.QueueReleaseNotPushed
	}
	store := h.stageStoreOrShared()
	now := time.Now()
	for _, pr := range prs {
		if !pr.ReleasedToQueue {
			continue
		}
		store.NoteQueueReleaseEnded(fixqueue.Key(h.canonicalRepoKey(pr.Repo), pr.Number), task, outcome, now)
	}
}

// releaseDroppedHeadMoved is the Why of a released item dropped because the
// PR's head moved under it: the same word fixReasonStale returns
// (fixStaleHeadMoved), declared once so the two spellings cannot drift.
const releaseDroppedHeadMoved = fixStaleHeadMoved

// noteReleaseDropped records that the released item it left the queue for
// why before any relay took it (dropClosedFixes): what it was released for
// no longer applies, so it is neither restored nor reported as lost.
func (h *ContributeWSHub) noteReleaseDropped(it fixqueue.Item, why string) {
	if !it.ReleasedToQueue {
		return
	}
	h.stageStoreOrShared().NoteQueueReleaseDropped(fixqueue.Key(h.canonicalRepoKey(it.Repo), it.Number), why, time.Now())
}

// releaseDroppedWords says in plain words why a released item left the
// queue untaken.
func releaseDroppedWords(why string) string {
	switch why {
	case releaseDroppedHeadMoved:
		return "a new commit landed on the PR"
	case "conflict-cleared":
		return "the conflict it was released for has cleared"
	case fixRemoveCarried:
		return "an open stack PR carries it now"
	case fixRemoveDuplicate:
		return "it is held as a duplicate of another PR"
	case fixRemovePRClosed:
		return "the PR is no longer open"
	case fixRemoveRepoArchived:
		return "its repository is archived"
	}
	return "what it was released for no longer applies"
}

// releaseRestoreMaxAge bounds how old a release may be and still be put back
// in the queue after the queue lost it: past it the operator's intent is
// stale, and the row says the release produced nothing instead.
const releaseRestoreMaxAge = 24 * time.Hour

// restoreReleasedFix puts repo#number back in the queue as the released item
// it was when rec carries a release no relay has taken yet: the queue lost
// it (a hub restart empties the queue). It reports whether it enqueued. A
// release some relay already took is not restored: that hand-out happened,
// and the row says how it ended. Nor is one the queue dropped because what
// it was released for no longer applies.
func (h *ContributeWSHub) restoreReleasedFix(sched *fixqueue.Scheduler, repo string, number int, rec stagelabels.Record) bool {
	rel, ok := rec.QueueReleased("")
	if !ok || !rel.TakenAt.IsZero() || rel.Outcome != "" || time.Since(rel.At) > releaseRestoreMaxAge {
		return false
	}
	item := fixqueue.Item{
		Repo: h.canonicalRepoKey(repo), Number: number, HeadSHA: rel.Head, OpenedAt: rec.EnteredAt,
		HumanChangesRequested: rel.HumanChangesRequested,
		Cause:                 fixqueue.Cause{Check: rel.Check, Signature: rel.Reason},
		Summary:               rel.Reason,
		RerouteFrom:           rec.Author, RerouteBy: rel.By, RerouteReason: rel.Reason,
		Author:          rec.Author,
		ReleasedToQueue: true,
	}
	if !sched.Enqueue("", item) {
		return false
	}
	h.logger.Info("[contribute-ws] fix queue: restored a released PR the queue had lost", "pr", item.Key(), "head", shortSHA(rel.Head), "released_by", rel.By, "released_at", rel.At.UTC().Format(time.RFC3339))
	return true
}

// operatorActionReleaseFacts is what the hive knows about a release when the
// row is built: the record on the PR's stage record and the live queue.
type operatorActionReleaseFacts struct {
	// Release is the release standing for the PR's current head; Standing
	// is false when the record holds none.
	Release  stagelabels.QueueRelease
	Standing bool
	// HeadMoved: a release is on record for an earlier head.
	HeadMoved bool
	// Work is where the PR stands in the fix queue right now.
	Work StageTrackerFixWork
	// AdoptNow says the row offers Adopt now.
	AdoptNow bool
}

// operatorActionReleaseFactsFor gathers the facts for it. ok is false when
// the item's newest action is not an applied release, so no lookup is made.
func (s *Server) operatorActionReleaseFactsFor(it StageTrackerItem, actions []OperatorAction) (operatorActionReleaseFacts, bool) {
	if len(actions) == 0 {
		return operatorActionReleaseFacts{}, false
	}
	a := actions[len(actions)-1]
	if a.Action != operatorActionReleaseQueue || a.Outcome != operatorActionOutcomeApplied {
		return operatorActionReleaseFacts{}, false
	}
	out := operatorActionReleaseFacts{AdoptNow: it.Takeover != nil && it.Takeover.AdoptNow}
	if rec, ok := s.stageStoreOrShared().Get(stagelabels.Key(it.Repo, it.Number)); ok {
		out.Release, out.Standing = rec.QueueReleased(it.Head)
		_, any := rec.QueueReleased("")
		out.HeadMoved = any && !out.Standing
	}
	if a.HeadSHA != "" && it.Head != "" && !strings.EqualFold(a.HeadSHA, it.Head) {
		// The ledger kept the head the release was pressed on.
		out.HeadMoved, out.Standing = true, false
	}
	if lookup := s.stageTrackerFixWorkLookup(); lookup != nil {
		out.Work, _ = lookup("", it.Repo, it.Number)
	}
	return out, true
}

// releaseRelayWords names the relay a release went to.
func releaseRelayWords(login string) string {
	if login = strings.TrimSpace(login); login != "" {
		return "@" + login + "'s relay"
	}
	return "a relay"
}

// operatorActionReleaseView fills State / Progress / ProgressAt / Human for
// an applied release from what became of it. It never leaves the row saying
// only that the release was recorded: each branch names where the work is
// now, and the ones where nothing is moving say what to press.
func operatorActionReleaseView(out *StageTrackerOperatorAction, f operatorActionReleaseFacts, now time.Time, stuckAfter time.Duration) {
	var since time.Duration
	if !out.At.IsZero() {
		since = now.Sub(out.At)
	}
	again := "Release it again for another relay attempt, or fix it on GitHub."
	if f.AdoptNow {
		again = "Press Adopt now: the hive opens its own PR carrying the author's commits and sign-off. Or release it again for another relay attempt."
	}
	stamp := func(t time.Time) {
		if !t.IsZero() {
			at := t.UTC()
			out.ProgressAt = &at
		}
	}
	rel := f.Release
	switch {
	case f.HeadMoved:
		out.State = operatorActionStateAddressed
		out.Progress = "a new commit landed on the PR after the release"
	case f.Work.InFlight:
		out.State = operatorActionStateExecuting
		at := f.Work.DispatchedAt
		if at.IsZero() {
			at = rel.TakenAt
		}
		out.Progress = releaseRelayWords(rel.TakenBy) + " took it from the fix queue and is working on it"
		if !at.IsZero() {
			out.Progress += " (" + formatSinceWords(now.Sub(at)) + " so far)"
		}
		stamp(at)
	case f.Work.Queued:
		out.State = operatorActionStateWaiting
		out.Progress = fmt.Sprintf("in the fix queue with %d ahead; no relay has taken it yet", f.Work.Ahead)
		if !rel.TakenAt.IsZero() {
			// Handed out once and returned (a refused push, a relay that
			// declined it): it waits for the next relay.
			out.Progress = fmt.Sprintf("back in the fix queue with %d ahead: %s was handed it and returned it", f.Work.Ahead, releaseRelayWords(rel.TakenBy))
		}
		if f.Work.NoPusher {
			out.Progress += ", and nobody connected can push to its branch"
		}
		if since >= stuckAfter {
			out.State = operatorActionStateStuck
			out.Human = "A relay takes it when it next asks for work. " + again
		}
	case f.Standing && rel.Outcome == stagelabels.QueueReleaseDropped:
		out.State = operatorActionStateAddressed
		out.Progress = "left the fix queue before a relay took it: " + releaseDroppedWords(rel.Why)
		stamp(rel.EndedAt)
	case f.Standing && !rel.EndedAt.IsZero() && rel.Outcome == stagelabels.QueueReleasePushed:
		out.State = operatorActionStateAddressed
		out.Progress = releaseRelayWords(rel.TakenBy) + " took it and pushed"
		stamp(rel.EndedAt)
	case f.Standing && !rel.EndedAt.IsZero():
		out.State = operatorActionStateStuck
		what := "GitHub shows no commit from that run on the PR"
		if rel.Outcome != stagelabels.QueueReleaseNotPushed {
			what = "the hive could not confirm a push, and the PR's head has not moved"
		}
		out.Progress = releaseRelayWords(rel.TakenBy) + " took it and ended its run after " + formatSinceWords(rel.EndedAt.Sub(rel.TakenAt)) + "; " + what + ". Nothing is queued now"
		out.Human = again
		stamp(rel.EndedAt)
	case f.Standing && !rel.TakenAt.IsZero():
		out.State = operatorActionStateStuck
		out.Progress = releaseRelayWords(rel.TakenBy) + " was handed it " + formatSinceWords(now.Sub(rel.TakenAt)) + " ago and that run ended without a report (the relay gave it up, or the hive restarted mid-run). Nothing is queued now"
		out.Human = again
		stamp(rel.TakenAt)
	case f.Standing && now.Sub(rel.At) > releaseRestoreMaxAge:
		out.State = operatorActionStateStuck
		out.Progress = "the fix queue lost it before a relay took it, and the release is too old to be put back by itself"
		out.Human = again
	case f.Standing:
		out.State = operatorActionStateWaiting
		out.Progress = "the fix queue no longer holds it (the hive restarted before a relay took it); it rejoins the queue when the next relay asks for work"
		if since >= stuckAfter {
			out.State = operatorActionStateStuck
			out.Human = again
		}
	default:
		// A release recorded before the hive kept its follow-through, or
		// whose stage record is gone: say that nothing is queued instead of
		// repeating that it was released.
		out.State = operatorActionStateStuck
		out.Progress = "not in the fix queue now, and the hive has no record of what became of this release"
		out.Human = again
	}
}
