package dashboard

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/delegatedecision"
	"github.com/hivecommons/hive/pkg/github"
)

// The human gate's one source of truth (hivecommons/hive#18769).
//
// A tracker row used to derive its "Needs human · review" pill from the
// cached reviewer verdict for the head (review_activity.state ==
// human_decision) while the verbs on that pill acted only on a PR the hive
// had actually parked on a person. A verdict never changes for a head, so
// once a person approved it the pill stayed and every verb answered
// "nothing to act on" (hivecommons/hive#18667). stageTrackerHumanGateFor is the
// single predicate now: it names the reasons a person is owed something
// right now, the verbs that would act, and — when nothing is owed — what
// the item is actually waiting on. The payload carries it as `human_gate`; the
// SPA's pill and its action precondition both read the same rule
// (tracker-gate-truth.js mirrors it for rows the page synthesizes, and
// testdata/gate_states.json pins the two implementations to one table).

// Gate reason keys, in the order they stand on the pill.
const (
	gateReasonMerge    = "merge"
	gateReasonReview   = "review"
	gateReasonDecision = "decision"
	gateReasonSentinel = "sentinel"
	gateReasonHold     = "hold"
)

// Gate verbs that are not decision actions (the decide:* ids live in
// stage_tracker_decision.go).
const (
	gateActionRequestChanges  = "gate:request-changes"
	gateActionDecide          = "gate:decide"
	gateActionConfirmSentinel = "gate:confirm-sentinel"
)

// What an item with no pending decision waits on.
const (
	gateWaitConflict      = "conflict"
	gateWaitAuthor        = "author"
	gateWaitFixing        = "fixing"
	gateWaitChecksFailing = "checks-failing"
	gateWaitChecksStuck   = "checks-stuck"
	gateWaitChecksMissing = "checks-missing"
	gateWaitCIRunning     = "ci-running"
	gateWaitReview        = "review-pending"
	gateWaitMergeQueue    = "merge-queue"
)

// The labels Prow's Tide requires on a head before it merges one.
const (
	stageTrackerProwLgtmLabel     = "lgtm"
	stageTrackerProwApprovedLabel = "approved"
)

// simpleWhyTrainLine is the hover of a row that stands in line for a merge
// train, however it got its approval (hivecommons/hive#28920).
const simpleWhyTrainLine = "In line for a merge train: the hive tests the ready pull requests together and merges them. If no second one is ready soon, this one merges alone."

// stageTrackerInTrainLine reports the hive's own mark of a pull request that
// stands in line for a merge train.
func stageTrackerInTrainLine(labels []string) bool {
	return slices.ContainsFunc(labels, func(l string) bool { return strings.EqualFold(strings.TrimSpace(l), github.TrainTideHoldLabel) })
}

// stageTrackerMergeQueueMissingLabels names the Tide labels absent from the
// row's labels, in the order Tide needs them. Only called when Tide is
// pending on the head, so a non-Prow repo (no Tide status) never gets a claim
// about labels its merger does not read.
func stageTrackerMergeQueueMissingLabels(labels []string) []string {
	has := func(want string) bool {
		for _, l := range labels {
			if strings.EqualFold(strings.TrimSpace(l), want) {
				return true
			}
		}
		return false
	}
	// A pull request in line for a merge train is landed by the hive, not
	// by Tide: Tide's labels are not what it waits for, and `approved` is
	// withheld from it on purpose (hivecommons/hive#27720).
	if has(github.TrainTideHoldLabel) {
		return nil
	}
	var missing []string
	for _, want := range []string{stageTrackerProwLgtmLabel, stageTrackerProwApprovedLabel} {
		if !has(want) {
			missing = append(missing, want)
		}
	}
	return missing
}

// stageTrackerChangeRequestBlockerWords renders the logins whose standing
// change request GitHub counts against the PR as "@a, @b".
func stageTrackerChangeRequestBlockerWords(logins []string) string {
	out := make([]string, 0, len(logins))
	for _, login := range logins {
		login = strings.TrimPrefix(strings.TrimSpace(login), "@")
		if login != "" {
			out = append(out, "@"+login)
		}
	}
	return strings.Join(out, ", ")
}

// stageTrackerChangeRequestBlockerText names a standing writer change
// request as the thing the merge queue cannot merge past
// (hivecommons/hive#26394): a labelled PR GitHub reports as changes
// requested used to read as plain "merging" while every merge attempt was
// refused. "" when no change request stands. The "on an older commit"
// clause is only claimed when the newest human change request was submitted
// against a commit the PR has since pushed past (prChangeRequestOnOlderCommit).
func stageTrackerChangeRequestBlockerText(it StageTrackerItem) string {
	short := stageTrackerChangeRequestBlockerShort(it)
	if short == "" {
		return ""
	}
	return short + " blocks the merge: GitHub will not merge this head until they re-review or a maintainer dismisses it"
}

