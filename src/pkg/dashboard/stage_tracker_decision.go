package dashboard

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The "Needs human" popover (hivecommons/hive#14994, owner request
// 2026-10-28): hovering the
// *Needs human decision* pill or the needs-human chip must say WHAT the
// person is being asked to decide, who asked, and which of the row's
// actions advance it. The tracker payload carries that as
// `decision_needed` on every row parked on a person: the reviewer's
// actual question (the `decision_question` the verdict relay recorded in
// review-verdicts.json for the PR's current head — the same text the 085
// stage comment prints after "reviewer question:"), the blocking reason in
// plain words, and the applicable actions under the SAME ids the row
// context menu uses, so the popover's buttons and the menu share one code
// path in the SPA.

// StageTrackerDecision is the decision a person owes on a tracker row.
type StageTrackerDecision struct {
	// Question is what the person must decide, in the asker's own words
	// when the hive has them (the reviewer's decision question), else a
	// sentence derived from the park reason.
	Question string `json:"question"`
	// AskedBy names who parked the item: "reviewer swarm", "sentinel",
	// "lane rule", "GitHub App permissions", "triage gate", "hive agent",
	// "escalation ledger".
	AskedBy string `json:"asked_by"`
	// Since is when the question was asked: the verdict's recorded time
	// for a reviewer question, else when the item entered its stage.
	Since *time.Time `json:"since,omitempty"`
	// Blocker says in plain words what stops the hive from proceeding on
	// its own (and, where it applies, what a human approval cannot do);
	// BlockerReason is the lane token behind it
	// ("contributor-lane:changes-requested", "sentinel-alert", …).
	Blocker       string `json:"blocker,omitempty"`
	BlockerReason string `json:"blocker_reason,omitempty"`
	// Detail is the technical background the popover folds behind one
	// collapsed "Details" (how to trust the author, the rails, DCO): never
	// in the first read (hivecommons/hive#15394).
	Detail string `json:"detail,omitempty"`
	// RedundantOf is the PR the reviewer named as already carrying this
	// PR's change (`<!-- hive-redundant-of: #N -->`), when the question is
	// "close this as a no-op?" (hivecommons/hive#15499). The popover shows
	// it as a chip and leads with "Close as superseded".
	RedundantOf int `json:"redundant_of,omitempty"`
	// Options are the actions that can advance the item, first the one the
	// owner asked to lead ("Let hive decide"), under the row context menu's
	// action ids. A disabled option says why; the SPA further greys out
	// what the signed-in viewer's role does not allow.
	Options []StageTrackerDecisionOption `json:"options"`
}

// StageTrackerDecisionOption is one action the popover offers.
type StageTrackerDecisionOption struct {
	Action           string `json:"action"`
	Label            string `json:"label"`
	Enabled          bool   `json:"enabled"`
	ReasonIfDisabled string `json:"reason_if_disabled,omitempty"`
	// Consequence says, in one clause, what happens when the action is
	// taken ("merges #317 into main now via hive's identity, attributed to
	// you"); the ⋯ menu and the popover print it under the label
	// (hivecommons/hive#15078).
	Consequence string `json:"consequence,omitempty"`
	// URL is set on link options (open:app-settings): the SPA opens it
	// instead of posting an action (hivecommons/hive#15099).
	URL string `json:"url,omitempty"`
	// Lead marks a destructive option (decide:close-*) the row may show as
	// its inline lead button. The SPA never leads a row with a close
	// unless the server says the close is the answer — a reviewer naming
	// the PR that supersedes this one (RedundantOf). Without it a human's
	// PR waiting on its author led with "Close as superseded" just because
	// the non-destructive options already sat in the Decide… submenu.
	Lead bool `json:"lead,omitempty"`
}

// Action ids shared with the SPA's row context menu
// (STAGE_TRACKER_ACTION_LABELS in index.html).
const (
	decisionActionDelegate        = "decide:delegate"
	decisionActionApprove         = "decide:approve"
	decisionActionDirection       = "decide:direction"
	decisionActionCloseSuperseded = "decide:close-superseded"
	decisionActionCloseWontfix    = "decide:close-wontfix"
	decisionActionMergeNow        = "decide:merge-now"
	decisionActionQueueMerge      = "decide:queue-merge"
	// decisionActionAllowCI approves the workflow runs GitHub holds on the
	// head the row showed (stage_tracker_held_ci.go). It approves no merge.
	decisionActionAllowCI      = "decide:allow-ci"
	decisionActionAcceptTriage = "accept-triage"
	decisionActionHold         = "hold"
	decisionActionRelease      = "release"
	// decisionActionReleaseQueue is the operator's alternative to a forced
	// takeover (hivecommons/hive#25040): the item joins the unclaimed fix
	// queue any relay, hive lane or person may pick up.
	decisionActionReleaseQueue = "decide:release-queue"
	// decisionActionGiveBackToAgents is the churn row's other answer
	// (hivecommons/hive#26501): apply the churn-triaged label so the hive
	// offers the issue to agents again, next to Close.
	decisionActionGiveBackToAgents = "decide:give-back-to-agents"
	// decisionActionOwnerWillDo is "I will do it" on a step only a person can
	// take (stage_tracker_owner_will_do.go).
	decisionActionOwnerWillDo = "decide:owner-will-do"
	decisionActionNeedsHuman  = "needs-human"
	decisionActionRetry       = "retry"
)

// Who asked, in the plain words the popover prints (owner, 2026-10-28:
// "exceedingly clear, easy to read, and concise" — no hive jargon).
const (
	decisionAskedByReviewer   = "a reviewer"
	decisionAskedBySentinel   = "the security check"
	decisionAskedByLane       = "the hive"
	decisionAskedByApp        = "GitHub permissions"
	decisionAskedByTriage     = "triage"
	decisionAskedByHiveAgent  = "the hive"
	decisionAskedByEscalation = "the needs-human label"
	decisionAskedByHumanOnly  = "the human-only marker"
)

// decisionWhyPersonOnly is why "Let hive decide" is off on an owner-only ask.
const decisionWhyPersonOnly = "Only a person can decide this; the hive would hand it to an agent that cannot act on it"

// A head with a check actually failing offers no approval and no merge, and
// its delegate verb is not a merge decision: it asks the author to fix CI.
// Offer "Approve as-is" beside "CI 73/77 · 4 failing" and the two read as
// contradictory. A head whose checks reported no verdict (inconclusive)
// also blocks an approval and a merge, but there is nothing for an author to
// fix, so its delegate verb stays "Let hive decide". A sentinel hold is a
// maintainer confirmation, not a repair, and keeps it too
// (hivecommons/hive#24344).
const (
	decisionNudgeFixCILabel       = "Ask author to fix CI"
	decisionNudgeFixCIConsequence = "Posts one instruction to the author: make the failing checks pass. Nothing is approved, merged, or re-authored."
	// decisionCINudgeWhyRed says why the row offers no approval or merge, in
	// front of what the nudge does.
	decisionCINudgeWhyRed = "CI is red on this head, so nothing is approved or merged. "
	// decisionCINudgeWhyInconclusive says why the row offers no approval or
	// merge when the head's checks reported no verdict.
	decisionCINudgeWhyInconclusive = "CI has not reported a verdict on this head, so nothing is approved or merged. "
	// decisionCINudgeChecksNamed bounds the failing check names the reason
	// prints before "and N more". The SPA spells the same rule for its own
	// surfaces (stageTrackerCIWhyRed in tracker-gate-truth.js, on
	// STAGE_TRACKER_CI_FAILING_NAMED): keep the two in step.
	decisionCINudgeChecksNamed = 3
)

// decisionCINudgeWarranted reports a head that may be told to fix its CI:
// the tracker calls it red only when at least one blocking (required) check
// finished without success. A head with no verdict (every observed check
// passed but branch protection's required set is unknown, or the checks have
// not reported) is not failing, and asking its author to "fix CI" describes
// something that is not there.
func decisionCINudgeWarranted(it StageTrackerItem) bool {
	return stageTrackerHumanGateCIState(it) == gateCIRed
}

// decisionCINudgeWhyRedFor names the failing checks in the red reason, so the
// author knows what to fix; the plain sentence when the row does not say.
// The JS twin is stageTrackerCIWhyRed (tracker-gate-truth.js), which the
// client's verb hover and menu consequence build on the same way.
func decisionCINudgeWhyRedFor(it StageTrackerItem) string {
	failing := stageTrackerCIFailingChecks(it)
	if len(failing) == 0 {
		return decisionCINudgeWhyRed
	}
	more := 0
	if len(failing) > decisionCINudgeChecksNamed {
		more = len(failing) - decisionCINudgeChecksNamed
		failing = failing[:decisionCINudgeChecksNamed]
	}
	what := " (" + strings.Join(failing, ", ")
	if more > 0 {
		what += fmt.Sprintf(" and %d more", more)
	}
	what += ")"
	return "CI is red on this head" + what + ", so nothing is approved or merged. "
}

// decisionCINoVerdictBlocker says why an approval and a merge are absent
// when the head's CI has not decided. It is the row's reason line, so the
// reason never names a CI failure the checks do not show; on a red head it
// names the failing checks with the same cap as the nudge, since
// hivecommons/hive#24524 moved the CI state here from the delegate verb
// (the JS twin is stageTrackerCIBlockReason in tracker-gate-truth.js).
func decisionCINoVerdictBlocker(it StageTrackerItem, state string) string {
	if state == gateCIRed {
		return strings.TrimSpace(decisionCINudgeWhyRedFor(it))
	}
	return strings.TrimSpace(decisionCINudgeWhyInconclusive)
}

// decisionCINotReadyPrefix opens the question of a row the tracker placed
// at "Ready for human merge" while its head has no passing CI: the stage
// lags the checks, and the row must not promise a merge its options cannot
// offer.
func decisionCINotReadyPrefix(state string) string {
	if state == gateCIRed {
		return "Not ready to merge: CI is red on this head."
	}
	return "Not ready to merge: CI has not reported a verdict on this head."
}

// decisionCIAdjustedQuestion retitles a ready-to-merge question when the
// head's CI forbids the merge, so the ask and its options agree.
func decisionCIAdjustedQuestion(state, question string) string {
	q := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(question), "Ready to merge."))
	return decisionCINotReadyPrefix(state) + " " + q
}

