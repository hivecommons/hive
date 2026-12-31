package dashboard

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/delegatedecision"
	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// decisionDelegateOption is "Let hive decide" for a state the hive would
// not otherwise decide: the delegate answers in plain words why it won't
// act itself and lists the person's options (hivecommons/hive#15078).
func decisionDelegateOption(held bool, consequence string) StageTrackerDecisionOption {
	o := decisionOption(decisionActionDelegate, "Let hive decide", !held, decisionWhyHeld)
	o.Consequence = consequence
	return o
}

// decisionForParked is the fallback for any needs-human state without a
// dedicated decision: say what the row is parked on and offer the generic
// moves — look again, hold, flag for a person (hivecommons/hive#15078).
func decisionForParked(it StageTrackerItem, held bool) *StageTrackerDecision {
	what := "issue"
	if it.Kind == "pr" {
		what = "PR"
	}
	stage := strings.TrimSpace(it.StageLabel)
	if stage == "" {
		stage = "stage " + strconv.Itoa(it.Stage)
	}
	d := &StageTrackerDecision{Since: it.StageSince, AskedBy: decisionAskedByLane, BlockerReason: strings.TrimSpace(it.Reason)}
	d.Question = "This " + what + " sits at " + stage + ", a stage the hive leaves to a person"
	if clause := decisionPlainReason(strings.TrimSpace(it.Reason)); strings.TrimSpace(it.Reason) != "" {
		d.Question += " (" + clause + ")"
	}
	d.Question += ". Act on it on GitHub, then re-evaluate so the hive picks it up."
	d.Blocker = "The hive makes no move here until a person does."
	if held {
		d.Blocker += " " + decisionHeldBlocker(it.Hold)
	}
	retry := decisionOption(decisionActionRetry, "Refresh from GitHub", true, "")
	retry.Consequence = "Re-reads GitHub and recomputes the stage"
	d.Options = []StageTrackerDecisionOption{retry, decisionDelegateOption(held, "Hive explains what it can do here"), decisionHoldOption(held)}
	if !slices.Contains(it.Modifiers, modNeedsHuman) {
		d.Options = append(d.Options, decisionOption(decisionActionNeedsHuman, "Mark needs-human", true, ""))
	}
	return d
}

// decisionForUnauthorized: a row wearing hive:unauthorized outside 085 —
// the hive's GitHub App lacks the permission for its next step, so a
// person takes that step on GitHub (approve the held workflow runs, merge
// the workflow-file PR, …) and then asks the hive to look again.
func decisionForUnauthorized(it StageTrackerItem, held bool) *StageTrackerDecision {
	d := &StageTrackerDecision{Since: it.StageSince, AskedBy: decisionAskedByApp, BlockerReason: strings.TrimSpace(it.Reason)}
	step := strings.TrimSpace(it.UnauthorizedStep)
	if step == "" {
		_, tip := stageTrackerUnauthorized(it.Reason)
		d.Question = "The hive bot lacks a permission for the next step. " + tip
	} else {
		d.Question = "The hive bot's GitHub App is missing the permission to " + unauthorizedStepWords(step) + " here. Do that step on GitHub, then re-evaluate so the hive picks it up."
	}
	d.Blocker = strings.TrimSpace(it.Unauthorized)
	if d.Blocker == "" {
		d.Blocker = decisionWhyNoPermission + "."
	}
	if held {
		d.Blocker += " " + decisionHeldBlocker(it.Hold)
	}
	retry := decisionOption(decisionActionRetry, "Refresh from GitHub", true, "")
	retry.Consequence = "Re-reads GitHub; hive resumes once the step is done"
	d.Options = []StageTrackerDecisionOption{retry, decisionDelegateOption(held, "Hive explains which step it may not take"), decisionHoldOption(held)}
	if !slices.Contains(it.Modifiers, modNeedsHuman) {
		d.Options = append(d.Options, decisionOption(decisionActionNeedsHuman, "Mark needs-human", true, ""))
	}
	return d
}