// stageTrackerChangeRequestBlockerShort is the clause form of
// stageTrackerChangeRequestBlockerText, "a change request from @a, @b" plus
// the older-commit clause, for the rows queued behind a blocked pool member.
func stageTrackerChangeRequestBlockerShort(it StageTrackerItem) string {
	who := stageTrackerChangeRequestBlockerWords(it.ChangesRequestedBy)
	if who == "" {
		return ""
	}
	if it.changesRequestedOnOlderCommit {
		who += " on an older commit"
	}
	return "a change request from " + who
}

// stageTrackerAtMergeQueue reports whether a row sits at or beyond the
// merge queue, the rows whose wait the merge-queue sentence words.
func stageTrackerAtMergeQueue(it StageTrackerItem) bool {
	return it.Stage >= trackerNumberAwaitingMerge || it.MergeGate != nil || it.MergeTrain != nil
}

// stageTrackerMergeQueueWaitText builds the merge-gate wait sentence. A
// standing change request is named first — GitHub refuses the merge however
// green and labelled the head is, so Tide's words cannot be the verdict
// (hivecommons/hive#26394) — then what the pool blocks, then what Tide's
// pending status says the merge still needs; when the row's labels show one
// of Tide's labels is missing, that label is named, then Tide's own words. A
// row nothing can name keeps the historical "the merge queue"
// (hivecommons/hive#25635).
func stageTrackerMergeQueueWaitText(it StageTrackerItem) string {
	text := "the merge queue"
	var tide *StageTrackerTide
	if it.CIActivity != nil {
		tide = it.CIActivity.Tide
	}
	var why []string
	if cr := stageTrackerChangeRequestBlockerText(it); cr != "" {
		why = append(why, cr)
	}
	if note := strings.TrimSpace(it.mergePoolBlockedNote); note != "" {
		why = append(why, note)
	}
	if tide.Pending() {
		if missing := stageTrackerMergeQueueMissingLabels(it.Labels); len(missing) > 0 {
			why = append(why, "missing "+strings.Join(missing, " and ")+" "+pluralVerb(len(missing), "label", "labels"))
		}
		if d := strings.TrimSpace(tide.Description); d != "" {
			why = append(why, "tide, Prow's merge bot, is pending: "+d)
		} else {
			why = append(why, "tide, Prow's merge bot, is pending on this head")
		}
	}
	if len(why) > 0 {
		text += " (" + strings.Join(why, "; ") + ")"
	}
	if mg := it.MergeGate; mg != nil && strings.TrimSpace(mg.Reason) != "" {
		text += " (" + strings.TrimSpace(mg.Reason) + ")"
	}
	return text
}

// The CI states a row's decision verbs depend on (human_gate.ci). A red or
// inconclusive head offers no approval and no merge: the one thing a person
// can usefully ask for there is a fix. The SPA's
// STAGE_TRACKER_CI_* mirror them, and the widget reads the same state off
// its row's `ci` field.
const (
	gateCIGreen        = "green"
	gateCIRed          = "red"
	gateCIInconclusive = "inconclusive"
	gateCIRunning      = "running"
)

// How an answered sign-off ask was answered (human_gate.answered_via). The
// SPA's STAGE_TRACKER_ANSWERED_VIA_* mirror them: only a GitHub Approve
// review reads "signed off"; a dashboard approval names its login; the
// owner-delegate policy reads "answered by policy".
const (
	gateAnsweredViaReview    = "review"
	gateAnsweredViaDashboard = "dashboard"
	gateAnsweredViaPolicy    = "policy"
)

// stageTrackerHumanGateDelegateAllMin mirrors the SPA's
// STAGE_TRACKER_DELEGATE_ALL_MIN: an issue row with this many open PRs
// delegates all of them.
const stageTrackerHumanGateDelegateAllMin = 2

// stageTrackerHumanGateTerminal mirrors the SPA's STAGE_TRACKER_TERMINAL: a row
// at or past it is merged or closed.
const stageTrackerHumanGateTerminal = 110

// stageTrackerHumanGateShortSHA is how many characters of a head the waiting
// text prints.
const stageTrackerHumanGateShortSHA = 7

// stageTrackerHumanGateOrder is the canonical reason order.
var stageTrackerHumanGateOrder = []string{gateReasonMerge, gateReasonReview, gateReasonDecision, gateReasonSentinel, gateReasonHold}