// decisionApplyCIGate narrows a PR row's options for its head's CI state,
// which the caller has already read (stageTrackerHumanGateCIState): red or
// inconclusive removes the approval and the merges. Only a red head turns
// the delegate verb into the author nudge; a sentinel hold is a maintainer
// confirmation, not a repair, so it keeps "Let hive decide" — though on a
// red head its consequence still carries the CI-red warning, so a delegate
// decision is never offered beside failing CI with no hint of it. Any other
// state leaves the options unchanged.
func decisionApplyCIGate(opts []StageTrackerDecisionOption, it StageTrackerItem, state string) []StageTrackerDecisionOption {
	if state != gateCIRed && state != gateCIInconclusive {
		return opts
	}
	nudge := state == gateCIRed && !stageTrackerSentinelHeld(it)
	out := make([]StageTrackerDecisionOption, 0, len(opts))
	for _, o := range opts {
		switch o.Action {
		case decisionActionApprove, decisionActionMergeNow, decisionActionQueueMerge:
			// Not offered at all: a greyed merge beside a red head still
			// reads as a merge decision.
			continue
		case decisionActionDelegate:
			// Not a merge decision on this head: name the one thing it
			// does, and why approve and merge are gone. A held verb keeps
			// its own reading, prefixed by the same warning.
			if nudge {
				o.Label = decisionNudgeFixCILabel
				o.Consequence = decisionCINudgeWhyRedFor(it) + decisionNudgeFixCIConsequence
			} else if state == gateCIRed {
				o.Consequence = decisionCINudgeWhyRedFor(it) + o.Consequence
			}
		}
		out = append(out, o)
	}
	return out
}

