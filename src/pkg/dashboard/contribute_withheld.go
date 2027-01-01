package dashboard

import (
	"fmt"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/convergence"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/worksource"
)

// withheldScope selects WHICH refusals a snapshot retains. One sweep always
// computes the same decisions; the scope decides how much of the explanation
// survives into the snapshot, so the two surfaces cannot drift apart by
// running different ladders.
//
//   - withheldNone: collect nothing. The default for every caller that only
//     wants the rendered queue, and the reason diagnostics cost nothing there.
//   - withheldConvergence: the #4246 shadow surface, unchanged — dependency
//     judgments only, open-PR claims deliberately excluded.
//   - withheldAll: the #6902 operator surface — every gate on the ladder.
type withheldScope int

const (
	withheldNone withheldScope = iota
	withheldConvergence
	withheldAll
)

// collects reports whether this scope retains anything at all.
func (s withheldScope) collects() bool { return s != withheldNone }

// Stable reason codes for the gates that had no reason type at all. The four
// structured reasons (open_pr_claim, workflow_blocked, dependency_blocked,
// dependency_unknown) keep their existing constants in contribute_admission.go
// and are reused verbatim, so one vocabulary covers the whole ladder.
const (
	// withheldReasonDisabledRepo: the repository is switched off for
	// contribution in hub config, so none of its issues are offered.
	withheldReasonDisabledRepo = "disabled_repo"
	// withheldReasonRepoUnmintable: a recorded repository-scoped token mint
	// failure excludes the repository until its cooldown expires.
	withheldReasonRepoUnmintable = taskUnavailableRepoUnmintable
	// withheldReasonTracker: a tracker/umbrella issue is coordination-only; its
	// children carry the work and are queued independently.
	withheldReasonTracker = "tracker"
	// withheldReasonUmbrella: an umbrella, epic or decomposed parent by the
	// hub.contribute_umbrella rules (label, marker, title prefix, task list,
	// sub-issues). Coordination work for the owner and the hive, never offered
	// to a contributor (hivecommons/hive#19078).
	withheldReasonUmbrella = "umbrella"
	// withheldReasonHumanOnly: waiting on something only a person can do
	// (`needs-human`, `human-only`, the human-only body marker).
	withheldReasonHumanOnly = "human_only"
	// withheldReasonCooldown: the issue completed recently and is inside its
	// post-completion cooldown window.
	withheldReasonCooldown = "cooldown"
	// withheldReasonNoWorkNeeded: a live no_work_needed verdict says there is
	// nothing to do on this issue until it changes again.
	withheldReasonNoWorkNeeded = "no_work_needed"
	// withheldReasonFailureCooldown: the issue failed recently and is inside its
	// failure cooldown (or the longer quarantine window).
	withheldReasonFailureCooldown = "failure_cooldown"
	// withheldReasonInFlight: a contributor is working the issue right now.
	withheldReasonInFlight = "in_flight"
	// withheldReasonHumanClaim: a person holds the issue by a claim in the
	// ledger: the dashboard, `hivectl claim`, or a forge signal the claim
	// gate recorded (an assignment, a `/claim` comment, a hand-applied
	// hive/claimed-by-human). Every agent lane stays off it, including an
	// agent session that runs under the person's own login
	// (hivecommons/hive#25982). It was reported as in_flight, which read as
	// "an agent is working it" and hid that the hold is a person's to
	// release.
	withheldReasonHumanClaim = "human_claim"
	// withheldReasonOwnerWorking: an author-owned rework item whose owner has
	// its own live clanker on it. The shared lane withholds it rather than
	// dropping it silently, so the board keeps saying who is working it
	// (measured live, 2026-12-21). The value stays in the snake_case wire
	// vocabulary the other reason codes use.
	withheldReasonOwnerWorking = "owner_working"
	// withheldReasonNoProgress: a pull request on a fixing lane whose current
	// head already had its share of clanker turns and none of them pushed, or
	// whose branch a worker reported it cannot push to
	// (clanker_lane_no_progress.go, hivecommons/hive#25999). The head is not
	// offered again until it moves.
	withheldReasonNoProgress = "no_progress"
	// withheldReasonContributorFilter: the hub's title / author / label
	// contributor filters rejected the candidate.
	withheldReasonContributorFilter = "contributor_filter"
	// withheldReasonAssignedToOther: the issue is assigned to someone else and
	// the skip-assigned toggle is on.
	withheldReasonAssignedToOther = "assigned_to_other"
	// withheldReasonClosePermission: the issue's terminal action is closing,
	// but this contributor has no verified issue-close permission on the
	// repository. It waits for a close-capable worker instead of returning to
	// the ordinary contributor pool.
	withheldReasonClosePermission = "close_permission"
	// withheldReasonLiveGate: the live assign gate refused this issue on a
	// recent forge read (a hold, a lost triage label, a closed issue, a skip
	// label added since the snapshot, or a failed read) and the remembered
	// refusal is still in force, so selection skips it without another read.
	// The value is the filtered-map key the gate already counted under.
	withheldReasonLiveGate = filterLiveGate
	// withheldReasonReviewSettled: the review swarm already recorded an
	// aggregate verdict for this exact head, so no reviewer can legitimately
	// claim it again (hivecommons/hive#25740's sibling on the reviewer lane).
	// The reviewer lane withholds it instead of counting it as demand; the
	// head re-enters only when ReviewIncomplete is true (a partially collected
	// aggregate still owes perspectives) or its head moves.
	withheldReasonReviewSettled = "review_settled"
	// The reviewer lane's other withholds (reviewerLaneAdmission,
	// hivecommons/hive#25950). Each names a head a reviewer could review in
	// full and never be credited for, so the lane neither offers nor counts
	// it.
	//
	// withheldReasonReviewStage: the stage engine has the PR in a stage that
	// does not wait on a reviewer (070 fixing, 071 needs-author, 072
	// returned-to-contributor, 085 needs-decision). It re-enters when the
	// engine moves it back to a review stage.
	withheldReasonReviewStage = "review_stage"
	// withheldReasonReviewRedCI: a gating check on the head failed, which the
	// verdict route refuses as red_ci. It re-enters at the next green head.
	withheldReasonReviewRedCI = "review_red_ci"
	// withheldReasonReviewChecksRunning: the head's checks have not finished
	// and review.spare_ci_pending does not allow a review before they do
	// (hivecommons/hive#27819). It re-enters when they pass.
	withheldReasonReviewChecksRunning = "review_checks_running"
	// withheldReasonReviewHeadMoved is not a listing reason: a renewal
	// answers it when a new commit replaced the head the claim was taken at.
	withheldReasonReviewHeadMoved = "review_head_moved"
	// withheldReasonReviewOwnPR: the caller authored the PR and is not a hive
	// owner, which the verdict route refuses as author_self_review. Withheld
	// from that caller only.
	withheldReasonReviewOwnPR = "review_own_pr"
	// withheldReasonReviewNotGranted: the caller's review.external_verdicts
	// grant does not cover the PR's repository, which the verdict route
	// refuses as unauthorized. Withheld from that caller only.
	withheldReasonReviewNotGranted = "review_not_granted"
	// The fix lanes' nothing-to-push withholds (clanker_lane_no_work.go,
	// hivecommons/hive#25979). Each names a pull request head a fixer already
	// took and found nothing to push on; the lane neither offers nor hides it
	// until the head moves.
	//
	// withheldReasonPRSuperseded: a fixer reported the head as superseded by
	// a merged pull request. The hive verified the report and either asked
	// the owner or left the pull request to whoever holds it (a verified
	// report on the hive's own pull request closes it, and it leaves the
	// lane).
	withheldReasonPRSuperseded = "pr_superseded"
	// withheldReasonPRNoWorkNeeded: a fixer reported that the pull request
	// needs no change at this head.
	withheldReasonPRNoWorkNeeded = "pr_no_work_needed"
	// withheldReasonAuthorDirection: a fix-queue row that carries the
	// author's recorded direction (contribute_author_direction.go). The
	// relay dispatch path refuses it to every login but the author's own
	// (takeableFixes), so the lane withholds it from workers the same way;
	// the author's own claim still lands (claimInFixQueueLane).
	withheldReasonAuthorDirection = "author_direction"

	// The four standing-label refusals below were the silent half of the
	// 2026-12-21 "board says actionable, lane says nothing" disagreement: an
	// actionable issue wearing one of these labels is not work a contributor
	// may take, but the lane's role-band matcher dropped it before the
	// admission ladder ran, so it appeared in neither `items` nor `withheld`.
	// They are named codes rather than one generic bucket so the operator (and
	// the dashboard) can read the actual reason on the row.
	//
	// withheldReasonRoleMismatch: the issue is actionable but outside the asking
	// role's band. The value is the filtered-map key the dispatcher counts the
	// same refusal under.
	withheldReasonRoleMismatch = filterRoleMismatch
	// withheldReasonBlocked: the issue wears the `blocked` workflow label.
	withheldReasonBlocked = "blocked"
	// withheldReasonNeedsHuman: the issue waits on a person (`needs-human`).
	withheldReasonNeedsHuman = "needs_human"
	// withheldReasonMetaTracker: the issue is a standing tracker
	// (`meta-tracker`); its children carry the work.
	withheldReasonMetaTracker = "meta_tracker"
	// withheldReasonPartiallyAddressed: merged pull requests did part of the
	// issue and a person has to say what is left, or close it
	// (partialRemainderRefusal).
	withheldReasonPartiallyAddressed = "partially_addressed"
	// withheldReasonSettledAfterPush: the item was released after a push and
	// its head has not moved, so CI/review own it until the settle window
	// lapses. It is named rather than dropped so the lane stays exhaustive.
	withheldReasonSettledAfterPush = "settled_after_push"
	// The four accounting codes below never describe a real refusal. They
	// exist so a raw actionable row that cannot become an item still lands in
	// `withheld` instead of vanishing: the lane is exhaustive over the board's
	// actionable set by construction.
	//
	// withheldReasonClosedRow: the board counted a row whose state is closed.
	withheldReasonClosedRow = "closed_row"
	// withheldReasonUnreadableRow: the row could not be decoded or carries no
	// usable identity.
	withheldReasonUnreadableRow = "unreadable_row"
	// withheldReasonDuplicateRow: the same item was enumerated twice.
	withheldReasonDuplicateRow = "duplicate_row"
	// withheldReasonUnclassified: the ladder neither offered nor refused the
	// candidate (an undecodable shape a future gate introduced). Counted, not
	// dropped, so the totals still add up.
	withheldReasonUnclassified = "unclassified"
)

