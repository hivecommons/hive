package dashboard

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/delegatedecision"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Is the next step being taken right now?
//
// Open moves to Actionable, Actionable to Claimed, Claimed to PR in progress.
// An issue row whose next step nobody is taking asks for a decision, whatever
// the reason, and "Let hive decide" answers it
// (api_repo_item_decide_next_step.go): the hive moves the issue, or the row
// says what the owner must do and offers that instead of the same button.

// trackerNextStep is why an early-stage issue's next step is not being taken.
type trackerNextStep struct {
	// Kind says what holds the issue (nextStep* below); Why is the row's one
	// plain line about it.
	Kind string
	Why  string
}

const (
	nextStepClaim      = "claim"      // claimed, with nothing to show for it
	nextStepBlocked    = "blocked"    // waits on something it names, or on nothing it says
	nextStepGate       = "gate"       // the hive's own decision-needed gate label
	nextStepParked     = "parked"     // parked on a person's decision (045)
	nextStepTriage     = "triage"     // waits for a maintainer's first look
	nextStepAuthor     = "author"     // waits for its author
	nextStepProposal   = "proposal"   // open for discussion
	nextStepTracker    = "tracker"    // a list of work, not work
	nextStepFiltered   = "filtered"   // left out by the hive's filters
	nextStepWithheld   = "withheld"   // actionable, but offered to nobody
	nextStepRemainder  = "remainder"  // worked on before; a person says what is left
	nextStepLikelyDone = "likelydone" // a merged pull request may have finished it
	nextStepUnplaced   = "unplaced"   // open for long and still without a stage
)

// nextStepUnplacedAfter is how long a new issue may go without a stage, and
// an owner's grace may run, before the row asks: past a few stage passes and
// well past the 15 minute grace.
const nextStepUnplacedAfter = 2 * time.Hour

// nextStepSelfEnding are the admission refusals that end without a person:
// somebody works the issue now, or a pause runs out. Any other refusal keeps
// an actionable issue where it is.
var nextStepSelfEnding = []string{
	contributorAdmissionReasonOpenPRClaim, contributorAdmissionReasonOpenPRLinked, contributorAdmissionReasonIssueClaim,
	contributorAdmissionReasonClosesOnNextRun, contributorAdmissionReasonDependencyUnknown,
	withheldReasonHumanClaim, // the hive ends a quiet one after the no-evidence window
	withheldReasonInFlight, withheldReasonOwnerWorking, withheldReasonCooldown, withheldReasonFailureCooldown, filterReclaimCooldown,
	withheldReasonRepoUnmintable, withheldReasonLiveGate, withheldReasonSettledAfterPush, withheldReasonRoleMismatch, filterCIPressure,
}

