package dashboard

import (
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Rework pickup on a waiting-on row (hivecommons/hive#15280): when a PR is
// returned to its author (071 Needs author for a human, 072 Returned to
// contributor for a clanker PR), the waiting-on pill said who the hive
// waits on and whether their clanker was online — nothing about whether
// anyone had picked the request up. The operator's question: "how can I
// know when the clanker or the author has started the rework?" The row's
// `rework` field answers from data the tracker already holds, never a
// fresh GitHub call: the stage record (when the request went out and for
// which head), the hub's fix queue (the clanker's relay was handed the fix
// task, or it waits in their queue), the PR list payload (updated_at,
// head) — in that order of confidence.

// Rework states and evidence on the wire.
const (
	reworkStateRequested    = "requested"
	reworkStateAcknowledged = "acknowledged"
	reworkStateInProgress   = "in_progress"
	reworkStatePushed       = "pushed"

	// reworkEvidenceQueued: the fix waits in the clanker's hub queue behind
	// other fixes (still "requested": nobody has it in hand yet).
	reworkEvidenceQueued = "queued"
	// reworkEvidenceClaim: the clanker's relay took the fix-pr task.
	reworkEvidenceClaim = "claim"
	// reworkEvidenceActivity: the PR's updated_at moved after the request
	// and after the hive's own last word — a comment or an edit by someone
	// (the list payload cannot say who).
	reworkEvidenceActivity = "activity"
	// reworkEvidenceCommit: the PR head is no longer the one the request
	// named.
	reworkEvidenceCommit = "commit"
	// reworkEvidenceNoPusher: nobody connected can push to the PR's branch,
	// so the rework waits for someone who can
	// (hivecommons/hive#25016).
	reworkEvidenceNoPusher = "no_pusher"

	// reworkActivitySlack is how far past the request (or the hive's own
	// nudge comment) updated_at must move before it counts as somebody
	// else's activity: the hive's label writes and nudge comment bump
	// updated_at themselves, within seconds of the record's timestamps.
	reworkActivitySlack = 2 * time.Minute
)

// StageTrackerRework is the `rework` field of a row returned to its author.
type StageTrackerRework struct {
	// State is requested (sent, nobody has acted), acknowledged (activity on
	// the PR since), in_progress (the clanker's relay holds the fix task)
	// or pushed (a new head is up; re-review pending).
	State string `json:"state"`
	// Actor is who the signal is about: the author, the clanker an
	// operator rerouted the fix to, or - once a relay holds the fix task -
	// the contributor whose relay is working it, who may be neither
	// (hivecommons/hive#26249).
	Actor string `json:"actor"`
	// RequestedAt is when the request went out: the first nudge / 071 note
	// when one was posted, else when the row entered the stage.
	RequestedAt *time.Time `json:"requested_at,omitempty"`
	// Since is when the current state began (absent when unknown).
	Since *time.Time `json:"since,omitempty"`
	// Evidence names what the state rests on: queued, claim, activity, commit.
	Evidence string `json:"evidence,omitempty"`
	// Mode is the fix dispatch mode on a claim (spawn / preempt / boundary).
	Mode string `json:"mode,omitempty"`
	// Ahead is how many fixes wait before this one in the clanker's queue.
	Ahead int `json:"ahead,omitempty"`
	// Head is the new head on a pushed state.
	Head string `json:"head,omitempty"`
	// OwedBy names who owes the next move on a pushed state
	// (hivecommons/hive#16615): "hive-reviewer" when the new head needs the
	// hive's re-review and nothing on it is the author's to fix, so the
	// waiting-on pill names the hive, not the author; "author" when they
	// still owe something on the pushed head — red CI, changes requested on
	// it, or a conflict nobody in the hive is rebasing. Empty on the other
	// states (and from older servers, which the dashboard reads from the
	// activities instead).
	OwedBy string `json:"owed_by,omitempty"`
	// LentPush: the in-progress rework pushes with a key the hive lent the
	// task (hivecommons/hive#25022).
	LentPush bool `json:"lent_push,omitempty"`
	// Reasked marks a pushed state whose head the hive has already answered:
	// the stage engine took the pushed head, found it wanting and returned
	// the PR to its author on that same head. The push still reads as the
	// author's answer to the original ask, but nothing is pending on the
	// hive's side any more: the rework is owed again, so the row is not held
	// by its lane and OwedBy names the author (hivecommons/hive#25960).
	Reasked bool `json:"reasked,omitempty"`
}

// awaitsHive reports that a pushed head still waits on the hive's answer: the
// engine has not evaluated it yet, so the push is work in flight. A pushed
// head the engine already re-asked on (Reasked) waits on nobody but whoever
// takes the rework up next.
func (r *StageTrackerRework) awaitsHive() bool {
	return r != nil && r.State == reworkStatePushed && !r.Reasked
}

// Who owes the next move on a pushed head.
const (
	reworkOwedByHiveReviewer = "hive-reviewer"
	reworkOwedByAuthor       = "author"
)

// stageTrackerApplyReworkOwedBy fills Rework.OwedBy once the row's CI and
// review activity are known (they are derived after the rework field).
func stageTrackerApplyReworkOwedBy(it *StageTrackerItem) {
	if it == nil || it.Rework == nil || it.Rework.State != reworkStatePushed {
		return
	}
	it.Rework.OwedBy = stageTrackerReworkOwedBy(*it)
}

// stageTrackerReworkOwedBy answers "who owes the next move on the pushed
// head?" The author owes it only when the head itself asks them for
// something: CI failing on it, review findings against it, or a merge
// conflict the hive is not rebasing. Otherwise the re-review of the new
// head is the hive reviewer's to deliver.
func stageTrackerReworkOwedBy(it StageTrackerItem) string {
	onHead := func(a *StageTrackerActivity) bool {
		return a != nil && (a.Head == "" || it.Head == "" || strings.EqualFold(a.Head, it.Head))
	}
	if onHead(it.CIActivity) && it.CIActivity.State == "failing" {
		return reworkOwedByAuthor
	}
	if onHead(it.ReviewActivity) && it.ReviewActivity.State == "changes_requested" {
		return reworkOwedByAuthor
	}
	conflict := strings.Contains(strings.ToLower(it.Reason), "conflict")
	rebasing := stageTrackerRebaseInHand(it)
	if conflict && !rebasing {
		return reworkOwedByAuthor
	}
	// The engine already answered the pushed head and returned the PR on
	// it: whatever it asked for is the author's, even when the CI reading
	// cannot say "failing" (required set unknown) and no reviewer verdict
	// stands on the head (hivecommons/hive#25960). A conflict the hive is
	// rebasing stays the hive's move.
	if it.Rework != nil && it.Rework.Reasked && !(conflict && rebasing) {
		return reworkOwedByAuthor
	}
	// A DCO ask parks the head on the author's sign-off; no re-review is
	// queued for it (hivecommons/hive#17789).
	if stageTrackerAuthorDCOReason(it.Reason) {
		return reworkOwedByAuthor
	}
	return reworkOwedByHiveReviewer
}

// stageTrackerRebaseInHand reports that the hive's own rebase loop still has
// the head: an attempt is dispatched or still to come. An exhausted loop
// ("Rebase failed · 2/2 — needs a person") has handed the head back, so it
// neither makes the next move the hive's nor keeps a second writer off the
// branch (hivecommons/hive#25969).
//
// An attempt that is only counted or routed is nobody's yet: it holds nothing
// (hivecommons/hive#26488). A rebase the merge train asked for does.
func stageTrackerRebaseInHand(it StageTrackerItem) bool {
	if it.Rebase == nil || it.Rebase.Exhausted {
		return false
	}
	return it.Rebase.Delivered || (it.LeftTrain != nil && it.LeftTrain.Why == "rebasing")
}

// stageTrackerAuthorDCOReason reports a lane reason that asks the author to
// fix their commits' sign-off.
func stageTrackerAuthorDCOReason(reason string) bool {
	switch strings.TrimSpace(reason) {
	case stagelabels.LaneReasonDCOMissing, stagelabels.LaneReasonHiveSignoffAttribution:
		return true
	}
	return false
}

// StageTrackerFixWork is the hub's fix-queue standing for one PR and one
// contributor (ContributeWSHub.FixWorkFor).
type StageTrackerFixWork struct {
	Queued       bool
	QueuedAt     time.Time
	Ahead        int
	InFlight     bool
	DispatchedAt time.Time
	// Holder is WHO holds the in-flight dispatch (the relay login, or
	// login#instance), so a row that says it is being worked can name the
	// worker instead of only the actor the tracker asked about.
	Holder string
	Mode   string
	// NoPusher: nobody connected can push to the PR's branch, so the rework
	// waits for someone who can (hivecommons/hive#25016). Set for a queued
	// PR and for a 072 PR that is in no queue.
	NoPusher bool
	// LentPush: the in-flight task was lent a push key
	// (hivecommons/hive#25022).
	LentPush bool
	// Worker is the login of the relay that holds the in-flight task. The
	// fix queue is global, so it can be another contributor than the one the
	// lookup was asked about (hivecommons/hive#26249). Empty when unknown.
	Worker string
}

// stageTrackerFixWorkLookup is the live fix-queue lookup the tracker uses:
// the contribute hub when the server has one. Tests inject fixWorkLookup.
func (s *Server) stageTrackerFixWorkLookup() func(login, repo string, number int) (StageTrackerFixWork, bool) {
	if s == nil {
		return nil
	}
	if s.fixWorkLookup != nil {
		return s.fixWorkLookup
	}
	if s.contributeHub == nil {
		return nil
	}
	hub := s.contributeHub
	return hub.FixWorkFor
}

// stageTrackerReworkFor derives the `rework` field for a PR row waiting on
// login at stage (071 / 072 only). rec is the row's stage record; fixWork
// is the hub's fix-queue lookup (nil when the server has none).
func stageTrackerReworkFor(it StageTrackerItem, login string, stage stagelabels.Stage, rec stagelabels.Record, hasRec bool, fixWork func(login, repo string, number int) (StageTrackerFixWork, bool), now time.Time) *StageTrackerRework {
	if login == "" || it.Kind != "pr" || !hasRec {
		return nil
	}
	if stage != stagelabels.NeedsAuthor && stage != stagelabels.ReturnedToContributor {
		return nil
	}
	requested := rec.NudgeStart()
	if requested.IsZero() {
		requested = rec.EnteredAt
	}
	// A re-ask on the head the author pushed restarts the nudge clock and
	// the stage entry; the ask the operator cares about is the original
	// one (hivecommons/hive#16021).
	pushedHead, pushedAt, reasked, pushed := stageTrackerReworkPushed(it, stage, rec)
	if pushed && !rec.ReworkAskedAt.IsZero() && rec.ReworkAskedAt.Before(requested) {
		requested = rec.ReworkAskedAt
	}
	if requested.IsZero() {
		return nil
	}
	out := &StageTrackerRework{State: reworkStateRequested, Actor: login}
	t := requested
	out.RequestedAt = &t
	// A rerouted fix is another clanker's to pick up while the reroute
	// stands on this head.
	actors := []string{login}
	if to := strings.TrimSpace(rec.RerouteTo); to != "" && !strings.EqualFold(to, login) && (rec.RerouteHead == "" || rec.RerouteHead == it.Head) {
		actors = append(actors, to)
	}
	// Pushed: the head the request named is gone. The stage engine routes
	// the row back to 050 on its next sweep; until then the row says so.
	// Or the engine already did, found the pushed head red again and asked
	// once more for it: the author answered the ask all the same.
	if pushed {
		out.State, out.Evidence, out.Head = reworkStatePushed, reworkEvidenceCommit, pushedHead
		out.Reasked = reasked
		if !pushedAt.IsZero() {
			if pushedAt.After(now) {
				pushedAt = now
			}
			out.Since = &pushedAt
		}
		return out
	}
	if fixWork != nil {
		var queued *StageTrackerFixWork
		var queuedActor string
		var noPusher bool
		for _, actor := range actors {
			w, ok := fixWork(actor, it.Repo, it.Number)
			if !ok {
				continue
			}
			if w.InFlight {
				// The row names whoever holds the task now, not only the
				// author it was first asked of (hivecommons/hive#26249):
				// the dispatch's worker (its lease owner, else its holder),
				// else the holder the lane booked it for, else the actor.
				holder := strings.TrimSpace(w.Worker)
				if holder == "" {
					holder = strings.TrimSpace(w.Holder)
				}
				if holder == "" {
					holder = actor
				}
				out.State, out.Evidence, out.Actor, out.Mode = reworkStateInProgress, reworkEvidenceClaim, holder, w.Mode
				out.LentPush = w.LentPush
				if !w.DispatchedAt.IsZero() {
					d := w.DispatchedAt
					out.Since = &d
				}
				return out
			}
			if w.NoPusher {
				noPusher = true
			}
			if w.Queued && queued == nil {
				wc := w
				queued, queuedActor = &wc, actor
			}
		}
		if queued != nil {
			out.Evidence, out.Actor, out.Ahead = reworkEvidenceQueued, queuedActor, queued.Ahead
			if !queued.QueuedAt.IsZero() {
				q := queued.QueuedAt
				out.Since = &q
			}
		}
		if noPusher {
			// Nobody connected can push to the PR's branch: the rework
			// waits for someone who can (hivecommons/hive#25016), queued
			// or not.
			out.Evidence = reworkEvidenceNoPusher
		}
	}
	// Acknowledged: the PR moved after the request and after the hive's own
	// last comment on it — somebody replied or edited.
	if it.UpdatedAt != nil {
		floor := requested
		if rec.LastNudgeAt.After(floor) {
			floor = rec.LastNudgeAt
		}
		if rec.EnteredAt.After(floor) {
			floor = rec.EnteredAt
		}
		if u := *it.UpdatedAt; u.After(floor.Add(reworkActivitySlack)) && !u.After(now.Add(reworkActivitySlack)) {
			out.State, out.Evidence, out.Mode, out.Ahead = reworkStateAcknowledged, reworkEvidenceActivity, "", 0
			out.Since = &u
			return out
		}
	}
	if out.Since == nil {
		out.Since = out.RequestedAt
	}
	return out
}

// stageTrackerReworkPushed reports the author's head pushed after the ask,
// and when it landed when the record knows: the row's head is no longer
// the one the nudge named (the sweep has not re-staged the row yet; the
// push instant is the booked one when the webhook saw it), or the record
// remembers the push across the re-ask on that head
// (hivecommons/hive#16021) — unless the re-ask is a review verdict on it,
// which means the re-review the push queued has happened and the new ask
// stands on its own. reasked is true for the remembered-across-the-re-ask
// case: the engine has evaluated the pushed head and asked the author again
// on it, so nothing about the push is still pending on the hive's side
// (hivecommons/hive#25960).
func stageTrackerReworkPushed(it StageTrackerItem, stage stagelabels.Stage, rec stagelabels.Record) (head string, at time.Time, reasked, ok bool) {
	if stageTrackerAuthorPushSatisfied(it, stage, rec) {
		if strings.EqualFold(rec.LastPushSha, it.Head) {
			at = rec.LastPushAt
		}
		return it.Head, at, false, true
	}
	head, at, ok = rec.ReworkPushed()
	if !ok || (it.Head != "" && !strings.EqualFold(it.Head, head)) {
		return "", time.Time{}, false, false
	}
	if stageTrackerReworkAnswered(rec.Reason) {
		return "", time.Time{}, false, false
	}
	// The record is back at an author stage on the head the author pushed
	// for the standing ask: the engine evaluated that head and asked again.
	return head, at, true, true
}

// stageTrackerReworkAnswered reports whether the standing ask's reason is
// a review verdict — a reviewer or the swarm looked at the pushed head and
// asked for more — rather than a gate the hive reads off the head (CI,
// conflict, sign-off).
func stageTrackerReworkAnswered(reason string) bool {
	return stageTrackerPushNext(stagelabels.NeedsAuthor, reason) == pushNextReReview
}

// stageTrackerReworkWorkerClaimant makes the row's holder the contributor
// whose relay is working its rework, when that is somebody other than the
// author (hivecommons/hive#26249). The fix queue hands a returned PR to any
// relay that can deliver the fix, so the author-derived claimant named the
// wrong person for exactly the rows another contributor had taken over. A row
// the claim ledger already names a holder for keeps that holder, and a row
// its own author is working is left as it was.
func stageTrackerReworkWorkerClaimant(it *StageTrackerItem) {
	if it == nil || it.Rework == nil || it.Rework.State != reworkStateInProgress || it.Rework.Evidence != reworkEvidenceClaim {
		return
	}
	worker := strings.TrimSpace(it.Rework.Actor)
	if worker == "" || strings.EqualFold(worker, strings.TrimSpace(it.Author)) {
		return
	}
	if c := it.Claimant; c != nil && c.Source != claimantSourceAuthor {
		return
	}
	it.Claimant = &StageTrackerClaimant{Kind: claimantKindClanker, Login: worker, Since: it.Rework.Since, Source: claimantSourceFixQueue}
}