// Blocker reason tokens the tracker coins when the lane left none. The
// token is for machines (filters, tests); the popover prints Blocker.
const (
	decisionBlockerSentinel = "sentinel-alert"
	decisionBlockerHold     = "hold"
	decisionBlockerHoldHive = "hold:hive"
)

const (
	decisionWhyHeld           = "On hold — release the hold first"
	decisionWhyNoPermission   = "Only a person with the permission can do this"
	decisionWhyApproveNoGrant = "Approving does not grant the missing permission"
	decisionHeldBlockerPlain  = "On hold — the hive does nothing until the hold is released."
	// decisionWhyBotAuthorBranch disables Give direction on another bot's
	// PR (stagelabels.LaneReasonBotAuthorFinding): no fixer pushes there.
	decisionWhyBotAuthorBranch = "No agent pushes to a branch another bot regenerates; fix it on the base branch"
)

// stageTrackerVerdictLookup returns a lookup over review-verdicts.json for
// the newest aggregate recorded for repo#number at head, mirroring the
// contributor lane's own match (cmd/hive contributorLaneVerdictFromArtifact)
// so the popover quotes the question the lane acted on. nil artifact → a
// lookup that never matches.
func stageTrackerVerdictLookup(artifact *review.Artifact) func(repo string, number int, head string) (review.Aggregate, bool) {
	return stageTrackerVerdictLookupIn(artifact, stageTrackerVerdictIndex(artifact))
}

// stageTrackerVerdictIndex is the positions of each PR number's aggregates in
// the artifact. A tracker build asks for a verdict up to three times per PR
// row, and Aggregate.Normalize scans the review's prose for risk terms:
// normalizing every aggregate on every lookup made one build of a hosted
// hive's board (about 8,000 aggregates) take around 30 seconds of CPU, and
// every "Let hive decide" preview of a PR waited for such a build.
func stageTrackerVerdictIndex(artifact *review.Artifact) map[int][]int {
	if artifact == nil {
		return nil
	}
	index := make(map[int][]int, len(artifact.Items))
	for i := range artifact.Items {
		n := artifact.Items[i].Number
		index[n] = append(index[n], i)
	}
	return index
}

// stageTrackerVerdictLookupIn is stageTrackerVerdictLookup over an index the
// caller already built; only the asked PR's aggregates are normalized.
func stageTrackerVerdictLookupIn(artifact *review.Artifact, index map[int][]int) func(repo string, number int, head string) (review.Aggregate, bool) {
	return func(repo string, number int, head string) (review.Aggregate, bool) {
		if artifact == nil || number == 0 || strings.TrimSpace(head) == "" {
			return review.Aggregate{}, false
		}
		var match review.Aggregate
		var ok bool
		for _, i := range index[number] {
			item := artifact.Items[i]
			if !strings.EqualFold(strings.TrimSpace(item.Repo), strings.TrimSpace(repo)) || !review.SameHeadSHA(item.HeadSHA, head) {
				continue
			}
			item = item.Normalize()
			if !ok || item.RecordedAt.After(match.RecordedAt) {
				match, ok = item, true
			}
		}
		return match, ok
	}
}

// stageTrackerDecisionVerdictLookup is stageTrackerVerdictLookup with the
// fallback a parked row needs (hivecommons/hive#15499): when the current
// head has no verdict yet — the hive moved the branch onto a new base and
// the re-review is in flight — but the PR is parked at 085 on a reviewer's
// decision, the question that parked it is the newest decision-requested
// aggregate on any head of the PR. Without it the popover printed "a
// reviewer handed this PR to a person without a specific question" while
// the review on the previous head asked a specific one.
func stageTrackerDecisionVerdictLookup(artifact *review.Artifact) func(repo string, number int, head string, parkedOnDecision bool) (review.Aggregate, bool) {
	index := stageTrackerVerdictIndex(artifact)
	atHead := stageTrackerVerdictLookupIn(artifact, index)
	return func(repo string, number int, head string, parkedOnDecision bool) (review.Aggregate, bool) {
		if a, ok := atHead(repo, number, head); ok {
			return a, true
		}
		if !parkedOnDecision || artifact == nil || number == 0 {
			return review.Aggregate{}, false
		}
		var match review.Aggregate
		var ok bool
		for _, i := range index[number] {
			item := artifact.Items[i]
			if !strings.EqualFold(strings.TrimSpace(item.Repo), strings.TrimSpace(repo)) {
				continue
			}
			item = item.Normalize()
			if !item.DecisionRequested {
				continue
			}
			if !ok || item.RecordedAt.After(match.RecordedAt) {
				match, ok = item, true
			}
		}
		return match, ok
	}
}

