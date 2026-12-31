package dashboard

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The last word on whether a row asks (hivecommons/hive#27691).
//
// Many places upstream conclude "a person is needed": the lane reasons, the
// stage, ownership, the human-need class, the decision offerings, the row
// resolver. stageTrackerApplyAskPolicy runs after all of them, states the
// finished row's facts to the one rule (pkg/askpolicy) and sets the row from
// its answer: the pill and the two buttons only on one of the five decisions,
// a plain "Waiting for you" line, the stuck state, or nothing. Every row an
// upstream derivation made ask against the rule is counted
// (conflictRuleAskOutsideRule), so the number names what is left to delete
// upstream and can be driven to zero.

const (
	// conflictRuleAskOutsideRule: something upstream made the row ask for a
	// thing the rule says the hive does itself. The row does not ask.
	conflictRuleAskOutsideRule = "ask-outside-the-rule"
	// conflictRuleRuleAsksUndrawn: the rule says a person owes a decision and
	// no upstream derivation gave the row something to press. Counted to be
	// seen; the row is left as it is.
	conflictRuleRuleAsksUndrawn = "rule-asks-but-nothing-to-press"
	// conflictRulePassedWithoutGreenCI: the row read "Review · passed", or
	// offered an approval, without positive knowledge that the checks on its
	// current head are green: they are running, red, missing, stale or
	// another head's. Under enforce the row reads CI, red or checking and
	// offers no approval (hivecommons/hive#27736). Expected to be zero.
	conflictRulePassedWithoutGreenCI = "passed-without-green-ci"
)

// simpleFactChecking is the fact of a pull request whose checks on the
// current head are not known: not passed, not red, not running. It is also
// the one word a not-current row's chevron carries after its stage name
// (stage_tracker_freshness.go, hivecommons/hive#27710): "CI · checking".
const simpleFactChecking = "checking"

// simpleFactStuckHive is the fact of a row in the stuck state: the hive's
// steps are spent. It is the hive's failure and carries no pill.
const simpleFactStuckHive = "stuck"

// ownerQuestionReason is the blocker reason of an issue held on a question a
// person was asked in its comments.
const ownerQuestionReason = "held: decision-needed"

// optionsWhenOffered is how many options a row that says "owner must choose
// an option" is counted as offering; the row does not carry the list.
const optionsWhenOffered = 2

// StageTrackerOutcome is the rule's answer for a row, as the page reads it.
type StageTrackerOutcome struct {
	// State is one of askpolicy's states: asks, waiting-for-you,
	// waiting-outside, moving, stuck, held, done.
	State string `json:"state"`
	// Ask is the decision kind when State is "asks".
	Ask string `json:"ask,omitempty"`
	// Line is the one sentence that says where the row is.
	Line string `json:"line,omitempty"`
	// Step is the automatic step the hive is on, when it is on one.
	Step string `json:"step,omitempty"`
	// Tried lists what the hive did before a row became stuck.
	Tried []string `json:"tried,omitempty"`
	// Checking is true when nothing says the current head's checks are green
	// (they are missing, stale or another head's): the chevron reads
	// "checking" and the row offers no approval.
	Checking bool `json:"checking,omitempty"`
	// RunApproval is true when approving allows a workflow run only.
	RunApproval bool `json:"run_approval,omitempty"`
	// Temporary marks the request for a re-review while a person’s review stands.
	Temporary bool `json:"temporary,omitempty"`
	// ownerWait is the kind of a plain "Waiting for you".
	ownerWait askpolicy.OwnerWaitKind
}

func stageTrackerOutcomeOf(o askpolicy.Outcome) *StageTrackerOutcome {
	out := &StageTrackerOutcome{State: string(o.State), Line: o.Line()}
	if o.Ask != nil {
		out.Ask, out.RunApproval, out.Temporary = string(o.Ask.Kind), o.Ask.RunApproval, o.Ask.Temporary
	}
	if o.Wait != nil {
		out.ownerWait = o.Wait.Kind
	}
	if o.Step != nil {
		out.Step = string(o.Step.Kind)
	}
	if o.Stuck != nil {
		out.Tried = o.Stuck.Tried
	}
	return out
}

// oneRuleMode is decisions.one_rule.mode for this server; a server with no
// configuration does not consult the rule.
func (s *Server) oneRuleMode() string {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return config.OneRuleModeOff
	}
	return s.deps.Config.Decisions.OneRuleMode()
}

func (s *Server) oneRuleSettings() askpolicy.Settings {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return askpolicy.DefaultSettings()
	}
	return s.deps.Config.Decisions.OneRuleSettings()
}