// withheldReasonLabels renders each code as the one-line English an operator
// reads in the Withheld section. Kept beside the constants so a new reason
// cannot ship without its prose, and exported through the API so the UI never
// has to carry a second copy of this vocabulary (the #6902 "one admission path"
// rule applies to the WORDS as much as to the decisions). The role-work lane's
// own reasons come from laneWithheldReasons.
var withheldReasonLabels = withLaneReasons(map[string]string{
	contributorAdmissionReasonOpenPRClaim:       "An open pull request already claims this issue",
	contributorAdmissionReasonOpenPRLinked:      "An open pull request already links this issue (claim skipped)",
	contributorAdmissionReasonIssueClaim:        "Someone has claimed this issue; the claim expires on its own",
	contributorAdmissionReasonMergedClaimStale:  "Fixed by a merged pull request; the issue is still open — close it or say what remains",
	contributorAdmissionReasonMergedPRClaim:     "Fixed by a merged pull request; waiting for the issue to be closed",
	contributorAdmissionReasonClosesOnNextRun:   "Waiting for the repository's workflow, which closes it after its next passing run",
	contributorAdmissionReasonIssueChurn:        "Too many pull requests on one issue — needs maintainer triage",
	contributorAdmissionReasonWorkflowBlocked:   "Workflow label: blocked",
	contributorAdmissionReasonLabelSkipped:      "Contribute skip label",
	contributorAdmissionReasonDependencyBlocked: "A dependency is still open",
	contributorAdmissionReasonDependencyUnknown: "A dependency could not be resolved",
	contributorAdmissionReasonOwnerGrace:        "Filed by an owner or maintainer moments ago; they claim first",
	contributorAdmissionReasonCoveringPRStalled: "The open pull request covering this issue has stalled — close it or take it over; the owner decides",
	contributorAdmissionReasonHeld:              "On hold: a maintainer put a hold label on this issue",
	contributorAdmissionReasonAwaitingTriage:    "Waiting for maintainer triage (reporter trust)",
	withheldReasonDisabledRepo:                  "Repository is disabled for contribution",
	filterUnsupportedForge:                      "Repository forge is not supported for contributor work",
	withheldReasonRepoUnmintable:                "Repository excluded after a GitHub App token mint failure",
	withheldReasonTracker:                       "Tracker / umbrella issue",
	withheldReasonUmbrella:                      "Umbrella issue: the owner and the hive coordinate it, its children carry the work",
	withheldReasonHumanOnly:                     "Owner-only: needs a person, not a contributor",
	withheldReasonCooldown:                      "Completion cooldown",
	withheldReasonNoWorkNeeded:                  "Previous no_work_needed verdict",
	completionVerdictNeedsDecision:              "Waiting on a maintainer decision",
	withheldReasonFailureCooldown:               "Failure cooldown",
	withheldReasonInFlight:                      "Already in flight",
	withheldReasonHumanClaim:                    "Claimed by a person: agents stay off it until the claim is released or expires",
	withheldReasonOwnerWorking:                  "The owner's live clanker is working it",
	withheldReasonNoProgress:                    "Clanker turns ended on this head without a push; waiting for a new head or a person",
	withheldReasonContributorFilter:             "Rejected by a contributor filter",
	withheldReasonAssignedToOther:               "Assigned to another contributor",
	withheldReasonClosePermission:               "Waiting for a worker with verified permission to close issues in this repository",
	withheldReasonLiveGate:                      "Live check refused this issue moments ago",
	filterOperatorHold:                          "On hold: an operator parked it with #queue-hold, and lifting the hold is a person's decision",
	withheldReasonReviewSettled:                 "Already reviewed: an aggregate verdict for this head is recorded, so no reviewer can claim it again",
	withheldReasonReviewStage:                   "Not in a review stage: the pull request is being fixed, was returned to its author or is parked on a decision, so it does not wait on a reviewer",
	withheldReasonReviewRedCI:                   "A required check failed on this head: a verdict on it would be refused (red_ci), so review waits for a green head",
	withheldReasonReviewChecksRunning:           "The head's checks are still running: review starts when they pass (review.spare_ci_pending)",
	withheldReasonReviewHeadMoved:               "A new commit replaced the head under review: the pull request returns to the review lane when the new head's checks pass",
	withheldReasonReviewOwnPR:                   "The reviewer authored this pull request: a verdict on its own work would be refused (author_self_review)",
	withheldReasonReviewNotGranted:              "The reviewer's grant does not cover this repository: a verdict on it would be refused (review.external_verdicts). Add the repository to the grant's repos, or set repos to [\"@managed\"] so the grant follows every repository this hive manages",
	fixingWithheldSharedCI:                      "Fixing: the red is an open shared-CI incident, which no push to this pull request can repair",
	fixingWithheldBaseRed:                       "Fixing: the base branch's own CI is red, which no push to this pull request can repair",
	fixingWithheldInfraGate:                     "Fixing: the red is external CI or a fork-guard check, which a maintainer answers, not a fixer",
	fixingWithheldCINotReady:                    "Fixing: the head's checks are still running or could not be read, so there is nothing to fix yet",
	fixingWithheldForkUnpushable:                "Fixing: the head is on a fork without maintainer edits, so the hive cannot push a fix",
	fixingWithheldAuthorEngaged:                 "Fixing: the author is a person who is working this pull request, so the lane does not race them",
	fixingWithheldHumanAuthor:                   "Fixing: a person opened this pull request; the hive pushes to it only after an operator adopts it",
	fixingWithheldBotAuthor:                     "Fixing: a foreign bot opened this pull request and its next run replaces it",
	fixingWithheldHeld:                          "Fixing: on hold, and lifting a hold is a person's decision",
	fixingWithheldTaken:                         "Fixing: somebody holds the fix right now (a hive fix kick, a live worker, the rebase loop, or a pushed head awaiting CI and re-review)",
	fixingWithheldNoFixableSignal:               "Fixing: the pull request is parked on a reason that names no red a fixer can act on",
	withheldReasonPRSuperseded:                  "A fixer reported this head as superseded by a merged pull request: the hive checked the report and the close is the owner's decision, so no other fixer is offered it until the head moves",
	withheldReasonPRNoWorkNeeded:                "A fixer found nothing to change at this head, so no other fixer is offered it until the head moves",
	withheldReasonAuthorDirection:               "The author's recorded direction waits for the author's own relay or worker, so it is not offered to anyone else's",
	withheldReasonMergeTrainWaits:               "Waiting member of a merge train; rebased when it reaches the front",
	withheldReasonAdjudicated:                   "An adjudicator already ruled on this head, so no other adjudicator is offered it until the head changes or the hive escalates it afresh",
	withheldReasonInPodAdjudicator:              "The hive's own adjudicator was handed this item on its last kick; it is offered to a farm adjudicator if it is not ruled on within the hold window",
	withheldReasonRecommended:                   "The adjudicator already recorded its recommendation for this revision, so the item is not offered again until it changes",
	withheldReasonChecksRunning:                 "Checks are still running on this version; the item is offered once they finish",
	withheldReasonReviewRunning:                 "The review of this version is still running; the item is offered once it settles",
	withheldReasonNoAnswer:                      "Two turns on this version ended without a recommendation; the item is offered again when it changes or after a few hours",
}, func(r laneWithheldReason) string { return r.label })