// stageTrackerDecisionNeeded derives the decision a row asks of a person,
// or nil when nothing on the row waits on one. verdict is the review
// aggregate for the PR's current head when the artifact has one;
// sentinelLabel is the configured sentinel alert label.
func stageTrackerDecisionNeeded(it StageTrackerItem, verdict *review.Aggregate, sentinelLabel string) *StageTrackerDecision {
	return stageTrackerDecisionNeededAt(it, verdict, sentinelLabel, time.Now())
}

// stageTrackerDecisionNeededAt is stageTrackerDecisionNeeded with the clock
// the tracker build uses, so spans in questions match the row's pill.
func stageTrackerDecisionNeededAt(it StageTrackerItem, verdict *review.Aggregate, sentinelLabel string, now time.Time) *StageTrackerDecision {
	return stageTrackerDecisionNeededWith(it, verdict, sentinelLabel, now, blockerOptionsContext{})
}

// stageTrackerDecisionNeededWith is stageTrackerDecisionNeededAt with the
// server context a blocked row's options need (the App settings link).
func stageTrackerDecisionNeededWith(it StageTrackerItem, verdict *review.Aggregate, sentinelLabel string, now time.Time, bctx blockerOptionsContext) *StageTrackerDecision {
	d := stageTrackerDecisionForRow(it, verdict, sentinelLabel, now, bctx)
	// A superseded PR the hive leaves to a person always carries the ask,
	// with the close as its lead, whatever else the row asks about
	// (hivecommons/hive#27304).
	if d == nil && stageTrackerSupersededAsks(it) {
		d = decisionForSuperseded(it, slices.Contains(it.Modifiers, modHold))
	}
	d = decisionLeadSupersededClose(it, d)
	// A PR whose head's CI is red or produced no verdict cannot be approved
	// or merged, whatever parked it: the options for the row's state are
	// narrowed here, once, so every ask (a reviewer's question, a human
	// merge, a needs-human label) reads the same.
	if d != nil && it.Kind == "pr" {
		state := stageTrackerHumanGateCIState(it)
		d.Options = decisionApplyCIGate(d.Options, it, state)
		if state == gateCIRed || state == gateCIInconclusive {
			// The reason line owns the same fact the options do: an approval
			// and a merge are absent because CI has no passing verdict.
			d.Blocker = strings.TrimSpace(strings.TrimSpace(d.Blocker) + " " + decisionCINoVerdictBlocker(it, state))
			if it.Stage == stagelabels.ReadyForHumanMerge.Number() {
				d.Question = decisionCIAdjustedQuestion(state, d.Question)
			}
		}
	}
	d = decisionPruneUnsatisfiableOffers(it, d)
	return d
}

