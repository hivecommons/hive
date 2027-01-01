package dashboard

import (
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/delegatedecision"
	"github.com/hivecommons/hive/pkg/github"
	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// One answer per row.
//
// The signals on a tracker row have different producers (GitHub's merge
// state, the CI listing, the review ledger, the stage store, ownership) and
// can contradict each other: "rebase it" beside "Review 5/5 approved",
// "Needs human" with nothing to press. stageTrackerResolveRow settles them by
// one precedence and names every contradiction it met, so the Simple view
// draws one answer and the count can be driven to zero at the producers.

// The seven columns a row can be in (StageTrackerSimple.Stage), named as the
// board's header names them.
const (
	simpleStageOpen       = "Open"
	simpleStageActionable = "Actionable"
	simpleStageClaimed    = "Claimed"
	simpleStagePR         = "PR in progress"
	simpleStageCI         = "CI"
	simpleStageReview     = "Review"
	simpleStageMerge      = "Merge queue"
)

// What a row wears instead of a decision (StageTrackerSimple.Marker).
const (
	simpleMarkerHold    = "hold"
	simpleMarkerBlocked = "blocked"
)

// The short facts a lit column may carry besides a count.
const (
	simpleFactConflicts = "conflicts"
	simpleFactRed       = "red"
	simpleFactFixOwed   = "fix owed"
	simpleFactDraft     = "draft"
	simpleFactPassed    = "passed"
	// simpleFactAsksPerson is a finished review whose verdict asks a person.
	// It is the resolver's own note and never leaves it: the row says "passed"
	// or "changes requested", and the pill says a person is asked
	// (stageTrackerReviewVocabulary, hivecommons/hive#27631).
	simpleFactAsksPerson = "asks a person"
	// simpleFactChangesRequested is a review, or a maintainer, that asked for
	// changes on this head.
	simpleFactChangesRequested = "changes requested"
	// simpleFactNotStarted and simpleFactNotFinished are the review of a pull
	// request that asks a person before its review ended: a gate ahead of the
	// review parked it.
	simpleFactNotStarted  = "not started"
	simpleFactNotFinished = "not finished"
	// simpleFactFixPushed is a pull request whose reviewer asked for changes
	// and whose author has pushed since: the reviewer is asked to look again.
	simpleFactFixPushed = "fix pushed"
	// simpleFactStuck is the one state in which a pull request that is not
	// through its review asks a person: the hive has no move left on it. The
	// chevron itself says so (stageTrackerAskOnlyWhereAllowed).
	simpleFactStuck = "stuck: needs you"
	// simpleFactRerunning is CI while the hive's own re-run of a check is in
	// flight.
	simpleFactRerunning = "re-running a check"
	simpleFactTrainSlot = "waits for merge train slot"
	// simpleFactTestingInBatch is a pull request at the merge queue that is a
	// member of the batch an open merge train pull request is testing now
	// (StageTrackerItem.TrainBatch, stage_tracker_merge_train_mode.go).
	simpleFactTestingInBatch = "testing in batch"
	// simpleTestingInBatchWaits is what such a row waits on, for its work line.
	simpleTestingInBatchWaits = "A merge train pull request is testing it in a batch"
	// simpleFactDeferred follows "red" or "conflicts" on a pull request that
	// waits on a decision while workers are offered that one job.
	simpleFactDeferred = "decision deferred"
)

// The contradictions counted in StageTrackerConsistency.ByRule.
const (
	conflictRuleCIUnknownPassed    = "ci-unknown-but-all-passed"
	conflictRuleNoDecisionControl  = "needs-human-without-control"
	conflictRuleHumanAndWorker     = "needs-human-while-fix-owed"
	conflictRuleNotYourTurn        = "waiting-on-you-but-not-your-turn"
	conflictRuleApprovedFixOwed    = "approved-but-fix-owed"
	conflictRuleApprovedRed        = "approved-but-ci-red"
	conflictRuleConflictInReview   = "conflict-shown-in-review"
	conflictRuleStalledInReview    = "stalled-in-review"
	conflictRuleNextStepNoControl  = "early-stage-stuck-without-control"
	conflictRuleCaptionWithheld    = "actionable-says-waiting-but-withheld"
	conflictRuleMergeBlocked       = "merge-queue-but-blocked"
	conflictRuleUnworked           = "pr-in-progress-but-nobody-working"
	conflictRuleUnreviewed         = "review-but-nobody-reviewing"
	conflictRuleWorkUnanswered     = "pr-in-progress-without-work-answer"
	conflictRuleClaimUnanswered    = "claimed-without-work-answer"
	conflictRuleReviewUnanswered   = "review-without-work-answer"
	conflictRuleBlockedUnexplained = "blocked-without-reason"
	// An Actionable issue is on offer to workers or asks a person; this one is
	// neither.
	conflictRuleActionableIdle = "actionable-but-not-offered-or-asking"
	// A pull request parked on a decision is on offer for a mechanical fix: it
	// both waits on a person and is somebody's work. The row reads PR in
	// progress with the decision deferred.
	conflictRuleDecisionDeferred = "needs-decision-while-mechanical-fix-offered"
	// A pull request needs a decision and no row draws its pill and buttons: it
	// is drawn under an issue whose row speaks for another pull request, and no
	// other issue's row speaks for it (hivecommons/hive#27631).
	conflictRuleDecisionUndrawn = "needs-decision-but-nothing-to-press"
	// The rules of the one grammar every row that asks follows
	// (stageTrackerAskOffGrammar). A pull request asks only at "Review ·
	// passed", "Review · fix pushed" and "PR in progress · stuck: needs you";
	// anywhere else is conflictRuleAskOutsideStage, which the resolver makes
	// impossible and the rule keeps at zero.
	conflictRuleAskOutsideStage = "ask-outside-allowed-stage"
	// The lead button is offered on a head that cannot merge.
	conflictRuleApproveUnmergeable = "approve-offered-not-mergeable"
	// The row offers an action the decision endpoint would answer "not yet"
	// to: its head is mid-flight (it.MidFlight).
	conflictRuleEndpointRefuses = "offered-action-endpoint-would-refuse"
	// A chevron word outside the fixed vocabulary.
	conflictRuleChevronVocabulary = "chevron-text-not-in-vocabulary"
	// A row that reads "Merge queue" with no fact after it, so it does not
	// say when it merges (stageTrackerMergeQueueBare). Counted to be seen.
	conflictRuleMergeQueueBare = "merge-queue-without-fact"
	// A pull request the hive has no move left on asks at "PR in progress ·
	// stuck: needs you". Not a contradiction: counted so the number is seen.
	conflictRuleStuckNeedsYou = "stuck-needs-you"
	// The "Why you" sentence is missing or longer than simpleWhyMax, or the
	// lead button is not an approval.
	conflictRuleAskOffGrammar = "asking-row-off-grammar"
	// conflictRuleAskWithoutDelegate: a row asks and "Let hive decide" is not
	// among its buttons.
	conflictRuleAskWithoutDelegate = "ask-without-let-hive-decide"
	// The signals put a pull request in Review or the merge queue while a check
	// on its head is red. The row reads PR in progress, red
	// (stage_tracker_ci_truth.go); the count names the producers to fix.
	conflictRuleRedPastPR = "ci-red-but-shown-past-pr"
)

// reviewSourceAdoptedDecision marks a review activity whose requires_human
// verdict stageTrackerAdoptHumanDecision re-worded as changes requested.
const reviewSourceAdoptedDecision = "+adopted-decision"

const (
	reviewStateApproved         = "approved"
	reviewStateChangesRequested = "changes_requested"
	reviewStateHumanDecision    = "human_decision"
)

// What one review perspective said (StageTrackerPerspective.Verdict), and the
// perspective whose question is a security sign-off.
const (
	reviewVerdictRequiresHuman = "requires_human"
	reviewVerdictReject        = "reject"
	reviewPerspectiveSecurity  = "security"
)

// simpleSignOffQuestion stands in for a requires_human verdict that recorded
// no question of its own.
const simpleSignOffQuestion = "The review asks for your sign-off"

// simpleOfflineQuestion is the ask on a PR returned to a contributor who is
// no longer there.
const simpleOfflineQuestion = "The contributor is offline and nobody else will fix it"

// unparkedIssueApproval is the direction an Approve records on an issue that
// needs a person but wears no parking label.
const unparkedIssueApproval = "go with the recommendation"

// simpleReviewOwed are the review states in which a reviewer still owes this
// head a verdict.
var simpleReviewOwed = []string{"unassigned", "assigned", "reviewing", "adjudicating", "waiting_ci", reviewStateNotStarted}

// simpleCodeWorked are the code states in which a worker is on this head;
// simpleCodePushed those in which its fix has landed.
var (
	simpleCodeWorked = []string{"fixing", "assigned", "claimed", codeStateRemediating}
	simpleCodePushed = []string{"pushed", codeStateFixPushed, "waiting_ci"}
)

// stageTrackerPRGroupMin is how many issues one pull request covers before the
// Simple view groups them (STAGE_TRACKER_PR_GROUP_MIN in tracker-pr-group.js).
const stageTrackerPRGroupMin = 2

// StageTrackerSimple is a row's resolved state: the Simple view renders from
// it and derives nothing itself.
type StageTrackerSimple struct {
	// Stage is one of the seven column names.
	Stage string `json:"stage"`
	// NeedsDecision is true when a person's answer is the thing owed; the
	// row then always offers one. Never true while a worker owes a step. On
	// a pull request whose head is red and that no worker is offered again it
	// is true at "PR in progress": the question names the red checks.
	NeedsDecision bool `json:"needs_decision"`
	// Fact is one short qualifier of the column: "conflicts", "red",
	// "passed", "12/14".
	Fact             string `json:"fact,omitempty"`
	RequestedChanges string `json:"requested_changes,omitempty"`
	// Checks is, on a draft at "PR in progress", how many of the head's
	// checks have passed, as "90/95": a draft's chevron stays in its column
	// and shows its CI all the same (hivecommons/hive#27710).
	Checks string `json:"checks,omitempty"`
	// Marker is "hold" or "blocked" on a row that waits on neither the hive
	// nor an answer.
	Marker string `json:"marker,omitempty"`
	// Blocked is true on a row that waits on something named by Why, whether
	// it wears the marker or asks for a decision.
	Blocked bool `json:"blocked,omitempty"`
	// Why is the reason behind the decision or the marker. On a row that asks
	// it is one short sentence from a fixed set (stage_tracker_simple_why.go);
	// WhyFull is then the whole reason, for the hover and the opened row.
	Why     string `json:"why,omitempty"`
	WhyFull string `json:"why_full,omitempty"`
	// Facts is, on a row that asks to allow a held CI run, what the person
	// needs to know to answer: the author, the files, whether a workflow file
	// is among them. The page draws it under Why.
	Facts string `json:"facts,omitempty"`
	// Security is true on a pull request that waits for a person's security
	// sign-off: the security check flagged it, or the review's security
	// perspective handed it to a person. The chevron reads "Review" with a
	// security icon. "passed" stands before the icon only when the ask is the
	// check's flag on a ready head, never when it is the review's own verdict
	// or the head is not ready (stageTrackerSetRowFromOutcome).
	Security bool `json:"security,omitempty"`
	// Approve is the row action behind the lead button ("Approve and merge" on
	// a pull request, "Approve" on an issue) when NeedsDecision is true; empty
	// when approving would move nothing.
	Approve string `json:"approve,omitempty"`
	// SendBack is true when a person can send the row back with a note: the
	// decision has an enabled `decide:direction`, and the ask is not an
	// early-stage one. The Simple row draws no button for it: "Give direction"
	// is in the row's menu.
	SendBack bool `json:"send_back,omitempty"`
	// NoDelegate is true when "Let hive decide" is not on offer: the decision
	// has no enabled `decide:delegate`, as on a step only the owner can take.
	// The row then draws no such button.
	NoDelegate bool `json:"no_delegate,omitempty"`
	// WaitsFor is the login of the one person the review's question asks,
	// while that person still has time to answer. The page draws the ask for
	// them and "Waiting for <login>" for everybody else.
	WaitsFor string `json:"waits_for,omitempty"`
	// Answer is what "Let hive decide" answered when it could not decide, or
	// what a worker concluded about the rest of a partly done issue: what
	// the owner must do. Actions then take the place of the two buttons, so
	// the same click is not offered for the same answer.
	// Wait is what a pull request in progress that nobody works on waits for,
	// in the few words the chevron shows after "PR waiting": "offered to a
	// worker", "worker takes it", "hive takes it over from sam". Set on every
	// row that carries pr_wait, from it (StageTrackerPRWait.words). WaitUntil
	// is when that wait ends on its own, where the row names a time, and
	// WaitOverdue says the time passed with the row still waiting.
	Wait string `json:"wait,omitempty"`
	// Claim is set on a claimed issue with nothing to show: "waiting" (handed
	// out, no worker yet), "starting" (its worker's session is alive), "quiet"
	// (the same, silent for a while) or "releasing" (the hive is taking the
	// claim back; the row then stands at Actionable). Empty on a claim with a
	// sign of work (stage_tracker_claim_live.go).
	Claim string `json:"claim,omitempty"`
	// Actor is whose face the lit chevron shows: whoever is on the row, or whom
	// it waits for (stage_tracker_chevron_actor.go). Absent when nobody is named.
	Actor *StageTrackerChevronActor `json:"actor,omitempty"`
	// Word is the one word a row at "PR in progress" carries, and Owed what
	// the pull request still owes, for the hover (stage_tracker_pr_word.go).
	Word        string                     `json:"word,omitempty"`
	Owed        string                     `json:"owed,omitempty"`
	WaitUntil   *time.Time                 `json:"wait_until,omitempty"`
	WaitOverdue bool                       `json:"wait_overdue,omitempty"`
	Answer      string                     `json:"answer,omitempty"`
	Actions     []StageTrackerSimpleAction `json:"actions,omitempty"`
	// Rerun is set on a row that waits only for a CI re-run the hive may not
	// start: the button that opens the failed run on GitHub, drawn with "Let
	// hive decide" (stage_tracker_rerun_refused.go).
	Rerun *StageTrackerRerun `json:"rerun,omitempty"`
	// nextStep is set on a decision the early-stage rule asks for
	// (stage_tracker_next_step.go).
	nextStep *trackerNextStep
	// ruleAsk is the one rule's sentence on a row only the rule made ask
	// (stage_tracker_rule_ask.go).
	ruleAsk string
	// reviewAsks is true when the review's own verdict left the decision to a
	// person, whatever Fact reads (stageTrackerReviewVocabulary).
	reviewAsks bool
	// gateAsk: only a gate label of the hive's own is left (stageTrackerApplyGateAsk).
	gateAsk bool
	// blockerWork says who works on the one item a blocked row waits for
	// (stage_tracker_blocker_work.go).
	blockerWork string
	// stuckOn is, on a row that reads simpleFactStuck, the fact it would have
	// read: "red", "conflicts", "changes requested", "not started".
	stuckOn string
	// Checking is true when a fact the row's outcome relies on was past its
	// named maximum age and could not be re-read (hivecommons/hive#27710,
	// stage_tracker_freshness.go): the lit chevron reads "<Stage> · checking" and the row offers nothing
	// to press. Nothing shown may be out of date.
	Checking bool `json:"checking,omitempty"`
	// checkingSince is, on a row that reads checking, when the stale fact
	// was last read; past stageTrackerCheckingStuckAfter the row reads stuck.
	// checkingOn is that fact's kind (freshnessKindCI, ...).
	checkingSince time.Time
	checkingOn    string
	// Unread is true while the row is as the previous process left it and
	// this one has not read it yet. It offers nothing; the board says why
	// once (StageTrackerResponse.Restart, hivecommons/hive#27873).
	Unread bool `json:"unread,omitempty"`
	// RestoredFrom is, on a row shown as the previous process left it, when
	// the oldest fact it relies on was read (stage_tracker_saved_board.go).
	RestoredFrom *time.Time `json:"restored_from,omitempty"`
	// Outcome is the one rule's answer for the row (hivecommons/hive#27691,
	// pkg/askpolicy): whether a person owes a decision, a plain "Waiting for
	// you", the automatic step the hive is on, or the stuck state. Everything
	// above that concerns asking is set from it (stageTrackerApplyAskPolicy).
	Outcome *StageTrackerOutcome `json:"outcome,omitempty"`
	// Surface is everything the row offers a person: two buttons when it
	// asks, and the same three-entry menu on every row
	// (askpolicy.RowActions). The page draws this and nothing of its own.
	Surface *askpolicy.RowActionSet `json:"surface,omitempty"`
	// Verdict is the one evaluator's answer for the row
	// (hivecommons/hive#28657, stageengine.Evaluate), set while
	// decisions.board_verdict picks the new answer: the ask, the buttons,
	// the hold, readiness, the next action and the row's forge-neutral
	// words, from the same answer the decision endpoint reads. The decision
	// endpoint and the page read it; neither works anything out.
	Verdict *StageTrackerVerdict `json:"verdict,omitempty"`
	// Ready is the verdict's readiness: every technical gate is green, the
	// review is done, and only a person's answer (or the repository's cap)
	// can keep it from merging. Set only from the verdict.
	Ready bool `json:"ready,omitempty"`
	// PR is, on an issue, the covering pull request this state is.
	PR int `json:"pr,omitempty"`
	// Own is true when the decision or the marker is the issue's, not PR's:
	// its own hold, or, where PR covers other issues too, its own question or
	// blocker (stageTrackerKeepOwnAsks).
	Own bool `json:"own,omitempty"`
}

// StageTrackerConsistency counts the contradictions one build resolved, over
// the rows that are not on hold.
type StageTrackerConsistency struct {
	// Rows is how many rows carried at least one contradiction, Resolved how
	// many contradictions they carried, ByRule the count per rule.
	Rows     int            `json:"rows"`
	Resolved int            `json:"resolved"`
	ByRule   map[string]int `json:"by_rule"`
}

// stageTrackerApplyConsistency resolves every row, makes waiting_on_you say
// what the resolved row says, and publishes and logs the counts. It reads the
// finished rows, so it runs after the gates and the merge blockers. After the
// rows are resolved it marks the ones whose facts are past their limit
// (stageTrackerApplyFreshness); every pass below that rewrites a row keeps the
// mark, so none offers a decision on a row that may be out of date.
func (s *Server) stageTrackerApplyConsistency(resp *StageTrackerResponse) {
	resp.Consistency = StageTrackerConsistency{ByRule: map[string]int{}}
	if n := len(resp.droppedClosed); n > 0 {
		resp.Consistency.Rows += n
		resp.Consistency.Resolved += n
		resp.Consistency.ByRule[conflictRuleClosedStillListed] = n
	}
	key := func(repo string, number int) string { return repo + "#" + strconv.Itoa(number) }
	prs := map[string]*StageTrackerItem{}
	now := resp.GeneratedAt
	if now.IsZero() {
		now = time.Now()
	}
	stageTrackerSetBlockedWhy(resp.Items, now)
	hiveID := s.configuredHiveID()
	claimStall := stagelabels.Dwell(stagelabels.Claimed, s.stageDwellOverrides())
	var swarm reviewSwarmState
	if s != nil && s.deps != nil {
		swarm.selfLogins, _ = reviewDeciderLoginsFor(s.deps.Config)
	}
	ruleOn, ruleSettings := s.oneRuleMode() != config.OneRuleModeOff, s.oneRuleSettings()
	// With merge trains switched off (auto_merge.merge_train.enabled: false)
	// no row says it waits for a merge train slot: nothing runs the trains
	// that wait names (hivecommons/hive#28600). An absent configuration keeps
	// the setting's default: trains on.
	trainsDisabled := false
	if s != nil && s.deps != nil && s.deps.Config != nil {
		trainsDisabled = !s.deps.Config.AutoMerge.MergeTrain.IsEnabled()
	}
	conflicts, held := make([][]string, len(resp.Items)), make([]bool, len(resp.Items))
	for i := range resp.Items {
		it := &resp.Items[i]
		it.hiveID = hiveID
		it.trainsDisabled = trainsDisabled
		stageTrackerSetNextStep(it, now, claimStall)
		simple, rules := stageTrackerResolveRow(*it)
		stageTrackerApplyNoProgress(it, &simple)
		stageTrackerApplyOwnerWillDo(it, &simple)
		if ruleOn {
			stageTrackerDrawRuleAsk(*it, &simple, ruleSettings)
		}
		if simple.nextStep != nil {
			it.DecisionNeeded = decisionForNextStep(*it, simple)
		} else if simple.NeedsDecision && (!stageTrackerOffersDecision(it.DecisionNeeded) || simple.ruleAsk != "" && !stageTrackerOffersDelegate(it.DecisionNeeded)) {
			if stageTrackerSupersededAsks(*it) {
				it.DecisionNeeded = decisionForSuperseded(*it, false)
			} else {
				it.DecisionNeeded = decisionForOwed(*it, simple.Why)
			}
		}
		if simple.NeedsDecision {
			simple.SendBack = simple.nextStep == nil && simple.Answer == "" && stageTrackerOffersDirection(it.DecisionNeeded)
			stageTrackerEnsureDelegate(it, simple)
			simple.NoDelegate = !stageTrackerOffersDelegate(it.DecisionNeeded)
			stageTrackerNoEarlyApproval(*it, &simple)
			// A row with an answer asks its own question (a superseded PR's
			// close), not the review's, so it waits for nobody in particular.
			if simple.Answer == "" {
				simple.WaitsFor = stageTrackerAskedLogin(*it, simple, swarm.ignoredDeciderMention, now)
			}
		}
		stageTrackerBlockedNoDelegate(it, &simple)
		s.stageTrackerSettleLoneAsk(it, &simple)
		if stageTrackerNextStepUncontrolled(*it, simple) {
			rules = append(rules, conflictRuleNextStepNoControl)
		}
		if it.Withheld != nil && stageTrackerSaysOnOffer(*it) {
			rules = append(rules, conflictRuleCaptionWithheld)
		}
		it.Simple = &simple
		if stageTrackerOperatorWaitUncontrolled(*it, simple) {
			rules = append(rules, conflictRuleOperatorWaitNoControl)
		}
		if stageTrackerInProgressUnworked(*it, simple) {
			rules = append(rules, conflictRuleUnworked)
		}
		if stageTrackerApprovedStillParked(*it, now) {
			rules = append(rules, conflictRuleApprovedStillParked)
		}
		if s.stageTrackerSetPRWait(it, simple, now) {
			rules = append(rules, conflictRulePRWaitUnowned)
		}
		if stageTrackerWaitDeadlinePast(*it, now) {
			rules = append(rules, conflictRuleWaitDeadlinePast)
		}
		if it.Kind == "issue" && it.Withheld != nil && simple.Stage == simpleStageActionable && !simple.NeedsDecision && !simple.parked() &&
			!slices.ContainsFunc(it.LinkedPRs, stageTrackerHumanGateOpenLinkedPR) {
			rules = append(rules, conflictRuleActionableIdle)
		}
		if it.Kind == "pr" {
			stageTrackerReviewIdle(*it, simple)
		}
		if stageTrackerInReviewUnreviewed(*it, simple) {
			rules = append(rules, conflictRuleUnreviewed)
		}
		if simple.Blocked && github.BlockedReasonMissing(simple.Why) {
			rules = append(rules, conflictRuleBlockedUnexplained)
		}
		if it.Kind == "pr" {
			prs[key(it.Repo, it.Number)] = it
		}
		conflicts[i], held[i] = rules, simple.Marker == simpleMarkerHold
	}
	// A row built from a fact past its named maximum age, or restored from
	// disk and not yet verified, is marked not current before anything
	// downstream reads its ask (hivecommons/hive#27710).
	for i, rules := range stageTrackerApplyFreshness(resp) {
		conflicts[i] = append(conflicts[i], rules...)
	}
	stageTrackerSetWaitingFor(resp.Items, now)
	s.stageTrackerSetWorkNext(resp.Items, now)
	own := map[int]StageTrackerSimple{}
	for i := range resp.Items {
		if it := &resp.Items[i]; it.Kind == "issue" {
			own[i] = *it.Simple
			stageTrackerRidePR(it, func(number int) *StageTrackerItem { return prs[key(it.Repo, number)] })
		}
	}
	stageTrackerKeepOwnAsks(resp.Items, own)
	for _, i := range stageTrackerDrawNestedAsks(resp.Items) {
		conflicts[i] = append(conflicts[i], conflictRuleDecisionUndrawn)
	}
	stageTrackerPointAtAskingBlocker(resp.Items)
	stageTrackerSetBlockerWork(resp.Items, now)
	stageTrackerShortWhys(resp.Items)
	for i := range resp.Items {
		conflicts[i] = append(conflicts[i], stageTrackerAskOffGrammar(resp.Items[i])...)
		if stageTrackerMergeQueueBare(resp.Items[i]) {
			conflicts[i] = append(conflicts[i], conflictRuleMergeQueueBare)
		}
	}
	// Last: the one rule has the final word on whether a row asks.
	for i, rules := range s.stageTrackerApplyAskPolicy(resp) {
		conflicts[i] = append(conflicts[i], rules...)
	}
	for i := range resp.Items {
		stageTrackerSettleClaimed(&resp.Items[i], now)
	}
	stageTrackerSayStuckChecking(resp)
	stageTrackerSettlePRWords(resp.Items)
	stageTrackerSettleReviews(resp.Items)
	stageTrackerSetChevronActors(resp.Items)
	s.stageTrackerSayReleasedDrafts(resp.Items)
	for i, rules := range conflicts {
		if rule := stageTrackerWorkUnanswered(resp.Items[i]); rule != "" {
			rules = append(rules, rule)
		}
		if len(rules) == 0 || held[i] {
			continue
		}
		resp.Consistency.Rows++
		resp.Consistency.Resolved += len(rules)
		for _, rule := range rules {
			resp.Consistency.ByRule[rule]++
		}
	}
	stageTrackerAlignWaiting(resp)
	stageTrackerCountHealth(resp, resp.freshness.restoredAt.IsZero())
	stageTrackerCountBeyondDecisions(resp)
	stageTrackerSayRestart(resp)
	if s != nil && s.deps != nil && s.deps.Logger != nil {
		unread := 0
		if resp.Restart != nil {
			unread = resp.Restart.Unread
		}
		s.deps.Logger.Info("activity monitor rows resolved", "rows", len(resp.Items), "conflicting_rows", resp.Consistency.Rows, "conflicts", resp.Consistency.Resolved, "by_rule", resp.Consistency.ByRule, "unread_since_restart", unread)
	}
}

// stageTrackerRidePR gives an issue the state of its covering pull request:
// one drawn on this row before one drawn under another issue, then one that
// needs a decision, then the furthest along. A hold on the issue itself holds
// the row, a PR drawn under another issue is decided on that issue's row, and
// a PR the issue is only blocked on is not its work: the issue stays blocked.
// It also copies each listed PR's `work` to its nested mirror, and the lead
// PR's to the issue. An issue that reads "checking" stays so in its pull
// request's column: a current pull request does not make the issue's own facts
// current (hivecommons/hive#27710).
func stageTrackerRidePR(it *StageTrackerItem, listed func(number int) *StageTrackerItem) {
	order := []string{simpleStageMerge, simpleStageReview, simpleStageCI, simpleStagePR}
	var lead *StageTrackerSimple
	var leadWork *StageTrackerWork
	leadOwn := false
	for i := range it.LinkedPRs {
		if row := listed(it.LinkedPRs[i].Number); row != nil {
			it.LinkedPRs[i].Work = row.Work
		}
		lp := it.LinkedPRs[i]
		if !stageTrackerHumanGateOpenLinkedPR(lp) {
			continue
		}
		own := lp.DrawnUnder == 0 || lp.DrawnUnder == it.Number
		if !own && it.BlockedOnPR != nil && it.BlockedOnPR.Number == lp.Number {
			continue
		}
		var state StageTrackerSimple
		if row := listed(lp.Number); row != nil && row.Simple != nil {
			state = *row.Simple
		} else {
			pr := stageTrackerLinkedPRRow(it.Repo, lp)
			state, _ = stageTrackerResolveRow(pr)
			stageTrackerReviewIdle(pr, state)
		}
		state.PR = lp.Number
		if !own {
			state.NeedsDecision = false
		}
		better := lead == nil
		switch {
		case better:
		case own != leadOwn:
			better = own
		case state.NeedsDecision != lead.NeedsDecision:
			better = state.NeedsDecision
		default:
			better = slices.Index(order, state.Stage) < slices.Index(order, lead.Stage)
		}
		if better {
			lead, leadOwn, leadWork = &state, own, lp.Work
		}
	}
	if lead == nil {
		return
	}
	if own := it.Simple; own != nil && own.Marker == simpleMarkerHold {
		lead.NeedsDecision, lead.Marker, lead.Why, lead.Fact, lead.Own = false, simpleMarkerHold, own.Why, simpleFactHold, true
	}
	checking := lead.Checking || it.Simple != nil && it.Simple.Checking
	it.Simple = lead
	if checking {
		stageTrackerMarkChecking(it)
	}
	if leadWork != nil {
		it.Work = leadWork
	}
}

// stageTrackerKeepOwnAsks gives an issue back what it asks for itself. The
// Simple view draws the issues fixed by one pull request as short lines under
// that pull request, whose state is on the line above them, so a line is free
// to say that this issue waits on a person, or is blocked, for a reason of its
// own. An issue alone on its pull request has one row and keeps that state,
// unless the issue is parked for a person and the pull request asks nobody.
// A row that reads "checking" gets nothing back: whether the pull request asks
// is one of the facts the hive is still reading.
// own is each issue's state, by index in items, before it rode anything.
func stageTrackerKeepOwnAsks(items []StageTrackerItem, own map[int]StageTrackerSimple) {
	type covering struct {
		repo string
		pr   int
	}
	riders := map[covering]int{}
	for i := range own {
		riders[covering{items[i].Repo, items[i].Simple.PR}]++
	}
	for i, mine := range own {
		it := &items[i]
		s := it.Simple
		if s.PR == 0 || s.Own || s.Checking {
			continue
		}
		if riders[covering{it.Repo, s.PR}] < stageTrackerPRGroupMin {
			// Parked for a person (045) while the pull request asks nobody: the
			// row is the issue's, or the question is on no row at all
			// (hivecommons/hive#27602).
			if it.Stage == trackerNumberIssueDecision && mine.NeedsDecision && !s.NeedsDecision {
				asks := mine
				it.Simple = &asks
			}
			continue
		}
		// Blocked on the pull request that fixes it is not a second wait.
		blocked := mine.Marker == simpleMarkerBlocked && (it.BlockedOnPR == nil || it.BlockedOnPR.Number != s.PR || !strings.EqualFold(it.BlockedOnPR.Repo, it.Repo))
		if !mine.NeedsDecision && !blocked {
			continue
		}
		kept := *s
		kept.NeedsDecision, kept.Marker, kept.Why, kept.Approve = mine.NeedsDecision, mine.Marker, mine.Why, mine.Approve
		kept.SendBack, kept.WaitsFor, kept.NoDelegate = mine.SendBack, mine.WaitsFor, mine.NoDelegate
		kept.Blocked = mine.Blocked
		if mine.Blocked {
			kept.Fact = mine.Fact
		}
		kept.Answer, kept.Actions, kept.nextStep, kept.Own = mine.Answer, mine.Actions, mine.nextStep, true
		it.Simple = &kept
	}
}

// stageTrackerAlignWaiting makes waiting_on_you and the header's list of waits
// follow the resolved rows. An issue riding its PR is added only for a question
// of its own: the PR's own row carries the PR's wait. A question whose only row
// reads "checking" is on neither list yet. The rule may list a row without one.
func stageTrackerAlignWaiting(resp *StageTrackerResponse) {
	waits := map[string]bool{}
	id := func(kind, repo string, number int) string { return kind + "|" + repo + "#" + strconv.Itoa(number) }
	for _, w := range resp.WaitingOnHuman.Items {
		waits[id(w.Type, w.Repo, w.Number)] = true
	}
	drop := map[string]bool{}
	var added []StageTrackerWaitingItem
	underChecking := stageTrackerAsksUnderChecking(resp.Items)
	for i := range resp.Items {
		it := &resp.Items[i]
		if it.Simple == nil {
			continue
		}
		own := id(it.Kind, it.Repo, it.Number)
		switch {
		case !it.Simple.NeedsDecision && !(it.Simple.Outcome != nil && it.Simple.Outcome.Listed) || underChecking[i]:
			it.WaitingOnYou, it.WaitKind = false, ""
			drop[own] = true
		case it.Simple.PR == 0 || it.Simple.Own:
			if !it.WaitingOnYou {
				it.WaitingOnYou, it.WaitKind = true, waitKindOther
			}
			if !waits[own] && (it.NestedUnder == 0 || !waits[id("issue", it.Repo, it.NestedUnder)]) {
				added = append(added, StageTrackerWaitingItem{Repo: it.Repo, Number: it.Number, Type: it.Kind, Kind: it.WaitKind, Since: stageTrackerWaitSince(*it), Who: waitWhoOperator})
			}
		}
	}
	items := slices.DeleteFunc(slices.Clone(resp.WaitingOnHuman.Items), func(w StageTrackerWaitingItem) bool { return drop[id(w.Type, w.Repo, w.Number)] })
	items = append(items, added...)
	if items == nil {
		items = []StageTrackerWaitingItem{}
	}
	stageTrackerSortWaiting(items)
	resp.WaitingOnHuman = StageTrackerWaitingOnHuman{Count: len(items), Items: items}
	yourTurn := resp.WaitingOnHuman
	resp.YourTurn = &yourTurn
}

// stageTrackerResolveRow settles one row's signals and names the ones that
// contradicted each other. When they disagree the first of these wins: on
// hold; a conflict (PR in progress); the hive re-running a failed check (CI,
// even while the last reading of it is still red); a red check or a fix owed
// (PR in progress); CI running; a review running or owed; and then the review
// has passed, so either a person is asked or the item is in the merge queue.
// A red check or a fix that no worker will ever pick up is a person's to
// decide, not a worker's: the row then asks, and still reads PR in progress,
// red, with the failing checks named in the question. No row reads Review or
// Merge queue while a check on its head is red (stageTrackerKeepRedInPR).
func stageTrackerResolveRow(it StageTrackerItem) (StageTrackerSimple, []string) {
	pr := it.Kind == "pr"
	stage := it.Stage
	// A delegated decision moves the row to the stage it should lead to.
	// Once nobody carried it out, the item is where it was.
	if d := it.Decided; d != nil && d.StageBefore > 0 && d.Effect != decidedEffectPending && d.Effect != decidedEffectDeferred && d.Effect != decidedEffectLanded {
		stage = d.StageBefore
	}
	activity := func(a *StageTrackerActivity) StageTrackerActivity {
		if !stageTrackerHumanGateOnHead(a, it.Head) {
			return StageTrackerActivity{}
		}
		return *a
	}
	ci, review, code := activity(it.CIActivity), activity(it.ReviewActivity), activity(it.CodeActivity)
	flight := ""
	if it.MidFlight != nil {
		flight = it.MidFlight.Kind
	}
	blocker := ""
	if it.MergeBlocker != nil {
		blocker = it.MergeBlocker.Kind
	}
	var reasons []string
	if g := it.HumanGate; g != nil {
		reasons = g.Reasons
	}

	ciAllPassed := ci.State == "unknown" && ci.ChecksTotal > 0 && ci.ChecksPassed >= ci.ChecksTotal && ci.ChecksFailed == 0
	conflict := stageTrackerBaseConflict(it)
	pushed := slices.Contains(simpleCodePushed, code.State) || stageTrackerPushPending(it)
	worked := it.LiveHolder != nil || slices.Contains(simpleCodeWorked, code.State)
	// Without a known required set the row's CI state stays "unknown" beside a
	// red check; a red one the merge policy counts is still a push somebody owes.
	// The listing's own failing checks count too: a failed status such as the
	// sign-off check posts no run on the CI track, and that head is as red as
	// any other (hivecommons/hive#28997).
	red := stageTrackerActivityRed(ci) || stageTrackerListingRed(it)
	// Workers are offered the head's mechanical job while the decision waits:
	// the row is theirs until the head is green and up to date.
	// Changes asked for on this head come before any question about it: the row
	// asks nothing and waits for the push, under the usual takeover clock
	// (hivecommons/hive#28794, hivecommons/hive#27321 item 6).
	changesOwed := stageTrackerFixOwed(it)
	deferred := pr && !changesOwed && it.ParkedFix != "" && (conflict || red)
	question := stageTrackerRowQuestion(it, review, conflict || red || worked)
	sentBack := pr && stageTrackerSentBack(it)
	if sentBack || changesOwed {
		question = ""
	}
	fixStage := slices.Contains([]int{trackerNumberFixing, trackerNumberNeedsAuthor, trackerNumberReturned, trackerNumberAdopted}, stage)
	// A fix nobody is coming to make is not a worker's: the hive gave up on
	// it, or its contributor went offline past the grace and the row already
	// asks a person what to do (no decision there means the wait was settled
	// another way: a human claim, an admission, maintainer_policy=never).
	// Neither is a pull request parked on a decision: no lane offers it to a
	// fixer or a reviewer until a person answers (hivecommons/hive#26002).
	// Nor is one whose park was about a commit that is gone: the new head is
	// fixed, checked and reviewed first (hivecommons/hive#28265).
	oldPark := it.guardParkOfOldHead()
	parked := pr && !worked && !deferred && !changesOwed && !oldPark && stage == trackerNumberNeedsDecision && ci.State != "running" && ci.State != "queued" && stageTrackerOffersDecision(it.DecisionNeeded) &&
		(it.Decided == nil || (it.Decided.Effect != decidedEffectPending && it.Decided.Effect != decidedEffectDeferred))
	// A parked pull request's conflict does not move it out of its decision.
	laneConflict := conflict && !parked
	// Nor is one the adjudicator handed to a person: needs-human keeps every
	// fixer away from it (hivecommons/hive#27602).
	handedOff := !oldPark && it.Ownership != nil && it.Ownership.YourTurn && it.Ownership.ReasonCode == OwnershipReasonAdjudicatorHandedOff
	stranded := parked || pr && !worked && (handedOff || stageTrackerHiveFixStalledReason(it) != "" || (it.WaitingOnYou && it.WaitKind == waitKindReturnedOffline && it.DecisionNeeded != nil))
	// A worker found nothing to change and every check passed: the head is
	// finished, so no fix is owed for standing at a fix stage, and it reads
	// as a pushed head does (hivecommons/hive#27329).
	noChangeGreen := pr && it.noChangeWait == noChangeWaitReview
	pushed = pushed || noChangeGreen
	fixOwed := pr && question == "" && !stranded && (worked || changesOwed || sentBack || review.State == reviewStateChangesRequested || (fixStage && !pushed) || stageTrackerBaseMergeOwed(it))

	// The hive re-runs the head's failed checks: nobody owes a push while they
	// run, even while the last reading of them is still red.
	rerunning := pr && !worked && !stranded && !deferred && !it.reasonOnOtherHead && review.State != reviewStateChangesRequested &&
		strings.TrimSpace(it.Reason) == stageengineprstage.StageReasonCIRerunRunning

	// Parked on a person before any review began: no reviewer is coming until
	// the person answers, so the answer is what is owed, not a review.
	parkedBeforeReview := pr && !oldPark && stage == trackerNumberNeedsDecision && review.State == reviewStateNotStarted && flight == "" && slices.Contains(reasons, gateReasonDecision)

	terminal := stage >= stageTrackerHumanGateTerminal || slices.Contains(it.Modifiers, "merged")
	out := StageTrackerSimple{Stage: simpleStageFor(stage, pr)}
	// ready: no machine step is ahead of a person's answer.
	ready := false
	switch {
	case terminal:
	case stageTrackerSupersededAsks(it):
		// Its issue is closed and no worker is coming: draft, red or
		// conflicting, the next step is a person's (hivecommons/hive#27304).
		ready = true
	case it.workerFinding != "":
		// No worker is offered it again: whatever it still needs, the next
		// step is the owner's.
		ready = true
		switch {
		case conflict:
			out.Fact = simpleFactConflicts
		case red:
			out.Fact = simpleFactRed
		}
	case pr && it.baseRedWait != "" && !conflict && question == "":
		// Red only because its base is: no worker can fix it and nobody
		// decides. The blocked marker below says what it waits for.
		ready = true
		out.Stage, out.Fact = simpleStagePR, simpleFactRed
	case pr && laneConflict:
		out.Stage, out.Fact = simpleStagePR, simpleFactConflicts
	case rerunning:
		out.Stage, out.Fact = simpleStageCI, simpleFactRerunning
	case pr && red && !stranded:
		out.Stage, out.Fact = simpleStagePR, simpleFactRed
	case deferred:
		// Stranded for another reason; the offer still makes it a worker's.
		out.Stage, out.Fact = simpleStagePR, simpleFactRed
	case fixOwed:
		out.Stage, out.Fact = simpleStagePR, simpleFactFixOwed
	case pr && slices.Contains(it.Modifiers, modDraft):
		out.Stage, out.Fact = simpleStagePR, simpleFactDraft
	case pr && (ci.State == "running" || ci.State == "queued" || flight == midFlightKindCI || flight == midFlightKindHead):
		out.Stage, out.Fact = simpleStageCI, simpleCount(ci.ChecksPassed, ci.ChecksTotal)
	case pr && !parked && !parkedBeforeReview && (slices.Contains(simpleReviewOwed, review.State) || flight == midFlightKindReview || (pushed && review.State != reviewStateApproved && review.State != reviewStateHumanDecision && question == "")):
		out.Stage, out.Fact = simpleStageReview, simpleCount(review.PerspectivesDone, review.PerspectivesTotal)
		if everyReviewerApproved(review) && stageTrackerCIKnownGreen(&ci) {
			out.Fact = simpleFactPassed
		}
	case pr:
		ready = true
		switch review.State {
		case reviewStateApproved:
			out.Stage = simpleStageMerge
		case reviewStateHumanDecision:
			out.Stage, out.Fact = simpleStageReview, simpleReviewFact(it, review, question)
		}
	case it.LiveHolder != nil:
		out.Stage = simpleStageClaimed
	case stageTrackerCoverMerged(it):
		out.Stage, ready = stageTrackerNextStepColumn(it), it.Claimant == nil
		if out.Stage == "" { // held: the marker says so
			out.Stage = simpleStageActionable
		}
	default:
		ready = stage != stagelabels.Claimed.Number()
	}

	blocked := stageTrackerRowBlocked(it, blocker)
	switch {
	case terminal:
	case it.nextStepMoved != nil || it.nextStep != nil && slices.Contains(nextStepOutranksAsk, it.nextStep.Kind):
		stageTrackerApplyNextStep(it, &out)
	case stageTrackerHeldAside(it) && it.nextStep == nil:
		out.Marker = simpleMarkerHold
		if it.Hold != nil {
			out.Why = strings.TrimSpace(it.Hold.Pill)
		}
	case ready && pr && stageTrackerOnHold(it) && question == "" && it.workerFinding == "" && blocked == "" && !stageTrackerSentinelHeld(it) &&
		!stageTrackerSupersededAsks(it) && !adjudicatorWaiting(it.Ownership) && simpleReviewFact(it, review, question) != simpleFactAsksPerson:
		stageTrackerApplyGateAsk(it, review, &out)
	case ready && pr && question == "" && it.workerFinding == "" && adjudicatorWaiting(it.Ownership) && stageTrackerRowAsks(it, reasons, question, blocked):
		// The adjudicator answers first; the row asks once its time is up and
		// ownership says "your turn". Not the merge queue: the label that
		// called the adjudicator also holds the merge.
		out.Stage, out.Why = simpleStageReview, it.Ownership.Reason
		out.Fact = ""
		if review.State == reviewStateApproved {
			out.Fact = simpleFactPassed
		}
	case ready && stageTrackerRowAsks(it, reasons, question, blocked):
		out.NeedsDecision, out.Why, out.Approve = true, stageTrackerRowWhy(it, question), simpleApproveAction(it, reasons)
		switch {
		case pr:
			out.Stage = simpleStageReview
			if question != "" || review.State == reviewStateApproved || review.State == reviewStateHumanDecision {
				out.Fact = simpleReviewFact(it, review, question)
			}
		case out.Stage != simpleStageOpen:
			// An issue whose pull request is gone has nothing in progress.
			out.Stage = simpleStageActionable
		}
	case it.nextStep != nil:
		stageTrackerApplyNextStep(it, &out)
	case ready && blocked != "":
		out.Marker, out.Why = simpleMarkerBlocked, blocked
	}
	if it.remainderDone && out.NeedsDecision {
		out.Answer, out.Approve, out.Actions = it.workerFinding, "", remainderDoneActions()
	}
	stageTrackerApplySupersededAsk(it, &out)
	// Merge queue means nothing but its turn stands between the row and its
	// merge: a row on hold or blocked goes back to Review, and one waiting for
	// a merge train slot stays here, with the fact saying what it waits for.
	// Read before the stage moves below: the rule counts what was contradicted.
	// With trains disabled no row waits for a slot: the fact is never
	// produced, so the row says what it actually waits for instead
	// (hivecommons/hive#28600).
	queuedButBlocked := !terminal && ready && blocked != "" && (review.State == reviewStateApproved || out.Stage == simpleStageMerge)
	if out.Stage == simpleStageMerge && !terminal {
		switch {
		case out.Marker != "":
			out.Stage, out.Fact = simpleStageReview, simpleFactPassed
		case it.TrainBatch != 0:
			// Its turn has come: the train pull request carries it through
			// the combined CI run, so it waits for no slot.
			out.Fact = simpleFactTestingInBatch
		case !it.trainsDisabled && (stageTrackerWaitsForTrainSlot(it) || stageTrackerHoldsRefreshSlot(it)):
			out.Fact = simpleFactTrainSlot
		}
		if out.Why == "" && out.Stage == simpleStageMerge && it.TrainBatch == 0 && stageTrackerInTrainLine(it.Labels) {
			out.Why = simpleWhyTrainLine
		}
	}

	// A row the early-stage rule moved or answered already says what came of
	// the decision, in more words than the fact has.
	if fact, why := stageTrackerDecisionFact(it, out.NeedsDecision); fact != "" && it.nextStepMoved == nil && out.Answer == "" {
		out.Fact = fact
		if why != "" {
			out.Why = why
		}
	}

	stageTrackerParkedFact(it, &out)
	if deferred && !terminal && out.Stage == simpleStagePR && !out.NeedsDecision && out.Marker == "" {
		out.Fact += ", " + simpleFactDeferred
		if out.Why == "" {
			out.Why = parkedFixDeferredWhy(it)
		}
	}

	// Last, so nothing above can undo it: a head with a red check is in the
	// PR-work stage whatever the review said (stage_tracker_ci_truth.go).
	redRewritten := stageTrackerKeepRedInPR(&out, ci, pr, red, conflict, terminal)
	stageTrackerKeepUnmergeableOutOfReview(&out, review, pr, red, conflict, terminal)
	stageTrackerReviewVocabulary(it, review, &out)
	stageTrackerAskOnlyWhereAllowed(it, &out)
	stageTrackerApplyHeldCI(it, &out, red, conflict, fixOwed, terminal)
	if pr && !terminal && out.Stage == simpleStagePR && slices.Contains(it.Modifiers, modDraft) {
		out.Checks = simpleCount(ci.ChecksPassed, ci.ChecksTotal)
	}

	// The contradictions, read off the signals as they arrived.
	var rules []string
	note := func(rule string, hit bool) {
		if hit {
			rules = append(rules, rule)
		}
	}
	approved := review.State == reviewStateApproved
	owedByWorker := pr && (fixStage || worked || code.State == codeStateUnassigned)
	inReview := stage == trackerNumberReviewPending || stage == stagelabels.Reviewed.Number()
	note(conflictRuleCIUnknownPassed, pr && ciAllPassed)
	note(conflictRuleNoDecisionControl, it.NeedsHuman && !stageTrackerOffersDecision(it.DecisionNeeded) && (it.HumanGate == nil || len(it.HumanGate.Actions) == 0))
	note(conflictRuleHumanAndWorker, it.NeedsHuman && owedByWorker)
	note(conflictRuleNotYourTurn, it.WaitingOnYou && it.Ownership != nil && !it.Ownership.YourTurn)
	note(conflictRuleApprovedFixOwed, approved && owedByWorker)
	note(conflictRuleApprovedRed, approved && red)
	note(conflictRuleConflictInReview, conflict && (approved || inReview || stage == trackerNumberNeedsDecision))
	note(conflictRuleMergeBlocked, pr && queuedButBlocked)
	note(conflictRuleStalledInReview, inReview && slices.Contains(it.Modifiers, modStalled))
	note(conflictRuleDecisionDeferred, deferred && !terminal)
	note(conflictRuleRedPastPR, redRewritten)
	return out, rules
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

// stageTrackerRowQuestion is the question a requires_human verdict asks on the
// row's head when a person's answer is all the review wants: no perspective
// reported a finding, nothing a worker owes comes first, and nobody has
// answered. Such a row must not read as a fix somebody owes.
func stageTrackerRowQuestion(it StageTrackerItem, review StageTrackerActivity, workerOwes bool) string {
	asked := review.State == reviewStateHumanDecision || strings.HasSuffix(review.Source, reviewSourceAdoptedDecision)
	if it.Kind != "pr" || !asked || workerOwes || it.reviewAnswered || it.Stage == trackerNumberAdopted {
		return ""
	}
	if slices.ContainsFunc(review.Perspectives, func(p StageTrackerPerspective) bool {
		return p.Verdict == reviewStateChangesRequested || p.Verdict == "reject"
	}) {
		return ""
	}
	if by, via := stageTrackerHumanGateAnswerer(it); by != "" || via != "" {
		return ""
	}
	if d := it.Decided; d != nil {
		// Work handed to the author's agent is that agent's until it goes
		// silent; a question handed to a person is still the person's.
		handedOver := d.Effect == decidedEffectLanded && it.AuthorKind != authorKindHuman && d.Rule != delegatedecision.RuleReturnToAuthor
		if d.Effect == decidedEffectPending || d.Effect == decidedEffectDeferred || handedOver {
			return ""
		}
	}
	if q := strings.TrimSpace(review.Blocker); q != "" {
		return q
	}
	if d := it.DecisionNeeded; d != nil && strings.TrimSpace(d.Question) != "" {
		return strings.TrimSpace(d.Question)
	}
	return simpleSignOffQuestion
}

// stageTrackerRowAsks reports whether a person's answer is what the row waits
// for. An advisory, an answer already given and an outside blocker are not.
func stageTrackerRowAsks(it StageTrackerItem, reasons []string, question, blocked string) bool {
	if stageTrackerSupersededAsks(it) {
		// A merged pull request replaced this one and the hive will not close
		// it: a person does, draft or not (hivecommons/hive#27304).
		return true
	}
	if it.Advisory != nil || stageTrackerHumanGateInert(it) || stageTrackerWaitStandingMeta(it) {
		return false
	}
	if it.Stage == stagelabels.ReadyForHumanMerge.Number() && it.AdmittedBy != "" && it.HumanMergeReason != stageengineprstage.HumanMergeReasonBreakingChange {
		return false
	}
	if question != "" || it.workerFinding != "" {
		return true
	}
	if stageTrackerDecisionTaken(it) {
		return false
	}
	if stageTrackerFinishedParent(it) {
		return true
	}
	// A blocked issue names what it waits for; approving it moves nothing.
	if blocked != "" && it.Kind == "issue" && it.Stage != trackerNumberIssueDecision {
		return false
	}
	if slices.ContainsFunc(reasons, func(r string) bool { return r != gateReasonHold }) {
		return true
	}
	if it.MergeBlocker != nil && it.MergeBlocker.Kind == mergeBlockerChanges && len(it.ChangesRequestedBy) > 0 {
		// The review passed and only an older change request stands: the
		// author has nothing left to push, so a person answers it.
		return true
	}
	if blocked != "" || it.takeoverDue {
		return false
	}
	return it.NeedsHuman || (it.WaitingOnYou && it.WaitKind != waitKindReturned && (it.WaitKind != waitKindReturnedOffline || it.DecisionNeeded != nil))
}

// The lane's reasons for a pull request that is ready and waits for a
// base-refresh slot, before it is in the merge queue
// (automerge_merge_train_front.go).
const (
	baseRefreshSlotsInUse    = "base-refresh:refresh-slots-in-use"
	baseRefreshGitHubCurrent = "base-refresh:github-requires-current-branch"
)

// stageTrackerHoldsRefreshSlot reports a pull request whose ticket holds its
// base's refresh slot on the current head: the lane is bringing it up to date
// with the base, and it merges once its checks pass on the refreshed head.
func stageTrackerHoldsRefreshSlot(it StageTrackerItem) bool {
	p := it.Preparation
	return p != nil && p.Role == preparationRoleOwner && p.State == preparationStateCurrent && strings.TrimSpace(it.BaseRef) != ""
}

// stageTrackerReChecked reports the front whose current head is the hive's own
// update onto the base (StageTrackerPreparation.Refreshing).
func stageTrackerReChecked(it StageTrackerItem) bool {
	return stageTrackerHoldsRefreshSlot(it) && it.Preparation.Refreshing
}

// simpleTrainMin is how many pull requests make a train whose members show
// their place on the chevron ("Merge queue · 2nd"); the page's
// STAGE_TRACKER_SIMPLE_TRAIN_MIN.
const simpleTrainMin = 2

// stageTrackerMergeQueueBare reports a row that reads "Merge queue" and
// nothing else: at the merge queue, not merging, soaking or merged, with no
// fact and no place in a train of two or more. Such a row does not say when
// it merges (conflictRuleMergeQueueBare). Only a pull request's own row is
// counted (an issue's row speaks for one), and never a row on hold or one
// that asks.
func stageTrackerMergeQueueBare(it StageTrackerItem) bool {
	s := it.Simple
	if s == nil || it.Kind != "pr" || s.Stage != simpleStageMerge || s.Fact != "" || s.Marker != "" || s.NeedsDecision {
		return false
	}
	switch stageByNumber(it.Stage) {
	case stagelabels.PreMergeSoak, stagelabels.MergeQueue:
		return false // the chevron reads "Soaking · 4m left" or "Merging"
	}
	if it.Stage >= stageTrackerHumanGateTerminal {
		return false
	}
	mt := it.MergeTrain
	return mt == nil || mt.Size < simpleTrainMin || mt.Position <= 0
}

// stageTrackerWaitsForTrainSlot reports whether the lane left this head
// waiting for a base-refresh slot, or for the merge another one is making.
func stageTrackerWaitsForTrainSlot(it StageTrackerItem) bool {
	reason := strings.TrimSpace(it.Reason)
	return !it.reasonOnOtherHead && (reason == baseRefreshSlotsInUse || reason == baseRefreshGitHubCurrent || reason == stageengineprstage.StageReasonBaseRefreshMergeGuard)
}

// stageTrackerRowBlocked is what a row waits for outside the hive, "" when
// nothing recorded says so.
func stageTrackerRowBlocked(it StageTrackerItem, blocker string) string {
	switch {
	case it.Kind == "issue" && it.blockedWhy != "":
		return it.blockedWhy
	case it.Kind == "pr" && it.baseRedWait != "":
		return it.baseRedWait
	case len(it.ChangesRequestedBy) > 0 && blocker == mergeBlockerChanges:
		return simpleOldRequest(it)
	case it.BlockedOnPR != nil || len(it.BlockedOn) > 0:
		return github.BlockedSentence(it.Repo, github.BlockedWait{Refs: stageTrackerBlockedRefs(it)}, time.Time{})
	case it.BlockedOwnerReason != "":
		return it.BlockedOwnerReason
	case it.BlockedOutsideReason != "":
		return it.BlockedOutsideReason
	case strings.TrimSpace(it.UnauthorizedStep) != "":
		return "A maintainer must " + strings.TrimSpace(it.UnauthorizedStep) + " on GitHub"
	case it.Blocker != nil && strings.TrimSpace(it.Blocker.Short) != "":
		return strings.TrimSpace(it.Blocker.Short)
	case blocker == mergeBlockerPermission:
		return it.MergeBlocker.Text
	case slices.Contains(it.Modifiers, modUnauthorized):
		return "Waiting for a permission only a maintainer can give."
	case blocker == mergeBlockerBlocked, slices.Contains(it.Modifiers, modBlocked):
		return github.BlockedReasonUnknown
	case stageTrackerTracksOpenChildren(it):
		return stageTrackerOpenChildrenWhy(it)
	}
	return ""
}

// simpleOldRequest names the people whose change request still stands.
func simpleOldRequest(it StageTrackerItem) string {
	if len(it.ChangesRequestedBy) == 0 {
		return ""
	}
	who := make([]string, 0, len(it.ChangesRequestedBy))
	for _, login := range it.ChangesRequestedBy {
		who = append(who, strings.TrimPrefix(strings.TrimSpace(login), "@"))
	}
	return "Old change request from " + strings.Join(who, ", ") + " is still open"
}

// stageTrackerRowWhy is what the person is being asked.
func stageTrackerRowWhy(it StageTrackerItem, question string) string {
	if question != "" {
		return question
	}
	if it.workerFinding != "" {
		return it.workerFinding
	}
	if stageTrackerSentinelHeld(it) {
		for _, d := range it.SentinelDetails {
			if len(d.Paths) > 0 {
				return "Sentinel flagged " + path.Clean(d.Paths[0])
			}
		}
	}
	candidates := []string{simpleOldRequest(it)}
	if d := it.DecisionNeeded; d != nil {
		candidates = append(candidates, d.Question)
	}
	candidates = append(candidates, it.HumanMergeReasonText)
	// The marker reason only restates that a person is needed.
	if why := it.NeedsHumanWhy; why != nil && why.Source != needsHumanSourceMarker {
		candidates = append(candidates, why.Reason)
	}
	if it.Ownership != nil {
		candidates = append(candidates, it.Ownership.Reason)
	}
	for _, c := range candidates {
		if c = strings.TrimSpace(c); c != "" {
			return c
		}
	}
	if it.WaitKind == waitKindReturnedOffline {
		return simpleOfflineQuestion
	}
	return simpleAskUnknown
}

// simpleApproveAction is the existing row action the lead button runs for the
// ask. A pull request the security check flagged takes the approval, not
// "Confirm safe": the approval is the person's review of the flagged head, so
// it takes the alert label off, records the acknowledgment and approves in one
// press (github.PullRequestApprovalOptions.SentinelLabel), where confirming
// alone left the row asking for a second press (hivecommons/hive#27631).
func simpleApproveAction(it StageTrackerItem, reasons []string) string {
	switch {
	case it.Kind == "issue" && stageTrackerWaitsOnTriage(&it):
		return decisionActionAcceptTriage
	case it.Kind == "issue" && it.workerFinding != "":
		// A worker's report that it could not go on proposes nothing to
		// approve: the row offers "Let hive decide" and the menu.
		return ""
	case it.Kind == "pr" && slices.Contains(reasons, gateReasonSentinel):
		return decisionActionApprove
	case it.Kind == "pr" && slices.Contains(reasons, gateReasonMerge):
		return stageTrackerHumanGateMergeVerb(it)
	}
	return decisionActionApprove
}

// stageTrackerOffersDecision reports a decision with at least one answer the
// person can give now.
func stageTrackerOffersDecision(d *StageTrackerDecision) bool {
	return d != nil && slices.ContainsFunc(d.Options, func(o StageTrackerDecisionOption) bool {
		return o.Enabled && (strings.HasPrefix(o.Action, "decide:") || o.Action == decisionActionAcceptTriage)
	})
}

// stageTrackerBaseMergeOwed reports a pull request on a fork that somebody has
// to bring up to date: its base changed workflow files, which GitHub does not
// let the hive push to a fork. The head waits for a push, however green and
// approved it is. It is not a change to workflow files of its own.
func stageTrackerBaseMergeOwed(it StageTrackerItem) bool {
	return it.Kind == "pr" && slices.Contains(stageTrackerReturnedStages, it.Stage) && !it.reasonOnOtherHead &&
		strings.TrimSpace(it.Reason) == stageengineprstage.AutoMergeReasonForkWorkflowUpdate
}

// stageTrackerOffersDelegate reports a decision the hive can be asked to make
// now.
func stageTrackerOffersDelegate(d *StageTrackerDecision) bool {
	return d != nil && slices.ContainsFunc(d.Options, func(o StageTrackerDecisionOption) bool {
		return o.Enabled && o.Action == decisionActionDelegate
	})
}

// stageTrackerEnsureDelegate puts "Let hive decide" on an ask whose decision
// does not list it: every ask carries that button (hivecommons/hive#28269). One
// that lists it switched off keeps it off, and allowing a contributor's CI to
// run has the one button of its own.
func stageTrackerEnsureDelegate(it *StageTrackerItem, row StageTrackerSimple) {
	if it.DecisionNeeded == nil || row.Approve == decisionActionAllowCI ||
		slices.ContainsFunc(it.DecisionNeeded.Options, func(o StageTrackerDecisionOption) bool { return o.Action == decisionActionDelegate }) {
		return
	}
	d := *it.DecisionNeeded
	d.Options = append(slices.Clone(d.Options), decisionDelegateOption(false, "The hive decides under its policy, or says why it leaves it to you"))
	it.DecisionNeeded = &d
}

// stageTrackerOffersDirection reports a decision a person can send back with a
// note now.
func stageTrackerOffersDirection(d *StageTrackerDecision) bool {
	return d != nil && slices.ContainsFunc(d.Options, func(o StageTrackerDecisionOption) bool {
		return o.Enabled && o.Action == decisionActionDirection
	})
}

// stageTrackerAskedLogin is the one person the review's own question names, ""
// when it names nobody or several, or once that person has had it for
// reviewDeciderAnswerWindow: then the row asks everybody. It reads only the
// question ownership would (reviewDeciderQuestion), never Blocker, which can be
// a reviewer's summary: a login there is not who is asked. The dashboard owner
// counts like anybody else here, because the page is read by more people than
// the owner.
func stageTrackerAskedLogin(it StageTrackerItem, simple StageTrackerSimple, ignored func(string) bool, now time.Time) string {
	a := it.ReviewActivity
	if it.Kind != "pr" || !simple.reviewAsks || a == nil || a.Since == nil || now.Sub(*a.Since) >= reviewDeciderAnswerWindow {
		return ""
	}
	if o := it.Ownership; o != nil && o.YourTurn && strings.Contains(o.Reason, reviewDeciderLapsedPhrase) {
		return ""
	}
	return reviewQuestionDecider(a.askedQuestion, it.Author, ignored)
}

// decisionForOwed is the generic ask, for a row that needs a person and
// matched none of stageTrackerDecisionForRow's cases. needs_human follows the
// ownership decision while those cases read the stage and the pills, so an
// issue the stage engine has not placed (or one the hive verified as done but
// could not close) read "Needs human" and offered nothing to press.
func decisionForOwed(it StageTrackerItem, why string) *StageTrackerDecision {
	approve := decisionOption(decisionActionApprove, "Approve", true, "")
	approve.Consequence = "Records your approval; the hive carries on"
	d := &StageTrackerDecision{Question: why, Since: it.StageSince, AskedBy: decisionAskedByLane, BlockerReason: strings.TrimSpace(it.Reason),
		Options: []StageTrackerDecisionOption{decisionDelegateOption(false, "The hive decides under its policy, or says why it leaves it to you"), approve, decisionHoldOption(false)}}
	if it.Kind == "pr" {
		d.Options = decisionApplyCIGate(d.Options, it, stageTrackerHumanGateCIState(it))
	}
	// A question already asked keeps its words and its other options, which
	// say why they are off.
	if asked := it.DecisionNeeded; asked != nil {
		merged := *asked
		merged.Options = slices.Clone(d.Options)
		for _, o := range asked.Options {
			if !slices.ContainsFunc(d.Options, func(have StageTrackerDecisionOption) bool { return have.Action == o.Action }) {
				merged.Options = append(merged.Options, o)
			}
		}
		return &merged
	}
	return d
}