// withheldReasonLabel returns the operator-facing prose for a reason code,
// falling back to the raw code so an unlabelled future reason still renders as
// something rather than as an empty line.
func withheldReasonLabel(reason string) string {
	if label, ok := withheldReasonLabels[reason]; ok {
		return label
	}
	return reason
}

// withheldReasonTags is the short plain-words tag for each reason code, shown
// on the Held back rows of the Operations lifecycle card. withheldReasonLabels
// above is the full sentence (the row's hover text); a tag is the few words an
// operator can scan down a column. Every code in withheldReasonLabels has one
// (TestWithheldReasonTag_EveryReasonHasATag), plus the convergence reasons a
// dependency refusal carries verbatim in its Reason field.
//
// label_skipped and workflow_blocked are named by the label itself instead
// (withheldLabelTag); the entries here are their fallback for a row that did
// not record which label matched.
var withheldReasonTags = withLaneReasons(map[string]string{
	contributorAdmissionReasonOpenPRClaim:       "Open PR covers it",
	contributorAdmissionReasonOpenPRLinked:      "Open PR covers it",
	contributorAdmissionReasonIssueClaim:        "Claimed by someone",
	contributorAdmissionReasonMergedClaimStale:  "Fixed, still open",
	contributorAdmissionReasonMergedPRClaim:     "Merged PR covers it",
	contributorAdmissionReasonClosesOnNextRun:   "Workflow closes it",
	contributorAdmissionReasonIssueChurn:        "Several PRs merged",
	contributorAdmissionReasonWorkflowBlocked:   "Blocked",
	contributorAdmissionReasonLabelSkipped:      "Skip label",
	contributorAdmissionReasonDependencyBlocked: "Waiting on another issue",
	contributorAdmissionReasonDependencyUnknown: "Dependency unclear",
	contributorAdmissionReasonOwnerGrace:        "Owner's first pick",
	contributorAdmissionReasonCoveringPRStalled: "Stalled PR covers it",
	contributorAdmissionReasonHeld:              "On hold",
	contributorAdmissionReasonAwaitingTriage:    "Awaiting triage",
	filterUnsupportedForge:                      "Forge not supported",
	withheldReasonDisabledRepo:                  "Repo switched off",
	withheldReasonRepoUnmintable:                "Repo access failed",
	withheldReasonTracker:                       "Epic or tracker",
	withheldReasonUmbrella:                      "Umbrella issue",
	withheldReasonHumanOnly:                     "Owner only",
	withheldReasonCooldown:                      "Worked recently",
	withheldReasonNoWorkNeeded:                  "Nothing to do",
	completionVerdictNeedsDecision:              "Needs a decision",
	withheldReasonFailureCooldown:               "Failed recently",
	withheldReasonInFlight:                      "Agent working",
	withheldReasonHumanClaim:                    "Person claimed it",
	withheldReasonOwnerWorking:                  "Owner's clanker working",
	withheldReasonNoProgress:                    "No progress on this head",
	withheldReasonContributorFilter:             "Filtered out",
	withheldReasonAssignedToOther:               "Assigned to someone",
	withheldReasonClosePermission:               "Needs close-capable worker",
	withheldReasonLiveGate:                      "Live check refused",
	filterOperatorHold:                          "On hold",
	withheldReasonReviewSettled:                 "Reviewed",
	withheldReasonReviewStage:                   "Not in review",
	withheldReasonReviewRedCI:                   "Checks failing",
	withheldReasonReviewChecksRunning:           "Checks running",
	withheldReasonReviewHeadMoved:               "New commit",
	withheldReasonReviewOwnPR:                   "Reviewer's own PR",
	withheldReasonReviewNotGranted:              "Repo not granted",
	fixingWithheldSharedCI:                      "Shared CI incident",
	fixingWithheldBaseRed:                       "Base branch red",
	fixingWithheldInfraGate:                     "Maintainer's gate",
	fixingWithheldCINotReady:                    "Checks not ready",
	fixingWithheldForkUnpushable:                "Fork not pushable",
	fixingWithheldAuthorEngaged:                 "Author working",
	fixingWithheldHumanAuthor:                   "Human-authored",
	fixingWithheldBotAuthor:                     "Bot's own PR",
	fixingWithheldHeld:                          "On hold",
	fixingWithheldTaken:                         "Fix in hand",
	fixingWithheldNoFixableSignal:               "Nothing to fix yet",
	withheldReasonPRSuperseded:                  "Reported superseded",
	withheldReasonPRNoWorkNeeded:                "Nothing to push",
	withheldReasonAuthorDirection:               "Author's own direction",
	withheldReasonMergeTrainWaits:               "Merge train, not the front",
	withheldReasonAdjudicated:                   "Already adjudicated",
	withheldReasonInPodAdjudicator:              "In-pod adjudicator has it",
	withheldReasonRecommended:                   "Already recommended",
	withheldReasonChecksRunning:                 "Checks running",
	withheldReasonReviewRunning:                 "Review running",
	withheldReasonNoAnswer:                      "Turns spent",
	// A dependency refusal's row carries the convergence Decision's own reason
	// (withheldItemFromDecision), not dependency_blocked / dependency_unknown.
	convergence.ReasonWaitingForDependency: "Waiting on another issue",
	convergence.ReasonDependencyUnknown:    "Dependency unclear",
	convergence.ReasonObserverUnavailable:  "Dependency unclear",
}, func(r laneWithheldReason) string { return r.tag })

