package dashboard

import (
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Who holds a returned pull request, and until when (hivecommons/hive#26488).
//
// A hive owner's pull request their own worker opened is on offer to every
// worker, the owner's included, as soon as it is returned. The row used to turn
// each reason the lane had for not offering it into "author-owned: X is live on
// its lane; nobody else may take it", from the author's roster presence alone.
// It now reads the lane's own verdict, on the finished row.

// codeSourceCIFailedOnPush marks the code activity of a pushed head whose CI
// finished red.
const codeSourceCIFailedOnPush = "ci-failed-on-push"

const stageTrackerReleasedPill = "released · any worker may take it"

// stageTrackerWorkerOf names whose worker owes the fix.
func stageTrackerWorkerOf(it *StageTrackerItem) string {
	if it.Author == "" {
		return "the author"
	}
	if it.AuthorKind == authorKindClanker {
		return it.Author + "'s worker"
	}
	return "@" + it.Author
}

// stageTrackerCIConcluded reports that every check observed on the head has a
// final result.
func stageTrackerCIConcluded(a *StageTrackerActivity) bool {
	return a != nil && a.ChecksTotal > 0 && len(a.ChecksPending) == 0 && a.ChecksPassed+a.ChecksFailed >= a.ChecksTotal
}

// stageTrackerPushFailedCI reports that CI finished red on the pushed head,
// after the push.
func stageTrackerPushFailedCI(it *StageTrackerItem, ev *StageTrackerRemediation) bool {
	a := it.CIActivity
	if a == nil || !strings.EqualFold(a.Head, it.Head) || a.ChecksFailed == 0 || !stageTrackerCIConcluded(a) {
		return false
	}
	return a.Since == nil || ev.Since == nil || !a.Since.Before(*ev.Since)
}

func stageTrackerCIFailedWord(it *StageTrackerItem) string {
	if a := it.CIActivity; a != nil && len(a.ChecksFailing) > 0 {
		return "CI failed: " + a.ChecksFailing[0]
	}
	return "CI failed"
}

// stageTrackerReleaseWords is the pill and the sentence of a released row. hold
// is why the lane does not offer it right now, "" when it does or when nothing
// more is known.
func stageTrackerReleaseWords(it StageTrackerItem, a StageTrackerAdoption, hold string, now time.Time) (pill, text string) {
	who := "the author"
	if it.Author != "" {
		who = "@" + it.Author
	}
	switch {
	case a.PoolOffered:
		return stageTrackerReleasedPill, poolOfferedAdoptionText(who)
	case it.Rework != nil && it.Rework.State == reworkStateInProgress && it.Rework.Actor != "":
		return "held by " + it.Rework.Actor + "'s worker", "held by @" + it.Rework.Actor + "'s worker until it pushes or its session ends"
	case it.FromFork && !it.MaintainerCanModify:
		return "only " + it.Author + " can push", "only " + who + " can push to this fork, so no other worker can take it"
	case a.ReleaseAt != nil:
		in := stageTrackerShortDuration(max(a.ReleaseAt.Sub(now), time.Minute))
		return "no worker on it · offered again in " + in, "no worker holds it: one reported nothing to change; offered to any worker again in " + in
	case hold != "":
		return "not on offer yet", "not on offer to other workers yet: " + hold
	}
	return "not on offer yet", "waiting on " + who + "'s worker; not on offer to other workers yet"
}

// stageTrackerReleaseCIFailedCaption words the pushed-red CI of a row any
// worker may take: the fix is not owed to the worker whose push failed. It
// runs on every pool-offered row, whatever route offered it — a worker's
// report lifting, the nudge clock, an operator's release — so the PR column
// cannot say "fix owed" under a pill that says any worker may take it.
func stageTrackerReleaseCIFailedCaption(it *StageTrackerItem) {
	if c := it.CodeActivity; c != nil && c.Source == codeSourceCIFailedOnPush {
		c.Caption = stageTrackerCIFailedWord(it) + " · any worker may take it"
	}
}

// stageTrackerApplyRelease words a released row from the lane's verdict, once
// the row's CI, review and rework are known. repo is the qualified repository.
func (s *Server) stageTrackerApplyRelease(it *StageTrackerItem, repo string, now time.Time) {
	a := it.Adoption
	if a != nil && a.BlockedBy == "" && a.QueuedBy == "" && a.PoolOffered {
		a.Pill = stageTrackerReleasedPill
		stageTrackerReleaseCIFailedCaption(it)
		return
	}
	if a == nil || a.BlockedBy != stagelabels.AdoptBlockedReleasedToWorkers {
		return
	}
	row := *it
	row.Repo = repo
	hold := ""
	if stageTrackerAuthorOwnedLaneStage(it.Stage) {
		a.PoolOffered = s.stageTrackerPoolOffered(row)
		hold = stageTrackerAuthorOwnedLaneHold(row)
	}
	a.ReleaseAt = nil
	if !a.PoolOffered {
		if rec, held := s.standingNoWork(s.clankerLaneClaims(), repo, it.Number, it.Head); held {
			if at, owed := s.noWorkReleaseAt(s.canonicalLaneRepo(repo), it.Number, rec); owed {
				a.ReleaseAt = &at
			}
		}
	}
	before := a.Text
	a.Pill, a.Text = stageTrackerReleaseWords(row, *a, hold, now)
	if before != "" {
		it.Caption = strings.Replace(it.Caption, before, a.Text, 1)
	}
	if a.PoolOffered {
		stageTrackerReleaseCIFailedCaption(it)
	}
}