// stageTrackerApplyAskPolicy sets every row from the one rule's answer and
// returns, per item index, the rules the row broke. A row says what the rule says in report mode too: that mode
// leaves the labels on GitHub alone, and a row GitHub still parks keeps its ask
// (hivecommons/hive#27810).
func (s *Server) stageTrackerApplyAskPolicy(resp *StageTrackerResponse) map[int][]string {
	now := resp.GeneratedAt
	if now.IsZero() {
		now = time.Now()
	}
	mode := s.oneRuleMode()
	if mode == config.OneRuleModeOff {
		return nil
	}
	settings := s.oneRuleSettings()
	key := func(repo string, number int) string { return repo + "#" + strconv.Itoa(number) }
	outcomes := make([]*askpolicy.Outcome, len(resp.Items))
	prs := map[string]int{}
	// ciOf is what is known of the checks on each pull request's head.
	ciOf := map[int]askpolicy.CIState{}
	// conflictOf is whether each pull request conflicts with its base: no
	// check runs on such a head, so its unknown CI is not "checking"
	// (hivecommons/hive#28997).
	conflictOf := map[int]bool{}
	// One check failing on several open pull requests at once is one problem,
	// not one stuck row each: those rows wait for its fix.
	shared := stageTrackerSharedCIFailures(resp.Items, settings.Limits.SharedCIFailureMinPRs)
	for i := range resp.Items {
		it := &resp.Items[i]
		if it.Simple == nil {
			continue
		}
		it.Simple.RequestedChanges = it.RequestedChanges.Summary()
		facts := stageTrackerAskFacts(*it)
		if it.Kind == "pr" && facts.CI == askpolicy.CIRed {
			facts.SharedCIFailure = askpolicy.OnlySharedCIFailures(stageTrackerFailingChecks(*it), shared)
			if facts.SharedCIFailure != "" {
				facts.SharedCIFixRef = stageTrackerSharedCIFixRef(*it, resp.Items)
			}
		}
		if it.Kind == "pr" {
			ciOf[i], conflictOf[i] = facts.CI, facts.Conflicting
		}
		o := settings.Resolve(facts, stageTrackerAskTried(*it))
		if w := it.PRWait; w != nil && w.State == prWaitStuck && (o.State == askpolicy.StateMoving || o.State == askpolicy.StateOutsideWait) {
			// The rule's facts know nothing of the lane's turn count, so it
			// would name a step no worker is coming for.
			o = askpolicy.Outcome{State: askpolicy.StateStuck, Stuck: &askpolicy.Stuck{Obstacle: "no worker can take it: " + w.For, Tried: []string{}}}
			if w.retry {
				o.Stuck.Obstacle = w.For + ", and " + w.Then
			}
		}
		outcomes[i] = &o
		if it.Kind == "pr" {
			prs[key(it.Repo, it.Number)] = i
		}
	}
	broke := map[int][]string{}
	for _, i := range stageTrackerPRsFirst(resp.Items) {
		it := &resp.Items[i]
		if it.Simple == nil || outcomes[i] == nil {
			continue
		}
		if it.Simple.Checking {
			// A row whose facts are past their limit offers nothing to press
			// and carries no outcome: it is counted as still being checked,
			// never by the answer its stale facts would give
			// (hivecommons/hive#27710).
			kind := askpolicy.KindIssue
			if it.Kind == "pr" || it.Simple.PR != 0 {
				kind = askpolicy.KindPR
			}
			surface := askpolicy.RowActions(kind, false)
			it.Simple.Surface = &surface
			continue
		}
		if it.Simple.gateAsk {
			// The rule asks nothing about a head that is ready; the label on
			// GitHub still stops the merge until a person takes it off.
			parked, surface := askpolicy.Outcome{State: askpolicy.StateParked}, askpolicy.RowActions(askpolicy.KindPR, true)
			outcomes[i], it.Simple.Surface = &parked, &surface
			it.Simple.Outcome = &StageTrackerOutcome{State: string(askpolicy.StateParked), Line: it.Simple.Answer}
			continue
		}
		o := *outcomes[i]
		// An issue whose row shows its pull request's state reads that pull
		// request's answer, unless the state is the issue's own.
		if it.Kind == "issue" && it.Simple.PR != 0 && !it.Simple.Own {
			if j, ok := prs[key(it.Repo, stageTrackerNewestLivePR(*it, resp.Items, prs, key))]; ok && outcomes[j] != nil {
				if pr := &resp.Items[j]; pr.Number == it.Simple.PR && it.Simple.NeedsDecision && pr.Simple.NeedsDecision && !pr.Simple.Checking {
					// Its pull request asks, and the pull request's row, settled
					// above, says why and carries the buttons. The issue's row
					// is the one people see, so it is the same row
					// (hivecommons/hive#27991).
					row := *pr.Simple
					row.PR, it.Simple, outcomes[i] = it.Simple.PR, &row, outcomes[j]
					continue
				}
				it.Simple.RequestedChanges = resp.Items[j].RequestedChanges.Summary()
				o = *outcomes[j]
				outcomes[i] = &o
			}
		}
		// "Passed" and an approval need positive knowledge that the checks on
		// the current head are green. The row follows the pull request it
		// shows: its own, or the one an issue's row rides.
		ci, isPR := ciOf[i]
		conflicting := conflictOf[i]
		if it.Kind == "issue" && it.Simple.PR != 0 && !it.Simple.Own {
			if j, ok := prs[key(it.Repo, it.Simple.PR)]; ok {
				ci, isPR = ciOf[j]
				conflicting = conflictOf[j]
			}
		}
		withheld := isPR && ci != askpolicy.CIGreen && stageTrackerClaimsPassed(*it.Simple)
		if withheld {
			broke[i] = append(broke[i], conflictRulePassedWithoutGreenCI)
		}
		// This one is a row saying something untrue, not a change of who is
		// asked, so it is corrected in report mode too, under its own setting.
		withheld = withheld && s.onePassedNeedsGreenCI()
		asked := it.Simple.NeedsDecision
		switch {
		case asked && !o.Asks():
			broke[i] = append(broke[i], conflictRuleAskOutsideRule)
		case !asked && o.Asks():
			broke[i] = append(broke[i], conflictRuleRuleAsksUndrawn)
		}
		it.Simple.Outcome = stageTrackerOutcomeOf(o)
		it.Simple.Outcome.Checking = isPR && ci == askpolicy.CIUnknown && !o.Asks() && o.State == askpolicy.StateMoving &&
			it.Simple.Fact != simpleFactDraft && // a draft waits for its author, whatever its checks say
			!conflicting // nothing checks a branch that cannot merge: the conflict is what it waits on
		if withheld {
			// Ahead of everything below, a parked row included: no approval
			// of a review is offered on a head whose checks are not known to
			// be green. An ask the rule itself makes ahead of readiness (a
			// security flag, a trust hold) stays, without the word "passed".
			stageTrackerWithholdPassed(it.Simple, ci, stageTrackerHeadCI(resp.Items, prs, key, *it), o.Asks())
			it.Simple.Outcome.Checking = ci == askpolicy.CIUnknown
			if !o.Asks() {
				// The row said a person was owed; say what the hive is doing.
				it.Simple.Why, it.Simple.WhyFull = o.Line(), ""
			}
		} else if parked, asks := stageTrackerPark(*it, o); asks {
			// The rule asks nobody, and the item is still parked on GitHub with
			// its question: no lane touches it until a person lifts the park,
			// so the row keeps the ask and says why.
			outcomes[i] = &askpolicy.Outcome{State: askpolicy.StateParked}
			it.Simple.Outcome = &StageTrackerOutcome{State: string(askpolicy.StateParked), Line: stageTrackerParkedLine(*it, o)}
		} else {
			if parked {
				// Parked with no question a person has to answer: the hive's
				// own failure, counted as stuck (hivecommons/hive#29211).
				o = askpolicy.Outcome{State: askpolicy.StateStuck, Stuck: &askpolicy.Stuck{Obstacle: "still parked on GitHub", Tried: []string{}}}
				outcomes[i], it.Simple.Outcome = &o, stageTrackerOutcomeOf(o)
			}
			stageTrackerSetRowFromOutcome(it.Simple, o)
			stageTrackerSayOpenWait(it, o, now)
		}
		if o.Asks() && !it.Simple.NeedsDecision {
			// The row cannot be answered now: it says what it waits for,
			// never a reason to press a button it does not have.
			unready := stageTrackerUnansweredAsk(*it)
			outcomes[i] = &unready
			it.Simple.Outcome = &StageTrackerOutcome{State: string(unready.State), Line: unready.Line()}
		}
		shown := stageTrackerShownPR(resp.Items, prs, key, *it)
		stageTrackerSayPermission(it.Simple, s.stageTrackerPermissionBlock(shown))
		s.stageTrackerSayRerun(it.Simple, shown)
		kind := askpolicy.KindIssue
		if it.Kind == "pr" || it.Simple.PR != 0 {
			kind = askpolicy.KindPR
		}
		surface := askpolicy.RowActions(kind, it.Simple.NeedsDecision)
		if it.Kind == "issue" && !it.Simple.NeedsDecision && stageTrackerHasLabel(it.Labels, github.BlockedLabel) {
			surface = surface.WithUnblock()
		}
		if it.Simple.Approve == decisionActionAllowCI {
			surface = askpolicy.RunApprovalActions()
		}
		it.Simple.Surface = &surface
	}
	// The rows are counted once the list of decisions is settled
	// (stageTrackerCountHealth).
	resp.Health = &askpolicy.Health{}
	resp.Health.NoteFailing(s.countFailing(resp.Items, resp.GeneratedAt))
	return broke
}