// withheldOtherTagPrefix starts the tag for a reason code this vocabulary does
// not know ("Other: <code>"), so a future gate still renders a tag that can be
// looked up rather than a blank.
const withheldOtherTagPrefix = "Other: "

// withheldUnrecordedTag is the tag for a row with no reason code at all (for
// example an integration-orchestration refusal, whose withheld row has always
// carried an empty reason and detail).
const withheldUnrecordedTag = "Reason not recorded"

// withheldReasonTag returns the short tag for one withheld row. Label refusals
// name the label; a dependency reason the map does not list (a degraded
// observer's own code) falls back on the Ready condition the evaluator set; any
// other unknown code is shown as "Other: <code>", and a row with no code as
// withheldUnrecordedTag. Never empty.
func withheldReasonTag(item AdmissionWithheldItem, hub config.HubConfig) string {
	reason := item.Reason
	switch reason {
	case contributorAdmissionReasonLabelSkipped, contributorAdmissionReasonWorkflowBlocked:
		if tag := withheldLabelTag(item.SkippedLabel, hub); tag != "" {
			return tag
		}
	}
	if tag, ok := withheldReasonTags[reason]; ok {
		return tag
	}
	switch item.Ready {
	case string(convergence.ConditionFalse):
		return withheldReasonTags[convergence.ReasonWaitingForDependency]
	case string(convergence.ConditionUnknown):
		return withheldReasonTags[convergence.ReasonDependencyUnknown]
	}
	if reason == "" {
		return withheldUnrecordedTag
	}
	return withheldOtherTagPrefix + reason
}