// decisionForWaitingOnAuthor: a human-authored PR at 071 Needs author /
// 072 Returned to contributor — the hive waits for its author to push.
// The hive never adopts a human's PR on its own, so the person's choices
// are to wait, hold, or close it (hivecommons/hive#15078) — unless the
// repository opted into the takeover timer (it.PersonTakeover), and then
// the question says when the hive takes it over (hivecommons/hive#19395).
func decisionForWaitingOnAuthor(it StageTrackerItem, held bool) *StageTrackerDecision {
	who := "its author"
	if a := strings.TrimSpace(it.Author); a != "" {
		who = "@" + a
	}
	ref := "#" + strconv.Itoa(it.Number)
	d := &StageTrackerDecision{Since: it.StageSince, AskedBy: decisionAskedByLane, BlockerReason: strings.TrimSpace(it.Reason)}
	what := "a new commit"
	if clause := decisionPlainReason(strings.TrimSpace(it.Reason)); strings.TrimSpace(it.Reason) != "" && clause != "the hive parked it" {
		what = "a new commit (" + clause + ")"
	}
	d.Question = "This PR waits on " + who + " to push " + what + ". The hive never rewrites a person's PR; it waits unless you say otherwise."
	if pt := it.PersonTakeover; pt != nil && pt.Text != "" {
		d.Question = "This PR waits on " + who + " to push " + what + ". " + pt.Text
	}
	d.Blocker = "Nothing for the hive to do until " + who + " pushes."
	if it.PersonTakeover != nil {
		d.Blocker = "The hive waits for " + who + " to push, or for this repository's takeover timer."
	}
	if held {
		d.Blocker += " " + decisionHeldBlocker(it.Hold)
	}
	closeSup := decisionOption(decisionActionCloseSuperseded, "Close as superseded", true, "")
	closeSup.Consequence = "Closes " + ref + ", naming the PR that replaces it"
	closeWontfix := decisionOption(decisionActionCloseWontfix, "Close as won't fix", true, "")
	closeWontfix.Consequence = "Closes " + ref + " without merging"
	d.Options = []StageTrackerDecisionOption{decisionDelegateOption(held, "Hive weighs waiting against closing; never rewrites the PR"), closeSup, closeWontfix, decisionHoldOption(held)}
	return d
}

// decisionAuthorGone says why the author is not moving the PR. A draft's author
// is not nudged (hivecommons/hive#27329), so no nudge is named without one.
func decisionAuthorGone(a StageTrackerAdoption, now time.Time) string {
	if a.AuthorOnline {
		if a.Nudges == 0 {
			return "is online but has not moved it"
		}
		return "is online but has not answered " + plural(a.Nudges, "nudge")
	}
	if off := strings.TrimSpace(stageTrackerAdoptionOfflineFor(a, now)); off != "" {
		return "has been offline for " + off
	}
	if a.Nudges == 0 {
		return "is offline"
	}
	return "has been offline since the nudge"
}

// adoptionBlockerPrefix opens the BlockerReason of an ask about a pull request
// whose contributor is gone.
const adoptionBlockerPrefix = "adoption:"