// stageTrackerNextStepStuck answers whether an issue row's next step is being
// taken right now: nil when it is, or when the row is not an early-stage
// issue's own (a covering pull request carries it, a person holds it, it is a
// note). claimStall is how long a claim may go without a pull request, the
// claimed stage's dwell.
func stageTrackerNextStepStuck(it StageTrackerItem, now time.Time, claimStall time.Duration) *trackerNextStep {
	column := stageTrackerNextStepColumn(it)
	if column == "" || it.workerFinding != "" {
		return nil // a worker's finding already asks, in its own words
	}
	if column == simpleStageClaimed {
		// A person's quiet claim is never asked about: the hive ends it itself
		// after the no-evidence window (claims_person_quiet.go). Like any
		// other claim it asks only once it has outlived the claimed stage's
		// dwell, which takes a claimant who keeps commenting without ever
		// opening a pull request.
		since := nextStepClaimSince(it)
		if claimStall <= 0 || since.IsZero() || now.Sub(since) < claimStall {
			return nil
		}
		return &trackerNextStep{Kind: nextStepClaim, Why: nextStepHolder(it) + " has held this for " + formatSinceWords(now.Sub(since)) + " and has no open pull request"}
	}
	stuck := func(kind, why string) *trackerNextStep { return &trackerNextStep{Kind: kind, Why: why} }
	settled := it.CreatedAt != nil && now.Sub(*it.CreatedAt) >= nextStepUnplacedAfter
	reason := strings.ToLower(it.Reason)
	if slices.ContainsFunc(it.Labels, func(l string) bool { return ghpkg.IsHiveGateLabel(l) }) {
		return stuck(nextStepGate, "The hive asked a person a question on this issue")
	}
	if why := stageTrackerRowBlocked(it, ""); why != "" {
		if stageTrackerWaitEndsByItself(it, now) {
			return nil // it moves when what it waits for is done: nobody decides
		}
		return stuck(nextStepBlocked, stageTrackerUnhealthyWaitWhy(it, why, now))
	}
	if it.decisionRecorded {
		return nil // a person already decided it: the row says what came of that
	}
	switch stageByNumber(it.Stage) {
	case stagelabels.IssueNeedsDecision:
		return stuck(nextStepParked, "Parked until a person decides")
	case stagelabels.TriageNeeded:
		if it.authorTrusted {
			return nil // the next stage pass places a trusted author's issue
		}
		return stuck(nextStepTriage, "Waits for a maintainer to accept it")
	case stagelabels.PossiblyExisting:
		return stuck(nextStepAuthor, "Waits for its author to say whether this already exists")
	case stagelabels.OpenForDiscussion:
		return stuck(nextStepProposal, "An open proposal nobody has decided")
	}
	switch {
	case stageTrackerLikelyDoneIssue(it):
		if it.verifyPending {
			// A merged pull request to verify is not an ask: the verify-once
			// kick has not made the issue's one verification yet (no agent
			// claim postdates the covering merge), so the hive verifies it
			// against the merged diff and the row asks nobody until the
			// verified result closes or re-offers the issue
			// (hivecommons/hive#27810).
			return nil
		}
		if it.verifyUnchecked != "" {
			return stuck(nextStepLikelyDone, stageTrackerUncheckedSince(it.verifyUnchecked))
		}
		return stuck(nextStepLikelyDone, "A merged pull request may have finished this")
	case strings.HasPrefix(reason, "parked on a person") || stageTrackerHasLabel(it.Labels, stagelabels.IssueNeedsDecision.Label()):
		return stuck(nextStepParked, "Parked until a person decides")
	case nextStepTrackerRefusal(it.Withheld):
		// With a child still open the row is blocked on its children and
		// never gets here (stageTrackerTracksOpenChildren).
		return stuck(nextStepTracker, nextStepTrackerWhy(it))
	case it.Bucket == ghpkg.ClosesOnNextRunBucket:
		return nil // its own workflow closes it after the next passing run
	case it.Stage == stagelabels.Excluded.Number() || it.Stage == 0 && it.Bucket == repoWorkBucketFiltered:
		return stuck(nextStepFiltered, "The hive's filters leave this issue out")
	case stageTrackerCoverMerged(it):
		return stuck(nextStepRemainder, "Its pull requests are merged, and nobody has said what is left")
	case it.Withheld != nil && it.Withheld.Reason == contributorAdmissionReasonOwnerGrace:
		if !settled {
			return nil
		}
		return stuck(nextStepWithheld, "Still waiting out its owner's grace")
	case it.Withheld != nil && (it.Withheld.Reason == contributorAdmissionReasonIssueChurn || it.Withheld.Reason == withheldReasonPartiallyAddressed):
		return stuck(nextStepRemainder, "Worked on before, and nobody has said what is left")
	case it.Withheld != nil && !slices.Contains(nextStepSelfEnding, it.Withheld.Reason):
		return stuck(nextStepWithheld, "Offered to nobody: "+it.Withheld.Short)
	case it.Stage == 0 && it.Bucket != "" && settled:
		// Without a bucket it is in the actionable set: already on offer.
		return stuck(nextStepUnplaced, "Open for "+formatSinceWords(now.Sub(*it.CreatedAt))+" and the hive has not placed it")
	}
	return nil
}

// stageTrackerNextStepColumn is the early column an issue row's own next step
// is judged in, "" when the question is not its to answer: a covering pull
// request carries it, a person holds it, it is a note, or it is further on.
func stageTrackerNextStepColumn(it StageTrackerItem) string {
	if it.Kind != "issue" || it.Advisory != nil || stageTrackerHumanGateInert(it) || stageTrackerWaitStandingMeta(it) ||
		it.WaitingOnPR || it.Mirrored || stageTrackerPersonHold(it) ||
		slices.ContainsFunc(it.LinkedPRs, stageTrackerHumanGateOpenLinkedPR) {
		return ""
	}
	if it.LiveHolder != nil {
		return simpleStageClaimed
	}
	if stageTrackerCoverMerged(it) {
		if it.Claimant != nil {
			return simpleStageClaimed
		}
		return simpleStageActionable
	}
	switch column := simpleStageFor(it.Stage, false); column {
	case simpleStageOpen, simpleStageActionable, simpleStageClaimed:
		return column
	}
	return ""
}