// withheldLabelNote is extra hover text for a skip label whose effect is not
// obvious from its name, or "" for every other label. needs-triage holds back
// only an outside author's issue (MatchContributeSkipLabelFor passes over it
// for a trusted author), so the same label also appears on offered issues.
func withheldLabelNote(label string) string {
	if strings.EqualFold(strings.TrimSpace(label), config.DefaultReporterTrustAwaitingLabel) {
		return "This label holds back only issues from outside authors; issues from trusted authors are offered with it."
	}
	return ""
}

// withheldLabelTag names the skip label that withheld an issue in plain words:
// the default skip labels (and this hive's already-done and needs-decision
// labels, whatever they are configured to) get a phrase, any other label is
// shown as itself. "" when no label was recorded.
func withheldLabelTag(label string, hub config.HubConfig) string {
	label = strings.TrimSpace(label)
	if label == "" {
		return ""
	}
	switch lower := strings.ToLower(label); {
	case lower == config.DefaultReporterTrustAwaitingLabel:
		return "Needs triage"
	case lower == strings.ToLower(hub.ContributeAlreadyDoneLabelOrDefault()),
		lower == config.DefaultContributeAlreadyDoneLabel:
		return "Marked already done"
	case lower == strings.ToLower(hub.ContributeNeedsDecisionLabelOrDefault()),
		lower == config.DefaultNeedsDecisionLabel,
		lower == config.LegacyNeedsDecisionLabel:
		return "Needs a decision"
	case lower == blockedWorkflowLabel:
		return "Blocked"
	case lower == "epic", lower == "tracking", lower == "tracker":
		return "Epic or tracker"
	case lower == "discussion":
		return "Discussion"
	case lower == "question":
		return "Question"
	}
	return "Label: " + label
}