// stageTrackerPRsFirst is the order the rows are settled in: every pull
// request before the issues that show one.
func stageTrackerPRsFirst(items []StageTrackerItem) []int {
	order := make([]int, 0, len(items))
	for _, pr := range []bool{true, false} {
		for i := range items {
			if (items[i].Kind == "pr") == pr {
				order = append(order, i)
			}
		}
	}
	return order
}

// stageTrackerSetRowFromOutcome makes the row say what the rule says. A row
// the rule lets ask keeps the pill, buttons and sentence the resolver gave
// it; any other row loses them.
func stageTrackerSetRowFromOutcome(row *StageTrackerSimple, o askpolicy.Outcome) {
	if o.Asks() {
		if o.Ask.Kind == askpolicy.AskPRUntrustedAuthor && row.Fact == simpleFactFixPushed {
			row.Fact, row.WaitsFor = simpleFactPassed, ""
			row.Why, row.WhyFull = o.Ask.Reason, o.Ask.Reason
		}
		if o.Ask.Review && row.NeedsDecision && row.Stage == simpleStageReview {
			// The review's verdict asks: the row says its question, whole.
			row.Why, row.WhyFull = o.Ask.Reason, ""
			if o.Ask.Kind == askpolicy.AskPRSecurity {
				// A security sign-off is the owner's, whoever the question
				// names.
				row.WaitsFor = ""
			}
		}
		return
	}
	asked := row.NeedsDecision
	row.NeedsDecision, row.Approve, row.SendBack, row.WaitsFor, row.Security = false, "", false, "", false
	switch o.State {
	case askpolicy.StateOwnerWait:
		row.Why, row.WhyFull, row.Blocked = o.Line(), "", true
		row.Answer, row.Actions = "", nil
	case askpolicy.StateStuck:
		// Stuck never looks like a routine question: no pill, no lead
		// button, and no "Let hive decide", since by definition the hive has
		// no further step. The row's menu stays.
		row.Fact, row.Why, row.WhyFull = simpleFactStuckHive, o.Line(), ""
		row.Answer, row.Actions, row.NoDelegate = "", nil, true
	case askpolicy.StateHeld:
		if row.Marker == "" {
			row.Marker = simpleMarkerHold
		}
	default:
		if asked {
			// The row said a person was owed; say what the hive is doing.
			row.Why, row.WhyFull = o.Line(), ""
			row.Answer, row.Actions = "", nil
			if row.Fact == simpleFactStuck {
				row.Fact = row.stuckOn
			}
		}
	}
}