// stageTrackerSetNextStep fills the row's answer to the question.
func stageTrackerSetNextStep(it *StageTrackerItem, now time.Time, claimStall time.Duration) {
	it.nextStep, it.nextStepMoved, it.nextStepAnswer = nil, nil, ""
	if stageTrackerNextStepColumn(*it) == "" {
		return
	}
	it.nextStep = stageTrackerNextStepStuck(*it, now, claimStall)
	if it.nextStep == nil && stageTrackerNextStepColumn(*it) == simpleStageClaimed {
		return // somebody is on it: an earlier answer has nothing to add
	}
	it.nextStepMoved, it.nextStepAnswer = stageTrackerNextStepAnswer(*it, it.nextStep, now)
}

// nextStepOutranksAsk are the waits this rule words itself. The others may
// already be asked in the words of the lane that raised them (a triage, a
// churned issue, a merged pull request to confirm), which then stand.
var nextStepOutranksAsk = []string{nextStepClaim, nextStepBlocked, nextStepGate, nextStepParked, nextStepProposal, nextStepTracker, nextStepFiltered}

// nextStepTrackerRefusal reports the refusals of an issue that lists work
// instead of being work.
func nextStepTrackerRefusal(w *StageTrackerWithheld) bool {
	return w != nil && slices.Contains([]string{withheldReasonTracker, withheldReasonUmbrella, withheldReasonMetaTracker}, w.Reason)
}

func nextStepTrackerWhy(it StageTrackerItem) string {
	if c := it.Children; c != nil && c.Total > 0 {
		return "A tracker: " + strconv.Itoa(c.Completed) + " of " + strconv.Itoa(c.Total) + " child issues done"
	}
	return "A tracker, not work an agent can take"
}

// nextStepClaimSince is when the current holder took the issue. A renewal
// does not move it, so a worker cannot look busy by renewing.
func nextStepClaimSince(it StageTrackerItem) time.Time {
	for _, at := range []*time.Time{nextStepClaimantSince(it.Claimant), nextStepLiveSince(it.LiveHolder), it.StageSince} {
		if at != nil && !at.IsZero() {
			return *at
		}
	}
	return time.Time{}
}

func nextStepClaimantSince(c *StageTrackerClaimant) *time.Time {
	if c == nil {
		return nil
	}
	return c.Since
}

func nextStepLiveSince(h *StageTrackerLiveHolder) *time.Time {
	if h == nil {
		return nil
	}
	return h.Since
}

// nextStepHolder names who holds the issue, without an @mention.
func nextStepHolder(it StageTrackerItem) string {
	if c := it.Claimant; c != nil {
		switch {
		case c.Agent != "":
			return "The hive's " + c.Agent
		case c.Login != "" && c.Kind == claimantKindPerson:
			return c.Login
		case c.Login != "":
			return c.Login + "'s worker"
		}
	}
	if h := it.LiveHolder; h != nil && h.Login != "" {
		return h.Login + "'s worker"
	}
	return "Somebody"
}

// stageTrackerPersonHold reports a hold a person set. The hive's own gate
// labels count as holds elsewhere, but they are the hive asking a question:
// such a row must ask it.
func stageTrackerPersonHold(it StageTrackerItem) bool {
	if it.Hold != nil {
		return true
	}
	if !stageTrackerOnHold(it) {
		return false
	}
	return personHoldLabel(it.Labels, it.hiveID) || !slices.ContainsFunc(it.Labels, ghpkg.IsHiveGateLabel)
}

// stageTrackerHeldAside reports a row the hive leaves alone: an issue under any
// hold, a pull request under a person's. A gate label of the hive's own on a
// pull request is a question, and the row asks it.
func stageTrackerHeldAside(it StageTrackerItem) bool {
	if it.Kind == "pr" {
		return stageTrackerPersonHold(it)
	}
	return stageTrackerOnHold(it) || it.Hold != nil
}

// stageTrackerLevelGateOnly reports a pull request held by nothing but the
// hive's ready-for-review label. That label stops the merge, not the work a
// review asks for.
func stageTrackerLevelGateOnly(it StageTrackerItem) bool {
	return it.Kind == "pr" && stageTrackerOnHold(it) && !stageTrackerPersonHold(it) && !slices.ContainsFunc(it.Labels, func(l string) bool {
		_, level := stageTrackerGateLabel([]string{l})
		return ghpkg.IsHiveGateLabel(l) && !level
	})
}