// isConvergenceWithheldReason reports whether a reason belongs to the #4246
// convergence diagnostics surface. That surface predates this file and has a
// pinned contract — open-PR claims are deliberately NOT convergence diagnostics
// (TestAdmissionDiagnostics_OpenPRClaimIsNotAConvergenceDiagnostic) — so the
// shadow-mode payload is filtered back down to exactly its historical
// membership rather than inheriting the broader vocabulary above.
func isConvergenceWithheldReason(reason string) bool {
	if _, ok := laneWithheldReasons[reason]; ok {
		return false
	}
	switch reason {
	case contributorAdmissionReasonOpenPRClaim,
		contributorAdmissionReasonOpenPRLinked,
		contributorAdmissionReasonIssueClaim,
		contributorAdmissionReasonMergedClaimStale,
		contributorAdmissionReasonMergedPRClaim,
		contributorAdmissionReasonClosesOnNextRun,
		contributorAdmissionReasonIssueChurn,
		contributorAdmissionReasonOwnerGrace,
		contributorAdmissionReasonCoveringPRStalled,
		withheldReasonDisabledRepo,
		filterUnsupportedForge,
		withheldReasonRepoUnmintable,
		withheldReasonTracker,
		withheldReasonUmbrella,
		withheldReasonHumanOnly,
		withheldReasonCooldown,
		withheldReasonNoWorkNeeded,
		completionVerdictNeedsDecision,
		withheldReasonFailureCooldown,
		withheldReasonInFlight,
		withheldReasonHumanClaim,
		withheldReasonContributorFilter,
		withheldReasonAssignedToOther,
		withheldReasonLiveGate,
		filterOperatorHold:
		return false
	}
	// What remains is the convergence vocabulary: dependency_blocked,
	// dependency_unknown, and the degraded-observation reasons the evaluator
	// mints itself. Matching by exclusion rather than by list is deliberate —
	// convergence owns its own reason strings and may add to them, and a new
	// convergence reason belongs on the convergence surface by default.
	return true
}

// withheldCandidate is the issue-level context the ladder already has in hand
// at every gate, so recording a refusal costs one struct literal rather than a
// re-read of the issue map.
type withheldCandidate struct {
	repoFull string
	ref      worksource.Ref
	title    string
	url      string
}

// newWithheldItem builds the common shell of a withheld row. Reason-specific
// evidence is attached by the caller, which is the only place that holds it.
func newWithheldItem(c withheldCandidate, reason string) AdmissionWithheldItem {
	return AdmissionWithheldItem{
		Repo:   c.repoFull,
		Number: c.ref.Number,
		Key:    c.ref.Key(),
		Title:  c.title,
		URL:    c.url,
		Reason: reason,
		Detail: withheldReasonLabel(reason),
	}
}

// withheldCollector accumulates refusals during one sweep under the same bound
// the rendered queue uses, so a pathological population can never blow out the
// payload. It is deliberately a value-semantics helper on the snapshot rather
// than a second pass: every Add call sits inside the ladder's own `continue`.
type withheldCollector struct {
	scope withheldScope
	limit int
	items []AdmissionWithheldItem
}

func newWithheldCollector(scope withheldScope, limit int) *withheldCollector {
	c := &withheldCollector{scope: scope, limit: limit}
	if scope.collects() {
		c.items = []AdmissionWithheldItem{}
	}
	return c
}

// accepts reports whether this scope retains a row with the given reason. The
// membership test lives here, at the collector, so every gate on the ladder can
// call add unconditionally — a gate never has to know which surface is asking,
// which is what stops a future reason from being wired into one surface and
// forgotten on the other.
func (c *withheldCollector) accepts(reason string) bool {
	switch c.scope {
	case withheldAll:
		return true
	case withheldConvergence:
		return isConvergenceWithheldReason(reason)
	default:
		return false
	}
}

// add records one refusal. Out-of-scope and over-limit are both silent no-ops:
// the collector never affects the ladder's control flow, so a caller can always
// write `collector.add(...)` immediately before its existing `continue`.
//
// The cap is applied AFTER the scope test, so each surface is bounded by the
// rows it actually keeps — a convergence snapshot cannot have its limit spent
// on rows it was never going to emit.
func (c *withheldCollector) add(item AdmissionWithheldItem) {
	if c == nil || !c.accepts(item.Reason) || len(c.items) >= c.limit {
		return
	}
	c.items = append(c.items, item)
}

// withheldCandidateFrom lifts the public metadata a withheld row carries out of
// the decoded issue map. Title and URL only: nothing here reaches for prompts,
// tokens, or contributor execution data, and the ladder holds none of that
// anyway.
func withheldCandidateFrom(repoFull string, ref worksource.Ref, issue map[string]any) withheldCandidate {
	title, _ := issue["title"].(string)
	url, _ := issue["url"].(string)
	return withheldCandidate{repoFull: repoFull, ref: ref, title: title, url: url}
}

func withheldNoWorkVerdictItem(c withheldCandidate, rec noWorkVerdictRecord) AdmissionWithheldItem {
	item := newWithheldItem(c, withheldReasonNoWorkNeeded)
	if rec.NeedsDecision {
		item.Reason = completionVerdictNeedsDecision
		item.Detail = "Waiting on a maintainer decision"
		if rec.OwnerAction {
			item.Detail = "Waiting on a one-shot owner action (re-nudged on a cadence)"
		}
		if rec.Reason != "" {
			item.Detail = fmt.Sprintf("%s: %s", item.Detail, rec.Reason)
		}
		return item
	}
	if rec.AwaitsNextRun {
		item.Reason = contributorAdmissionReasonClosesOnNextRun
		item.Detail = "Waiting for the next green run to confirm the fix"
		if rec.Reason != "" {
			item.Detail = fmt.Sprintf("%s: %s", item.Detail, rec.Reason)
		}
		return item
	}
	if rec.Blocked {
		item.Detail = "Previous blocked verdict"
		if rec.Reason != "" {
			item.Detail = fmt.Sprintf("Previous blocked verdict: %s", rec.Reason)
		}
	}
	return item
}