// decisionForWaitingOnContributor: a 072 clanker PR whose adoption came due
// and is held (hivecommons/hive#15038). The options are the takeover's.
func decisionForWaitingOnContributor(it StageTrackerItem, held bool, now time.Time) *StageTrackerDecision {
	a := it.Adoption
	who := "the author"
	if a.Author != "" {
		who = "@" + a.Author
	}
	d := &StageTrackerDecision{Since: a.Since, AskedBy: decisionAskedByLane, BlockerReason: adoptionBlockerPrefix + a.BlockerReason()}
	gone := decisionAuthorGone(*a, now)
	d.Question = who + " " + gone + " and the hive is not adopting on its own; take the PR over now, or reroute its follow-up work to another clanker?"
	if pt := it.PersonTakeover; pt != nil && pt.Text != "" {
		// An owner's agent PR in a repository with the takeover timer on
		// (hivecommons/hive#19395): the hive will adopt it on its own.
		d.Question = who + " " + gone + ". " + pt.Text + " Take the PR over now, or reroute its follow-up work to another clanker?"
	}
	d.Blocker = "The PR waits on " + who + "'s hive; adoption is held (" + a.BlockerReason() + ")."
	if it.PersonTakeover != nil {
		d.Blocker = "The PR waits on " + who + "'s hive; adoption is held (" + a.BlockerReason() + ") until this repository's takeover timer runs."
	}
	if a.BlockedBy == stagelabels.AdoptBlockedForkRehomeRefused {
		// Neither the clock, Adopt now nor the person-PR takeover timer
		// adopts a fork head the hive cannot push to, so the question
		// offers no takeover and the timer's promise is dropped.
		d.Question = who + " " + gone + ". The hive cannot push to this fork's branch, so it will not adopt the PR and Adopt now cannot take it over. Recommended: reroute its follow-up work to another clanker, which opens a pull request that supersedes this one and keeps the author's commits. Or leave it with its author?"
		d.Blocker = "The PR waits on " + who + "'s hive; the hive cannot push to this fork's branch, so it will not adopt it (" + a.BlockedBy + "). An idle head the hive can move is taken over onto its own branch; otherwise it stays with its author."
	}
	if held {
		d.Blocker += " " + decisionHeldBlocker(it.Hold)
	}
	d.Options = append(takeoverDecisionOptions(it.Takeover, held), decisionHoldOption(held))
	return d
}

// adoptionReasonLaneOffline is the decision reason for a row-level Adopt
// offer (stageTrackerAdoptRowOffer): the author's lane is not live and no
// adoption block was recorded. It is never a maintainer ask.
const adoptionReasonLaneOffline = "lane-offline"

// decisionForAdoption: a nudged 072 PR whose author maintains the
// repository, held for an owner under
// governor.labels.stage.adoption.maintainer_policy: ask
// (hivecommons/hive#14524). The question names the author and how long
// their clanker has been gone; the lead option is Adopt.
func decisionForAdoption(it StageTrackerItem, held bool, now time.Time) *StageTrackerDecision {
	a := it.Adoption
	who := "the author"
	if a.Author != "" {
		who = "@" + a.Author
	}
	reason := a.BlockedBy
	if reason == "" {
		reason = adoptionReasonLaneOffline
	}
	d := &StageTrackerDecision{Since: a.Since, AskedBy: decisionAskedByLane, BlockerReason: adoptionBlockerPrefix + reason}
	gone := decisionAuthorGone(*a, now)
	if a.BlockedBy == stagelabels.AdoptBlockedAuthorMaintainer {
		d.Question = who + " maintains this repository and " + gone + "; adopt the PR? The hive would take it over as it does any contributor's (the author's commits and sign-off are kept)."
		d.Blocker = "maintainer_policy is ask: the hive asks a person before it adopts a maintainer's PR."
		if a.AutoAdoptAt != nil {
			d.Blocker += " " + stageTrackerAskTakeoverText(*a.AutoAdoptAt, now) + "."
		}
	} else {
		lane := who + " has no live lane, so nothing is moving this PR"
		if off := strings.TrimSpace(stageTrackerAdoptionOfflineFor(*a, now)); off != "" {
			lane = who + " has had no live lane for " + off + ", so nothing is moving this PR"
		}
		d.Question = lane + "; adopt the PR? The hive would take it over as it does any contributor's (the author's commits and sign-off are kept)."
		d.Blocker = "No live lane is working on this PR, and the hive does not adopt a PR at this stage on its own; a person decides."
	}
	if held {
		d.Blocker += " " + decisionHeldBlocker(it.Hold)
	}
	adoptOK, adoptWhy := !held, "Release the hold first"
	if it.Takeover != nil && it.Takeover.AdoptNowReason == takeoverAdoptNowDisabledWorkflowPath {
		adoptOK, adoptWhy = false, takeoverAdoptNowDisabledWorkflowPath
	}
	// One adopt offer per row, in every takeover state. The takeover's
	// decide:adopt-now is the one entry when its offer is live (adopt_now,
	// not yet spent); in every other state — no takeover payload, an offer
	// switched off by its disabled reason, or spent (forced_by) — the policy
	// decide:adopt is the one entry and the takeover's disabled duplicate is
	// skipped. Two identically worded options would post different payloads
	// ({"decision":"adopt"} waits for the sweep, the takeover's adds
	// force:true), indistinguishable once both read "Adopt now".
	takeoverLive := it.Takeover != nil && it.Takeover.AdoptNow && it.Takeover.ForcedBy == ""
	if !takeoverLive {
		d.Options = append(d.Options, decisionOption(decisionActionAdopt, decisionLabelAdoptNow, adoptOK, adoptWhy))
	}
	for _, o := range takeoverDecisionOptions(it.Takeover, held) {
		if o.Action == decisionActionAdoptNow && !takeoverLive {
			continue
		}
		d.Options = append(d.Options, o)
	}
	d.Options = append(d.Options, decisionHoldOption(held))
	return d
}