// stageTrackerDecisionForRow is the decision a row's own state asks before
// the CI gate narrows it.
func stageTrackerDecisionForRow(it StageTrackerItem, verdict *review.Aggregate, sentinelLabel string, now time.Time, bctx blockerOptionsContext) *StageTrackerDecision {
	held := slices.Contains(it.Modifiers, modHold)
	switch {
	case it.Kind == "pr" && it.MergeTrain != nil && it.MergeTrain.State == MergeGateStateRebaseExhausted:
		return decisionForMergeTrain(it, held)
	case it.Kind == "pr" && it.MergeGate != nil && mergeGateClaimConflictOf(it.MergeGate.State) > 0:
		return decisionForClaimConflict(it, held)
	case it.Kind == "issue" && it.Blocker != nil && !it.Mirrored && (slices.Contains(it.Modifiers, modNeedsHuman) || it.Stage == stagelabels.IssueNeedsDecision.Number() || slices.Contains(it.Modifiers, modNeedsDecision)):
		// A structured blocker outranks the generic park wording: the
		// person is not being asked to decide, the hive is saying what it
		// cannot do (hivecommons/hive#15099).
		return decisionForBlocker(it, held, bctx)
	case it.Kind == "issue" && it.BlockedOwnerReason != "" && !it.Mirrored:
		// An owner-action block (#26500): the blocked-on marker names a
		// step only a person can take, so the ask keeps "Let hive decide"
		// off and offers the person's own moves.
		return decisionForBlockedOwner(it, held)
	case it.Kind == "pr" && it.FiledForHelpIssue > 0 && (it.Stage == stagelabels.NeedsDecision.Number() || slices.Contains(it.Modifiers, modNeedsDecision)):
		// Parked because its agent filed the issue it works on for outside
		// help: only releasing that issue moves it (hivecommons/hive#24141).
		return decisionForFiledForHelpPR(it, held)
	case it.Kind == "pr" && stageTrackerReviewDecisionAnsweredHere(it):
		// The reviewer's question was answered on this head: what is left is
		// another trusted account's approval, which the review hold's own
		// wait names. Asking for the decision again would re-park a question
		// that is already answered (hivecommons/hive#25370).
		return nil
	case it.Kind == "pr" && (it.Stage == stagelabels.NeedsDecision.Number() || slices.Contains(it.Modifiers, modNeedsDecision)):
		return decisionForPR(it, verdict, sentinelLabel, held)
	case it.Kind == "pr" && it.Stage == stagelabels.ReadyForHumanMerge.Number() && stageTrackerSentinelHeld(it):
		// The sentinel is a gate on the PR's real stage, not a stage of its
		// own (hivecommons/hive#17327): a green, reviewed head sits in the
		// merge queue as "held" and asks the sentinel question — Approve,
		// give direction, or close — never "ready to merge".
		return decisionForPR(it, verdict, sentinelLabel, held)
	case it.Kind == "pr" && it.Stage == stagelabels.ReadyForHumanMerge.Number():
		return decisionForHumanMerge(it, held)
	case it.Kind == "pr" && it.Stage == 0 && it.New != nil && it.New.AutoMergeOff && it.New.NextMover == StageTrackerMoverMaintainer:
		return decisionForAutoMergeOffNew(it, held)
	case it.Kind == "issue" && stageTrackerFiledForHelpStuckReason(it) != "":
		// Nobody in the hive may claim it while its marker refuses the
		// filer (hivecommons/hive#24141).
		return decisionForFiledForHelp(it, held)
	case stageTrackerFinishedParent(it):
		return decisionForFinishedParent(it, held)
	case it.Kind == "issue" && it.issueChurnReason != "":
		// Withheld for issue_churn: a maintainer moves it, so the row
		// leads with the close; the churn-triaged label stays a GitHub
		// action named in the caption (hivecommons/hive#25797).
		return decisionForIssueChurn(it, held)
	case it.Kind == "issue" && (stageTrackerHasLabel(it.Labels, ghpkg.VerifyCloseLabel) || !it.verifyPending && stageTrackerOwnershipReasonCode(it) == OwnershipReasonVerifiedDone):
		// The scanner verified it complete; the hive only stopped short of
		// closing it. The answer is Close, one click. The ownership pass
		// also reads hive/already-done, hive/likely-done and a covered-by-pr
		// label with no open PR as verified done (#26500), so its decision
		// drives the same ask and the two ladders cannot disagree. While the
		// hive's own verification is still to come, the ownership reading
		// alone asks nobody (it.verifyPending).
		return decisionForVerifyClose(it, held)
	case it.Kind == "issue" && it.likelyDone:
		// The hive marked it likely done and left it without a stage on
		// purpose (hivecommons/hive#26579): a merged PR awaits a person's
		// confirmation, so the row the caption calls the maintainer's move
		// carries that lead (Close, one click) instead of only the generic
		// danger entry in the ⋯ menu.
		return decisionForLikelyDoneIssue(it, held)
	case it.Kind == "issue" && it.Mirrored:
		// The issue rides its covering PR; the PR's own row (nested under
		// the issue) carries the decision.
		return nil
	case it.Kind == "issue" && issueOwnerOnlyAsk(it) && (it.Stage == stagelabels.IssueNeedsDecision.Number() || slices.Contains(it.Modifiers, modNeedsDecision) || slices.Contains(it.Modifiers, modNeedsHuman)):
		// The ask is a person's alone (a security review hand-off, a
		// human-only marker): "Let hive decide" would only send it to an
		// agent that cannot act on it (hivecommons/hive#19229).
		return decisionForOwnerOnlyIssue(it, held)
	case it.Kind == "issue" && (it.Stage == stagelabels.IssueNeedsDecision.Number() || slices.Contains(it.Modifiers, modNeedsDecision)):
		return decisionForIssue(it, held)
	case it.Kind == "issue" && !it.authorTrusted && stageTrackerWaitsOnTriage(&it):
		// A trusted author's issue is never asked about triage, even on a
		// 015 the engine has not re-derived yet (hivecommons/hive#13298).
		// The predicate is the tracker's one triage rule, so a lingering
		// needs-triage label on an 018 discussion (which the stage engine
		// deliberately puts past 015) no longer asks to accept triage.
		return decisionForTriage(it, held)
	case it.Kind == "issue" && len(it.LinkedPRs) > 0 && !it.Mirrored && stageTrackerHasLinkedPRAtReviewStage(it):
		// The issue has a linked PR at a review/ready stage (Reviewed=60 or
		// ReadyForHumanMerge=90) that is green and approved. The issue row
		// projects the linked PR's next step so the row is never silently
		// empty (hivecommons/hive#24395).
		return decisionForIssueWithLinkedPR(it, held)
	case slices.Contains(it.Modifiers, modNeedsHuman):
		return decisionForNeedsHuman(it, held)
	case slices.Contains(it.Modifiers, modUnauthorized):
		return decisionForUnauthorized(it, held)
	case it.Kind == "pr" && it.Adoption != nil && it.Adoption.Action == decisionActionAdopt:
		return decisionForAdoption(it, held, now)
	case it.Kind == "pr" && it.Adoption != nil && it.Adoption.QueuedBy != "":
		// Adopt now already pressed: nothing is asked until the sweep lands.
		return nil
	case it.Kind == "pr" && it.Takeover != nil && it.Takeover.GraceElapsed && it.Adoption != nil && (it.Adoption.BlockedBy == "" || stageTrackerAdoptionNeedsDecision(it.Adoption.BlockedBy, it.Adoption.Policy)):
		// The nudge grace ran out and the engine has not adopted (ask is
		// the case above; never stays the policy's word): the wait is a
		// person's to end (Adopt now / Reroute) — hivecommons/hive#15038.
		// No recorded block (grace elapsed, engine not yet adopted) asks too.
		// Blocks that already settled the wait elsewhere (operator
		// admission, a human claim, another open PR) ask nobody.
		return decisionForWaitingOnContributor(it, held, now)
	case it.Kind == "pr" && it.AuthorKind == authorKindHuman && slices.Contains(stageTrackerNeedsHumanAuthorStages, it.Stage):
		if stageTrackerPushPending(it) {
			// The author pushed and CI / the re-review for the new head
			// still run: nothing to decide until the hive has looked
			// (hivecommons/hive#16021).
			return nil
		}
		if stageTrackerAuthorWorkOnly(it) {
			// The only named blocker is the head's own CI: that is work for
			// the author's push or a hive fix, never a decision the board
			// asks for (stageTrackerAuthorWorkOnly).
			return nil
		}
		return decisionForWaitingOnAuthor(it, held)
	case stageTrackerNeedsHuman(it) || (held && stageTrackerNeedsHuman(stageTrackerWithoutHold(it))):
		// Flagged for a person by a stage/kind pairing none of the cases
		// above knows (an issue wearing a PR stage label by hand, a PR at
		// a triage stage): still never a pill without an action.
		return decisionForParked(it, held)
	}
	return nil
}