// stageTrackerAskFacts states a finished row's facts to the rule. It reads
// what the build already settled (the resolved row, the activities on the
// head, the merge blocker, the lane reason) and concludes nothing itself.
func stageTrackerAskFacts(it StageTrackerItem) askpolicy.Facts {
	row := it.Simple
	f := askpolicy.Facts{}
	f.Finished = it.Stage >= stageTrackerHumanGateTerminal || slices.Contains(it.Modifiers, "merged")
	gateRecord, parkLabel := false, false
	for _, label := range it.Labels {
		if name := strings.TrimSpace(label); strings.EqualFold(name, askpolicy.LabelStuck) || strings.EqualFold(name, askpolicy.LabelAdjudicating) {
			gateRecord = true
		}
		if askpolicy.IsParkLabel(label) {
			parkLabel = true
		}
	}
	// A person's hold. A park label the hive wrote beside its stuck or
	// hand-off record is not one: the record says whose it is.
	f.Held = stageTrackerHeldAside(it) || (row != nil && row.Marker == simpleMarkerHold)
	if it.rerunRefused {
		f.OwnerOnlyStep = rerunRefusedStep
	}
	if it.workerFinding != "" || it.hiveFixStalled != "" {
		f.WorkerFailed = true
	}
	if owner := strings.TrimSpace(it.BlockedOwnerReason); owner != "" {
		f.OwnerOnlyStep = owner
	}
	if it.noProgress != "" {
		f.OwnerOnlyStep = it.noProgress
	}
	if it.ownerWillDo {
		// The owner took the step: nothing else about the item is asked.
		return askpolicy.Facts{Kind: stageTrackerAskKind(it), Finished: f.Finished, Held: f.Held, OwnerOnlyStep: ownerWillDoStep}
	}
	if it.Kind != "pr" {
		f.Kind = askpolicy.KindIssue
		f.TriagePending = it.triageWaiting || it.WaitKind == waitKindTriage
		asked := row != nil && row.NeedsDecision
		if asked {
			f.ChoiceOwed = true
			if row.Fact == simpleFactOwnerChooses {
				f.Options = optionsWhenOffered
			}
			// A worker's "could not finish" note is not a proposal, whatever it
			// recommends.
			if d := it.DecisionNeeded; d != nil && it.workerFinding == "" && strings.Contains(strings.ToLower(d.Question+" "+d.Blocker+" "+d.Detail), "recommend") {
				f.Recommendation = true
			}
			if it.likelyDone || stageTrackerAsksVerifiedDone(it, it.Labels) {
				// The hive proposes to close it: a choice with a
				// recommendation. No worker is offered such an issue, so
				// nothing moves it until the answer.
				f.Recommendation = true
			}
			if row.Stage == simpleStageClaimed {
				// "Release it?" is not a question: a quiet claim is released
				// at its limit.
				f.ChoiceOwed, f.ClaimLapsed = false, true
			}
		}
		if step := it.nextStep; step != nil && (step.Kind == nextStepTriage || step.Kind == nextStepGate) {
			// A maintainer's first look, and the hive's own proposal waiting
			// to be accepted before any work starts: both are triage.
			f.TriagePending = true
		}
		if d := it.DecisionNeeded; d != nil && strings.HasPrefix(strings.TrimSpace(d.BlockerReason), ownerQuestionReason) {
			f.OwnerQuestion = it.URL
		}
		switch {
		case strings.TrimSpace(it.BlockedOutsideReason) != "":
			event := strings.TrimPrefix(strings.TrimSpace(it.BlockedOutsideReason), stageTrackerBlockedOutsidePrefix+": ")
			f.BlockedOn, f.OutsideEvent = strings.TrimPrefix(event, "waiting on "), true
		case it.BlockedOnPR != nil:
			f.BlockedOn = "#" + strconv.Itoa(it.BlockedOnPR.Number)
		case len(it.BlockedOn) > 0:
			f.BlockedOn = strings.Join(it.BlockedOn, ", ")
		case f.OwnerOnlyStep == "" && (row != nil && row.Marker == simpleMarkerBlocked || stageTrackerIssueBlocked(it)):
			// The `blocked` label keeps the issue from every worker, whatever a
			// worker reported: it is never on offer while it stands.
			f.BlockedOn = "something its block does not name"
		}
		f.HasOpenPR = row != nil && row.PR != 0
		f.DoneUnverified = stageTrackerSaysDone(it)
		if it.Withheld != nil {
			f.NotOffered = "no worker is offered it: " + strings.TrimSpace(it.Withheld.Short)
		}
		if parkLabel && !gateRecord && !f.TriagePending && !(f.ChoiceOwed && (f.Options > 0 || f.Recommendation)) && f.OwnerOnlyStep == "" && f.OwnerQuestion == "" {
			// A park label left on an issue the rule does not ask about is
			// somebody's own mark: it reads as their hold until it is lifted.
			f.Held = true
		}
		return f
	}

	f.Kind = askpolicy.KindPR
	switch {
	case it.hiveAuthored:
		f.Author = askpolicy.TrustHive
	case it.authorTrusted || it.laneTakesAuthor:
		f.Author = askpolicy.TrustTrusted
	default:
		f.Author = askpolicy.TrustUntrusted
	}
	f.Draft = slices.Contains(it.Modifiers, modDraft)
	review := StageTrackerActivity{}
	if stageTrackerHumanGateOnHead(it.ReviewActivity, it.Head) {
		review = *it.ReviewActivity
	}
	blocker := ""
	if it.MergeBlocker != nil {
		blocker = it.MergeBlocker.Kind
	}
	f.Conflicting = it.baseConflict || it.ConflictsWithBase || blocker == mergeBlockerConflict || slices.Contains(it.Modifiers, modNeedsRebase) ||
		(row != nil && (row.Fact == simpleFactConflicts || row.stuckOn == simpleFactConflicts))
	f.BaseRed = it.baseRedWait != ""
	// CI is read from the checks on the current head. Green is positive
	// knowledge only: checks that are missing, stale or another head's leave
	// CI unknown, whatever column the resolved row stands in. The row may
	// still say red or running where the checks say nothing.
	var ci *StageTrackerActivity
	if stageTrackerHumanGateOnHead(it.CIActivity, it.Head) {
		ci = it.CIActivity
	}
	switch {
	case ci != nil && stageTrackerActivityRed(*ci):
		f.CI = askpolicy.CIRed
	case stageTrackerCIKnownGreen(ci):
		f.CI = askpolicy.CIGreen
	case stageTrackerCIGateState(ci) == gateCIRunning:
		f.CI = askpolicy.CIPending
	case stageTrackerListingRed(it):
		// The listing's verdict on the current head: a failed status such as
		// the sign-off check has no check run on the CI track, and the row is
		// red, not "checking" (hivecommons/hive#28997).
		f.CI = askpolicy.CIRed
	case row == nil:
		f.CI = askpolicy.CIUnknown
	case row.Fact == simpleFactRed || row.stuckOn == simpleFactRed || strings.HasPrefix(row.Fact, simpleFactRed+","):
		f.CI = askpolicy.CIRed
	case row.Stage == simpleStageCI:
		f.CI = askpolicy.CIPending
	default:
		f.CI = askpolicy.CIUnknown
	}
	f.ReviewFinished = review.State == reviewStateApproved || review.State == reviewStateHumanDecision
	f.RequestedChangesChecked = it.RequestedChanges.Settled()
	stageTrackerSetChangeRequests(it, review, &f)
	f.NoReviewComing = it.reviewByPerson
	// Only a finding that blocks the merge asks. An informational notice (a
	// trusted author, no label) says itself that the merge is not blocked.
	f.SentinelFlag = stageTrackerSentinelHeld(it)
	if review.State == reviewStateHumanDecision && !it.reviewAnswered {
		// The review's own question, when it recorded one, is for the owner:
		// the ask is that question, never a note to the author.
		f.ReviewOwnerQuestion, f.ReviewRiskHigh = strings.TrimSpace(review.askedQuestion), review.askedRiskHigh
		if stageTrackerSecurityAsks(review) {
			f.SecurityReviewRequiresPerson = true
		} else if f.ReviewOwnerQuestion != "" || !f.ChangesRequested {
			f.ReviewRequiresPerson = true
		}
		if f.ReviewOwnerQuestion == "" && f.ReviewRequiresPerson {
			f.ReviewOwnerQuestion = stageTrackerOwnerQuestion(review.Blocker)
		}
	}
	f.OwnerApproved = stageTrackerOwnerApproved(it)
	f.Superseded = stageTrackerSupersededAsks(it)
	if reason := strings.TrimSpace(it.HumanMergeReason); reason != "" {
		f = askpolicy.ApplyReason(f, reason)
	}
	if it.ManualMerge && f.MergeKind == "" {
		f.MergeKind = askpolicy.MergeKindManualPolicy
	}
	if !it.reasonOnOtherHead {
		reason := strings.TrimSpace(it.Reason)
		if stageTrackerBaseMergeOwed(it) {
			f.Conflicting, reason = true, ""
		}
		// A review verdict's reason (bare or human-approved, hivecommons/hive#28611) is read from the review itself, above.
		if !reasonIsReviewerQuestion(reason) && !(reason == simpleReasonNeedsHumanLabel && it.guardParkOfOldHead() && !f.ReviewFinished) {
			f = askpolicy.ApplyReason(f, reason)
		}
	}
	if f.Unreadable == "" {
		readFailures.clear(readFailureKey(it))
	} else if !readFailures.stands(readFailureKey(it), time.Now()) {
		// One read that failed, or one the hive has not made since it
		// started, is read again; only a failure that stays is a person's.
		f.SecurityUnknown = false
	}
	// What GitHub was seen holding outranks the lane's reason, which can be
	// a pass old: the runs may have started since.
	f.WorkflowRunNeedsApproval = false
	if held := stageTrackerHeldCI(it); held != nil {
		f.WorkflowRunHeld = true
		f.WorkflowRunNeedsApproval, f.WorkflowRunIsPersons = held.Asks, held.Asks
	}
	if gateRecord && parkLabel {
		f.Held = stageTrackerHeldAside(it)
	}
	if !f.Untrusted() && f.MergeKind == "" && everyReviewerApproved(review) {
		// Nobody is asked about it, so nothing waits for the hive's own
		// summary of the verdicts: the review is finished.
		f.ReviewFinished = true
	}
	if f.BaseRed {
		// The base-red wait names the tracker the head's shared failure is
		// filed under, the same way the shared-CI wait does. It has no rows
		// beside it to read a fix pull request from, so it names the tracker
		// alone.
		f.SharedCIFixRef = stageTrackerBaseRedFixRef(it)
	}
	return stageTrackerHeldKinds(it, f)
}

