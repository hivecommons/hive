package dashboard

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/delegatedecision"
	"github.com/hivecommons/hive/pkg/escalation"
	"github.com/hivecommons/hive/pkg/gfi"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The simple workflow takes its own needs-human off a pull request once the
// finding it asked about is gone: the head moved, or the check the worker
// reported about ended differently. liftStallFallbackNeedsHuman needs the
// adjudicator to clear the head; this needs only that nothing is left to ask.

// simpleCIRerunWait is how long a "nothing to change" report on a red head
// waits for the bounded CI re-run (auto_merge.ci_rerun) to start before the
// owner is asked. needs-human stops that re-run, so asking first would cancel
// it. Once CI ran again after the report, each re-run the head may still get
// has as long (simpleCIRerunWaitFor), so the owner is not asked, and the label
// not put on, in the middle of a re-run (hivecommons/hive#27632).
const simpleCIRerunWait = time.Hour

// simpleCIRerunOver reports a stage reason that says no re-run will come: the
// re-runs are spent, only cancelled runs are left, or GitHub refused the hive
// the re-run. The owner is then asked at once, not an hour later.
func simpleCIRerunOver(reason string) bool {
	return strings.HasPrefix(reason, prstage.StageReasonCIRerunExhaustedPrefix) ||
		strings.HasPrefix(reason, prstage.StageReasonCIRerunCancelledPrefix) ||
		reason == prstage.StageReasonUnauthorizedPrefix+prstage.UnauthorizedStepRerunCI
}

// simpleCIRerunStarted reports that CI ran on pr's listed head after a worker
// reported it at reported: checks run now, or one started or ended since.
func simpleCIRerunStarted(pr ghpkg.PullRequest, reported time.Time) bool {
	if pr.CIChecksRunning {
		return true
	}
	a := pr.CIActivity
	if a == nil || !strings.EqualFold(a.Head, pr.HeadSHA) {
		return false
	}
	return slices.ContainsFunc(a.Checks, func(c ghpkg.PRActivityCheck) bool { return c.Since != nil && c.Since.After(reported) })
}

// simpleCIRerunWaitFor is how long after the report the owner is not asked:
// simpleCIRerunWait for the first re-run to start, and once CI ran again, as
// long again for each of the maxPerHead re-runs.
func simpleCIRerunWaitFor(started bool, maxPerHead int) time.Duration {
	if !started {
		return simpleCIRerunWait
	}
	return simpleCIRerunWait * time.Duration(1+max(maxPerHead, 0))
}

// simpleAwaitsCIRerun reports a head whose worker found nothing to change, whose
// CI is red or was cut off, and whose red runs the stage pass may still re-run
// by itself or is re-running now.
func (s *Server) simpleAwaitsCIRerun(it StageTrackerItem, now time.Time) bool {
	if it.Kind != "pr" || !s.noChangeRerunAllowed(it) || simpleCIRerunOver(it.Reason) || escalation.HasNeedsHumanLabel(it.Labels) || simpleConflictsNow(it) {
		return false
	}
	rec, ok := s.standingNoWork(s.clankerLaneClaims(), it.Repo, it.Number, it.Head)
	if !ok || rec.Outcome != clankerLaneOutcomeNoWorkNeeded {
		return false
	}
	pr, listed := s.listedPR(s.canonicalLaneRepo(it.Repo), it.Number)
	if !listed || !strings.EqualFold(pr.HeadSHA, it.Head) {
		return false
	}
	started := it.Reason == prstage.StageReasonCIRerunRunning || simpleCIRerunStarted(pr, rec.At)
	if now.Sub(rec.At) >= simpleCIRerunWaitFor(started, s.deps.Config.AutoMerge.CIRerun.EffectiveMaxPerHead()) {
		return false
	}
	sig := clankerLaneHeadSignalsOf(pr)
	if len(sig.ChangesRequestedBy) > 0 {
		return false
	}
	// While checks run sig.Checks is empty, even with one red again already.
	// A check that was cut off (cancelled, timed out, stale) is not counted
	// in the status, and is what the re-run is for.
	return pr.CIChecksRunning || (len(sig.Checks) > 0 && sig.Checks[0] == "failure") || len(sig.CutOff) > 0
}