// stageTrackerWithoutHold is the item as it reads with the hold pill off,
// so a held row still derives the decision its underlying state asks for.
func stageTrackerWithoutHold(it StageTrackerItem) StageTrackerItem {
	it.Modifiers = slices.DeleteFunc(slices.Clone(it.Modifiers), func(m string) bool { return m == modHold })
	return it
}

// The verify-close lane's action id and asker (hivecommons/hive#19299).
const (
	decisionActionCloseIssue = "decide:close-issue"
	decisionAskedByScanner   = "the scanner's verification"
)

// stageTrackerHasLabel reports whether labels carries want (case-insensitive).
func stageTrackerHasLabel(labels []string, want string) bool {
	for _, l := range labels {
		if strings.EqualFold(strings.TrimSpace(l), want) {
			return true
		}
	}
	return false
}

// decisionForVerifyClose is the verify-close lane's popover: the scanner
// verified the issue complete, a guard kept the hive from closing it
// itself (its status card says which), and Close leads, one click. The
// ownership pass admits the same verdict through hive/already-done,
// hive/likely-done and hive/covered-by-pr (#26500); the label named as the
// one to remove is whichever the row actually carries.
func decisionForVerifyClose(it StageTrackerItem, held bool) *StageTrackerDecision {
	label := ghpkg.VerifyCloseLabel
	askedBy := decisionAskedByScanner
	switch {
	case stageTrackerHasLabel(it.Labels, ghpkg.VerifyCloseLabel):
	case stageTrackerHasLabel(it.Labels, ownershipLabelAlreadyDone):
		label, askedBy = ownershipLabelAlreadyDone, decisionAskedByHiveAgent
	case stageTrackerHasLabel(it.Labels, ownershipLabelCoveredByPR):
		label, askedBy = ownershipLabelCoveredByPR, decisionAskedByHiveAgent
	case stageTrackerHasLabel(it.Labels, ownershipLabelLikelyDone):
		label, askedBy = ownershipLabelLikelyDone, decisionAskedByHiveAgent
	}
	d := &StageTrackerDecision{Since: it.StageSince, AskedBy: askedBy, BlockerReason: "label:" + label}
	question := "The hive verified this issue is done but could not close it."
	if label == ghpkg.VerifyCloseLabel {
		question = "The scanner verified this issue complete."
	}
	d.Question = question + " Close it, or remove " + label + " if work remains?"
	d.Blocker = "The hive did not close it on its own; the reason is in the issue's status card. No agent picks it up while it waits here."
	if held {
		d.Blocker += " " + decisionHeldBlocker(it.Hold)
	}
	closeOpt := decisionOption(decisionActionCloseIssue, "Close as completed", true, "")
	closeOpt.Lead = true
	closeOpt.Consequence = "Closes this issue as completed, attributed to you"
	// Every ask offers Let hive decide (hivecommons/hive#27810).
	d.Options = []StageTrackerDecisionOption{
		closeOpt,
		decisionDelegateOption(held, "The hive decides under its policy, or says why it leaves it to you"),
		decisionOption(decisionActionDirection, "Send back", true, ""),
		decisionHoldOption(held),
	}
	return d
}