// stageTrackerHumanGateVerbs maps a reason to its verbs (the SPA's
// STAGE_TRACKER_GATE_VERBS).
var stageTrackerHumanGateVerbs = map[string][]string{
	gateReasonMerge:    {decisionActionQueueMerge, gateActionRequestChanges, decisionActionDelegate, gateActionDecide},
	gateReasonReview:   {decisionActionApprove, gateActionRequestChanges, decisionActionDelegate},
	gateReasonDecision: {gateActionDecide, decisionActionApprove, decisionActionDelegate},
	gateReasonSentinel: {gateActionConfirmSentinel, decisionActionDelegate},
	gateReasonHold:     {decisionActionRelease, decisionActionDelegate},
}

// stageTrackerHumanGateVerbOrder is the one order the verbs stand in on every
// row, whatever reasons put them there (hivecommons/hive#26485): what lets the
// item go on, what sends it back, then who else answers. The SPA's
// STAGE_TRACKER_GATE_LABELS lists them in the same order.
var stageTrackerHumanGateVerbOrder = []string{
	decisionActionQueueMerge, decisionActionMergeNow, decisionActionApprove, gateActionConfirmSentinel, decisionActionRelease,
	gateActionRequestChanges, decisionActionDelegate, gateActionDecide,
}

// stageTrackerHumanGatePROnly are the verbs that need a head to act on.
var stageTrackerHumanGatePROnly = []string{decisionActionApprove, gateActionRequestChanges}

// stageTrackerHumanGateAuthorDCO are the reasons that make needs_human the
// author's move rather than a decision (hivecommons/hive#17789).
var stageTrackerHumanGateAuthorDCO = []string{"dco-missing", "hive-signoff-attribution"}

// StageTrackerHumanGate is the live human-gate state of one tracker row.
type StageTrackerHumanGate struct {
	// Reasons a person is owed something right now, in pill order; empty
	// when nothing is.
	Reasons []string `json:"reasons"`
	// Actions are the verbs that would act on the item now. A verb absent
	// here answers "nothing to act on" and is never drawn.
	Actions []string `json:"actions"`
	// Answered is true when the reviewer asked for a person's sign-off on
	// this head and the hive no longer parks the PR on it; AnsweredBy is
	// the person who answered when one is known. AnsweredVia is how: a
	// GitHub Approve review (review), a dashboard approval (dashboard) or
	// the owner-delegate policy (policy); empty when the row does not say.
	Answered    bool   `json:"answered,omitempty"`
	AnsweredBy  string `json:"answered_by,omitempty"`
	AnsweredVia string `json:"answered_via,omitempty"`
	// CI is the state of the head's checks the row's verbs depend on:
	// "green", "red", "inconclusive" (the checks reported no verdict),
	// "running", or "" when there is no evidence (no PR, or an older
	// payload). Red and inconclusive heads offer no approval or merge. Only
	// a red head (a check actually failing) turns the row's delegate verb
	// into the author nudge ("Ask author to fix CI"); an inconclusive head
	// keeps "Let hive decide" (hivecommons/hive#24344).
	CI string `json:"ci,omitempty"`
	// WaitingOn names what the item actually waits on when no decision is
	// pending.
	WaitingOn *StageTrackerHumanGateWait `json:"waiting_on,omitempty"`
}

// StageTrackerHumanGateWait is the real blocker of a row nobody owes a decision on.
type StageTrackerHumanGateWait struct {
	// Kind is one of the gateWait* constants.
	Kind string `json:"kind"`
	// Text is the sentence the row and the stale-click toast print.
	Text string `json:"text"`
	// Checks names the required checks behind a checks-* kind.
	Checks []string `json:"checks,omitempty"`
}

// stageTrackerHumanGateInert reports rows that never carry a gate: closed,
// superseded, adopted, merged or draft.
func stageTrackerHumanGateInert(it StageTrackerItem) bool {
	if it.Superseded != nil || it.SupersededBy > 0 || it.AdoptedBy > 0 || it.Stage >= stageTrackerHumanGateTerminal {
		return true
	}
	return slices.Contains(it.Modifiers, "merged") || slices.Contains(it.Modifiers, modDraft)
}

// stageTrackerHumanGatePRParked mirrors the SPA's stageTrackerPRParked: the PR
// is parked on a person (045 / 085, the needs-decision pill, superseded, or
// ready for a human merge).
func stageTrackerHumanGatePRParked(stage int, modifiers []string, superseded, manualMerge bool, humanMergeReason string) bool {
	return superseded || slices.Contains(modifiers, modNeedsDecision) ||
		stage == trackerNumberIssueDecision || stage == trackerNumberNeedsDecision ||
		manualMerge || strings.TrimSpace(humanMergeReason) != ""
}

