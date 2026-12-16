package dashboard

import (
	"fmt"
	"slices"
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
	decisionActionAcceptTriage    = "accept-triage"
	decisionActionHold            = "hold"
	decisionActionRelease         = "release"
	decisionActionNeedsHuman      = "needs-human"
	decisionActionRetry           = "retry"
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
// reason never names a CI failure the checks do not show.
func decisionCINoVerdictBlocker(state string) string {
	if state == gateCIRed {
		return strings.TrimSpace(decisionCINudgeWhyRed)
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

// decisionApplyCIGate narrows a PR row's options for its head's CI state:
// red or inconclusive removes the approval and the merges. Only a red head
// turns the delegate verb into the author nudge; a sentinel hold keeps "Let
// hive decide" for the same reason — but on a red head its consequence
// still carries the CI-red warning, so a delegate decision is never offered
// beside failing CI with no hint of it. Any other state leaves the options
// unchanged.
func decisionApplyCIGate(opts []StageTrackerDecisionOption, it StageTrackerItem) []StageTrackerDecisionOption {
	state := stageTrackerHumanGateCIState(it)
	if state != gateCIRed && state != gateCIInconclusive {
		return opts
	}
	// A sentinel hold is a maintainer confirmation, not a repair: its
	// delegate verb stays "Let hive decide" even on a red head. But on a
	// red head its consequence still carries the CI-red warning, so a
	// delegate decision is never offered beside failing CI with no hint of it.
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
			// does, and why approve and merge are gone.
			if nudge {
				o.Label = decisionNudgeFixCILabel
				o.Consequence = decisionCINudgeWhyRedFor(it) + decisionNudgeFixCIConsequence
			} else if state == gateCIRed {
				// A sentinel hold keeps the delegate verb a decision, but
				// not at the cost of the warning: beside failing CI the
				// consequence still says why nothing is approved or merged.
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
	return func(repo string, number int, head string) (review.Aggregate, bool) {
		if artifact == nil || number == 0 || strings.TrimSpace(head) == "" {
			return review.Aggregate{}, false
		}
		var match review.Aggregate
		var ok bool
		for _, item := range artifact.Items {
			item = item.Normalize()
			if item.Number != number || !strings.EqualFold(strings.TrimSpace(item.Repo), strings.TrimSpace(repo)) || !review.SameHeadSHA(item.HeadSHA, head) {
				continue
			}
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
	atHead := stageTrackerVerdictLookup(artifact)
	return func(repo string, number int, head string, parkedOnDecision bool) (review.Aggregate, bool) {
		if a, ok := atHead(repo, number, head); ok {
			return a, true
		}
		if !parkedOnDecision || artifact == nil || number == 0 {
			return review.Aggregate{}, false
		}
		var match review.Aggregate
		var ok bool
		for _, item := range artifact.Items {
			item = item.Normalize()
			if item.Number != number || !strings.EqualFold(strings.TrimSpace(item.Repo), strings.TrimSpace(repo)) || !item.DecisionRequested {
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
	// A PR whose head's CI is red or produced no verdict cannot be approved
	// or merged, whatever parked it: the options for the row's state are
	// narrowed here, once, so every ask (a reviewer's question, a human
	// merge, a needs-human label) reads the same.
	if d != nil && it.Kind == "pr" {
		state := stageTrackerHumanGateCIState(it)
		d.Options = decisionApplyCIGate(d.Options, it)
		if state == gateCIRed || state == gateCIInconclusive {
			// The reason line owns the same fact the options do: an approval
			// and a merge are absent because CI has no passing verdict.
			d.Blocker = strings.TrimSpace(strings.TrimSpace(d.Blocker) + " " + decisionCINoVerdictBlocker(state))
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
	case it.Kind == "pr" && it.FiledForHelpIssue > 0 && (it.Stage == stagelabels.NeedsDecision.Number() || slices.Contains(it.Modifiers, modNeedsDecision)):
		// Parked because its agent filed the issue it works on for outside
		// help: only releasing that issue moves it (hivecommons/hive#24141).
		return decisionForFiledForHelpPR(it, held)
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
	case it.Kind == "issue" && stageTrackerHasLabel(it.Labels, ghpkg.VerifyCloseLabel):
		// The scanner verified it complete; the hive only stopped short of
		// closing it. The answer is Close, one click.
		return decisionForVerifyClose(it, held)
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
// itself (its status card says which), and Close leads, one click.
func decisionForVerifyClose(it StageTrackerItem, held bool) *StageTrackerDecision {
	d := &StageTrackerDecision{Since: it.StageSince, AskedBy: decisionAskedByScanner, BlockerReason: "label:" + ghpkg.VerifyCloseLabel}
	d.Question = "The scanner verified this issue complete. Close it, or remove " + ghpkg.VerifyCloseLabel + " if work remains?"
	d.Blocker = "The hive did not close it on its own; the reason is in the issue's status card. No agent picks it up while it waits here."
	if held {
		d.Blocker += " " + decisionHeldBlocker(it.Hold)
	}
	closeOpt := decisionOption(decisionActionCloseIssue, "Close as completed", true, "")
	closeOpt.Lead = true
	closeOpt.Consequence = "Closes this issue as completed, attributed to you"
	d.Options = []StageTrackerDecisionOption{
		closeOpt,
		decisionOption(decisionActionDirection, "Send back", true, ""),
		decisionHoldOption(held),
	}
	return d
}
