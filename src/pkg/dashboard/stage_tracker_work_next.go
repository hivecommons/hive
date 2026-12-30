package dashboard

import (
	"slices"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/github/automerge"
)

// A row that is not moving says what it waits for and until when; a row that
// is moving does not look idle (hivecommons/hive#27710). work.waiting_for
// names who or what (stage_tracker_waiting_for.go); work.next adds what
// happens next and when, and work.moving why a row nobody holds is not idle.

// stageTrackerOwnAuthored reports a pull request under one of the hive's
// owners' or authorized users' logins: the adoption engine treats it as a
// person's own and takes it over only when an operator asks
// (automerge.personAuthored). One a repository workflow opened under such a
// login is not theirs (hivecommons/hive#17450).
func (s *Server) stageTrackerOwnAuthored(it StageTrackerItem) bool {
	author := strings.TrimPrefix(strings.TrimSpace(it.Author), "@")
	return author != "" && !it.workflowOpened && s.delegatedOwnerLogin(author)
}

// stageTrackerSetWorkNext runs after stageTrackerSetWaitingFor, on the
// resolved rows.
func (s *Server) stageTrackerSetWorkNext(items []StageTrackerItem, now time.Time) {
	for i := range items {
		it := &items[i]
		if it.Kind != "pr" || it.Simple == nil || it.Simple.Stage != simpleStagePR || it.Simple.NeedsDecision || it.Simple.parked() || it.Work == nil {
			continue
		}
		// Written to a copy, since the pointer may be shared; a row that gains
		// nothing keeps the pointer it had.
		work := *it.Work
		if work.Active {
			work.Next = s.stageTrackerHeldDraftNext(*it, now)
		} else {
			work.Next = stageTrackerWaitNext(*it, work.WaitingFor, now)
			if it.PRWait == nil || it.PRWait.State != prWaitStuck {
				work.Moving = stageTrackerMoving(*it, now)
			}
			if work.WaitingFor == "" && work.Next != "" && it.PRWait != nil {
				work.WaitingFor = it.PRWait.For
				// An outside wait's words are a clause ("CI is running
				// again"), which cannot follow "Waiting for" on its own.
				if it.PRWait.State == prWaitOutside {
					work.WaitingFor = "the hive (" + strings.TrimSuffix(it.PRWait.For, ".") + ")"
				}
			}
		}
		if work.Next != it.Work.Next || work.Moving != it.Work.Moving || work.WaitingFor != it.Work.WaitingFor {
			it.Work = &work
		}
	}
}

// stageTrackerWaitNext is when the wait on a row nobody holds ends, from its
// pr_wait. "" when waiting already says it, or nothing is known.
func stageTrackerWaitNext(it StageTrackerItem, waiting string, now time.Time) string {
	w := it.PRWait
	if w == nil || stageTrackerSupersededGracePending(it) {
		return ""
	}
	var left, late string
	if w.Deadline != nil {
		if w.Deadline.After(now) {
			left = stageTrackerShortDuration(w.Deadline.Sub(now))
		} else {
			late = stageTrackerShortDuration(now.Sub(*w.Deadline))
		}
	}
	switch w.State {
	case prWaitContributorOnline, prWaitContributorOffline:
		switch {
		case w.Then == prWaitThenOwnAuthor:
			return "the hive does not take it over"
		case strings.Contains(waiting, "the hive takes it over"):
			return ""
		case left != "":
			return "the hive takes it over in " + left + " if nothing is pushed"
		case late != "":
			// The takeover's time has passed, so it is due: the adoption
			// sweep runs it. The row says the step that runs, never a wait
			// resting on the time it missed (hivecommons/hive#27710); the
			// count keeps the miss visible past the sweeps' slack.
			return "the hive takes it over on its next sweep"
		case it.PersonTakeover != nil:
			return w.Then
		}
	case prWaitOutside:
		if left != "" {
			// A recheck wait restates its time in the pass that reads it
			// (stageTrackerPRWaitOf), so its deadline is always ahead.
			return "the hive looks at it again in " + left
		}
	case prWaitOffered:
		switch {
		case w.For == prWaitWordsOwnDraftFor && left != "":
			return "a hive worker takes it in " + left
		case late != "":
			// Past the limit the offer does not rest: the lane hands the row
			// out first (arrangeLanePriority), so the next worker that frees
			// up takes it, and the miss stays counted
			// (pr-waiting-without-owner-or-deadline,
			// hivecommons/hive#27710).
			return "it is on offer to workers now and is handed out first"
		default:
			// The offer still runs, and the miss is counted
			// (pr-waiting-without-owner-or-deadline), not restated as a
			// past time on the row.
			return "it is on offer to workers now"
		}
	}
	return ""
}

// stageTrackerHeldDraftNext is the takeover time of a contributor's draft that
// a live session holds. Such a row has no pr_wait, and the engine's clock runs
// all the same (automerge.DraftAdoption), so the row names it.
func (s *Server) stageTrackerHeldDraftNext(it StageTrackerItem, now time.Time) string {
	contributor := it.AuthorKind == authorKindClanker || (it.workflowOpened && it.AuthorKind == authorKindHuman)
	if s == nil || s.deps == nil || s.deps.Config == nil || !slices.Contains(it.Modifiers, modDraft) || !contributor {
		return ""
	}
	clock := s.stageTrackerAdoptionClock()
	if !clock.Enabled || !s.deps.Config.HubView().DraftTakeoverEnabled() || s.stageTrackerOwnAuthored(it) ||
		it.OnHold || stageTrackerOnHold(it) || slices.Contains(it.Modifiers, modNeedsHuman) || stageTrackerSentinelHeld(it) {
		return ""
	}
	var presence automerge.ContributorPresence
	if lookup := s.stageTrackerPresence(); lookup != nil {
		presence, _ = lookup(strings.TrimPrefix(strings.TrimSpace(it.Author), "@"))
	}
	v := automerge.DraftAdoption(nonEmpty(it.Head, "draft"), stageTrackerQuietSince(it), clock.AdoptionClock, now, presence, true)
	if !v.Running || !v.At.After(now) {
		return ""
	}
	return "the hive takes it over in " + stageTrackerShortDuration(v.At.Sub(now)) + " if nothing is pushed"
}

// stageTrackerMoving says why a pull request nobody holds is still moving:
// its checks or a review are running on this head, or it was pushed inside the
// activity window. "" when none of those.
func stageTrackerMoving(it StageTrackerItem, now time.Time) string {
	if stageTrackerHumanGateOnHead(it.CIActivity, it.Head) && stageTrackerCIGateState(it.CIActivity) == gateCIRunning {
		return "checks are running on this head"
	}
	if stageTrackerHumanGateOnHead(it.ReviewActivity, it.Head) && it.ReviewActivity != nil &&
		slices.Contains(simpleReviewRunning, it.ReviewActivity.State) {
		return "a review is running"
	}
	push := it.Work.LastPushAt
	if push != nil && !push.After(now) && now.Sub(*push) <= stageTrackerPersonPushFresh {
		return "pushed " + stageTrackerShortDuration(now.Sub(*push)) + " ago"
	}
	return ""
}

// simpleReviewRunning are the review states in which a reviewer is at this
// head now.
var simpleReviewRunning = []string{"reviewing", "adjudicating"}