// stageTrackerHumanGateOpenLinkedPR reports a nested PR that is still in play.
func stageTrackerHumanGateOpenLinkedPR(lp StageTrackerLinkedPR) bool {
	return lp.State != "closed" && lp.SupersededBy == 0 && lp.AdoptedBy == 0 &&
		lp.Stage < stageTrackerHumanGateTerminal && !slices.Contains(lp.Modifiers, "merged")
}

// stageTrackerHumanGateDecisionTarget mirrors the SPA's
// stageTrackerDecisionTarget: whether a decide:* action on the row has an
// item to act on. A PR decides itself when parked; an issue decides its one
// parked nested PR, else itself when parked at 045.
func stageTrackerHumanGateDecisionTarget(it StageTrackerItem) bool {
	if it.Kind == "pr" {
		return stageTrackerHumanGatePRParked(it.Stage, it.Modifiers, it.Superseded != nil, it.ManualMerge, it.HumanMergeReason)
	}
	parked := 0
	for _, lp := range it.LinkedPRs {
		if stageTrackerHumanGatePRParked(lp.Stage, lp.Modifiers, false, lp.ManualMerge, lp.HumanMergeReason) && stageTrackerHumanGateOpenLinkedPR(lp) {
			parked++
		}
	}
	if parked > 0 {
		return parked == 1
	}
	if it.Mirrored {
		return false
	}
	return slices.Contains(it.Modifiers, modNeedsDecision) || it.Stage == trackerNumberIssueDecision
}

// stageTrackerHumanGateSentinelTarget reports whether the PR a decision on the
// row acts on has an open sentinel alert. A delegated decision there is only
// recorded: its approval is deferred until a person clears the label, so the
// pill does not offer it (hivecommons/hive#26485).
func stageTrackerHumanGateSentinelTarget(it StageTrackerItem) bool {
	if it.Kind == "pr" {
		return stageTrackerSentinelHeld(it)
	}
	return slices.ContainsFunc(it.LinkedPRs, func(lp StageTrackerLinkedPR) bool {
		return lp.SentinelAlert && !lp.SentinelNotice && stageTrackerHumanGateOpenLinkedPR(lp) &&
			stageTrackerHumanGatePRParked(lp.Stage, lp.Modifiers, false, lp.ManualMerge, lp.HumanMergeReason)
	})
}

// stageTrackerHumanGateAccepts is the action precondition: whether verb would
// act on the row. It is the rule the SPA's runRowAction applies before it
// posts anything, so a verb this refuses is never offered.
func stageTrackerHumanGateAccepts(it StageTrackerItem, verb string) bool {
	switch {
	case verb == decisionActionDelegate:
		if stageTrackerHumanGateDecisionTarget(it) {
			return !stageTrackerHumanGateSentinelTarget(it)
		}
		open := 0
		for _, lp := range it.LinkedPRs {
			if stageTrackerHumanGateOpenLinkedPR(lp) {
				open++
			}
		}
		return it.Kind != "pr" && open >= stageTrackerHumanGateDelegateAllMin
	case strings.HasPrefix(verb, "decide:"):
		return stageTrackerHumanGateDecisionTarget(it)
	}
	return true
}

// stageTrackerHumanGateOnHead reports an activity recorded for the row's head.
func stageTrackerHumanGateOnHead(a *StageTrackerActivity, head string) bool {
	return a != nil && (a.Head == "" || head == "" || strings.EqualFold(a.Head, head))
}

// stageTrackerCIGateState classifies a row's CI activity into the four
// states a decision depends on; "" when there is no evidence.
func stageTrackerCIGateState(a *StageTrackerActivity) string {
	if a == nil {
		return ""
	}
	switch a.State {
	case "passing":
		return gateCIGreen
	case "failing":
		return gateCIRed
	case "missing", "unknown":
		return gateCIInconclusive
	case "running", "queued":
		return gateCIRunning
	}
	return ""
}

// stageTrackerHumanGateCIActivity is the CI the row's verbs depend on: its
// own on the current head for a PR, or the one parked nested PR an issue
// row decides (the verbs act on that PR).
func stageTrackerHumanGateCIActivity(it StageTrackerItem) *StageTrackerActivity {
	if it.Kind == "pr" {
		if stageTrackerHumanGateOnHead(it.CIActivity, it.Head) {
			return it.CIActivity
		}
		return nil
	}
	for i := range it.LinkedPRs {
		lp := &it.LinkedPRs[i]
		if stageTrackerHumanGateOpenLinkedPR(*lp) && stageTrackerHumanGatePRParked(lp.Stage, lp.Modifiers, false, lp.ManualMerge, lp.HumanMergeReason) {
			return lp.CIActivity
		}
	}
	return nil
}