const (
	gateAskReview   = "Waits for a maintainer's review. Anyone with write access may release it to merge."
	gateAskQuestion = "Waits for an answer to the hive's comment. Anyone with write access may release it."
)

// stageTrackerApplyGateAsk makes a finished pull request that only a gate label
// holds ask for the one thing left: somebody looks at it and takes the label
// off. Approving would not, so the button is Release.
func stageTrackerApplyGateAsk(it StageTrackerItem, review StageTrackerActivity, out *StageTrackerSimple) {
	out.Answer = gateAskReview
	if !stageTrackerLevelGateOnly(it) {
		out.Answer = gateAskQuestion
	}
	label, _ := stageTrackerGateLabel(it.Labels)
	out.NeedsDecision, out.NoDelegate, out.gateAsk = true, true, true
	out.Stage, out.Fact, out.Approve = simpleStageReview, "", ""
	if review.State == reviewStateApproved {
		out.Fact = simpleFactPassed
	}
	out.Why = out.Answer + " Label: " + label
	out.Actions = []StageTrackerSimpleAction{{decisionActionRelease, "Release"}}
}

// personHoldLabel reports a hold among labels that is not one of the hive's
// own gate labels: holdLabels' vocabulary, less the questions.
func personHoldLabel(labels []string, hiveID string) bool {
	return slices.ContainsFunc(holdLabels(labels, hiveID), func(l string) bool { return !ghpkg.IsHiveGateLabel(l) })
}

// StageTrackerSimpleAction is one button of a row whose answer is the
// owner's to act on.
type StageTrackerSimpleAction struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// nextStepApprove is the row action behind "Approve" while the hive has not
// answered yet, "" where approving would move nothing. A withheld issue is
// not among them: the direction an approval records lifts no refusal.
func nextStepApprove(kind string) string {
	switch kind {
	case nextStepTriage:
		return decisionActionAcceptTriage
	case nextStepParked, nextStepProposal, nextStepUnplaced, nextStepAuthor, nextStepLikelyDone, nextStepRemainder:
		return decisionActionApprove
	}
	return ""
}

// ownerActions are the owner's moves on this row.
func (step *trackerNextStep) ownerActions() []StageTrackerSimpleAction {
	return nextStepOwnerActions(step.Kind)
}

// nextStepOwnerActions are the owner's own moves once the hive has said it
// cannot decide: they take the place of "Let hive decide".
func nextStepOwnerActions(kind string) []StageTrackerSimpleAction {
	closeIt := StageTrackerSimpleAction{decisionActionCloseIssue, "Close"}
	hold := StageTrackerSimpleAction{decisionActionHold, "Put on hold"}
	switch kind {
	case nextStepBlocked:
		// `blocked` is a parking label, so decide:approve takes it off along
		// with recording the approval (RecordOperatorIssueDecision).
		return []StageTrackerSimpleAction{{decisionActionApprove, "Unblock"}, hold}
	case nextStepGate:
		return []StageTrackerSimpleAction{{decisionActionRelease, "Release"}, closeIt}
	case nextStepRemainder:
		return []StageTrackerSimpleAction{{decisionActionDirection, "Say what is left"}, {decisionActionApprove, "Approve"}, closeIt}
	case nextStepTriage:
		return []StageTrackerSimpleAction{{decisionActionAcceptTriage, "Approve"}, closeIt}
	case nextStepParked, nextStepProposal, nextStepUnplaced, nextStepAuthor, nextStepLikelyDone:
		return []StageTrackerSimpleAction{{decisionActionApprove, "Approve"}, closeIt}
	}
	return []StageTrackerSimpleAction{closeIt, hold}
}

// nextStepMove is where a row shows an issue the hive or a person just moved,
// until the labels and claims this build read catch up.
type nextStepMove struct{ kind, column, fact string }

var nextStepMoves = map[string]nextStepMove{
	delegatedecision.RuleStaleClaim:       {nextStepClaim, simpleStageActionable, "claim released"},
	delegatedecision.RuleBlockerResolved:  {nextStepBlocked, simpleStageActionable, "unblocked"},
	delegatedecision.RuleProposalAccepted: {nextStepProposal, simpleStageActionable, "accepted"},
	delegatedecision.RuleClaimAlreadyDone: {nextStepClaim, simpleStageClaimed, "closed"},
}

