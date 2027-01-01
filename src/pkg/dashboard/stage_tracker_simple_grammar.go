package dashboard

import (
	"slices"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/askpolicy"
	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// What stageTrackerResolveRow and stageTrackerApplyConsistency call to keep
// every row that asks inside one grammar (hivecommons/hive#27631). The
// sentences are in stage_tracker_simple_why.go.

// reviewAskedForChanges reports a review that asked for changes on this head:
// its state says so, or one of its perspectives does. A requires_human verdict
// the hive re-worded as changes requested (reviewSourceAdoptedDecision) is a
// question for a person, not a change request.
func reviewAskedForChanges(review StageTrackerActivity) bool {
	if review.State == reviewStateChangesRequested && !strings.HasSuffix(review.Source, reviewSourceAdoptedDecision) {
		return true
	}
	return slices.ContainsFunc(review.Perspectives, func(p StageTrackerPerspective) bool {
		return p.Verdict == reviewStateChangesRequested || p.Verdict == reviewVerdictReject
	})
}

// everyReviewerApproved reports a review whose every perspective approved this
// head, whether or not the hive has folded the verdicts into one yet.
func everyReviewerApproved(review StageTrackerActivity) bool {
	return review.PerspectivesTotal > 0 && len(review.Perspectives) >= review.PerspectivesTotal &&
		!slices.ContainsFunc(review.Perspectives, func(p StageTrackerPerspective) bool { return p.Verdict != "approve" })
}

// simpleReviewFact is what a finished review said: "passed" once it approved,
// or once a person answered what it asked; "asks a person" until then.
func simpleReviewFact(it StageTrackerItem, review StageTrackerActivity, question string) string {
	by, via := stageTrackerHumanGateAnswerer(it)
	if question != "" || review.State == reviewStateHumanDecision && !it.reviewAnswered && by == "" && via == "" {
		return simpleFactAsksPerson
	}
	return simpleFactPassed
}

// simpleStageFor is the column of a stage before any signal outranks it.
func simpleStageFor(stage int, pr bool) string {
	switch stageByNumber(stage) {
	case stagelabels.None, stagelabels.Excluded:
		if pr {
			return simpleStagePR
		}
		return simpleStageOpen
	case stagelabels.Claimed:
		return simpleStageClaimed
	case stagelabels.PRInProgress, stagelabels.CoveredByPR, stagelabels.Fixing, stagelabels.NeedsAuthor, stagelabels.ReturnedToContributor, stagelabels.AdoptedByHive:
		return simpleStagePR
	case stagelabels.ReviewPending:
		return simpleStageReview
	case stagelabels.NeedsDecision:
		if pr {
			return simpleStageReview
		}
		return simpleStageActionable
	case stagelabels.Reviewed, stagelabels.AwaitingMergeAdmission, stagelabels.ReadyForHumanMerge, stagelabels.PreMergeSoak, stagelabels.MergeQueue:
		return simpleStageMerge
	}
	if stage >= stageTrackerHumanGateTerminal {
		return simpleStageMerge
	}
	return simpleStageActionable
}

// simpleCount is "12/14", or "" when nothing was counted.
func simpleCount(done, total int) string {
	if total <= 0 {
		return ""
	}
	return strconv.Itoa(done) + "/" + strconv.Itoa(total)
}

// stageTrackerDrawNestedAsks makes sure the pill and buttons of a pull request
// that needs a decision are drawn on some row, and returns the indices of the
// ones no row can draw. A pull request listed under an issue is not a row
// itself: the issue's row speaks for it. One that names several issues is
// listed under the lowest-numbered of them, and stageTrackerRidePR leaves its
// decision to that issue's row. When that row speaks for a different pull
// request, nothing drew the decision (hivecommons/hive#27631), so the one
// other issue row that speaks for it asks instead. Two or more such rows are
// drawn as a group whose heading is the pull request's own state.
func stageTrackerDrawNestedAsks(items []StageTrackerItem) []int {
	rows := map[int]bool{}
	for _, i := range stageTrackerRowIndices(items) {
		rows[i] = true
	}
	var undrawn []int
	for i := range items {
		pr := &items[i]
		if pr.Kind != "pr" || pr.Simple == nil || !pr.Simple.NeedsDecision || rows[i] {
			continue
		}
		var riders []*StageTrackerItem
		for j := range items {
			it := &items[j]
			if rows[j] && it.Kind == "issue" && it.Repo == pr.Repo && it.Simple != nil && it.Simple.PR == pr.Number {
				riders = append(riders, it)
			}
		}
		switch {
		case len(riders) == 0:
			undrawn = append(undrawn, i)
		case len(riders) >= stageTrackerPRGroupMin:
		case riders[0].Simple.Own || riders[0].Simple.NeedsDecision || riders[0].Simple.Checking:
			// Its own hold, it asks already, or it is not current and asks
			// nothing until it is (hivecommons/hive#27710).
		default:
			ask := *pr.Simple
			ask.PR = pr.Number
			riders[0].Simple = &ask
		}
	}
	return undrawn
}

// stageTrackerKeepUnmergeableOutOfReview makes a row that asks say what stands
// between its head and a merge, and stops it offering the merge
// (hivecommons/hive#27631). A head that conflicts with its base reads "PR in
// progress · conflicts" even when it is parked on a person, as a red one reads
// "PR in progress · red" (stageTrackerKeepRedInPR): the chevron and the ask
// then say the same thing. And the lead button is withheld while the head
// cannot merge: it conflicts, a check on it is red, or its review asked for
// changes. "Let hive decide" and the row menu stay. A review whose verdict is that
// a person decides keeps the button, whatever another perspective asked for:
// the answer is what the row is for.
func stageTrackerKeepUnmergeableOutOfReview(out *StageTrackerSimple, review StageTrackerActivity, pr, red, conflict, terminal bool) {
	if !pr || terminal || !out.NeedsDecision || out.Marker != "" {
		return
	}
	if conflict && (out.Stage == simpleStageReview || out.Stage == simpleStageMerge) {
		out.Stage, out.Fact = simpleStagePR, simpleFactConflicts
	}
	if conflict || red || reviewAskedForChanges(review) && review.State != reviewStateHumanDecision {
		out.Approve = ""
	}
}

// stageTrackerReviewVocabulary gives a finished review one of two words,
// whoever is asked: "passed", or "changes requested" when the review or one of
// its perspectives asked for changes. A verdict that left the decision to a
// person is "passed" too: the pill says a person is asked, and reviewAsks keeps
// the fact for the code that needs it. A pull request that asks before its
// review ended (a gate ahead of the review parked it) says so, "not started"
// or "not finished", so the chevron never reads as a review still on its way.
//
// It then marks the row that waits for a security sign-off: the security
// check flagged the head, or the review's security perspective handed it to a
// person. The page draws a security icon after the chevron's words. stageTrackerSettleReview
// has the last word on both, except on a row whose chevron says something other
// than what the review did (fix pushed, filed for help): the icon set here stays.
//
// It runs last, after stageTrackerKeepRedInPR, so a head with a red check is
// never worded "passed" or marked.
func stageTrackerReviewVocabulary(it StageTrackerItem, review StageTrackerActivity, out *StageTrackerSimple) {
	changes := reviewAskedForChanges(review)
	security := slices.ContainsFunc(review.Perspectives, func(p StageTrackerPerspective) bool {
		return p.Verdict == reviewVerdictRequiresHuman && strings.EqualFold(strings.TrimSpace(p.Name), reviewPerspectiveSecurity)
	})
	if out.Fact == simpleFactAsksPerson {
		out.reviewAsks, out.Fact = true, simpleFactPassed
		if changes {
			out.Fact = simpleFactChangesRequested
		}
	}
	if it.Kind != "pr" || !out.NeedsDecision || out.Marker != "" || out.Stage != simpleStageReview {
		return
	}
	if out.Fact == "" {
		switch {
		case changes:
			out.Fact = simpleFactChangesRequested
		case review.State == reviewStateApproved || review.State == reviewStateHumanDecision:
			out.Fact = simpleFactPassed
		case review.PerspectivesDone > 0:
			out.Fact = simpleFactNotFinished
		default:
			out.Fact = simpleFactNotStarted
		}
	}
	out.Security = (out.Fact == simpleFactPassed || out.reviewAsks) && (security || stageTrackerSentinelHeld(it))
}

// stageTrackerAskOnlyWhereAllowed makes the chevron the one statement of
// whether a pull request asks. A pull request asks in these states and no
// other: "Review · passed" (the review found nothing to change and something
// is reserved to a person, also when its verdict asks one; "Review · filed
// for help" is that state under its policy's name), "Review · changes
// requested" (the verdict asks a person and another perspective wants changes
// too), "Review · fix pushed" (a person's change request stands and the
// author has pushed since), "Review" with the security icon, counted or not
// (a security sign-off once the review has passed on the head, or on a hive
// with no reviewer once nothing else is owed; while nothing is counted yet
// the row reads bare, hivecommons/hive#28794), and "PR in progress ·
// stuck: needs you". The
// one ask ahead of all of them, "CI · held", is set after this
// (stageTrackerApplyHeldCI). Every other ask the signals produce (a red or conflicting head no
// worker is offered again, a gate that parked the head before its review
// ended, a contributor who went offline) is moved to the stuck state, so a
// chevron that says work is in progress, waiting or running never carries a
// pill. stuckOn keeps what the row would have read, for its reason.
//
// A head that is mid-flight asks nothing at all. it.MidFlight is the predicate
// the decision endpoints and the page's buttons already refuse on ("the
// decision opens when CI and review finish on the current head"): CI is
// running, the review is unfinished, or a push or a re-run restarted them. The
// row reads the same predicate, so it never offers a button the endpoint would
// answer "not yet" to: it is in CI or Review, counting, with no pill.
func stageTrackerAskOnlyWhereAllowed(it StageTrackerItem, out *StageTrackerSimple) {
	if it.Kind != "pr" || !out.NeedsDecision || out.Marker != "" || out.Answer != "" {
		return
	}
	if mf := it.MidFlight; mf != nil {
		*out = stageTrackerMidFlightRow(it, mf)
		return
	}
	if out.Stage == simpleStageReview && out.reviewAsks && out.Fact == simpleFactChangesRequested {
		return // the verdict asks, and another perspective wants changes too
	}
	if d := it.DecisionNeeded; it.WaitKind == waitKindReturnedOffline && d != nil && strings.HasPrefix(d.BlockerReason, adoptionBlockerPrefix) && !stageTrackerSentinelHeld(it) {
		// It was sent back and its contributor is gone: it needs a push, so it
		// is not a passed review that waits for an approval, whatever the
		// review said (hivecommons/hive#28104).
		out.stuckOn, out.Stage, out.Fact = out.Fact, simpleStagePR, simpleFactStuck
		return
	}
	if out.Stage == simpleStageReview && out.Fact == simpleFactFiledForHelp {
		// The review is done and the park is a named policy
		// (hivecommons/hive#26992): the chevron already says why it asks.
		return
	}
	if out.Stage == simpleStageReview && out.Fact == simpleFactPassed {
		if it.MergeBlocker != nil && it.MergeBlocker.Kind == mergeBlockerChanges && len(it.ChangesRequestedBy) > 0 {
			out.Fact = simpleFactFixPushed
		}
		return
	}
	if it.Kind == "pr" && stageTrackerSentinelHeld(it) && it.workerFinding == "" && !slices.Contains(simpleUnmergeableFacts, out.Fact) {
		// A security flag is the owner's to sign off once the review has
		// passed on the head, or where no review is coming. "PR in progress"
		// would say that work is under way and nobody waits
		// for him (hivecommons/hive#27866, re-timed by hivecommons/hive#28794):
		// it asks in Review, with the security icon, and offers no merge. A
		// red or conflicting head stays where its fix is.
		out.Stage, out.Fact, out.Security, out.Approve = simpleStageReview, "", true, ""
		return
	}
	out.stuckOn, out.Stage, out.Fact = out.Fact, simpleStagePR, simpleFactStuck
}

// stageTrackerMidFlightRow is the row of a head whose decision is not open
// yet: the CI column while checks run or the tracks restarted, the Review
// column while the review is unfinished, each with its count, and no ask.
func stageTrackerMidFlightRow(it StageTrackerItem, mf *StageTrackerMidFlight) StageTrackerSimple {
	out := StageTrackerSimple{Stage: simpleStageCI, Why: "Waiting on " + strings.TrimSpace(mf.Text)}
	track := it.CIActivity
	if mf.Kind == midFlightKindReview {
		out.Stage, track = simpleStageReview, it.ReviewActivity
	}
	if stageTrackerHumanGateOnHead(track, it.Head) {
		if mf.Kind == midFlightKindReview {
			out.Fact = simpleCount(track.PerspectivesDone, track.PerspectivesTotal)
		} else {
			out.Fact = simpleCount(track.ChecksPassed, track.ChecksTotal)
		}
	}
	return out
}

// A head whose review asked for changes asks nobody to decide
// (hivecommons/hive#28794). The rule is askpolicy.Facts.FixOwed; the code below
// states the two facts it reads and applies its answer to the row, so the
// column, the buttons, the reason, the "Your turn" count and the decision
// endpoint cannot disagree about it.

// stageTrackerSetChangeRequests states in f who asked for changes on the row's
// head: the hive's review, a person whose request blocks the merge, or both.
//
// "Asked for changes" is a blocking review by somebody who may, on the current
// commit. The forge layer names both (PullRequestProtection's change requests
// and the commit each was made on); a request whose commit the forge does not
// give counts as made on the current one, so it stays owed until its author
// withdraws it or approves, or the stage engine saw the push that answered it.
func stageTrackerSetChangeRequests(it StageTrackerItem, review StageTrackerActivity, f *askpolicy.Facts) {
	f.ChangesRequested = reviewAskedForChanges(review) || len(it.RequestedChanges) > 0 && !it.RequestedChanges.AllDone()
	if review.State == reviewStateHumanDecision && !it.reviewAnswered && stageTrackerReviewAsksOwner(review) {
		// The verdict on this head is the question. Any perspective's change
		// request goes ahead of one (review.changesFirst), so where both show
		// here a perspective rejected the head or no fix round is left.
		f.ChangesRequested = false
	}
	if len(it.ChangesRequestedBy) == 0 && !stageTrackerSentBack(it) {
		return
	}
	f.PersonChangeRequest = true
	// The review must predate the push. An approval from the swarm alone says
	// nothing about when a maintainer asked for changes.
	_, reReview := stageengineprstage.ParseReReviewRequested(strings.TrimSpace(it.Reason))
	f.PushedSinceChangeRequest = it.changesRequestedOnOlderCommit || reReview && !it.reasonOnOtherHead && !it.changeRequestCommitKnown
	if f.PushedSinceChangeRequest && f.ChangesRequested {
		// The author answered the person, and the review of that push wants
		// more: the review's request is the one owed.
		f.PersonChangeRequest, f.PushedSinceChangeRequest = false, false
	}
}

// stageTrackerReviewAsksOwner reports a review with a question of its own for a
// person: the security perspective's, or one it recorded for the owner.
func stageTrackerReviewAsksOwner(review StageTrackerActivity) bool {
	return strings.TrimSpace(review.askedQuestion) != "" || stageTrackerSecurityAsks(review) || stageTrackerOwnerQuestion(review.Blocker) != ""
}

// stageTrackerSecurityAsks reports a review whose security perspective handed
// the head to a person.
func stageTrackerSecurityAsks(review StageTrackerActivity) bool {
	return slices.ContainsFunc(review.Perspectives, func(p StageTrackerPerspective) bool {
		return p.Verdict == reviewVerdictRequiresHuman && strings.EqualFold(strings.TrimSpace(p.Name), reviewPerspectiveSecurity)
	})
}

// stageTrackerSentBack reports a head the stage engine recorded as sent back by
// a person's change request.
func stageTrackerSentBack(it StageTrackerItem) bool {
	return !it.reasonOnOtherHead && strings.TrimSpace(it.Reason) == stagelabels.LaneReasonHumanChangesRequested
}

// stageTrackerFixOwed is askpolicy.Facts.FixOwed for a row whose review has
// reached its verdict: while the perspectives are still being taken together the
// row counts them in Review, and asks nobody either. It leaves out the rows no
// worker can move: one a person holds, one the adjudicator has or handed on, and
// one the hive's own fixing ran out on. Those keep saying so.
func stageTrackerFixOwed(it StageTrackerItem) bool {
	if it.Kind != "pr" || it.workerFinding != "" || stageTrackerHiveFixStalledReason(it) != "" || stageTrackerHeldAside(it) || adjudicatorWaiting(it.Ownership) ||
		it.Ownership != nil && it.Ownership.YourTurn && it.Ownership.ReasonCode == OwnershipReasonAdjudicatorHandedOff ||
		stageTrackerHasLabel(it.Labels, askpolicy.LabelNeedsHuman) {
		return false
	}
	review := StageTrackerActivity{}
	if a := it.ReviewActivity; stageTrackerHumanGateOnHead(a, it.Head) && (a.State == reviewStateChangesRequested ||
		it.Stage == trackerNumberNeedsDecision && a.State == reviewStateUnverified && a.PerspectivesDone >= a.PerspectivesTotal) {
		// The second case is a finished review whose only change request is
		// rated low. It is a note while the head moves on by itself, and a fix
		// owed once a lane parks the head on a person (hivecommons/hive#29211).
		review = *a
	}
	it.RequestedChanges = nil // its open points go back through the review verdict
	f := askpolicy.Facts{
		Kind:       askpolicy.KindPR,
		Finished:   it.Stage >= stageTrackerHumanGateTerminal || slices.Contains(it.Modifiers, "merged"),
		Superseded: stageTrackerSupersededAsks(it),
	}
	stageTrackerSetChangeRequests(it, review, &f)
	return f.FixOwed()
}

// stageTrackerSettleFixOwed takes the decision off the rows whose fix is owed
// and that still stand at the decision stage. The next stage pass moves them;
// until then a row must not offer what the rule refuses.
func stageTrackerSettleFixOwed(items []StageTrackerItem) {
	for i := range items {
		it := &items[i]
		if it.Stage == trackerNumberNeedsDecision && stageTrackerFixOwed(*it) {
			it.DecisionNeeded = nil
		}
	}
}