func decisionHoldOption(held bool) StageTrackerDecisionOption {
	if held {
		return StageTrackerDecisionOption{Action: decisionActionRelease, Label: "Release hold", Enabled: true}
	}
	return StageTrackerDecisionOption{Action: decisionActionHold, Label: "Hold", Enabled: true}
}

func decisionOption(action, label string, enabled bool, why string) StageTrackerDecisionOption {
	if enabled {
		why = ""
	}
	return StageTrackerDecisionOption{Action: action, Label: label, Enabled: enabled, ReasonIfDisabled: why}
}

// decisionChangesRequested reports whether the base reason says a swarm
// reviewer asked for changes — directly, or as the lane reason an adoption
// stalled on.
func decisionChangesRequested(base string) bool {
	lower := strings.ToLower(strings.TrimSpace(base))
	lower = strings.TrimPrefix(lower, stagelabels.LaneReasonAdoptionStalledPrefix)
	switch lower {
	case stageengineprstage.ContributorLaneReasonChangesRequested, stagelabels.LaneReasonChangesRequested,
		"reviewer-verdict:request_changes", "changes-requested", stageengineprstage.AutoMergeReasonHumanChangesRequested:
		return true
	}
	return false
}

// decisionLaneRule reports whether the base reason is a lane rule that
// never merges unattended whoever approves (fenced workflow files, removed
// tests, human-merge paths, no reviewer, refused merges, …).
func decisionLaneRule(base string) bool {
	lower := strings.ToLower(strings.TrimSpace(base))
	switch lower {
	case stageengineprstage.ContributorLaneReasonWorkflowPath, stageengineprstage.ContributorLaneReasonTestsRemoved,
		stageengineprstage.ContributorLaneReasonNoReviewer, stageengineprstage.ContributorLaneReasonReviewOff,
		stageengineprstage.ContributorLaneReasonReporterTrustHold,
		stageengineprstage.ContributorLaneReasonNoAppBotLogin, stageengineprstage.ContributorLaneReasonFilesEvidence,
		stageengineprstage.AutoMergeReasonHumanMergePath, stageengineprstage.AutoMergeReasonHumanMergePathEvidence,
		stageengineprstage.AutoMergeReasonIntentUnauthorized, stageengineprstage.AutoMergeReasonIntentEvidence,
		stageengineprstage.AutoMergeReasonMergeRefusedReview, stageengineprstage.AutoMergeReasonMergeRefusedMethod,
		stageengineprstage.AutoMergeReasonNoAppBotLogin, stageengineprstage.AutoMergeReasonHumanMergeRequired:
		return true
	}
	return false
}

