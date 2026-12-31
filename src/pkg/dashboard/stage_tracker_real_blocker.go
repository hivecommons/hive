package dashboard

import (
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/writeback"
)

// The row names the real blocker (hivecommons/hive#26372).
//
// A stage's own caption says what usually holds a pull request there. These
// rows were held by something else the hive already knew: GitHub's conflict
// with the base, a run the merge gate refuses, a worker's "nothing to change".
// Each case below reads the same fact the merge gate or the lane reads.

const (
	mergeGateReasonConflicting = "conflicting"

	noChangeWaitRunning = "CI is running again"
	noChangeWaitRerun   = "waiting for the hive to re-run its CI"
	noChangeWaitPerson  = "waiting for a person to re-run or look at its CI"
	// noChangeWaitReview: every check on the head passed, so nothing is left
	// for a fixer or for a person's re-run. The head goes to review and then
	// to the merge gate (hivecommons/hive#27329).
	noChangeWaitReview = "every check on it passed, so it goes to review and then the merge gate"
)

// humanizeRealBlockerReason words the reasons of the bounded CI re-run and of
// a queue place whose front is gone, "" for any other.
func humanizeRealBlockerReason(reason string) string {
	if runs, ok := strings.CutPrefix(reason, stageengineprstage.StageReasonCIRerunExhaustedPrefix); ok {
		return "the hive re-ran " + runs + " as often as it may and it is still not green; a maintainer must look at the run"
	}
	if runs, ok := strings.CutPrefix(reason, stageengineprstage.StageReasonCIRerunCancelledPrefix); ok {
		return runs + " was cancelled on this head and the hive did not re-run it; a maintainer must re-run it or look at why it was cancelled"
	}
	switch reason {
	case stageengineprstage.StageReasonCIRerunRunning:
		return "the hive re-ran CI on this head and waits for the result"
	case stageengineprstage.StageReasonBaseRefreshFrontLeft:
		return "the PR ahead of it merged or closed; next in line for a base refresh"
	}
	return ""
}

// prConflictsWithBase reports GitHub's merge conflict with the base. The
// needs-rebase label counts only while GitHub has no answer: it lags a rebase.
func prConflictsWithBase(pr github.PullRequest) bool {
	switch strings.ToLower(strings.TrimSpace(pr.MergeableState)) {
	case "dirty", "conflicting":
		return true
	case "", "unknown":
		return labelSet(pr.Labels)["needs-rebase"]
	}
	return false
}

// stageTrackerApplyRealBlocker rewrites the caption, the next mover and the
// merge gate of a PR row whose stage words name the wrong blocker.
func (s *Server) stageTrackerApplyRealBlocker(it *StageTrackerItem, repo string) {
	if it == nil || it.Kind != "pr" {
		return
	}
	stage := stageByNumber(it.Stage)
	switch stage {
	case stagelabels.Reviewed, stagelabels.AwaitingMergeAdmission, stagelabels.PreMergeSoak:
		if it.baseConflict && it.MergeTrain == nil { // a train rebases its own members and says so
			base := nonEmpty(strings.TrimSpace(it.BaseRef), "its base branch")
			it.Caption = "Approved, but it conflicts with " + base + "; it cannot merge until the conflict is resolved"
			stageTrackerSetNextMover(it, stageTrackerConflictMover(it), "a merge conflict with "+base+" has to be resolved")
			stageTrackerHoldMergeGate(it, mergeGateReasonConflicting)
			return
		}
		if runs, ok := strings.CutPrefix(it.Reason, stageengineprstage.CIAwarenessReasonFailedRun+":"); ok {
			it.Caption = "Approved, but the merge gate holds it: the latest run of a workflow on this head is not green (" + runs + ")"
			stageTrackerHoldMergeGate(it, it.Reason)
		}
	case stagelabels.ReviewPending, stagelabels.Fixing, stagelabels.NeedsAuthor, stagelabels.ReturnedToContributor:
		if it.Reason == stageengineprstage.StageReasonBaseRefreshFrontLeft && stageTrackerActivityOnHead(it, it.ReviewActivity) && it.ReviewActivity.State == "approved" {
			it.Caption = stageTrackerApprovedWord(it.ReviewActivity) + " · " + humanizeRealBlockerReason(it.Reason)
			it.Actor = "automerge lane"
			return
		}
		if stage == stagelabels.ReviewPending && !it.ciRed {
			return
		}
		if it.Reason == stagelabels.LaneReasonDCOMissing {
			// Green checks and a worker's "nothing to change" do not sign a
			// commit off: the caption keeps naming it (hivecommons/hive#29175).
			return
		}
		rec, ok := s.standingNoWork(s.clankerLaneClaims(), repo, it.Number, it.Head)
		if !ok || rec.Outcome != clankerLaneOutcomeNoWorkNeeded {
			return
		}
		wait := noChangeWaitPerson
		switch {
		case it.Reason == stageengineprstage.StageReasonCIRerunRunning || it.ciUnsettled:
			wait = noChangeWaitRunning
		case it.ciRed && s.noChangeRerunAllowed(*it):
			wait = noChangeWaitRerun
		case it.ciGreen:
			// Green and nothing to change is a finished head, not a wait
			// for a person: a row said "waiting for a person to re-run or
			// look at its CI" over 88 passed checks.
			wait = noChangeWaitReview
		}
		it.Caption = "Nothing to change at this head, a worker reported; withheld from fixers, " + wait
		if wait == noChangeWaitReview {
			it.Caption = "Nothing to change at this head, a worker reported; " + wait
		}
		if rec.Reason != "" {
			it.Caption += ". Its note: " + rec.Reason
		}
		if at, owed := s.noWorkReleaseAt(s.canonicalLaneRepo(repo), it.Number, rec); owed {
			it.Caption += " · offered to a worker again in " + stageTrackerShortDuration(max(at.Sub(s.clankerLaneClaims().now()), time.Minute))
		}
		it.noChangeWait = wait
		mover := StageActorHive
		if wait == noChangeWaitPerson {
			mover = StageActorHuman
		}
		stageTrackerSetNextMover(it, mover, "nothing to change at this head; "+wait)
	}
}