// stageTrackerHumanGateCIState is the human_gate.ci value of one row.
func stageTrackerHumanGateCIState(it StageTrackerItem) string {
	return stageTrackerCIGateState(stageTrackerHumanGateCIActivity(it))
}

// stageTrackerCIBlocksHead reports a head whose CI is red or produced no
// verdict: no approval and no merge is offered on it.
func stageTrackerCIBlocksHead(it StageTrackerItem) bool {
	s := stageTrackerHumanGateCIState(it)
	return s == gateCIRed || s == gateCIInconclusive
}

// stageTrackerCIFailingChecks names the head's failing checks, in the row's
// order, so the author nudge says what to fix.
func stageTrackerCIFailingChecks(it StageTrackerItem) []string {
	a := stageTrackerHumanGateCIActivity(it)
	if a == nil {
		return nil
	}
	out := make([]string, 0, len(a.ChecksFailing))
	for _, name := range a.ChecksFailing {
		if n := strings.TrimSpace(name); n != "" {
			out = append(out, n)
		}
	}
	return out
}

// stageTrackerSentinelHeld reports whether the row is held by a blocking
// sentinel alert — an alert the trusted-author notice has not downgraded to
// informational. The one definition for every surface that asks: the
// decision lanes, the human gate's reasons, the widget rows and the
// requires-human candidates.
func stageTrackerSentinelHeld(it StageTrackerItem) bool {
	return it.SentinelAlert && !it.SentinelNotice
}

// stageTrackerCIGateBlocksVerb reports a verb a red or inconclusive head
// must not offer: an approval, or a merge.
func stageTrackerCIGateBlocksVerb(it StageTrackerItem, verb string) bool {
	if !stageTrackerCIBlocksHead(it) {
		return false
	}
	switch verb {
	case decisionActionApprove, decisionActionMergeNow, decisionActionQueueMerge:
		return true
	}
	return false
}

// stageTrackerHumanGateReasons derives the reasons a person is owed on the row.
func stageTrackerHumanGateReasons(it StageTrackerItem) []string {
	if stageTrackerHumanGateInert(it) || stageTrackerFixOwed(it) {
		return nil
	}
	pr := it.Kind == "pr"
	target := stageTrackerHumanGateDecisionTarget(it)
	var out []string
	// A requires_human verdict is a live ask only while the hive parks the
	// PR on it. Off the park the person has answered (or the head is not
	// there yet): the verdict for the head stays as it was recorded.
	// An answered review question keeps the recorded answer as the row's
	// state, not a fresh ask (stageTrackerReviewDecisionAnsweredHere).
	answeredReview := stageTrackerReviewDecisionAnsweredHere(it)
	review := pr && stageTrackerHumanGateOnHead(it.ReviewActivity, it.Head) && it.ReviewActivity.State == "human_decision" && target && !answeredReview
	if review {
		out = append(out, gateReasonReview)
	}
	decisionStage := it.Stage == trackerNumberNeedsDecision || (!pr && it.Stage == trackerNumberIssueDecision)
	labelled := (decisionStage || slices.Contains(it.Modifiers, modNeedsDecision) || slices.Contains(it.Modifiers, modNeedsHuman)) && !answeredReview
	// needs_human alone (triage needed, a human author's turn, ready for
	// human merge) is a decision only where a decision can be recorded.
	bare := stageTrackerNeedsHuman(it) && !slices.Contains(stageTrackerHumanGateAuthorDCO, strings.TrimSpace(it.Reason)) && target && !answeredReview
	blocked := it.Blocker != nil && strings.TrimSpace(it.Blocker.Short) != ""
	sentinel := stageTrackerSentinelHeld(it)
	hold := it.Hold != nil || slices.Contains(it.Modifiers, modHold)
	if (labelled || bare) && strings.TrimSpace(it.UnauthorizedStep) == "" && !blocked && !review {
		// Ready for human merge asks for the merge itself, not for an answer
		// to a question. An alert or a hold comes first: neither lets it merge.
		if !labelled && !sentinel && !hold && pr && (it.ManualMerge || strings.TrimSpace(it.HumanMergeReason) != "") {
			out = append(out, gateReasonMerge)
		} else {
			out = append(out, gateReasonDecision)
		}
	}
	if sentinel {
		out = append(out, gateReasonSentinel)
	}
	if hold {
		out = append(out, gateReasonHold)
	}
	// The ownership fallback (#26500): a row the ownership pass marks your
	// turn, or one whose decision has an enabled option, still owes its
	// control when no stage rule above drew one.
	if len(out) == 0 {
		if key := stageTrackerOwnershipGateReason(it); key != "" {
			out = append(out, key)
		}
	}
	return out
}