// stageTrackerNextStepAnswer reads the row's last recorded action against
// what holds it now. moved: the issue was moved and the row shows it. answer:
// the hive said it cannot decide, and that still stands because the same
// thing holds the issue and nobody took it since.
func stageTrackerNextStepAnswer(it StageTrackerItem, step *trackerNextStep, now time.Time) (moved *nextStepMove, answer string) {
	a := it.LastOperatorAction
	if a == nil || a.Outcome != operatorActionOutcomeApplied {
		return nil, ""
	}
	if since := nextStepClaimantSince(it.Claimant); since != nil && since.After(a.At) {
		return nil, ""
	}
	if nextStepStageOutranAction(it, a.At) {
		return nil, ""
	}
	if step != nil && a.Action == operatorActionLetHiveDecide && a.Rule == delegatedecision.CannotDecideRule(step.Kind) {
		return nil, delegatedecision.CapitalizeFirst(strings.TrimPrefix(a.Detail, delegatedecision.CannotDecidePrefix))
	}
	if now.Sub(a.At) >= nextStepUnplacedAfter {
		return nil, ""
	}
	if m, ok := nextStepMoves[a.Rule]; ok && (step == nil || step.Kind == m.kind) {
		return &m, ""
	}
	approved := a.Action == operatorActionApprove || a.Action == operatorActionLetHiveDecide && delegatedDecisionResolves(delegatedecision.Verdict(a.Verdict))
	if step != nil && approved && !delegatedecision.IsEarlyStageRule(a.Rule) && !strings.HasPrefix(a.Verdict, "close") {
		if nextStepApprovalLeftPark(it, a.At, now) {
			return nil, ""
		}
		return nextStepApprovedMove(it, step.Kind)
	}
	return nil, ""
}

// nextStepActionSettle is how long after a recorded action a stage change is
// still read as that action's own write: the stage store books the labels a
// decision moved within the same few seconds.
const nextStepActionSettle = time.Minute

// nextStepStageOutranAction reports an issue that entered the stage it is in
// after the action at was recorded and had settled: the action was carried
// out and something newer holds the issue. An approval a worker answered with
// a new question is the case: the issue is parked again, and a row that still
// read "Actionable, approved" asked nobody while no worker was offered it.
func nextStepStageOutranAction(it StageTrackerItem, at time.Time) bool {
	return it.StageSince != nil && it.StageSince.After(at.Add(nextStepActionSettle))
}

// nextStepApprovalSettle is how long an approval may show an issue as
// "Actionable, approved" while its stage still reads parked: well past the
// label writes and the next stage pass. A park that is still there after it
// was not lifted, and no worker is offered a parked issue.
const nextStepApprovalSettle = 10 * time.Minute

// nextStepApprovalLeftPark reports an approval recorded at at that left the
// issue at the decision park: the row asks again instead of reading
// "Actionable" while the dispatcher withholds the issue.
func nextStepApprovalLeftPark(it StageTrackerItem, at, now time.Time) bool {
	return it.Kind == "issue" && stageByNumber(it.Stage) == stagelabels.IssueNeedsDecision && now.Sub(at) >= nextStepApprovalSettle
}

// conflictRuleApprovedStillParked counts an issue a person approved that is
// still parked on the decision the approval answered
// (stageTrackerApprovedStillParked).
const conflictRuleApprovedStillParked = "approved-but-still-parked"

// stageTrackerApprovedStillParked is the consistency rule: a person approved
// the issue, the approval was applied, and the issue is still parked on a
// decision that began before the approval. The row asks again; the count names
// an un-park that did not take.
func stageTrackerApprovedStillParked(it StageTrackerItem, now time.Time) bool {
	a := it.LastOperatorAction
	return a != nil && a.Action == operatorActionApprove && a.Outcome == operatorActionOutcomeApplied &&
		nextStepApprovalLeftPark(it, a.At, now) && !nextStepStageOutranAction(it, a.At)
}

// nextStepApprovedMove is where an approval just given shows the row, nil
// where it moved nothing the row waits on: an approval lifts `blocked`, but no
// dependency GitHub lists, no filter and no refusal.
func nextStepApprovedMove(it StageTrackerItem, kind string) (*nextStepMove, string) {
	switch {
	case kind == nextStepBlocked:
		if !stageTrackerHasLabel(it.Labels, ghpkg.BlockedLabel) || len(it.BlockedOn) > 0 {
			return nil, ""
		}
		return &nextStepMove{kind, simpleStageActionable, "unblocked"}, ""
	case nextStepApprove(kind) == "":
		return nil, ""
	}
	return &nextStepMove{kind, simpleStageActionable, "approved"}, ""
}