// stageTrackerBaseRedFixRef is the open `[shared-ci]` tracker a base-red
// row's head is deferred to ("#N"): the incident number the stage engine
// recorded in the row's reason, or the standing deferral's. "" when neither
// names one.
func stageTrackerBaseRedFixRef(it StageTrackerItem) string {
	n := 0
	if !it.reasonOnOtherHead {
		reason, _ := stagelabels.HumanApprovedReason(it.Reason)
		if rest, ok := strings.CutPrefix(strings.TrimSpace(reason), stageengineprstage.StageReasonSharedCIIncident); ok {
			n, _ = strconv.Atoi(strings.TrimSpace(rest))
		}
	}
	if n <= 0 && it.Deferral != nil {
		n = it.Deferral.Incident
	}
	if n <= 0 {
		return ""
	}
	return "#" + strconv.Itoa(n)
}

// stageTrackerAskTried is what the hive already did about the row, as far as
// the row carries it: a spent stall budget, a fix lane that gave up, or the
// stuck record on GitHub mean every step is spent. The hand-off record means
// every step but the adjudicator's, which has not ruled yet.
func stageTrackerAskTried(it StageTrackerItem) askpolicy.Tried {
	wears := func(want string) bool {
		return slices.ContainsFunc(it.Labels, func(label string) bool {
			return strings.EqualFold(strings.TrimSpace(label), want)
		})
	}
	stuckLabel := wears(askpolicy.LabelStuck)
	if !stuckLabel && wears(askpolicy.LabelAdjudicating) {
		return askpolicy.StepsSpent()
	}
	spent := stuckLabel || it.hiveFixStalled != "" || (it.StallBudget > 0 && it.StallCycles >= it.StallBudget)
	if !spent {
		return nil
	}
	tried := askpolicy.StepsSpent()
	tried[askpolicy.StepEscalate] = askpolicy.DefaultEscalateLimit
	return tried
}