// hiveSignedCommitsAre opens a sentence about commits on a PR whose sign-off
// is wrong or missing: "Commit 0f3aa21 is", "Commits 0f3aa21 and 9bc1d04
// are". Without SHAs (a record from before they were kept) it says "A commit
// on this PR is".
func hiveSignedCommitsAre(commits []string) string {
	const named = 3
	switch len(commits) {
	case 0:
		return "A commit on this PR is"
	case 1:
		return "Commit " + shortHead(commits[0]) + " is"
	}
	var names []string
	for _, sha := range commits[:min(len(commits), named)] {
		names = append(names, shortHead(sha))
	}
	last := names[len(names)-1]
	if more := len(commits) - len(names); more > 0 {
		last = strconv.Itoa(more) + " more"
	} else {
		names = names[:len(names)-1]
	}
	return "Commits " + strings.Join(names, ", ") + " and " + last + " are"
}

// decisionPlainReason renders a lane rule in plain words for the popover
// (the owner's bar: no reason slugs, no stage codes, no hive jargon).
func decisionPlainReason(base string) string {
	switch strings.ToLower(strings.TrimSpace(base)) {
	case stageengineprstage.ContributorLaneReasonWorkflowPath:
		// The fence holds more than CI definitions since #28724; name every
		// class so a golden-file-only PR is not told it edits workflow files.
		return "it edits " + stageengineprstage.FencedFileList
	case stageengineprstage.ContributorLaneReasonTestsRemoved:
		return "it removes tests"
	case stageengineprstage.ContributorLaneReasonNoReviewer:
		return "no reviewer is configured for this repo"
	case stageengineprstage.ContributorLaneReasonReviewOff:
		return "it is waiting for a review that is switched off (it needs a reviewer verdict and this hive dispatches no reviewer); to fix, " + reviewOffConfigFix
	case stageengineprstage.ContributorLaneReasonReporterTrustHold:
		return "the hive held it for the trust level of the linked issue's reporter"
	case stageengineprstage.ContributorLaneReasonNoAppBotLogin, stageengineprstage.AutoMergeReasonNoAppBotLogin:
		return "the hive's GitHub App login is not known"
	case stageengineprstage.ContributorLaneReasonFilesEvidence:
		return "the hive could not read its changed files"
	case stageengineprstage.AutoMergeReasonHumanMergePath, stageengineprstage.AutoMergeReasonHumanMergePathEvidence:
		return "it touches files a person must merge"
	case stageengineprstage.AutoMergeReasonHumanMergeRequired:
		return "it has a breaking-change title or the needs-owner-merge label (a breaking change or a human-merge path), so the owner merges it"
	case stageengineprstage.AutoMergeReasonIntentUnauthorized, stageengineprstage.AutoMergeReasonIntentEvidence:
		return "the hive could not confirm the author's merge intent"
	case stageengineprstage.AutoMergeReasonMergeRefusedReview:
		return "GitHub requires a review the hive cannot give"
	case stageengineprstage.AutoMergeReasonMergeRefusedMethod:
		return "GitHub refused the hive's merge method"
	case stageengineprstage.ContributorLaneReasonNoLinkedIssue:
		return "it links no issue, so the hive cannot tell which claim it fulfils and does not trust its author yet"
	}
	// The shared decision glossary (pkg/delegatedecision) covers the
	// reasons the lane shares with the delegate — changes requested,
	// sentinel, conflicts, red CI, DCO — in the same words the toast and
	// the PR comment use (hivecommons/hive#14822).
	if e, ok := delegatedecision.Explain(base); ok && e.Kind == delegatedecision.GlossaryReason {
		return e.Plain
	}
	if text := humanizeStageReason(base); text != "" {
		return text
	}
	return decisionPlainReasonFallback
}

// decisionPlainReasonFallback is what decisionPlainReason says of a lane
// reason it has no words for.
const decisionPlainReasonFallback = "the hive parked it"