// stageTrackerApplyNextStep puts the answer to "is the next step being taken?"
// on a resolved row.
func stageTrackerApplyNextStep(it StageTrackerItem, out *StageTrackerSimple) {
	step := it.nextStep
	if m := it.nextStepMoved; m != nil {
		out.Stage, out.Fact, out.Marker, out.Why = m.column, m.fact, "", ""
		return
	}
	if step == nil {
		return
	}
	out.NeedsDecision, out.Marker, out.Why, out.Approve, out.nextStep = true, "", step.Why, nextStepApprove(step.Kind), step
	if d := it.DecisionNeeded; d != nil && strings.TrimSpace(d.Question) != "" && (step.Kind == nextStepParked || step.Kind == nextStepGate || nextStepKeepsVerifiedAsk(it, step.Kind)) {
		out.Why = strings.TrimSpace(d.Question)
	}
	if it.nextStepAnswer == "" && step.Kind == nextStepBlocked && stageTrackerBlockedUndecidable(it) {
		// The hive's only answer is known: it is blocked. The row says so and
		// offers the owner's own moves in place of "Let hive decide".
		out.Answer, out.Approve, out.Actions = step.Why, "", step.ownerActions()
	}
	if it.nextStepAnswer != "" {
		if it.nextStepAnswer+"." == it.blockedWhy {
			it.nextStepAnswer = it.blockedWhy // the same sentence, not a second one
		}
		out.Why, out.Answer, out.Approve, out.Actions = it.nextStepAnswer, it.nextStepAnswer, "", step.ownerActions()
	}
}

// nextStepKeepsVerifiedAsk reports a row whose question is whether to close an
// issue the hive verified as done, held by nothing that comes before it: its
// Approve and its Let hive decide are the yes to that question
// (delegatedVerifiedDoneAsk). On a blocked, gated, claimed or filtered row the
// same buttons answer what holds the issue instead.
func nextStepKeepsVerifiedAsk(it StageTrackerItem, kind string) bool {
	return nextStepApprove(kind) == decisionActionApprove && stageTrackerAsksVerifiedDone(it, it.Labels)
}

// decisionForNextStep is the decision behind such a row, for the menus and
// popovers: "Let hive decide" first, or, once it answered, the owner's moves.
func decisionForNextStep(it StageTrackerItem, simple StageTrackerSimple) *StageTrackerDecision {
	d := &StageTrackerDecision{Question: simple.Why, Since: it.StageSince, AskedBy: decisionAskedByLane, BlockerReason: strings.TrimSpace(it.Reason)}
	if nextStepKeepsVerifiedAsk(it, simple.nextStep.Kind) {
		d.BlockerReason = it.DecisionNeeded.BlockerReason
	}
	delegate := decisionOption(decisionActionDelegate, "Let hive decide", simple.Answer == "", "The hive already answered: "+simple.Answer)
	if simple.Answer == "" {
		delegate.ReasonIfDisabled = ""
		delegate.Consequence = "The hive moves it forward, or says what you must do"
	}
	d.Options = []StageTrackerDecisionOption{delegate}
	actions := simple.nextStep.ownerActions()
	for _, a := range actions {
		d.Options = append(d.Options, decisionOption(a.ID, a.Label, true, ""))
	}
	if simple.Approve != "" && !slices.ContainsFunc(actions, func(a StageTrackerSimpleAction) bool { return a.ID == simple.Approve }) {
		d.Options = append(d.Options, decisionOption(simple.Approve, "Approve", true, ""))
	}
	// A lane that already asked keeps its other options.
	if asked := it.DecisionNeeded; asked != nil {
		for _, o := range asked.Options {
			if !slices.ContainsFunc(d.Options, func(have StageTrackerDecisionOption) bool { return have.Action == o.Action }) {
				d.Options = append(d.Options, o)
			}
		}
	}
	return d
}

// stageTrackerNextStepUncontrolled is the consistency rule: an early-stage
// row nobody is moving that gives a person nothing to press.
func stageTrackerNextStepUncontrolled(it StageTrackerItem, simple StageTrackerSimple) bool {
	if it.nextStep == nil || it.nextStepMoved != nil {
		return false
	}
	if !simple.NeedsDecision {
		return true
	}
	if simple.nextStep == nil {
		return false // the lane that raised it asks in its own words
	}
	if simple.Answer != "" {
		return len(simple.Actions) == 0
	}
	return it.DecisionNeeded == nil || !slices.ContainsFunc(it.DecisionNeeded.Options, func(o StageTrackerDecisionOption) bool {
		return o.Enabled && o.Action == decisionActionDelegate
	})
}