// stageTrackerCountBeyondDecisions puts the plain waits and the stuck rows on
// the "your turn" header beside its count of decisions.
func stageTrackerCountBeyondDecisions(resp *StageTrackerResponse) {
	if resp.Health == nil {
		return
	}
	waits := 0
	for _, n := range resp.Health.OwnerWaits {
		waits += n
	}
	resp.WaitingOnHuman.OwnerWaits, resp.WaitingOnHuman.Stuck = waits, resp.Health.Stuck
	if resp.YourTurn != nil {
		resp.YourTurn.OwnerWaits, resp.YourTurn.Stuck = waits, resp.Health.Stuck
	}
}

// stageTrackerSharedCIIncident is the open [shared-ci] incident the row's
// head is deferred to, as the stage engine recorded it in the lane reason
// (prstage.StageReasonSharedCIIncident); 0 on any other row.
func stageTrackerSharedCIIncident(it StageTrackerItem) int {
	if it.Kind != "pr" {
		return 0
	}
	reason, _ := stagelabels.HumanApprovedReason(it.Reason)
	rest, ok := strings.CutPrefix(reason, stageengineprstage.StageReasonSharedCIIncident)
	if !ok {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(rest))
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

// stageTrackerSharedCIFixRef names what tracks the fix of the shared-CI
// failure a row waits on (hivecommons/hive#27772): the [shared-ci] tracker
// the head is deferred to, and, when the tracker's own row carries an open
// pull request covering it, that fix pull request too — "#12, fix in #15".
// "" when the row is not deferred to a tracker; a tracker with no row here,
// or no open pull request, is named by its number alone.
func stageTrackerSharedCIFixRef(it StageTrackerItem, items []StageTrackerItem) string {
	incident := stageTrackerSharedCIIncident(it)
	if incident <= 0 {
		return ""
	}
	for i := range items {
		tracker := &items[i]
		if tracker.Kind != "issue" || tracker.Number != incident || !strings.EqualFold(strings.TrimSpace(tracker.Repo), strings.TrimSpace(it.Repo)) {
			continue
		}
		fix := tracker.LinkedPR
		if fix == 0 {
			for _, lp := range tracker.LinkedPRs {
				if lp.Number > 0 {
					fix = lp.Number
					break
				}
			}
		}
		if fix > 0 {
			return "#" + strconv.Itoa(incident) + ", fix in #" + strconv.Itoa(fix)
		}
		break
	}
	return "#" + strconv.Itoa(incident)
}

// stageTrackerNewestLivePR is the pull request an issue's row is judged on:
// the one its row shows, unless a newer open pull request by the same author
// covers the issue too. An older pull request its author replaced with a
// newer one must not make the row stuck, or ask (hivecommons/hive#27691).
func stageTrackerNewestLivePR(it StageTrackerItem, items []StageTrackerItem, prs map[string]int, key func(string, int) string) int {
	lead := it.Simple.PR
	j, ok := prs[key(it.Repo, lead)]
	if !ok {
		return lead
	}
	author := strings.ToLower(strings.TrimSpace(items[j].Author))
	newest := lead
	for _, lp := range it.LinkedPRs {
		k, listed := prs[key(it.Repo, lp.Number)]
		if !listed || lp.Number <= newest || author == "" {
			continue
		}
		other := items[k]
		if other.Stage >= stageTrackerHumanGateTerminal || slices.Contains(other.Modifiers, "merged") {
			continue
		}
		if strings.ToLower(strings.TrimSpace(other.Author)) == author {
			newest = lp.Number
		}
	}
	return newest
}

// The phrases that open a question a review put to the owner, as the review
// records it (review.decisionReason) and as its notice words it. Nothing else
// in a review's blocker text is a question: "fix cycle cap reached (3/3)" is
// the hive's own steps running out.
var ownerQuestionLeads = []string{"maintainer decision requested:", "decision needed:", "decision requested:"}

// stageTrackerOwnerQuestion reads the question a review put to the owner out
// of its blocker text: what follows the last of ownerQuestionLeads. "" when
// the text carries none.
func stageTrackerOwnerQuestion(blocker string) string {
	lower := strings.ToLower(blocker)
	at, lead := -1, ""
	for _, l := range ownerQuestionLeads {
		if i := strings.LastIndex(lower, l); i > at {
			at, lead = i, l
		}
	}
	if at < 0 {
		return ""
	}
	return strings.TrimSpace(strings.Trim(strings.TrimSpace(blocker[at+len(lead):]), "*"))
}

// stageTrackerStillParked reports an item GitHub still parks on a person: it
// wears a label that parks it, or stands at a decision stage. While that is
// so no lane moves it, whatever the rule says should happen.
func stageTrackerStillParked(it StageTrackerItem) bool {
	if it.Stage == trackerNumberNeedsDecision || it.Stage == trackerNumberIssueDecision {
		return true
	}
	return slices.ContainsFunc(it.Labels, askpolicy.IsParkLabel)
}

// stageTrackerShownPR is the pull request a row speaks for: the row itself, or
// the one an issue's row shows.
func stageTrackerShownPR(items []StageTrackerItem, prs map[string]int, key func(string, int) string, it StageTrackerItem) StageTrackerItem {
	if it.Kind == "issue" && it.Simple != nil && it.Simple.PR != 0 && !it.Simple.Own {
		if j, ok := prs[key(it.Repo, it.Simple.PR)]; ok {
			return items[j]
		}
	}
	return it
}

// stageTrackerParkIsHandOff reports a park that is only the gate's hand-off to
// the adjudicator: the ruling lifts it, so nobody is asked to.
func stageTrackerParkIsHandOff(it StageTrackerItem) bool {
	handedOff := slices.ContainsFunc(it.Labels, func(label string) bool {
		return strings.EqualFold(strings.TrimSpace(label), askpolicy.LabelAdjudicating)
	})
	return handedOff && !slices.ContainsFunc(it.Labels, func(label string) bool {
		return askpolicy.IsParkLabel(label) && !strings.EqualFold(strings.TrimSpace(label), askpolicy.LabelNeedsHuman)
	})
}

// stageTrackerPersonHeld reports a hold somebody put on the item, as opposed to
// a park label the rule only reads as one: a row that asks under such a label
// has a question, and nobody asked for it to be left alone.
func stageTrackerPersonHeld(it StageTrackerItem) bool {
	return stageTrackerHeldAside(it) || it.Simple != nil && it.Simple.Marker == simpleMarkerHold
}

// stageTrackerPark reports a row the rule asks nobody about though GitHub still
// parks it, and whether the row keeps the question it was parked with. Only a
// finished review keeps one, or an issue at stage/045. A pull request in
// progress, or one whose review has not passed, is never such a row: it says
// what the hive does next, and the stage pass sends it on.
func stageTrackerPark(it StageTrackerItem, o askpolicy.Outcome) (parked, asks bool) {
	row := it.Simple
	if !stageTrackerStillParked(it) || stageTrackerParkIsHandOff(it) {
		return false, false
	}
	switch o.State {
	case askpolicy.StateMoving, askpolicy.StateOutsideWait:
	case askpolicy.StateHeld:
		if !row.NeedsDecision || stageTrackerPersonHeld(it) {
			return false, false
		}
	default:
		return false, false
	}
	if it.Kind == "pr" || row.PR != 0 && !row.Own {
		reviewed := row.Stage == simpleStageReview && (row.Fact == simpleFactPassed || row.Fact == simpleFactFixPushed || row.reviewAsks)
		return reviewed, reviewed
	}
	return true, it.Stage == trackerNumberIssueDecision
}

// stageTrackerParkedLine says why a row still asks though the rule does not:
// what parks it, and what the hive would do once the park is lifted.
func stageTrackerParkedLine(it StageTrackerItem, o askpolicy.Outcome) string {
	why := strings.TrimSpace(it.Reason)
	if d := it.DecisionNeeded; d != nil && strings.TrimSpace(d.BlockerReason) != "" {
		why = strings.TrimSpace(d.BlockerReason)
	}
	line := "Still parked on GitHub"
	if why != "" {
		line += " (" + why + ")"
	}
	if next := o.Line(); next != "" && o.State != askpolicy.StateHeld {
		line += ". Once the park is lifted: " + next
	}
	return askpolicy.PlainLogins(line)
}

// stageTrackerClaimsPassed reports a row that says its review passed, or
// offers an approval, at the Review column.
func stageTrackerClaimsPassed(row StageTrackerSimple) bool {
	return row.Stage == simpleStageReview && (row.Fact == simpleFactPassed || row.Approve != "")
}

// stageTrackerHeadCI is the CI activity on the head of the pull request a row
// shows, nil when nothing is known of it.
func stageTrackerHeadCI(items []StageTrackerItem, prs map[string]int, key func(string, int) string, it StageTrackerItem) *StageTrackerActivity {
	if it.Kind == "issue" && it.Simple != nil && it.Simple.PR != 0 {
		j, ok := prs[key(it.Repo, it.Simple.PR)]
		if !ok {
			return nil
		}
		it = items[j]
	}
	if !stageTrackerHumanGateOnHead(it.CIActivity, it.Head) {
		return nil
	}
	return it.CIActivity
}

// stageTrackerWithholdPassed takes "passed" and the approval off a row whose
// head is not known to be green, and makes the row say what is known: CI with
// its count while checks run, red, or checking when nothing is known. It
// leaves the rest of the row (its reason, its place in the list) alone.
func stageTrackerWithholdPassed(row *StageTrackerSimple, ci askpolicy.CIState, activity *StageTrackerActivity, ruleAsks bool) {
	if ruleAsks {
		if row.Fact == simpleFactPassed {
			row.Fact = ""
			if ci == askpolicy.CIUnknown {
				row.Fact = simpleFactChecking
			}
		}
		return
	}
	row.NeedsDecision, row.Approve, row.SendBack, row.Security, row.WaitsFor = false, "", false, false, ""
	row.Answer, row.Actions = "", nil
	switch ci {
	case askpolicy.CIPending:
		row.Stage, row.Fact = simpleStageCI, ""
		if activity != nil {
			row.Fact = simpleCount(activity.ChecksPassed, activity.ChecksTotal)
		}
	case askpolicy.CIRed, askpolicy.CICancelled:
		row.Stage, row.Fact = simpleStagePR, simpleFactRed
	default:
		row.Fact = simpleFactChecking
	}
}

// stageTrackerCIKnownGreen reports positive knowledge that the checks on the
// current head passed: the required set is green, or, with no required set
// known, every check that reported passed and none is red or pending.
// A head no CI runs on, read and found so, has nothing left to pass. Missing,
// stale or another head's checks are not knowledge.
func stageTrackerCIKnownGreen(ci *StageTrackerActivity) bool {
	if ci == nil {
		return false
	}
	if ci.noCI || stageTrackerCIGateState(ci) == gateCIGreen {
		return true
	}
	return ci.State == "unknown" && ci.ChecksTotal > 0 && ci.ChecksPassed >= ci.ChecksTotal && ci.ChecksFailed == 0 && len(ci.ChecksPending) == 0
}

// onePassedNeedsGreenCI is decisions.one_rule.passed_needs_green_ci for this
// server.
func (s *Server) onePassedNeedsGreenCI() bool {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return false
	}
	return s.deps.Config.Decisions.OneRulePassedNeedsGreenCI()
}