// decisionForIssueChurn is the popover of an actionable issue the contributor
// queue withholds for issue_churn (hivecommons/hive#25797). Several PRs
// already merged or closed on it, so the answer is a person's: close it when
// it is done (the lead, one click), or give it back to agents — the
// churn-triaged label applied from the row, not a hand edit on GitHub
// (hivecommons/hive#26501: crux#216 still had work left, and Close was the
// only answer offered).
func decisionForIssueChurn(it StageTrackerItem, held bool) *StageTrackerDecision {
	d := &StageTrackerDecision{Since: it.StageSince, AskedBy: decisionAskedByLane, BlockerReason: "issue_churn"}
	d.Question = "Several PRs already merged or closed on this issue. Is it finished? Close it, or give it back to agents."
	d.Blocker = "The hive withholds it from agents until a maintainer says what is left. " + strings.TrimSpace(it.issueChurnReason) + "."
	if held {
		d.Blocker += " " + decisionHeldBlocker(it.Hold)
	}
	closeOpt := decisionOption(decisionActionCloseIssue, "Close as completed", true, "")
	closeOpt.Lead = true
	closeOpt.Consequence = "Closes this issue as completed, attributed to you"
	giveBack := decisionOption(decisionActionGiveBackToAgents, "Give it back to agents", !held, decisionWhyHeld)
	giveBack.Consequence = "Applies `" + churnTriagedMarker + "`; the hive offers this issue to agents again on its next pass"
	d.Options = []StageTrackerDecisionOption{closeOpt, decisionDelegateOption(held, "The hive decides under its policy, or says why it leaves it to you"), giveBack, decisionHoldOption(held)}
	return d
}

// stageTrackerHasLinkedPRAtReviewStage reports whether the issue has a
// linked PR at a review/ready stage (Reviewed=60 or ReadyForHumanMerge=90)
// that is green and approved, so the issue row should project the PR's
// next step.
func stageTrackerHasLinkedPRAtReviewStage(it StageTrackerItem) bool {
	for i := range it.LinkedPRs {
		lp := &it.LinkedPRs[i]
		if lp.Stage == stagelabels.Reviewed.Number() || lp.Stage == stagelabels.ReadyForHumanMerge.Number() {
			// The linked PR must be green (CI passing) and approved
			// (review approved or human_decision). If it has a decision
			// needed, it's already handled by the nested PR row.
			if stageTrackerLinkedPRIsGreenAndApproved(lp) {
				return true
			}
		}
	}
	return false
}

// stageTrackerLinkedPRIsGreenAndApproved reports whether a linked PR is
// green and approved. A missing CI or review verdict is not green: the
// issue row must not project a merge the evidence does not back (a PR with
// no verdict is exactly the row decisionApplyCIGate narrows on its own
// nested row). CI still running admits the PR — its question then says the
// row waits on checks — and the review must say approved or a human
// decision. The CI states are read through the tracker's own gate
// classification (stageTrackerCIGateState), never raw strings.
func stageTrackerLinkedPRIsGreenAndApproved(lp *StageTrackerLinkedPR) bool {
	if lp.CIActivity == nil || lp.ReviewActivity == nil {
		return false
	}
	if s := stageTrackerCIGateState(lp.CIActivity); s != gateCIGreen && s != gateCIRunning {
		return false
	}
	if s := lp.ReviewActivity.State; s != "approved" && s != "human_decision" {
		return false
	}
	// If it has a decision_needed, it's parked and handled by the nested PR row
	if lp.DecisionNeeded != nil {
		return false
	}
	return true
}