// checksCutOff names the finished checks on pr's head that ended without a
// verdict (cancelled, timed out, stale). CIStatus does not count them as red.
// nil means the head's checks were not read; empty means there are none.
func checksCutOff(pr ghpkg.PullRequest) []string {
	a := pr.CIActivity
	if a == nil || !strings.EqualFold(a.Head, pr.HeadSHA) {
		return nil
	}
	names := []string{}
	for _, c := range a.Checks {
		if c.State == "completed" && ghpkg.CheckConclusionIsRed(c.Conclusion) && c.Conclusion != "failure" && c.Conclusion != "action_required" {
			names = append(names, c.Name)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// simpleParkHeadGreen reports that every check seen on the listed head finished
// and passed, leaving out the check needs-human itself keeps red. It counts the
// checks itself: with native-queue-policy as the only required check the row's
// own CI state reads "unknown" while needs-human is on, never "passing".
func simpleParkHeadGreen(it StageTrackerItem, pr ghpkg.PullRequest, now time.Time) bool {
	sig := clankerLaneHeadSignalsOf(pr)
	if len(sig.Checks) != 1 || sig.Checks[0] != "success" || sig.Conflict || len(sig.ChangesRequestedBy) > 0 {
		return false
	}
	row := it.CIActivity
	if row == nil || !strings.EqualFold(row.Head, it.Head) || (row.State != "passing" && (row.State != "unknown" || row.Blocker != "")) {
		return false
	}
	a := ghpkg.HeadCIActivity(it.Repo, it.Head, pr.CIActivity)
	if a == nil || !strings.EqualFold(a.Head, it.Head) || a.WorkflowApprovalUnknown || len(a.WorkflowStartupFailures) > 0 ||
		(a.WorkflowApproval != nil && a.WorkflowApproval.Pending > 0) {
		return false
	}
	// The row's own tally drops the check needs-human keeps red by name
	// whatever its state (stageTrackerDropHeldPolicy), which is the right
	// reading for a display. A label-lift decision takes the tighter one:
	// only a check that ended red is excused, so a pending or passing check
	// of that name still counts toward the head. The name match itself
	// stays the documented trade-off of HeldPolicyChecks — an actor who
	// could name a failing job so could take the label off by hand.
	counted := stageTrackerCITestActivity(a)
	counted.Checks = slices.DeleteFunc(counted.Checks, func(c ghpkg.PRActivityCheck) bool {
		return c.State == "completed" && ghpkg.CheckConclusionIsRed(c.Conclusion) && ghpkg.IsHeldPolicyCheck(pr.Labels, c.Name)
	})
	var seen StageTrackerActivity
	stageTrackerCountHeadChecks(&seen, counted, now)
	return seen.ChecksTotal > 0 && seen.ChecksPassed == seen.ChecksTotal
}

// simpleParkSettled reports a pull request parked only by the simple workflow's
// own needs-human, whose finding is gone and whose head has nothing left to
// fix or to ask.
func (s *Server) simpleParkSettled(it StageTrackerItem, rec stagelabels.Record, now time.Time) bool {
	if it.Kind != "pr" || it.Head == "" || it.OnHold || rec.StallAt.IsZero() ||
		rec.StallAction != stagelabels.StallActionNeedsHuman || rec.StallReason != simpleUnmovedReason ||
		!escalation.HasNeedsHumanLabel(it.Labels) {
		return false
	}
	// The park asked about a worker report. A new green head answers "nothing
	// to change", "could not move it" and "cannot push to the branch"; it does
	// not answer "close it?" (superseded) or a wait on another item (blocked)
	// unless the wait was for red checks (simpleParkBlockedOnCI), and a park from before the outcome was recorded is not lifted either.
	aboutHead := slices.Contains([]string{clankerLaneOutcomeNoWorkNeeded, clankerLaneOutcomeUnmoved, clankerLaneOutcomeNotWritable}, rec.StallOutcome)
	if aboutHead && rec.StallHead != "" && !strings.EqualFold(rec.StallHead, it.Head) && s.simpleParkHeadGone(it) {
		return true
	}
	if it.Reason != "label:"+config.DefaultNeedsHumanLabel {
		return false
	}
	switch {
	case aboutHead:
	case rec.StallOutcome == simpleParkBlockedOnCI:
		// What it waited for reached the branch with a new commit. The head
		// it was reported on turning green says less, so that keeps asking.
		if rec.StallHead == "" || strings.EqualFold(rec.StallHead, it.Head) {
			return false
		}
	default:
		return false
	}
	if simpleParkOtherQuestion(it) || stageTrackerReworkDefects(it).any() {
		return false
	}
	// The review as a whole can ask for a person while every perspective approves.
	if a := it.ReviewActivity; a != nil && (a.State == reviewStateHumanDecision || slices.ContainsFunc(a.Perspectives, func(p StageTrackerPerspective) bool {
		return !strings.EqualFold(p.Verdict, string(review.VerdictApprove))
	})) {
		return false
	}
	repo := s.canonicalLaneRepo(it.Repo)
	if _, onHead := s.clankerLaneClaims().noWorkAtHead(repo, it.Number, it.Head); onHead && !s.simpleNothingLeftToFix(it, s.clankerLaneClaims()) {
		return false
	}
	// No report stands on this head, or the one that does says that nothing is
	// left to change and the listing agrees: it is a new head, a check the
	// worker reported about changed, or it was parked on an older reading.
	// What is left is that the head needs nothing.
	pr, listed := s.listedPR(repo, it.Number)
	return listed && strings.EqualFold(pr.HeadSHA, it.Head) && simpleParkHeadGreen(it, pr, now) &&
		!s.changesRequestedSince(repo, it.Number, it.Head, rec.StallAt) && s.simpleReworkUnheld(it, now)
}

// simpleParkHeadGone reports a park about a commit that is no longer the head,
// with nobody else's question beside it. What the new head still needs is a
// worker's or the review's: a conflict, a red check and a change request do not
// keep it (hivecommons/hive#28265). A worker's own finding on the new head does,
// or the next sweep would only ask again.
func (s *Server) simpleParkHeadGone(it StageTrackerItem) bool {
	if reason := strings.TrimSpace(it.Reason); reason != "label:"+config.DefaultNeedsHumanLabel &&
		!stageTrackerReworkDefects(StageTrackerItem{Head: it.Head, Reason: reason, ReasonHead: it.ReasonHead}).any() {
		return false
	}
	if simpleParkOtherQuestion(it) {
		return false
	}
	if simpleReviewAsksPerson(it) {
		return false
	}
	pr, listed := s.listedPR(s.canonicalLaneRepo(it.Repo), it.Number)
	return listed && strings.EqualFold(pr.HeadSHA, it.Head) && s.simplePRFinding(it, s.clankerLaneClaims()) == ""
}

// simpleParkBlockedOnCI is the StallOutcome of a park on a "blocked" report
// whose head had nothing wrong but red checks: the worker waited for a fix of
// CI elsewhere. hivecommons/hive#27870 waited for such a fix, got it with a
// merge of its base, and stayed parked for seven hours, green and approved,
// because a plain "blocked" is never lifted (hivecommons/hive#27998).
const simpleParkBlockedOnCI = "blocked_on_ci"

// simpleParkOutcome is the outcome a park on rec is recorded with.
func simpleParkOutcome(rec clankerLaneNoWork) string {
	seen := rec.Seen
	if rec.Outcome != clankerLaneOutcomeBlocked || seen == nil || seen.Conflict || len(seen.ChangesRequestedBy) > 0 {
		return rec.Outcome
	}
	if len(seen.FailedSoFar) > 0 || len(seen.Checks) > 0 && seen.Checks[0] == "failure" {
		return simpleParkBlockedOnCI
	}
	return rec.Outcome
}

// simpleParkOtherQuestion reports that somebody else's question stands on the
// pull request too.
func simpleParkOtherQuestion(it StageTrackerItem) bool {
	for _, label := range []string{ownershipLabelReviewerHandoff, ownershipLabelReviewerRecommendClose, delegatedecision.LabelNeedsOwner, gfi.SkipHumanOnly, prstage.SupersessionPendingLabel} {
		if hasLabelFold(it.Labels, label) {
			return true
		}
	}
	// A notice asks nobody anything; only a blocking alert is a question.
	return stageTrackerSentinelHeld(it)
}

// simpleParkSentBack reports a pull request parked only by the simple
// workflow's own needs-human on which a person asked for changes afterwards,
// on the current head: that review is the answer the park asked for. The
// review is read from the listing, because the merge lanes stop at the label or
// a conflict before they record it. A question whether to close the pull
// request, or a branch no worker can push to, is not answered by a review.
func (s *Server) simpleParkSentBack(it StageTrackerItem, rec stagelabels.Record, now time.Time) bool {
	if it.Kind != "pr" || it.Head == "" || it.OnHold || rec.StallAt.IsZero() ||
		rec.StallAction != stagelabels.StallActionNeedsHuman || rec.StallReason != simpleUnmovedReason ||
		(rec.StallOutcome != clankerLaneOutcomeUnmoved && rec.StallOutcome != clankerLaneOutcomeNoWorkNeeded) ||
		!escalation.HasNeedsHumanLabel(it.Labels) || simpleParkOtherQuestion(it) {
		return false
	}
	pr, listed := s.listedPR(s.canonicalLaneRepo(it.Repo), it.Number)
	if !listed || !strings.EqualFold(pr.HeadSHA, it.Head) || pr.Protection == nil {
		return false
	}
	f := pr.Protection
	return f.LatestHumanReviewState == ghpkg.ReviewDecisionChangesRequested && strings.EqualFold(f.LatestHumanReviewCommit, it.Head) &&
		f.LatestHumanReviewSubmittedAt.After(rec.StallAt) && s.simpleReworkUnheld(it, now)
}

// liftSettledSimplePark removes the needs-human simpleParkUnmoved added, when
// simpleParkSettled or simpleParkSentBack and nobody labeled it again since. Any
// failed read leaves the label on. It reports whether it removed the label.
func (s *Server) liftSettledSimplePark(ctx context.Context, it StageTrackerItem, rec stagelabels.Record, store *stagelabels.Store, now time.Time) bool {
	why, takeover := "", takeoverNone
	switch {
	case s.simpleParkSettled(it, rec, now):
		why = "the finding is gone and the head is green"
		if !strings.EqualFold(rec.StallHead, it.Head) {
			why = "the head it was about is gone"
		}
	case s.simpleParkSentBack(it, rec, now):
		why = "a person asked for changes on this head"
	default:
		// The hive goes on with this head itself (simple_takeover.go).
		if takeover = s.simpleParkTakeover(it, rec, now); takeover != takeoverWorkers && takeover != takeoverFork && takeover != takeoverReroute && takeover != takeoverPaused && takeover != takeoverAuthorFirst && takeover != takeoverCopy {
			return false
		}
		why = "the hive takes it over"
	}
	gh := s.deps.GHClient
	appLogin := strings.TrimSpace(gh.AppBotLogin())
	if appLogin == "" {
		return false
	}
	if _, paused := s.repoWritesPaused(it.Repo); paused {
		return false
	}
	// The escalation ledger asked for the label too while it was already on,
	// which leaves no event on GitHub's timeline. A ledger that cannot be read
	// may hold that request, so it keeps the label on.
	ledger, err := escalation.LoadStrict(ownershipEscalationLedgerPath)
	if err != nil {
		s.logger.Warn("simple workflow: settled park not lifted: the escalation ledger is unreadable", "repo", it.Repo, "number", it.Number, "error", err)
		return false
	}
	if at, ok := ledger.LabelAppliedAt(it.Repo, it.Number); ok && at.After(rec.StallAt) {
		return false
	}
	// Neither does a person's send-to-human: its comment is the only trace.
	handedOff, err := gh.HasReviewLoopHandOffNotice(ctx, it.Repo, it.Number)
	if err != nil {
		s.logger.Warn("simple workflow: settled park not lifted: reading the comments failed", "repo", it.Repo, "number", it.Number, "error", err)
		return false
	}
	if handedOff {
		return false
	}
	events, err := gh.IssueTimelineSince(ctx, it.Repo, it.Number, rec.StallAt)
	if err != nil {
		s.logger.Warn("simple workflow: settled park not lifted: reading the timeline failed", "repo", it.Repo, "number", it.Number, "error", err)
		return false
	}
	if needsHumanRelabeledByOther(events, appLogin, rec.StallAt) {
		return false
	}
	if err := gh.RemoveLabel(ctx, it.Repo, it.Number, config.DefaultNeedsHumanLabel); err != nil { // writeback:solicited takes back the simple workflow's own needs-human once its finding is gone
		s.logger.Warn("simple workflow: settled park not lifted: removing needs-human failed", "repo", it.Repo, "number", it.Number, "error", err)
		return false
	}
	store.NoteStallFallback(stagelabels.Key(it.Repo, it.Number), rec.StallReason, rec.StallHead,
		stagelabels.StallActionNeedsHumanLifted, "", rec.StallCycles, rec.StallAt)
	if takeover != takeoverNone {
		report, _ := s.standingNoWork(s.clankerLaneClaims(), it.Repo, it.Number, it.Head)
		s.simpleTakeOver(ctx, it, report, takeover, store, now)
	}
	if s.audit != nil {
		s.audit.LogRecord(s.delegateHiveID(), auditStallFallbackLift, auditDetail(
			"repo", it.Repo,
			"number", fmt.Sprint(it.Number),
			"head", it.Head,
			"parked_head", rec.StallHead,
			"why", why,
		), "", it.Repo, it.Number)
	}
	s.logger.Info("simple workflow: own needs-human lifted", "why", why, "repo", it.Repo, "number", it.Number, "head", it.Head, "parked_head", rec.StallHead)
	return true
}