// stageTrackerHumanGateMergeVerb is the merge answer of a ready-for-human-merge
// row: approve and let the hive merge, or the person's own merge when the
// server refuses the first and offers the second (a breaking change, a branch
// to rebase).
func stageTrackerHumanGateMergeVerb(it StageTrackerItem) string {
	if it.DecisionNeeded == nil {
		return decisionActionQueueMerge
	}
	enabled := func(action string) (offered, on bool) {
		for _, o := range it.DecisionNeeded.Options {
			if o.Action == action {
				return true, o.Enabled
			}
		}
		return false, false
	}
	if offered, on := enabled(decisionActionQueueMerge); offered && !on {
		if _, now := enabled(decisionActionMergeNow); now {
			return decisionActionMergeNow
		}
	}
	return decisionActionQueueMerge
}

// stageTrackerHumanGateActions is the union of the reasons' verbs, in
// stageTrackerHumanGateVerbOrder, de-duplicated, keeping only what the action
// precondition accepts.
func stageTrackerHumanGateActions(it StageTrackerItem, reasons []string) []string {
	out := []string{}
	for _, key := range stageTrackerHumanGateOrder {
		if !slices.Contains(reasons, key) {
			continue
		}
		for _, verb := range stageTrackerHumanGateVerbs[key] {
			if verb == decisionActionQueueMerge {
				verb = stageTrackerHumanGateMergeVerb(it)
			}
			if slices.Contains(out, verb) || (it.Kind != "pr" && slices.Contains(stageTrackerHumanGatePROnly, verb)) || !stageTrackerHumanGateAccepts(it, verb) {
				continue
			}
			// A red or inconclusive head offers no approval or merge: the
			// person's usable verb there is the delegate nudge, never a
			// merge decision.
			if stageTrackerCIGateBlocksVerb(it, verb) {
				continue
			}
			out = append(out, verb)
		}
	}
	slices.SortFunc(out, func(a, b string) int {
		return slices.Index(stageTrackerHumanGateVerbOrder, a) - slices.Index(stageTrackerHumanGateVerbOrder, b)
	})
	return out
}

// stageTrackerHumanGateFor is the gate of one row: nil for a row that never
// carries one.
func stageTrackerHumanGateFor(it StageTrackerItem, now time.Time) *StageTrackerHumanGate {
	if (it.Kind != "pr" && it.Kind != "issue") || stageTrackerHumanGateInert(it) {
		return nil
	}
	reasons := stageTrackerHumanGateReasons(it)
	g := &StageTrackerHumanGate{Reasons: append([]string{}, reasons...), Actions: stageTrackerHumanGateActions(it, reasons), CI: stageTrackerHumanGateCIState(it)}
	if it.Kind != "pr" {
		return g
	}
	if stageTrackerHumanGateOnHead(it.ReviewActivity, it.Head) && it.ReviewActivity.State == "human_decision" && !slices.Contains(reasons, gateReasonReview) {
		g.Answered = true
		g.AnsweredBy, g.AnsweredVia = stageTrackerHumanGateAnswerer(it)
	}
	if len(reasons) == 0 {
		g.WaitingOn = stageTrackerHumanGateWaitingOn(it, now)
	}
	return g
}

// stageTrackerHumanGateAnswerer names who answered a sign-off ask on the
// row's head and how. The `:human-approved@login` suffix (a GitHub Approve
// review) wins; otherwise the newest applied operator action on this head:
// a dashboard approve / queue-merge / merge-now credits its actor, and an
// approving let-hive-decide is the owner-delegate policy
// (delegatedecision.PolicyName), which has no person to credit. Both are
// empty when nothing on the row says.
func stageTrackerHumanGateAnswerer(it StageTrackerItem) (by, via string) {
	if approver := strings.TrimPrefix(strings.TrimSpace(it.HumanApprover), "@"); approver != "" {
		return approver, gateAnsweredViaReview
	}
	a := it.LastOperatorAction
	if a == nil || a.Outcome != operatorActionOutcomeApplied {
		return "", ""
	}
	if head := strings.TrimSpace(a.HeadSHA); head != "" && it.Head != "" && !strings.EqualFold(head, it.Head) {
		return "", ""
	}
	switch a.Action {
	case operatorActionApprove, operatorActionQueueMerge, operatorActionMergeNow:
		return strings.TrimPrefix(strings.TrimSpace(a.Actor), "@"), gateAnsweredViaDashboard
	case operatorActionLetHiveDecide:
		if a.Verdict == string(delegatedecision.VerdictApprove) {
			return "", gateAnsweredViaPolicy
		}
	}
	return "", ""
}