// withheldCooldownItem records a cooldown refusal with the moment it lapses, so
// the operator can tell "comes back in two minutes" from "comes back tomorrow"
// rather than only that it is gated.
func withheldCooldownItem(c withheldCandidate, reason string, until time.Time) AdmissionWithheldItem {
	item := newWithheldItem(c, reason)
	if !until.IsZero() {
		item.CooldownUntil = until.UTC().Format(time.RFC3339)
		item.Detail = fmt.Sprintf("%s until %s", withheldReasonLabel(reason), until.UTC().Format("15:04 MST"))
	}
	return item
}

// withheldFilterItem records which contributor filter rejected the candidate,
// because "rejected by a filter" with three configured is not an answer an
// operator can act on.
func withheldFilterItem(c withheldCandidate, decision config.ContributeFilterDecision) AdmissionWithheldItem {
	item := newWithheldItem(c, withheldReasonContributorFilter)
	item.Filter = decision.Filter
	item.FilterScope = decision.Scope
	item.FilterMode = decision.Mode
	item.FilterMatch = decision.Match
	if decision.Scope == "repo" {
		item.Detail = fmt.Sprintf("Repo filter %s %q %s for %s", decision.Filter, decision.Match, filterModeVerb(decision.Mode), decision.Repo)
		return item
	}
	item.Detail = fmt.Sprintf("Rejected by the contributor %s filter", decision.Filter)
	return item
}

func filterModeVerb(mode string) string {
	if config.NormalizeFilterMode(mode) == config.FilterModeAllow {
		return "required"
	}
	return "denied"
}

// withheldAssignedItem records the skip-assigned refusal and names the logins
// the gate saw.
func withheldAssignedItem(c withheldCandidate, assignees []string) AdmissionWithheldItem {
	item := newWithheldItem(c, withheldReasonAssignedToOther)
	trimmed := make([]string, 0, len(assignees))
	for _, a := range assignees {
		if a = strings.TrimSpace(a); a != "" {
			trimmed = append(trimmed, a)
		}
	}
	if len(trimmed) > 0 {
		item.Assignees = trimmed
		item.Detail = fmt.Sprintf("Assigned to %s", strings.Join(trimmed, ", "))
	}
	return item
}

// withheldFromAdmissionDecision renders a refusal from evaluateContributorNeutral‐
// Admission. The convergence reasons keep the exact #4246 projection of the
// Decision the sweep computed; the two non-convergence reasons it can also
// return (open-PR claim, `blocked` workflow label) get their own evidence,
// which the convergence projection has no field for.
func withheldFromAdmissionDecision(c withheldCandidate, d contributorAdmissionDecision) AdmissionWithheldItem {
	switch d.reason {
	case contributorAdmissionReasonOpenPRClaim:
		item := newWithheldItem(c, d.reason)
		item.ClaimURL = d.claim.PRURL
		item.ClaimAuthor = d.claim.PRAuthor
		if d.claim.PRNumber > 0 {
			item.Detail = fmt.Sprintf("Existing pull request #%d", d.claim.PRNumber)
		}
		return item
	case contributorAdmissionReasonOpenPRLinked:
		item := newWithheldItem(c, d.reason)
		item.ClaimURL = d.openPR.PRURL
		item.ClaimAuthor = d.openPR.PRAuthor
		if d.openPR.PRNumber > 0 {
			item.Detail = fmt.Sprintf("Claim skipped: open pull request #%d already links this issue", d.openPR.PRNumber)
		}
		return item
	case contributorAdmissionReasonMergedClaimStale:
		item := newWithheldItem(c, d.reason)
		item.ClaimURL = d.claim.PRURL
		item.ClaimAuthor = d.claim.PRAuthor
		item.Detail = mergedClaimStaleDetail(d.claim, time.Now())
		return item
	case contributorAdmissionReasonMergedPRClaim:
		item := newWithheldItem(c, d.reason)
		item.ClaimURL = d.claim.PRURL
		item.ClaimAuthor = d.claim.PRAuthor
		item.Detail = mergedPRClaimDetail(d.claim, time.Now())
		return item
	case contributorAdmissionReasonClosesOnNextRun:
		item := newWithheldItem(c, d.reason)
		item.ClaimURL = d.claim.PRURL
		item.ClaimAuthor = d.claim.PRAuthor
		item.Detail = "Fixed by " + mergedClaimBy(d.claim) + "; its workflow closes it after the next run passes"
		if d.claim.PRURL == "" && !d.claim.MergedPR {
			// A maintainer's `/hive wait-for-run`, no merged fix (#22381).
			item.Detail = "A maintainer decided to leave it for its workflow, which closes it after the next run passes"
		}
		return item
	case contributorAdmissionReasonCoveringPRStalled:
		// The covering PR came from the ledger (claim) or the live link
		// guard (openPR); either way the row links it.
		item := newWithheldItem(c, d.reason)
		item.ClaimURL, item.ClaimAuthor = d.claim.PRURL, d.claim.PRAuthor
		if d.openPR.PRNumber > 0 {
			item.ClaimURL, item.ClaimAuthor = d.openPR.PRURL, d.openPR.PRAuthor
		}
		item.Detail = d.detail
		return item
	case contributorAdmissionReasonIssueClaim:
		// #8380: the evidence is the claimant and the expiry — the two facts
		// a reader needs to decide whether to wait or to coordinate.
		item := newWithheldItem(c, d.reason)
		item.ClaimedBy = d.issueClaim.Identity
		item.ClaimExpiresAt = formatRunTime(d.issueClaim.ExpiresAt)
		item.Detail = fmt.Sprintf("Claimed by %s until %s", d.issueClaim.Identity, item.ClaimExpiresAt)
		return item
	case contributorAdmissionReasonIssueChurn:
		item := newWithheldItem(c, d.reason)
		item.ChurnMerged = len(d.churn.Merged)
		item.ChurnClosed = len(d.churn.ClosedUnmerged)
		item.ChurnPRs = d.churn.PRNumbers()
		// The counts ARE the answer a maintainer is being asked for, so the
		// prose states them rather than restating the rule.
		item.Detail = d.churn.Reason()
		return item
	case contributorAdmissionReasonOwnerGrace:
		item := newWithheldItem(c, d.reason)
		item.Detail = d.detail
		return item
	case contributorAdmissionReasonHeld, contributorAdmissionReasonAwaitingTriage:
		return newWithheldItem(c, d.reason)
	case contributorAdmissionReasonWorkflowBlocked, contributorAdmissionReasonLabelSkipped:
		item := newWithheldItem(c, d.reason)
		if d.skippedLabel != "" {
			item.SkippedLabel = d.skippedLabel
			if d.reason == contributorAdmissionReasonWorkflowBlocked {
				item.Detail = fmt.Sprintf("Workflow label: %s", d.skippedLabel)
			} else {
				item.Detail = fmt.Sprintf("Skipped by contribute label: %s", d.skippedLabel)
			}
		}
		return item
	}
	return withheldItemFromDecision(c.repoFull, c.ref, c.title, c.url, d.convergence)
}

