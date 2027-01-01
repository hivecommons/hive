package dashboard

import (
	"slices"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/rebasemerge"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stageengine"
	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

func decisionForPR(it StageTrackerItem, verdict *review.Aggregate, sentinelLabel string, held bool) *StageTrackerDecision {
	base, reasonApprover := stagelabels.HumanApprovedReason(it.Reason)
	base = strings.TrimSpace(base)
	lower := strings.ToLower(base)
	sha := shortHead(it.Head)
	at := ""
	if sha != "" {
		at = " on " + sha
	}
	d := &StageTrackerDecision{Since: it.StageSince, AskedBy: decisionAskedByLane, BlockerReason: base}
	approveOK, approveWhy := true, ""
	delegateOK, delegateWhy := !held, decisionWhyHeld
	var selfHold *StageTrackerHold
	if held && it.Hold != nil && strings.EqualFold(it.Hold.By, stagelabels.HoldByHive) && it.Hold.Source != "" && it.Hold.Source != stagelabels.HoldSourceLabel {
		selfHold = it.Hold
	}

	sentinel := !it.SentinelNotice && (it.SentinelAlert || lower == "sentinel" || lower == stageengineprstage.ContributorLaneReasonSentinelBlocked)
	changes := decisionChangesRequested(base)
	laneRule := decisionLaneRule(base)
	// A fenced-file edit is the one lane rule an owner's approval of
	// the head answers, on every merge path (hivecommons/hive#28409). One
	// that is approved and still here is a person's merge: the App lacks the
	// permission, or the owner turned the release off.
	workflowFence := lower == stageengineprstage.ContributorLaneReasonWorkflowPath && reasonApprover == "" && strings.TrimSpace(it.HumanApprover) == ""
	adoptionLane, adoptionStalled := strings.CutPrefix(base, stagelabels.LaneReasonAdoptionStalledPrefix)
	forkGuard, forkGuarded := strings.CutPrefix(base, stageengineprstage.StageReasonForkGuard)
	heldRuns, runsHeld := stageengineprstage.ParseWorkflowRunsHeld(base)
	// hivecommons/hive#15307: the hive's adoption copy (or the original it
	// supersedes) after the fixer's two rebase-resolve attempts failed.
	rebaseFailedTwice := lower == stagelabels.LaneReasonRebaseFailedTwice || (adoptionStalled && adoptionLane == stagelabels.LaneReasonRebaseFailedTwice)
	reviewerDeferred := lower == stageengine.StageReasonVerdictRequiresHuman || lower == stageengine.StageReasonDecisionRequested
	// hivecommons/hive#15744: the hive's own PR after its fixer spent the
	// re-engagement cap; nobody is fixing it any more.
	fixerAttempts, fixerExhausted := stagelabels.ParseFixerExhausted(base)
	// A contributor's PR the hive adopted in place parks the same way once
	// its fixer gave up. At the cap the dispatcher refuses every further
	// fix, a person's direction included, and the head's verdict is the fix
	// cycle cap's requires_human, so an approval is the answer that moves it.
	fixerExhaustedContributor := fixerExhausted && fixerExhaustedContributorPR(it)
	// Another bot's PR the reviewer asked to change: nobody pushes to the
	// branch that bot regenerates, so the fix lands on the base branch.
	botAuthorFinding := lower == stagelabels.LaneReasonBotAuthorFinding
	// Another bot's PR that only a person merges, whose only red checks
	// failed and are ones the base does not require: the merge-request
	// relay refuses a PR with any failed check, and the hive does not fix
	// the bot's branch.
	botOptionalRedCheck, botOptionalRed := stagelabels.ParseBotAuthorOptionalRed(base)
	hiveSupersederStop := stagelabels.HiveSupersederHardStopReason(base)
	// Every standing change request is on an older commit the author has
	// pushed past: the reviewer re-reviews, not the author
	// (projectbluefin/chairlift#799).
	reReviewers, reReview := stageengineprstage.ParseReReviewRequested(base)
	// A trusted merger already approved this head (hivecommons/hive#18849
	// follow-up): that approval answers a reviewer's requires_human
	// question, so the question is not asked again, and a second Approve
	// adds nothing — what holds the PR at 085 is something else.
	approvedBy := strings.TrimPrefix(strings.TrimSpace(it.HumanApprover), "@")
	// GitHub refused the merge for unresolved review conversations the hive
	// does not resolve itself: a person answers them on GitHub.
	unresolvedThreads := lower == stageengineprstage.AutoMergeReasonUnresolvedReviewThreads
	// GitHub's merge queue kept failing this head on an unchanged base, so
	// the hive retries it only on a slow backoff. The cause is usually
	// outside the PR; an Approve of the head after the failure is the
	// person's "retry now" (the lane re-queues it on its next pass).
	queueRejected := lower == stageengineprstage.AutoMergeReasonNativeQueueRejectedRepeatedly
	// GitHub refused the merge (or the merge queue enqueue) for a missing
	// approving review. It is a lane rule, but not one a maintainer merges
	// past: the refusal re-arms when GitHub's review decision changes, so
	// the hive merges or queues the head itself once the approval is there.
	reviewRefused := lower == stageengineprstage.AutoMergeReasonMergeRefusedReview
	// The author answered the review in writing after the nudge instead of
	// pushing, so the hive did not adopt it on its own: merge as is, give
	// direction, or take it over (stageTrackerAuthorRepliedPark).
	// When a person's change request also stands on the head, an approval
	// does not clear it, so Approve is off as in the changes case.
	replyOverChanges, authorReplied := stagelabels.ParseAuthorReplied(base)
	// GitHub refused the merge queue enqueue for a required check that
	// failed on the head, which the hive's App cannot re-run: a person
	// re-runs it or pushes a fix, and the hive queues the head itself
	// afterwards.
	refusedCheck, checkRefused := stageengineprstage.ParseMergeRefusedRequiredCheck(base)
	// The merge step skips these on every pass and no retry cures it: a PR
	// stacked on another author's PR branch, and a PR with no changed files.
	personPRBase := lower == "person-pr-base"
	emptyDiff := lower == "empty-diff"

	// The hive signed a commit on someone else's PR, and could not hand the
	// fix to its author or clear it by adopting (hivecommons/hive#27633).
	hiveSignoff := lower == stagelabels.LaneReasonHiveSignoffAttribution || (adoptionStalled && strings.EqualFold(adoptionLane, stagelabels.LaneReasonHiveSignoffAttribution))

	// WHAT it is waiting on: the question, most specific source first. A
	// reviewer's own question is quoted verbatim — it is the text the
	// hive's "Needs a decision" comment on the PR prints after "reviewer
	// question:", read from the same verdict record.
	switch {
	case it.UnauthorizedStep != "":
		d.AskedBy = decisionAskedByApp
		d.Question = "The hive bot's GitHub App is missing the permission to " + unauthorizedStepWords(it.UnauthorizedStep) + " here. A maintainer has to do that step on GitHub."
		d.Blocker = strings.TrimSpace(it.Unauthorized)
		delegateOK, delegateWhy = false, decisionWhyNoPermission
		approveOK, approveWhy = false, decisionWhyApproveNoGrant
	case len(it.ChangesAddressedBy) > 0:
		// hivecommons/hive#19538: the reviewer's change request is
		// addressed and their review re-requested; only their (or an
		// owner's) approval is missing.
		d.AskedBy = decisionAskedByLane
		d.Question = changesAddressedQuestion(it.ChangesAddressedBy, sha)
	case hiveSupersederStop != "":
		// The owner's superseder rule (hive-authored superseding PRs
		// auto-merge with no decision) was overridden by its one exception
		// class; the caption names which stop, never "needs your decision".
		d.AskedBy = decisionAskedByLane
		d.Question = "The hive's superseding PR would auto-merge (owner rule), but " + stagelabels.HiveSupersederHardStopProse(hiveSupersederStop) + ". Clear that stop and the lane merges it on its next pass, or close it?"
	case authorReplied:
		who := "The author"
		if a := strings.TrimSpace(it.Author); a != "" {
			who = "@" + a
		}
		d.Question = who + " replied to the review instead of pushing a change. A maintainer decides: merge it as is (Approve), give direction, or let the hive adopt it (Adopt now)?"
		d.Blocker = "The author answered in writing after the hive sent the PR back, and an adoption cannot be undone, so the hive does not take it over on its own."
		if replyOverChanges {
			d.Question = who + " replied to the review instead of pushing a change, and a person's change request stands on this head. A maintainer decides: give direction, or let the hive adopt it (Adopt now)?"
			approveOK, approveWhy = false, "A person requested changes on this head; approving here does not clear that review. They re-review, or a maintainer dismisses it."
		}
	case approvedBy == "" && verdict != nil && strings.TrimSpace(verdict.DecisionQuestion) != "":
		d.AskedBy = decisionAskedByReviewer
		d.Question = strings.TrimSpace(verdict.DecisionQuestion)
		if first := verdict.FirstRecorded(); !first.IsZero() {
			d.Since = &first
		}
	case verdict != nil && verdict.RedundantOf > 0:
		d.AskedBy = decisionAskedByReviewer
		d.Question = "A reviewer found this PR's change already on the base through #" + strconv.Itoa(verdict.RedundantOf) + ". Close it as superseded, or give direction?"
		if first := verdict.FirstRecorded(); !first.IsZero() {
			d.Since = &first
		}
	case selfHold != nil:
		// The hive held the PR itself (hivecommons/hive#15020): say so,
		// name the gate and the issue, and offer release / keep.
		d.AskedBy = decisionAskedByLane
		d.Question = "The hive held this PR itself for " + decisionHoldReason(selfHold) + ". Release the hold (the lane then merges it on its next pass once the other gates are clear), or keep it?"
		if strings.EqualFold(selfHold.Source, stagelabels.HoldSourceHumanMergePath) {
			// No lane merges a human-merge-path PR, held or not: the
			// person's step is the merge (projectbluefin/utah#1097).
			d.Question = "The hive held this PR because " + decisionHoldReason(selfHold) + ": the hive never merges it. Review it and merge it by hand, or close it?"
		}
		if selfHold.Since != nil {
			t := *selfHold.Since
			d.Since = &t
		}
		d.Blocker = "The hive set `hold` on its own: " + decisionHoldReason(selfHold) + ". It does nothing more until the hold is released."
		d.BlockerReason = decisionBlockerHoldHive
	case fixerExhausted:
		d.AskedBy = decisionAskedByReviewer
		d.Question = "The hive's fixer gave up on this PR after " + strconv.Itoa(fixerAttempts) + " attempts"
		if finding := decisionFixerExhaustedFinding(it, verdict); finding != "" {
			d.Question += ": " + finding
		}
		if fixerExhaustedContributor {
			d.Question += ". Approve it to merge as is, or close it as not planned?"
		} else {
			d.Question += ". Give direction, hand it to a person, or close it as not planned?"
		}
	case botOptionalRed:
		d.Question = "Only the non-required check `" + botOptionalRedCheck + "` is red on this bot's PR, which a person merges; the merge-request relay refuses any failed check and the hive won't fix a bot's branch. Merge it by hand, re-run or fix the check, or close it?"
	case botAuthorFinding:
		d.AskedBy = decisionAskedByReviewer
		d.Question = "A reviewer asked for changes on a PR another bot opened and regenerates, so neither the hive nor the bot will change this branch"
		if verdict != nil {
			if s := decisionFirstNonEmpty(verdict.HumanSummaries); s != "" {
				d.Question += ": " + s
			}
		}
		d.Question += ". Fix it on the base branch, merge it as is, or close it?"
	case approvedBy == "" && verdict != nil && decisionFirstNonEmpty(verdict.HumanSummaries) != "":
		d.AskedBy = decisionAskedByReviewer
		d.Question = "A reviewer handed this to a person: " + decisionFirstNonEmpty(verdict.HumanSummaries)
		if first := verdict.FirstRecorded(); !first.IsZero() {
			d.Since = &first
		}
	case approvedBy == "" && reviewerDeferred:
		d.AskedBy = decisionAskedByReviewer
		d.Question = "A reviewer handed this PR to a person without a specific question. Merge it as is, give direction, or close it?"
	case sentinel:
		d.AskedBy = decisionAskedBySentinel
		reason := strings.TrimSpace(it.SentinelReason)
		if reason == "" {
			reason = "security-relevant changes"
		}
		d.Question = "The security check flagged " + reason + at + ". Accept it as is, give direction, or close it?"
	case lower == stagelabels.LaneReasonAdoptionChildClosedTwice:
		d.Question = "The hive's copies of this PR were closed without merging twice within an hour, so the hive stopped opening copies. Reopen the last copy (#" + strconv.Itoa(it.AdoptedBy) + "), give direction, or close it?"
	case rebaseFailedTwice:
		d.Question = "The hive adopted this PR but its fixer could not resolve the conflicts with the base in two attempts. Adopt the commits into a fresh branch, give direction, or close it as superseded?"
	case lower == stagelabels.LaneReasonAdoptionFixerReverts:
		d.Question = "The hive adopted this PR, but the commit it pushed to fix CI undoes most of the PR's own change, so the hive will not merge it. Wait for what the PR depends on, revert the hive's commit, give direction, or close it?"
	case lower == stagelabels.LaneReasonAdoptionCopyFailed:
		d.Question = "The hive's copy of this PR (#" + strconv.Itoa(it.AdoptedBy) + ") failed, so this PR was reopened. Ask the hive to supersede it again, give direction, or close it?"
	case adoptionStalled && adoptionLane == stagelabels.AdoptBlockedForkRehomeRefused && forkTakeoverOpen(it, it.forkTakeoverHeld):
		// The refusal was terminal only while nobody could move the fork's
		// branch. With the author gone and every guard clear, the hive takes
		// the work over itself (a base-repo branch and its own PR), so the
		// row must not ask a person to do what the hive now does.
		d.AskedBy = decisionAskedByLane
		d.Question = "The hive could not finish this fork PR on the branch its author pushed, so it is taking the work over: a hive PR on a base branch carries the author's commits and the fix, and this one closes as superseded. Give direction for that work, or close it?"
	case hiveSignoff:
		d.Question = hiveSignedCommitsAre(it.hiveSignedCommits) + " signed by the hive's bot, so squashing this PR would put the bot's sign-off under the author's name. Approve this head so the hive can land it with a merge commit, merge it yourself with a merge commit (not squash), or close it? If this repo only allows squash merges, someone first has to re-sign that work as their own; the hive's note on the PR has the steps."
	case adoptionStalled:
		d.Question = "The hive took this PR over but could not move it (" + decisionPlainReason(adoptionLane) + "). Give direction, or close it?"
		if adoptionLane == stagelabels.AdoptBlockedForkRehomeRefused {
			// A guard the tracker row can see keeps the head a person's: the
			// fork allows no maintainer edits, the head publishes a workflow
			// change, a sentinel alert stands, or a step the App is not
			// permitted to take is open. The hold the rule reads is a
			// person's (it.forkTakeoverHeld), not the row's merge hold: the
			// hive's own gate label does not keep the head a person's
			// (hivecommons/hive#29441).
			d.Blocker = forkRehomeStillHumanBlocker(it, it.forkTakeoverHeld)
		}
	case runsHeld:
		// GitHub holds the head's workflow runs and the hive's approval
		// policy did not approve them: a person reviews the change and
		// lets them run. Allowing CI approves no merge.
		d.Question = askpolicy.ReasonRunApproval + " GitHub is holding " + decisionHeldRunsWords(heldRuns) + at + " for a maintainer's approval. " + askpolicy.LabelAllowCI + " here, or click Approve and run on GitHub, or close it."
	case forkGuarded:
		// The guard's own message says what a maintainer does: some repos
		// run or admit the check for the head, others want the branch in
		// the repo (hivecommons/hive#14273).
		check, them, its := "check", "it", "its own message asks"
		if strings.Contains(forkGuard, ",") {
			check, them, its = "checks", "them", "their own messages ask"
		}
		d.Question = "CI will not run for this fork PR (" + strings.ReplaceAll(forkGuard, ",", ", ") + "). A maintainer must act on the fork-guarded " + check + " as " + its + " (run or admit " + them + " for this head, or push the branch to this repo), or close it?"
	case reReview:
		d.AskedBy = decisionAskedByReviewer
		d.Question = decisionReReviewQuestion(reReviewers, it.Author, sha)
	case changes:
		d.AskedBy = decisionAskedByReviewer
		d.Question = "A reviewer requested changes" + at + ". Give direction for a new commit, or close it?"
	case unresolvedThreads:
		d.Question = "GitHub will not merge this until every review conversation is resolved, and the hive left the open ones for a person. Answer and resolve them on GitHub, or close the PR?"
	case queueRejected:
		d.Question = "GitHub's merge queue failed this head repeatedly on the same base, so the hive stopped queueing it every " + strconv.Itoa(int(stageengineprstage.MergeRefusalRecheck.Minutes())) + " minutes. Fix what the failing merge-group check needs (often in another repository), then Retry now; the hive also retries it on its own every " +
			nativeQueueRepeatedHours(stageengineprstage.NativeQueueRepeatedRecheck) + ". Or close it?"
	case checkRefused:
		d.Question = "GitHub will not queue this PR: " + decisionRefusedCheckWords(refusedCheck) + " failed" + at + ", and the hive's App cannot re-run a check. Re-run it or push a fix, and the hive queues it again; or close it?"
	case personPRBase:
		d.Question = "This PR's base branch is the head branch of another pull request that the hive did not open, and the hive never merges into such a branch: the work would ship under that pull request's author when it is squash-merged. Merge this PR into that branch yourself, retarget it to the default branch, add the `" + stagelabels.MergeCommitLabel + "` label to the base pull request, or close it?"
	case emptyDiff:
		d.Question = "This PR changes no files against its base, so there is nothing to merge, and the hive only closes an empty PR by itself when the hive opened it or a review says the change already landed. Close it, or give direction?"
	case reviewRefused:
		d.Question = "GitHub needs an approving review from someone with write access before the hive can merge this, and the hive's App cannot give it. Approve it on GitHub and the hive merges it on its next pass, or give direction, or close it?"
	case workflowFence:
		d.Question = "It changes " + stageengineprstage.FencedFileList + ", so it waits for an owner's approval of this head. Approve it, give direction, or close it?"
	case laneRule:
		d.Question = "The hive never merges this by itself (" + decisionPlainReason(base) + "). Approve it for a maintainer to merge, give direction, or close it?"
	default:
		clause := decisionPlainReason(base)
		if base == "" {
			clause = strings.TrimSpace(it.Caption)
		}
		if clause == "" {
			clause = "the hive parked it"
		}
		d.Question = "A person must decide (" + clause + "). Approve, give direction, or close?"
	}

	// The blocker in plain words, and what it disables.
	switch {
	case it.UnauthorizedStep != "":
		// set above
	case reReview:
		d.Blocker = "GitHub keeps " + decisionReReviewNames(reReviewers) + "'s change request blocking until it is re-reviewed or dismissed. The author has nothing left to push for it."
		approveOK, approveWhy = false, "Approving here does not clear "+decisionReReviewNames(reReviewers)+"'s change request on GitHub; they re-review, or a maintainer dismisses the review."
	case changes:
		d.Blocker = "A reviewer requested changes" + at + " — needs a new commit. Approving cannot override that."
		approveOK, approveWhy = false, d.Blocker
	case sentinel:
		d.Blocker = "The security check has an open alert. The hive will not merge until a person removes the `" + sentinelLabel + "` label."
		if base == "" {
			d.BlockerReason = decisionBlockerSentinel
		}
	case unresolvedThreads:
		d.Blocker = "The repository requires conversation resolution. The hive resolves its own non-blocking threads itself when nothing else is open; it leaves a person's or another bot's thread, a hive thread someone replied in and any hive finding not marked non-blocking (with review.severity.block_at: P3, every finding). A reply from the pull request's author alone stops counting once the commented lines change or the hive's review approves a newer head after the reply. It also parks here when GitHub kept refusing with nothing left it could resolve. The hive tries the merge again within 30 minutes or on a new push."
		approveOK, approveWhy = false, "Approving does not resolve review threads on GitHub."
	case queueRejected:
		d.Blocker = "The merge group fails the same way at this head and base, so queueing it again buys the same failure. The hive retries it " +
			nativeQueueRepeatedHours(stageengineprstage.NativeQueueRepeatedRecheckFirst) + " after the second failure and then every " +
			nativeQueueRepeatedHours(stageengineprstage.NativeQueueRepeatedRecheck) + ", and at once on a new commit, a base change or Retry now."
	case checkRefused:
		d.Blocker = "GitHub refused the merge queue entry because " + decisionRefusedCheckWords(refusedCheck) + " failed on this head. The hive tries again on a new push, and every " +
			strconv.Itoa(int(stageengineprstage.MergeRefusalRecheck.Minutes())) + " minutes."
		approveOK, approveWhy = false, "Approving does not re-run the check. Re-run it on GitHub, or push a fix."
	case personPRBase:
		d.Blocker = "The hive's merge step refuses this PR on every pass while its base is another author's pull request branch. It merges on its own only after the base changes or the base pull request carries the `" + stagelabels.MergeCommitLabel + "` label."
		approveOK, approveWhy = false, "Approving does not lift the stacked-PR rule. Merge it yourself on GitHub, retarget it, or label the base pull request."
	case emptyDiff:
		d.Blocker = "The PR's diff against its base lists no files, so the hive's merge step skips it on every pass."
		approveOK, approveWhy = false, "Approving does not give the PR a diff. Close it, or push a change."
	case reviewRefused:
		d.Blocker = "Branch protection refused the hive's merge until someone with write access approves this head on GitHub (or the reviewer who requested changes clears that review). Once GitHub's rule is met the hive merges or queues it on its next pass; it also tries again every " +
			strconv.Itoa(int(stageengineprstage.MergeRefusalRecheck.Minutes())) + " minutes."
	case hiveSignoff:
		d.Blocker = "The hive will not squash-merge a commit that carries its own sign-off under another person's name. Nothing is wrong with the change itself, and its review continues."
	case workflowFence:
		d.Blocker = "The hive merges no change to " + stageengineprstage.FencedFileList + " until an owner approves this exact head. A new commit asks again."
	case laneRule:
		d.Blocker = "The hive never merges this by itself. After approval, a maintainer merges."
	case forkGuarded:
		d.Blocker = "Neither the author nor the hive can make CI run for this fork PR."
	case runsHeld:
		if held := stageTrackerHeldCI(it); held != nil && held.Asks {
			d.Blocker = held.Facts + " "
		}
		d.Blocker += "No required check can report until the held workflow runs are approved. The hive will not update the branch meanwhile: a new head's runs would be held again."
	case botOptionalRed:
		d.Blocker = "The check `" + botOptionalRedCheck + "` is red" + at + ". The base branch does not require it, but this PR needs a person to merge it, the merge-request relay refuses a PR with any failed check, and the bot that opened this PR rewrites its branch, so no fix is pushed here."
		approveOK, approveWhy = false, "Approving does not clear the red check. Merge it yourself on GitHub to take it as is."
	case botAuthorFinding:
		d.Blocker = "A reviewer requested changes" + at + ". The bot that opened this PR rewrites its branch, so no fix is pushed here; the fix lands on the base branch, and the bot's next run brings it in."
		approveOK, approveWhy = false, "Approving does not clear the reviewer's change request. Merge it yourself on GitHub to take it as is."
	case fixerExhausted:
		d.Blocker = "The fix dispatcher refuses another fix for this head (" + strconv.Itoa(fixerAttempts) + " attempts spent). No agent is on it until a person decides."
		if !fixerExhaustedContributor {
			approveOK, approveWhy = false, "The head still carries the reviewer's unresolved findings; approving does not fix them."
		}
	case reviewerDeferred:
		d.Blocker = "The hive will not merge until a person decides."
		if hold := strings.TrimSpace(it.TrustedAuthorMerges); hold != "" {
			// The trusted-author lane's review gate does not enforce, so the
			// open question does not stop its merge (hivecommons/hive#19421).
			d.Blocker = "The trusted-author lane will still merge this once its checks are green; the open question does not stop it. Add the `" + hold + "` label to stop it until the question is answered."
		}
		if verdict != nil && strings.TrimSpace(verdict.DecisionFinding) != "" {
			d.Blocker = "The review found: " + strings.TrimSpace(verdict.DecisionFinding) + ". " + d.Blocker
		}
	}
	if approvedBy != "" && approveOK && !sentinel && !queueRejected {
		// A queue-rejected head keeps Approve: an approval after the
		// failure is the retry, whoever approved it before.
		// A sentinel alert keeps Approve: on this row it also clears the
		// alert's label in the same click.
		approveOK, approveWhy = false, "@"+approvedBy+" already approved this head on GitHub; another approval does not clear what holds it here."
	}
	if held && selfHold == nil {
		if d.Blocker != "" {
			d.Blocker += " "
		}
		d.Blocker += decisionHeldBlocker(it.Hold)
		if d.BlockerReason == "" {
			d.BlockerReason = decisionBlockerHold
		}
	}

	d.Options = []StageTrackerDecisionOption{
		decisionSentinelDelegate(decisionOption(decisionActionDelegate, "Let hive decide", delegateOK, delegateWhy), sentinel),
		decisionOption(decisionActionApprove, "Approve", approveOK, approveWhy),
		decisionOption(decisionActionDirection, "Give direction", true, ""),
		decisionOption(decisionActionCloseSuperseded, "Close as superseded", true, ""),
		decisionOption(decisionActionCloseWontfix, "Close as won't fix", true, ""),
		decisionHoldOption(held),
	}
	if runsHeld {
		// The one answer the head needs now; approving its merge comes when
		// its checks and review are done.
		allow := decisionOption(decisionActionAllowCI, askpolicy.LabelAllowCI, true, "")
		allow.Consequence = "GitHub runs this head's workflows with the repository's CI rights; nothing is approved or merged"
		d.Options[0], d.Options[1] = allow, d.Options[0]
	}
	// A red contributor PR that lands in the decision park has no adopt path
	// today: adoption is only a 074 action. When adoption is on, the
	// maintainer policy is adopt and the engine can push this head
	// (it.Adoptable), offer the adopt action the 074 rows use
	// (hivecommons/hive#24247). It reuses the existing forced-adoption path
	// (handleRepoItemAdoptNow): that is the one that ensures the adoption
	// record and drives the supersession, so the original is labelled and
	// closed through the existing close-first machinery rather than only
	// queued by a label. The unclaimed-queue release rides the same gate
	// (hivecommons/hive#25040): the operator's takeover-free alternative,
	// never offered where Adopt is not. On a head known to edit a fenced
	// file (it.AdoptFenced) Adopt now stays in the list but disabled with
	// the reason, and the release stays available: it is the way out that
	// works there (hivecommons/hive#28704).
	if it.Adoptable && !held && !slices.ContainsFunc(d.Options, func(o StageTrackerDecisionOption) bool { return o.Action == decisionActionAdoptNow }) {
		adopt := decisionOption(decisionActionAdoptNow, decisionLabelAdoptNow, !it.AdoptFenced, takeoverAdoptNowDisabledWorkflowPath)
		adopt.Consequence = "the hive takes the PR over, records the adoption, and opens its own PR carrying the author's commits and sign-off; the original closes as superseded"
		d.Options = slices.Insert(d.Options, 2, adopt)
	}
	if it.Adoptable && !held && !slices.ContainsFunc(d.Options, func(o StageTrackerDecisionOption) bool { return o.Action == decisionActionReleaseQueue }) {
		// Right after Adopt, its takeover-free alternative: one slot past
		// wherever Adopt sits (index 2 when the block above just inserted
		// it there).
		at := 1 + slices.IndexFunc(d.Options, func(o StageTrackerDecisionOption) bool { return o.Action == decisionActionAdoptNow })
		release := decisionOption(decisionActionReleaseQueue, "Release to the fix queue", true, "")
		release.Consequence = "puts the PR in the unclaimed fix queue: any relay, hive lane or person may pick it up; the author keeps the PR and their commits"
		d.Options = slices.Insert(d.Options, at, release)
	}
	// A PR parked here that also needs a rebase has no lane rebasing it
	// until a person speaks (hivecommons/hive#14822): offer the maintainer
	// merge with the rebase folded in, right after Approve.
	if stageTrackerNeedsRebase(it) && !sentinel {
		d.Options = slices.Insert(d.Options, 2, decisionMergeNowOption(it, held))
	}
	if queueRejected {
		decisionQueueRejectedOptions(d.Options, approveOK)
	}
	if authorReplied {
		// Adopt now (and Reroute) after Give direction: the operator's
		// takeover is one of the answers here. The park's release option
		// (above) and the takeover's are one action: keep the first.
		at := slices.IndexFunc(d.Options, func(o StageTrackerDecisionOption) bool { return o.Action == decisionActionDirection }) + 1
		takeoverOpts := takeoverDecisionOptions(it.Takeover, held)
		if slices.ContainsFunc(d.Options, func(o StageTrackerDecisionOption) bool { return o.Action == decisionActionReleaseQueue }) {
			takeoverOpts = slices.DeleteFunc(takeoverOpts, func(o StageTrackerDecisionOption) bool { return o.Action == decisionActionReleaseQueue })
		}
		d.Options = slices.Insert(d.Options, at, takeoverOpts...)
	}
	if rebaseFailedTwice {
		// The two answers to a rebase nobody could finish lead, as they do
		// for merge-now (rebaseMergeFailureOptions). The adopt answers lead
		// only where adoption can take the head: on one known to edit a
		// fenced file it stays in the list but disabled with the reason,
		// like every other adopt offer (hivecommons/hive#28704).
		d.Options = slices.Insert(d.Options, 0, decisionOption(decisionActionAdopt, rebasemerge.OptionAdoptFreshLabel, !it.AdoptFenced, takeoverAdoptNowDisabledWorkflowPath))
	}
	if fixerExhaustedContributor {
		d.Options = decisionLeadFixerExhaustedContributor(d.Options)
	} else if fixerExhausted {
		d.Options = decisionLeadFixerExhausted(d.Options, it)
	}
	if botAuthorFinding || botOptionalRed {
		// Direction goes to a fixer, and no fixer pushes to this branch.
		for i := range d.Options {
			if d.Options[i].Action == decisionActionDirection {
				d.Options[i] = decisionOption(decisionActionDirection, d.Options[i].Label, false, decisionWhyBotAuthorBranch)
			}
		}
	}
	if selfHold != nil {
		// Release leads: it is the one action that answers the question.
		d.Options = append([]StageTrackerDecisionOption{decisionHoldOption(true)}, d.Options[:len(d.Options)-1]...)
	}
	if verdict != nil && verdict.RedundantOf > 0 && selfHold == nil {
		// The reviewer named the PR that already carries this change
		// (hivecommons/hive#15499): closing as superseded is the answer
		// to that question, so it leads and says which PR.
		d.RedundantOf = verdict.RedundantOf
		d.Options = decisionLeadWithCloseSuperseded(d.Options, verdict.RedundantOf)
	}
	return d
}

// forkRehomeStillHumanBlocker says what keeps a fork-rehome-refused head a
// person's, by the engine's own rule (forkTakeoverGuard). "" when no guard the
// row can see stands.
func forkRehomeStillHumanBlocker(it StageTrackerItem, held bool) string {
	if !it.FromFork {
		return "The hive cannot read this fork head's facts, so it will not carry the author's commits into its own branch."
	}
	switch forkTakeoverGuard(it, held) {
	case automerge.ForkTakeoverHeld:
		return "The item is on hold; the hive does not take it over until a person releases the hold."
	case automerge.ForkTakeoverMaintainerEdits:
		return "The fork does not allow maintainer edits, so the hive cannot carry the author's head into its own branch."
	case automerge.ForkTakeoverWorkflowFiles:
		return "The change edits " + stageengineprstage.FencedFileList + ", which the hive never publishes upstream, so it cannot supersede this head."
	case automerge.ForkTakeoverSentinel:
		return "A sentinel alert is open on this head: resolve it and have a maintainer clear its label first."
	case automerge.ForkTakeoverUnauthorized:
		return "A step the hive's App is not permitted to take is needed here, so a person does it on GitHub."
	}
	return ""
}

// decisionRefusedCheckWords names the check of a required-check refusal,
// or says a required check when GitHub named none.
func decisionRefusedCheckWords(check string) string {
	if check == "" {
		return "a required check"
	}
	return "the required check `" + check + "`"
}

// decisionRetryNowLabel is the Approve option on a PR the merge queue kept
// failing on an unchanged base: approving the head after the failure clears
// the queue-rejection mark, so the lane queues it again on its next pass.
const (
	decisionRetryNowLabel            = "Retry now (the cause is fixed)"
	decisionRetryNowConsequence      = "Approves this head as you; the hive puts it back in the merge queue on its next pass. Nothing merges here."
	decisionWhyQueueRejectedFix      = "Give direction sends a fixer to this PR, and the merge-group failure is usually outside it. If the PR itself is the cause, push a fix on GitHub: a new commit also retries it."
	decisionWhyQueueRejectedDelegate = "The hive cannot tell whether the cause outside this PR is fixed, and its decision could send a fixer to the PR. Use Retry now once the cause is fixed, or close it."
)

// decisionQueueRejectedOptions turns Approve into the lead "Retry now" and
// disables Give direction and Let hive decide: a fixer kicked at the PR
// cannot fix a cause in another repository, and the hive cannot know when
// that cause is fixed.
func decisionQueueRejectedOptions(opts []StageTrackerDecisionOption, approveOK bool) {
	for i := range opts {
		switch opts[i].Action {
		case decisionActionApprove:
			if approveOK {
				opts[i].Label, opts[i].Lead, opts[i].Consequence = decisionRetryNowLabel, true, decisionRetryNowConsequence
			}
		case decisionActionDirection:
			opts[i] = decisionOption(decisionActionDirection, opts[i].Label, false, decisionWhyQueueRejectedFix)
		case decisionActionDelegate:
			opts[i] = decisionOption(decisionActionDelegate, opts[i].Label, false, decisionWhyQueueRejectedDelegate)
		}
	}
}

// decisionReReviewQuestion is the question for a re-review-requested PR:
// it names the reviewers, the author and the head they pushed, and never
// calls the author offline (projectbluefin/chairlift#799).
func decisionReReviewQuestion(reviewers []string, author, sha string) string {
	who := "the author"
	if a := strings.TrimSpace(author); a != "" {
		who = "@" + a
	}
	pushed := " pushed new commits"
	if sha != "" {
		pushed = " pushed `" + sha + "`"
	}
	return decisionReReviewNames(reviewers) + " requested changes on an older commit; " + who + pushed + " since. Re-review it, or dismiss the review?"
}

// decisionReReviewNames renders the reviewers as "@a", "@a and @b".
func decisionReReviewNames(reviewers []string) string {
	var names []string
	for _, r := range reviewers {
		if r = strings.TrimSpace(r); r != "" {
			names = append(names, "@"+r)
		}
	}
	switch len(names) {
	case 0:
		return "the reviewer"
	case 1:
		return names[0]
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// decisionApproveSignOffConsequence is the inline Approve pill's hover on
// a sign-off ask.
const decisionApproveSignOffConsequence = "Posts /lgtm + /approve as you; the merge queue takes it from there. Nothing merges here."

// stageTrackerLeadApproveForSignOff marks Approve the lead answer on a PR
// parked for a policy sign-off: a reviewer or the security check asked a
// person to accept something (a workflow change from a fork touching a
// secret, hivecommons/hive#16572), the reviews are otherwise done
// (human_decision / approved on this head), Approve is enabled and CI is
// not failing. The row then reads "Approve ▸ · Let hive decide ▸" instead
// of leading with delegate. Runs after CI and review activity are
// derived, since decisionForPR sees neither. A lead the question already
// chose (Re-author, Close as superseded) stands.
func stageTrackerLeadApproveForSignOff(it *StageTrackerItem) {
	if it == nil || it.Kind != "pr" || it.DecisionNeeded == nil {
		return
	}
	d := it.DecisionNeeded
	if d.AskedBy != decisionAskedByReviewer && d.AskedBy != decisionAskedBySentinel {
		return
	}
	for _, o := range d.Options {
		if o.Lead {
			return
		}
	}
	if it.CIActivity != nil && it.CIActivity.Head == it.Head && (it.CIActivity.State == "failing" || it.CIActivity.ChecksFailed > 0) {
		return
	}
	if it.ReviewActivity == nil || it.ReviewActivity.Head != it.Head ||
		(it.ReviewActivity.State != "human_decision" && it.ReviewActivity.State != "approved") {
		return
	}
	for i := range d.Options {
		o := &d.Options[i]
		if o.Action != decisionActionApprove || !o.Enabled {
			continue
		}
		o.Lead = true
		if o.Consequence == "" {
			o.Consequence = decisionApproveSignOffConsequence
		}
		return
	}
}

// decisionLeadWithCloseSuperseded moves "Close as superseded" to the front
// of opts with the superseding PR named in its consequence.
func decisionLeadWithCloseSuperseded(opts []StageTrackerDecisionOption, redundantOf int) []StageTrackerDecisionOption {
	lead := decisionOption(decisionActionCloseSuperseded, "Close as superseded", true, "")
	lead.Consequence = "Closes this PR as superseded by #" + strconv.Itoa(redundantOf) + ", which already carries its change."
	lead.Lead = true
	out := make([]StageTrackerDecisionOption, 0, len(opts)+1)
	out = append(out, lead)
	for _, o := range opts {
		if o.Action == decisionActionCloseSuperseded {
			continue
		}
		out = append(out, o)
	}
	return out
}

// decisionLeadFixerExhausted shapes the options for a fixer-exhausted PR.
// The hive re-authors its own exhausted PR by itself (once per issue; see
// automerge's reauthorExhaustedHivePR), so no "re-author" answer is
// offered here: a person gives direction (the lead), hands it to someone,
// or closes it as not planned. A contributor's PR may instead be adopted.
func decisionLeadFixerExhausted(opts []StageTrackerDecisionOption, it StageTrackerItem) []StageTrackerDecisionOption {
	lead := decisionOption(decisionActionDirection, "Give direction", true, "")
	lead.Consequence = "Tell the hive what to change; its next attempt starts from your words instead of the reviewer's."
	lead.Lead = true
	out := make([]StageTrackerDecisionOption, 0, len(opts)+2)
	out = append(out, lead)
	if it.AuthorKind != authorKindHive && it.AuthorKind != authorKindHuman {
		// Disabled with the reason on a head known to edit a fenced file
		// (hivecommons/hive#28704): the endpoint would refuse the decision.
		adopt := decisionOption(decisionActionAdopt, decisionLabelAdoptNow, !it.AdoptFenced, takeoverAdoptNowDisabledWorkflowPath)
		adopt.Consequence = "The hive opens a fresh PR for the same issue from the current base and closes this one as superseded."
		out = append(out, adopt)
	}
	for _, o := range opts {
		switch o.Action {
		case decisionActionDirection, decisionActionAdopt:
			continue
		case decisionActionCloseWontfix:
			o.Label = "Close as not planned"
			o.Consequence = "Closes this PR as not planned; the issue stays open for someone else."
		}
		out = append(out, o)
	}
	return out
}

// fixerExhaustedContributorPR reports whether a fixer-exhausted row is a
// contributor's PR (an agent's or a person's) rather than the hive's own:
// the stage engine parks one only when the hive adopted it in place.
func fixerExhaustedContributorPR(it StageTrackerItem) bool {
	return it.AuthorKind == authorKindClanker || it.AuthorKind == authorKindHuman
}

// decisionLeadFixerExhaustedContributor shapes the options for an adopted
// contributor's PR whose fixer gave up: Approve leads (the fix cycle cap
// made the head's verdict requires_human, which an approval releases), and
// close reads "not planned". Neither Give direction nor Adopt is offered:
// the dispatcher refuses every fix at the cap, so a direction reaches no
// one, and the hive already owns the branch.
func decisionLeadFixerExhaustedContributor(opts []StageTrackerDecisionOption) []StageTrackerDecisionOption {
	out := make([]StageTrackerDecisionOption, 0, len(opts))
	for _, o := range opts {
		switch o.Action {
		case decisionActionDirection, decisionActionAdopt:
			continue
		case decisionActionApprove:
			if !o.Enabled {
				out = append(out, o)
				continue
			}
			o.Lead = true
			o.Consequence = "Merges this head as is once CI and the other merge gates pass; the reviewer's last findings stay unfixed."
			out = append([]StageTrackerDecisionOption{o}, out...)
			continue
		case decisionActionCloseWontfix:
			o.Label = "Close as not planned"
			o.Consequence = "Closes this PR as not planned; the issue stays open for someone else."
		}
		out = append(out, o)
	}
	return out
}

// decisionFixerExhaustedFinding is the reviewer's last finding in one line
// for the fixer-exhausted question: the verdict's blocking summary or
// finding, else the caption's dash clause.
func decisionFixerExhaustedFinding(it StageTrackerItem, verdict *review.Aggregate) string {
	if s := stageTrackerFixerExhaustedSummary(verdict); s != "" {
		return s
	}
	if _, after, ok := strings.Cut(it.Caption, " — "); ok {
		return strings.TrimSpace(after)
	}
	return ""
}

// decisionHoldReason is the hold's plain-words reason for the popover.
func decisionHoldReason(h *StageTrackerHold) string {
	if h != nil {
		if reason := strings.TrimSpace(h.Reason); reason != "" {
			return reason
		}
	}
	return "its own gate"
}

// decisionHeldBlocker is the "On hold" blocker sentence, naming who set the
// hold when the row knows (hivecommons/hive#15020).
func decisionHeldBlocker(h *StageTrackerHold) string {
	if h == nil || strings.TrimSpace(h.By) == "" {
		return decisionHeldBlockerPlain
	}
	who := "@" + strings.TrimSpace(h.By)
	if strings.EqualFold(h.By, stagelabels.HoldByHive) {
		who = "the hive"
	}
	s := "On hold (set by " + who
	if reason := strings.TrimSpace(h.Reason); reason != "" {
		s += ": " + reason
	}
	return s + ") — the hive does nothing until the hold is released."
}

func decisionForIssue(it StageTrackerItem, held bool) *StageTrackerDecision {
	d := &StageTrackerDecision{Since: it.StageSince, AskedBy: decisionAskedByHiveAgent, BlockerReason: strings.TrimSpace(it.Reason)}
	d.Question = "The hive parked this issue for a person. Approve the direction, send it back with direction, or close it?"
	d.Blocker = "No agent picks this up until a person answers. The hive's question is in its latest comment on the issue."
	if held {
		d.Blocker += " " + decisionHeldBlocker(it.Hold)
		if d.BlockerReason == "" {
			d.BlockerReason = decisionBlockerHold
		}
	}
	d.Options = []StageTrackerDecisionOption{
		decisionOption(decisionActionDelegate, "Let hive decide", !held, decisionWhyHeld),
		decisionOption(decisionActionApprove, "Approve direction", true, ""),
		decisionOption(decisionActionDirection, "Send back", true, ""),
		decisionOption(decisionActionCloseSuperseded, "Close as superseded", true, ""),
		decisionOption(decisionActionCloseWontfix, "Close as won't fix", true, ""),
		decisionHoldOption(held),
	}
	return d
}

// issueOwnerOnlyAsk reports an issue row whose ask is a person's alone
// (StageTrackerItem.OwnerOnly from the human-only marker, a human-only
// label or a governor security follow-up). `needs-human` alone is the
// ordinary park a delegated decision answers, so it does not count.
func issueOwnerOnlyAsk(it StageTrackerItem) bool {
	why := strings.TrimSpace(it.OwnerOnly)
	return why != "" && !strings.EqualFold(why, "label:"+stageengine.NeedsHumanLabel)
}

// decisionForOwnerOnlyIssue is the popover of an issue parked for the owner
// on an ask only a person can answer: it says so, offers the person's own
// moves, and keeps "Let hive decide" off (hivecommons/hive#19229).
func decisionForOwnerOnlyIssue(it StageTrackerItem, held bool) *StageTrackerDecision {
	why := strings.TrimSpace(it.OwnerOnly)
	d := &StageTrackerDecision{Since: it.StageSince, AskedBy: decisionAskedByHumanOnly, BlockerReason: "owner-only:" + why}
	if why == humanOnlyWhySecurityFollowUp {
		d.AskedBy = decisionAskedByReviewer
		d.Question = "A security review handed this to a person. Read the source PR's change yourself, then record your decision or close this issue."
	} else {
		d.Question = "This issue is marked for a person only. Decide it yourself, then approve a direction or close it."
	}
	d.Blocker = "Needs the owner: no agent can act on this, so the hive keeps it parked and does not decide it for you."
	if held {
		d.Blocker += " " + decisionHeldBlocker(it.Hold)
	}
	d.Options = []StageTrackerDecisionOption{
		decisionOption(decisionActionApprove, "Approve direction", true, ""),
		decisionOption(decisionActionCloseWontfix, "Close as won't fix", true, ""),
		decisionOption(decisionActionCloseSuperseded, "Close as superseded", true, ""),
		decisionOption(decisionActionDelegate, "Let hive decide", false, decisionWhyPersonOnly),
		decisionHoldOption(held),
	}
	return d
}

func decisionForTriage(it StageTrackerItem, held bool) *StageTrackerDecision {
	d := &StageTrackerDecision{Since: it.StageSince, AskedBy: decisionAskedByTriage, BlockerReason: strings.TrimSpace(it.Reason)}
	d.Question = "Should the hive work on this issue? Accept triage so an agent can take it, hold it, or mark it needs-human."
	d.Blocker = "No agent picks up an issue until a maintainer accepts triage."
	if held {
		d.Blocker += " " + decisionHeldBlocker(it.Hold)
	}
	d.Options = []StageTrackerDecisionOption{
		decisionOption(decisionActionAcceptTriage, "Accept triage", true, ""),
		decisionDelegateOption(held, "Hive triages it for you, or explains why not"),
		decisionHoldOption(held),
	}
	if !slices.Contains(it.Modifiers, modNeedsHuman) {
		d.Options = append(d.Options, decisionOption(decisionActionNeedsHuman, "Mark needs-human", true, ""))
	}
	return d
}

func decisionForNeedsHuman(it StageTrackerItem, held bool) *StageTrackerDecision {
	d := &StageTrackerDecision{Since: it.StageSince, AskedBy: decisionAskedByEscalation, BlockerReason: "label:" + modNeedsHuman}
	what := "issue"
	if it.Kind == "pr" {
		what = "PR"
	}
	d.Question = "This " + what + " is marked needs-human: automated fixes ran out, or a person flagged it. Review it, then resolve it here (lifts the label) or remove the label on GitHub when the hive may continue."
	d.Blocker = "The hive does nothing with a needs-human item until a person removes the label."
	if held {
		d.Blocker += " " + decisionHeldBlocker(it.Hold)
	}
	// The matching action for the ask (hivecommons/hive#15078): Approve
	// lifts needs-human — on a PR it also posts /lgtm + /approve as the
	// operator, on an issue it records /hive approve and un-parks it.
	resolve := decisionOption(decisionActionApprove, "Resolve — lift needs-human", !held, "Release the hold first")
	if it.Kind == "pr" {
		resolve.Consequence = "Lifts needs-human and approves as you; hive merges"
	} else {
		resolve.Consequence = "Lifts needs-human and approves as you; hive carries on"
	}
	d.Options = []StageTrackerDecisionOption{resolve}
	// A needs-human PR still waiting on its contributor's clanker offers
	// the takeover actions too (hivecommons/hive#15038).
	d.Options = append(d.Options, takeoverDecisionOptions(it.Takeover, held)...)
	d.Options = append(d.Options, decisionDelegateOption(held, "Hive reviews it and lifts needs-human, or explains why not"), decisionHoldOption(held))
	return d
}

func decisionFirstNonEmpty(ss []string) string {
	for _, s := range ss {
		if t := strings.TrimSpace(s); t != "" {
			return t
		}
	}
	return ""
}

// decisionHeldRunsWords names the held workflow runs of a
// workflow-approval-required:held-runs reason: "workflow runs 1, 2", or
// "workflow runs" when the reason carries no ids.
func decisionHeldRunsWords(ids []string) string {
	switch len(ids) {
	case 0:
		return "workflow runs"
	case 1:
		return "workflow run " + ids[0]
	}
	return "workflow runs " + strings.Join(ids, ", ")
}