// stageTrackerHumanGateWaitingOn names what a PR nobody owes a decision on is
// waiting for, the first that applies: a conflict, its author, required
// checks (red, stuck, unreported, running), the review of this head, the
// merge queue.
func stageTrackerHumanGateWaitingOn(it StageTrackerItem, now time.Time) *StageTrackerHumanGateWait {
	if it.noChangeWait != "" {
		kind := gateWaitCIRunning
		switch it.noChangeWait {
		case noChangeWaitPerson:
			kind = gateWaitChecksStuck
		case noChangeWaitReview:
			kind = gateWaitReview
		}
		return &StageTrackerHumanGateWait{Kind: kind, Text: "nothing to change at this head; " + it.noChangeWait}
	}
	if (it.baseConflict && it.MergeTrain == nil) || slices.Contains(it.Modifiers, modNeedsRebase) || (it.MergeTrain != nil && it.MergeTrain.State == MergeGateStateRebaseExhausted) {
		base := strings.TrimSpace(it.BaseRef)
		if base == "" {
			base = "its base branch"
		}
		return &StageTrackerHumanGateWait{Kind: gateWaitConflict, Text: "blocked by a merge conflict with " + base}
	}
	switch it.Stage {
	case trackerNumberNeedsAuthor, trackerNumberReturned:
		who := strings.TrimPrefix(strings.TrimSpace(it.Author), "@")
		if who == "" {
			return &StageTrackerHumanGateWait{Kind: gateWaitAuthor, Text: "the author's turn"}
		}
		return &StageTrackerHumanGateWait{Kind: gateWaitAuthor, Text: "the author's turn (@" + who + ")"}
	case trackerNumberFixing:
		return &StageTrackerHumanGateWait{Kind: gateWaitFixing, Text: "the hive fixing this head"}
	}
	if ci := it.CIActivity; stageTrackerHumanGateOnHead(ci, it.Head) {
		tally := ""
		if ci.ChecksTotal > 0 {
			tally = fmt.Sprintf(" (%d/%d)", ci.ChecksPassed, ci.ChecksTotal)
		}
		switch {
		case len(ci.ChecksFailing) > 0 && ci.State == "failing":
			return &StageTrackerHumanGateWait{Kind: gateWaitChecksFailing, Checks: ci.ChecksFailing, Text: "required checks failing: " + strings.Join(ci.ChecksFailing, ", ")}
		case len(ci.ChecksStuck) > 0:
			text := "required checks stuck: " + strings.Join(ci.ChecksStuck, ", ")
			if ci.StuckSince != nil && now.After(*ci.StuckSince) {
				text += " (in progress " + stageTrackerHumanGateSpan(now.Sub(*ci.StuckSince)) + ", far longer than a normal run)"
			}
			if len(ci.ChecksPending) > len(ci.ChecksStuck) {
				text += " · CI running" + tally
			}
			return &StageTrackerHumanGateWait{Kind: gateWaitChecksStuck, Checks: ci.ChecksStuck, Text: text}
		case ci.State == "missing" && len(ci.ChecksPending) > 0:
			return &StageTrackerHumanGateWait{Kind: gateWaitChecksMissing, Checks: ci.ChecksPending, Text: "required checks not reported: " + strings.Join(ci.ChecksPending, ", ")}
		case ci.State == "running" || ci.State == "queued":
			return &StageTrackerHumanGateWait{Kind: gateWaitCIRunning, Checks: ci.ChecksPending, Text: "CI running" + tally}
		}
	}
	if rv := it.ReviewActivity; stageTrackerHumanGateOnHead(rv, it.Head) {
		switch rv.State {
		case "approved", "human_decision":
		case "changes_requested":
			return &StageTrackerHumanGateWait{Kind: gateWaitAuthor, Text: "the author's turn: review findings on this head"}
		default:
			head := strings.TrimSpace(it.Head)
			if len(head) > stageTrackerHumanGateShortSHA {
				head = head[:stageTrackerHumanGateShortSHA]
			}
			if head == "" {
				return &StageTrackerHumanGateWait{Kind: gateWaitReview, Text: "the review of the current head"}
			}
			return &StageTrackerHumanGateWait{Kind: gateWaitReview, Text: "the review re-run on head " + head}
		}
	}
	if stageTrackerAtMergeQueue(it) {
		return &StageTrackerHumanGateWait{Kind: gateWaitMergeQueue, Text: stageTrackerMergeQueueWaitText(it)}
	}
	return nil
}