// decisionForIssueWithLinkedPR builds a decision for an issue row that has
// a linked PR at a review/ready stage (Reviewed=60 or ReadyForHumanMerge=90)
// that is green and approved. It projects the linked PR's next step so the
// issue row is never silently empty (hivecommons/hive#24395).
func decisionForIssueWithLinkedPR(it StageTrackerItem, held bool) *StageTrackerDecision {
	// Find the lead linked PR at review/ready stage
	var leadLP *StageTrackerLinkedPR
	for i := range it.LinkedPRs {
		lp := &it.LinkedPRs[i]
		if (lp.Stage == stagelabels.Reviewed.Number() || lp.Stage == stagelabels.ReadyForHumanMerge.Number()) && stageTrackerLinkedPRIsGreenAndApproved(lp) {
			leadLP = lp
			break
		}
	}
	if leadLP == nil {
		return nil
	}

	d := &StageTrackerDecision{Since: it.StageSince, AskedBy: decisionAskedByLane, BlockerReason: "linked-pr-reviewed"}

	// Determine the question and blocker based on the linked PR's state
	var question, blocker string
	var options []StageTrackerDecisionOption

	// Check if the linked PR is mergeable (no conflicts, no blocking checks)
	needsRebase := stageTrackerLinkedPRNeedsRebase(leadLP)
	hasBlockingChecks := stageTrackerLinkedPRHasBlockingChecks(leadLP)
	isMerged := strings.EqualFold(leadLP.State, "merged")
	isClosed := strings.EqualFold(leadLP.State, "closed")

	switch {
	case isMerged:
		// Linked PR merged but issue not closed
		question = "The linked PR #" + strconv.Itoa(leadLP.Number) + " has merged. Close this issue as completed?"
		blocker = "The issue remains open after its covering PR merged. A person must close it."
		options = []StageTrackerDecisionOption{
			decisionOption(decisionActionCloseIssue, "Close issue as completed", true, ""),
			decisionOption(decisionActionDirection, "Send back", true, ""),
			decisionHoldOption(held),
		}
		if len(options) > 0 {
			options[0].Lead = true
			options[0].Consequence = "Closes this issue as completed, attributed to you"
		}
	case isClosed:
		// Linked PR closed without merge
		question = "The linked PR #" + strconv.Itoa(leadLP.Number) + " was closed without merging. Close this issue or keep it open?"
		blocker = "The covering PR was closed without merging. The issue has no active PR."
		options = []StageTrackerDecisionOption{
			decisionOption(decisionActionCloseWontfix, "Close issue as won't fix", true, ""),
			decisionOption(decisionActionDirection, "Send back", true, ""),
			decisionHoldOption(held),
		}
		if len(options) > 0 {
			options[0].Lead = true
			options[0].Consequence = "Closes this issue as not planned, attributed to you"
		}
		if len(options) > 1 {
			// The question offers keeping it open; say what that does.
			options[1].Consequence = "Keeps the issue open and posts your direction for what should happen next"
		}
	case needsRebase:
		// Linked PR has conflicts with base
		question = "The linked PR #" + strconv.Itoa(leadLP.Number) + " is approved but has conflicts with the base branch. Rebase it, then merge, or give direction?"
		blocker = "The PR conflicts with the base branch; the merge queue cannot take it until rebased."
		options = []StageTrackerDecisionOption{
			decisionOption(decisionActionDelegate, "Let hive decide", !held, decisionWhyHeld),
			decisionOption(decisionActionMergeNow, "Rebase, then merge as maintainer", !held, "Release the hold first"),
			decisionOption(decisionActionDirection, "Give direction", true, ""),
			decisionOption(decisionActionCloseSuperseded, "Close as superseded", true, ""),
			decisionOption(decisionActionCloseWontfix, "Close as won't fix", true, ""),
			decisionHoldOption(held),
		}
		if len(options) > 1 {
			options[1].Lead = true
			options[1].Consequence = "Rebases the PR onto the latest base and merges it via hive's identity, attributed to you"
		}
	case hasBlockingChecks:
		// Linked PR has blocking checks (e.g., waiting on release, base refresh)
		question = "The linked PR #" + strconv.Itoa(leadLP.Number) + " is approved but waiting on required checks. Let the hive decide, or give direction?"
		blocker = "Required checks are still running or pending (release in progress, base refresh). The hive will merge when they pass."
		options = []StageTrackerDecisionOption{
			decisionOption(decisionActionDelegate, "Let hive decide", true, ""),
			decisionOption(decisionActionDirection, "Give direction", true, ""),
			decisionOption(decisionActionCloseSuperseded, "Close as superseded", true, ""),
			decisionOption(decisionActionCloseWontfix, "Close as won't fix", true, ""),
			decisionHoldOption(held),
		}
		if len(options) > 0 {
			options[0].Lead = true
			options[0].Consequence = "The hive will merge the PR when required checks pass; recorded as your decision with an audit marker"
		}
	default:
		// Linked PR is green, approved, and mergeable
		question = "The linked PR #" + strconv.Itoa(leadLP.Number) + " is approved and ready to merge. Merge it now, queue it, or give direction?"
		blocker = "The PR is green, approved, and mergeable. A maintainer can merge it now or queue it for the merge queue."
		options = []StageTrackerDecisionOption{
			decisionOption(decisionActionDelegate, "Let hive decide", true, ""),
			decisionOption(decisionActionMergeNow, "Merge now", !held, "Release the hold first"),
			decisionOption(decisionActionQueueMerge, "Queue merge", !held, "Release the hold first"),
			decisionOption(decisionActionDirection, "Give direction", true, ""),
			decisionOption(decisionActionCloseSuperseded, "Close as superseded", true, ""),
			decisionOption(decisionActionCloseWontfix, "Close as won't fix", true, ""),
			decisionHoldOption(held),
		}
		if len(options) > 1 {
			options[1].Lead = true
			options[1].Consequence = "Merges the PR into main now via hive's identity, attributed to you"
		}
		if len(options) > 2 {
			options[2].Consequence = "Enqueues the PR in the merge queue; the hive merges it when it reaches the front"
		}
	}

	d.Question = question
	d.Blocker = blocker
	if held {
		d.Blocker += " " + decisionHeldBlocker(it.Hold)
		if d.BlockerReason == "" {
			d.BlockerReason = decisionBlockerHold
		}
	}
	d.Options = options
	return d
}

// stageTrackerLinkedPRNeedsRebase reports whether a linked PR needs rebase
// (has conflicts with the base branch). Structured fields only — the
// needs-rebase modifier and the merge gate's conflicts state — never
// caption substrings, which matching unrelated text would misread.
func stageTrackerLinkedPRNeedsRebase(lp *StageTrackerLinkedPR) bool {
	if lp == nil {
		return false
	}
	for _, m := range lp.Modifiers {
		if m == "needs-rebase" {
			return true
		}
	}
	return lp.MergeGate != nil && lp.MergeGate.State == "conflicts"
}

// stageTrackerLinkedPRHasBlockingChecks reports whether a linked PR has
// blocking checks that prevent merge (checks still running, a release in
// progress, a base refresh). Structured fields only, read through the
// tracker's own CI gate classification.
func stageTrackerLinkedPRHasBlockingChecks(lp *StageTrackerLinkedPR) bool {
	if lp == nil {
		return false
	}
	if lp.CIActivity != nil && stageTrackerCIGateState(lp.CIActivity) == gateCIRunning {
		return true
	}
	if lp.MergeGate != nil {
		state := strings.ToLower(lp.MergeGate.State)
		if state == "waiting" || state == "pending" || state == "release" || state == "base-refresh" {
			return true
		}
	}
	return false
}