// noChangeRerunAllowed reports whether the stage pass re-runs the red runs on
// this pull request once a worker reported its head as needing no change: the
// re-run is not switched off (auto_merge.ci_rerun.enabled: false), and the
// write-back gate would let it through. It is on by default
// (hivecommons/hive#27632). The gate is asked what the re-run itself asks it
// (github.Client.RerunNoChangeHead), without recording a refusal, so a row
// never says the hive will re-run CI on a repository where it may not.
func (s *Server) noChangeRerunAllowed(it StageTrackerItem) bool {
	if s == nil || s.deps == nil || s.deps.Config == nil || !s.deps.Config.AutoMerge.CIRerun.NoChangeIsEnabled() {
		return false
	}
	gh := s.deps.GHClient
	if gh == nil {
		return true
	}
	item := writeback.Item{Number: it.Number, IsPR: true, Author: it.Author,
		HiveAuthored: it.Author != "" && gh.IsHiveAuthorLogin(it.Author), WorkerRequestedRerun: true}
	return gh.WritebackGate().Decide(s.canonicalLaneRepo(it.Repo), item, writeback.KindCIRerun).Allowed
}

func stageTrackerConflictMover(it *StageTrackerItem) string {
	if it.AuthorKind == authorKindHive {
		return StageActorHive
	}
	return StageActorHuman
}

// stageTrackerSetNextMover sets who acts next: the hive, or a person (the
// author where the row has one, since a conflict is theirs).
func stageTrackerSetNextMover(it *StageTrackerItem, kind, why string) {
	since := it.StageSince
	it.StageActor = &StageTrackerActor{Kind: kind, Why: why, Since: since}
	if kind == StageActorHive {
		it.Actor = "the hive"
		return
	}
	it.Actor = nonEmpty(it.Author, "maintainer")
	if it.noChangeWait == noChangeWaitPerson {
		it.Actor = "maintainer"
		it.StageActor.HumanReason = "CI needs a person"
		return
	}
	it.StageActor.Login = it.Author
	it.StageActor.HumanReason = "resolve the conflict"
}

// stageTrackerHoldMergeGate stops a gate that reads "ready" or "soaking".
func stageTrackerHoldMergeGate(it *StageTrackerItem, reason string) {
	if it.MergeGate == nil {
		return
	}
	switch it.MergeGate.State {
	case MergeGateStateReady, MergeGateStateSoaking, MergeGateStatePending:
		it.MergeGate.State, it.MergeGate.Reason = MergeGateStatePending, reason
	}
}

// stageTrackerSignoffClause names the commits whose sign-off holds a pull
// request with its author, and what the author does about them; "" for any
// other reason, or when the record does not name the unsigned commits.
func stageTrackerSignoffClause(reason, who string, rec stagelabels.Record, head string) string {
	switch strings.TrimSpace(reason) {
	case stagelabels.LaneReasonDCOMissing:
		if commits, _ := rec.DCOUnsignedCommitsFor(head); len(commits) > 0 {
			return hiveSignedCommitsAre(commits) + " not signed off; " + who + " adds the Signed-off-by line and pushes the branch again"
		}
	case stagelabels.LaneReasonHiveSignoffAttribution:
		commits, _, _ := rec.DCOHiveCommitsFor(head)
		own := "it their own commit"
		if len(commits) > 1 {
			own = "them their own commits"
		}
		return hiveSignedCommitsAre(commits) + " signed by the hive's bot, not by " + who + "; make " + own + " and credit the bot as Co-authored-by"
	}
	return ""
}