// stageTrackerLogMergeQueueBlockers writes one Debug line per item per
// tracker build (the build reruns on every webhook, so Info would flood)
// naming an item that sits at the merge gate and still cannot merge, with
// the reason the row carries. The fall-back loop used to be invisible:
// the row said "waiting on the merge queue" and no log said which label or
// check was missing (hivecommons/hive#25635).
func (s *Server) stageTrackerLogMergeQueueBlockers(items []StageTrackerItem) {
	if s == nil || s.deps == nil || s.deps.Logger == nil {
		return
	}
	for _, it := range items {
		if it.Kind != "pr" || it.Stage < trackerNumberAwaitingMerge {
			continue
		}
		gate := it.HumanGate
		if gate == nil || gate.WaitingOn == nil || gate.WaitingOn.Kind != gateWaitMergeQueue {
			continue
		}
		s.deps.Logger.Debug("stage/080 item cannot merge yet",
			"repo", it.Repo, "number", it.Number, "head", it.Head, "reason", gate.WaitingOn.Text)
	}
}

// stageTrackerHumanGateSpan prints a wait as whole hours or minutes.
func stageTrackerHumanGateSpan(d time.Duration) string {
	if d >= time.Hour {
		return strconv.Itoa(int(d/time.Hour)) + "h"
	}
	return strconv.Itoa(int(d/time.Minute)) + "m"
}

// stageTrackerResolveHumanGates sets every row's gate and mirrors a listed PR's
// gate onto the links that draw it. It runs after the decision, actor and
// human-attention projections so it reads the finished row.
func stageTrackerResolveHumanGates(items []StageTrackerItem, now time.Time) {
	stageTrackerResolveMidFlight(items)
	stageTrackerResolveMergePoolBlockers(items)
	prs := map[string]*StageTrackerItem{}
	for i := range items {
		it := &items[i]
		it.HumanGate = stageTrackerHumanGateFor(*it, now)
		if it.Kind == "pr" {
			prs[it.Repo+"#"+strconv.Itoa(it.Number)] = it
		}
	}
	for i := range items {
		it := &items[i]
		for j := range it.LinkedPRs {
			lp := &it.LinkedPRs[j]
			lp.HumanGate = nil
			if pr := prs[it.Repo+"#"+strconv.Itoa(lp.Number)]; pr != nil && pr.Head == lp.Head && stageTrackerHumanGateOpenLinkedPR(*lp) {
				lp.HumanGate = pr.HumanGate
			}
		}
	}
}

// stageTrackerResolveMergePoolBlockers fills each merge-queue row's
// mergePoolBlockedNote with the labelled PRs in its repository's merge pool
// a standing change request blocks (hivecommons/hive#26394). A pool GitHub
// refuses to drain parks every clean member behind the blocked one — Tide
// retried the whole pool for an hour while the tracker showed the clean PRs
// as plain "merging" — so the rows behind name the PR at fault. A row with
// its own standing change request names that instead (its own wait text);
// the note never names the row itself.
func stageTrackerResolveMergePoolBlockers(items []StageTrackerItem) {
	type poolBlocker struct {
		number int
		short  string
	}
	byRepo := map[string][]poolBlocker{}
	for i := range items {
		it := &items[i]
		if it.Kind != "pr" || !stageTrackerAtMergeQueue(*it) {
			continue
		}
		if short := stageTrackerChangeRequestBlockerShort(*it); short != "" {
			byRepo[it.Repo] = append(byRepo[it.Repo], poolBlocker{number: it.Number, short: short})
		}
	}
	if len(byRepo) == 0 {
		return
	}
	for i := range items {
		it := &items[i]
		if it.Kind != "pr" || !stageTrackerAtMergeQueue(*it) || len(it.ChangesRequestedBy) > 0 {
			continue
		}
		var waits []string
		for _, b := range byRepo[it.Repo] {
			if b.number == it.Number {
				continue
			}
			waits = append(waits, "#"+strconv.Itoa(b.number)+", which "+b.short+" blocks")
		}
		if len(waits) > 0 {
			it.mergePoolBlockedNote = "waits behind " + strings.Join(waits, "; ")
		}
	}
}