// mergedClaimStaleDetail is the #8003 question put to a maintainer: which PR
// fixed it, how long ago, and what the two possible answers are. The age is
// in whole days because the point is "days, not hours" — the hold has already
// outlasted every automatic bound.
func mergedClaimStaleDetail(claim ghpkg.IssueClaim, now time.Time) string {
	days := int(now.Sub(claim.SettledAt()).Hours() / 24)
	unit := "days"
	if days == 1 {
		unit = "day"
	}
	return fmt.Sprintf("Fixed by %s %d %s ago; the issue is still open — close it or say what remains", mergedClaimBy(claim), days, unit)
}

// mergedClaimBy names what a merged claim says fixed the issue, for the
// merged_pr_claim and merged_claim_stale details: the merged PR, or the
// verified no_work_needed verdict and the PR it cited.
func mergedClaimBy(claim ghpkg.IssueClaim) string {
	// "merged" is said only when the claim records a merge. Only a merged
	// or settled claim reaches these reasons, and a verdict citing an open
	// PR is not settled, but the prose must never assert a merge the ledger
	// lacks.
	pr := "PR"
	if claim.MergedPR {
		pr = "merged PR"
	}
	by := "a merged pull request"
	if claim.PRNumber > 0 {
		by = fmt.Sprintf("%s #%d", pr, claim.PRNumber)
	}
	if claim.Source == ghpkg.ClaimSourceVerdict {
		by = "a verified no_work_needed verdict"
		if claim.PRNumber > 0 {
			by = fmt.Sprintf("a verified no_work_needed verdict citing %s #%d", pr, claim.PRNumber)
		}
	}
	return by
}

// mergedPRClaimDetail is the merged_pr_claim sentence: what fixed the issue,
// how long ago it merged, and that the hold waits for the issue to close.
// The pull request is merged, so it never says "open" or "existing" the way
// the open_pr_claim detail does. A settled claim also says when a maintainer
// will be asked (merged_claim_stale); an unsettled one (an external author's
// merged PR) never reaches that reason, so it does not promise it.
func mergedPRClaimDetail(claim ghpkg.IssueClaim, now time.Time) string {
	detail := "Fixed by " + mergedClaimBy(claim)
	at := claim.MergedAt
	if at.IsZero() {
		at = claim.SettledAt()
	}
	if !at.IsZero() {
		switch days := int(now.Sub(at).Hours() / 24); {
		case days < 1:
			detail += " less than a day ago"
		case days == 1:
			detail += " 1 day ago"
		default:
			detail += fmt.Sprintf(" %d days ago", days)
		}
	}
	detail += "; waiting for the issue to be closed"
	if claim.Settled() {
		detail += fmt.Sprintf(". After %d days a maintainer is asked to close it or say what remains", int(ghpkg.SettledClaimStaleAfter.Hours()/24))
	}
	return detail
}

// rejectingContributorFilter reports WHICH of the three contributor filters
// rejects this candidate, or "" when all three pass. Short-circuit order and
// outcome are identical to the single boolean expression it replaces — the only
// thing it adds is the name of the filter that said no.
func rejectingContributorFilter(hub config.HubConfig, repo, title, author string, labels []string, authorTrusted bool) config.ContributeFilterDecision {
	return hub.EvaluateContributeFiltersFor(repo, title, author, labels, authorTrusted)
}

// simpleTurnsSpentDetail is what a withheld row says in the simple workflow in
// place of a failure cooldown: that workflow counts turns and has no cooldown,
// so there is no time to name (src/docs/simple-workflow.md).
const simpleTurnsSpentDetail = "Worker turns are spent: no worker is offered this until something changes or a person decides"
