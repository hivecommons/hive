package dashboard

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
)

// The rows of 2026-12-29, 03:18 to 03:36 UTC (hivecommons/hive#27866).

func rowPR(review string, change func(*StageTrackerItem)) StageTrackerItem {
	it := consistencyPR(trackerNumberNeedsDecision, "passing", review)
	it.CIActivity.ChecksPassed, it.CIActivity.ChecksTotal = 70, 70
	it.hiveAuthored = true
	change(&it)
	it.MidFlight = stageTrackerMidFlightFor(it)
	return it
}

func eachRuleMode(t *testing.T, name string, it StageTrackerItem, check func(StageTrackerSimple) string) {
	t.Helper()
	for _, mode := range ruleModes {
		if s := settledRow(mode, time.Now(), it); check(s) != "" {
			t.Errorf("%s, %s: %s: %+v (outcome %+v)", name, mode, check(s), s, s.Outcome)
		}
	}
}

// A row asks with its buttons, or says what it waits for: never an ask in
// words alone.
func TestAnAskNobodyCanAnswerYetIsNotAnAsk(t *testing.T) {
	security := func(it *StageTrackerItem) {
		it.Labels = []string{"stage/085-needs-decision"}
		it.ReviewActivity.Perspectives = []StageTrackerPerspective{{Name: reviewPerspectiveSecurity, Verdict: reviewVerdictRequiresHuman}}
	}
	for name, tc := range map[string]struct {
		it   StageTrackerItem
		line string
	}{
		"27786 while its checks run again": {rowPR(reviewStateHumanDecision, func(it *StageTrackerItem) {
			it.Stage, it.SentinelAlert, it.CIActivity = 50, true, consistencyActivity("running")
		}), "CI is running"},
		"27786 once it was answered": {rowPR(reviewStateHumanDecision, func(it *StageTrackerItem) {
			security(it)
			it.Decided = &StageTrackerDecided{Effect: decidedEffectPending}
		}), askWaitAnswered},
	} {
		eachRuleMode(t, name, tc.it, func(s StageTrackerSimple) string {
			if s.NeedsDecision || s.Outcome.State == string(askpolicy.StateAsks) || !strings.Contains(s.Outcome.Line, tc.line) {
				return "want no ask and " + tc.line
			}
			return ""
		})
	}
	eachRuleMode(t, "27786 settled", rowPR(reviewStateHumanDecision, security), func(s StageTrackerSimple) string {
		if !s.NeedsDecision || s.Approve == "" || s.NoDelegate || s.Stage != simpleStageReview {
			return "want the whole ask"
		}
		return ""
	})
}

// A security flag asks once the review has passed on the head, and not before:
// a draft and a head still in review wait for the hive or the author, not for a
// person (hivecommons/hive#28794, which replaces the ask of
// hivecommons/hive#27866 that came as soon as the flag stood).
func TestASecurityFlagAsksOnceTheReviewHasPassed(t *testing.T) {
	flagged := func(review string, mods ...string) StageTrackerItem {
		return rowPR(review, func(it *StageTrackerItem) { it.SentinelAlert, it.Modifiers = true, mods })
	}
	for name, it := range map[string]StageTrackerItem{
		"draft, review passed":  flagged(reviewStateApproved, modDraft),
		"review not started":    flagged(reviewStateNotStarted),
		"the review is running": flagged("reviewing"),
	} {
		eachRuleMode(t, name, it, func(s StageTrackerSimple) string {
			if s.NeedsDecision || s.Approve != "" || s.Outcome.State != string(askpolicy.StateMoving) {
				return "want no question before the review has passed"
			}
			return ""
		})
	}
	eachRuleMode(t, "review passed", flagged(reviewStateApproved), func(s StageTrackerSimple) string {
		if !s.NeedsDecision || s.NoDelegate || s.Stage != simpleStageReview || !s.Security || s.Fact != simpleFactPassed {
			return "want Review · passed with the security icon and its question"
		}
		return ""
	})
}

// 27784 and 27809: a draft reads "draft" whatever is known of its checks.
func TestADraftIsNotChecking(t *testing.T) {
	for name, ci := range map[string]*StageTrackerActivity{"green": consistencyActivity("passing"), "unread": nil, "inconclusive": consistencyActivity("unknown")} {
		it := rowPR(reviewStateNotStarted, func(it *StageTrackerItem) { it.Stage, it.CIActivity, it.Modifiers = 0, ci, []string{modDraft} })
		eachRuleMode(t, name, it, func(s StageTrackerSimple) string {
			if s.Outcome.Checking || s.Word != simpleFactDraft || !strings.Contains(s.Outcome.Line, "its author has not marked ready") {
				return "want draft, waiting for its author"
			}
			return ""
		})
	}
}

// 27825: only a re-run is missing, and GitHub refuses the hive that re-run.
func TestARefusedRerunIsNotACodeDecision(t *testing.T) {
	const sha = "aaa1111aaa1111aaa1111aaa1111aaa1111aaa11"
	red := func(it *StageTrackerItem) {
		it.Repo, it.Number, it.Head, it.Labels = "acme/api", 27825, sha, []string{"needs-human"}
		it.CIActivity = &StageTrackerActivity{Head: sha, State: "failing", ChecksFailing: []string{"test (rest 1/4)"}, ChecksFailed: 1, ChecksTotal: 70}
		it.ReviewActivity.Head = sha
	}
	it := rowPR(reviewStateApproved, red)
	s := &Server{}
	if s.rerunRefusedOnHead(it) {
		t.Fatal("no refusal was recorded for this head")
	}
	t.Cleanup(func() { ghpkg.ClearCIRerunRefused("acme/api", 27825) })
	ghpkg.NoteCIRerunRefused("acme/api", 27825, sha, ghpkg.CIRerunNoWayNoWorkflow, 0)
	conflicting := it
	conflicting.baseConflict, conflicting.Modifiers = true, []string{modNeedsRebase}
	pushed := it
	pushed.Head = strings.Repeat("b", len(sha))
	if !s.rerunRefusedOnHead(it) || s.rerunRefusedOnHead(conflicting) || s.rerunRefusedOnHead(pushed) {
		t.Fatal("the refusal stands for this head alone, and only while nothing else is owed")
	}
	byReason := it
	byReason.Number, byReason.Reason = 1, prstage.StageReasonUnauthorizedPrefix+prstage.UnauthorizedStepRerunCI
	if !s.rerunRefusedOnHead(byReason) {
		t.Fatal("the stage pass's own reason says so too")
	}
	// With the retries on a worker is offered it (fork_carrier_test.go).
	off := -1
	s.deps = &Dependencies{Config: &config.Config{Hub: config.HubConfig{PRTakeoverLimit: &off}}}
	if v := s.simpleReworkLaneVerdict(it, nil); v.admitted || v.withheldReason != withheldReasonRerunRefused {
		t.Fatalf("verdict = %+v, want no worker offered", v)
	}
	it.rerunRefused = true
	it.workerFinding = simpleUnmovedFinding("new commit")
	it.DecisionNeeded = decisionForWorkerFinding(it, it.workerFinding, false)
	eachRuleMode(t, "the row", it, func(s StageTrackerSimple) string {
		if s.NeedsDecision || s.Approve != "" || s.Outcome.State != string(askpolicy.StateOwnerWait) || !strings.Contains(s.Outcome.Line, "not allowed to re-run CI on acme/api") || s.Stage != simpleStageCI || s.Fact != simpleFactNeedsRerun || s.Word != "" {
			return "want a wait for the owner in the CI stage that names the permission and the repository"
		}
		return ""
	})
}

// 27784: the issue it closes was blocked. The pull request is not on hold.
func TestAPullRequestTakesNoHoldFromItsIssue(t *testing.T) {
	it := rowPR("reviewing", func(it *StageTrackerItem) { it.Stage, it.Reason = 50, "linked-issue:hold:#27782:blocked" })
	eachRuleMode(t, "in review", it, func(s StageTrackerSimple) string {
		if s.Marker != "" || s.Outcome.State == string(askpolicy.StateHeld) || s.Stage != simpleStageReview {
			return "want an ordinary review"
		}
		return ""
	})
	own := rowPR("reviewing", func(it *StageTrackerItem) { it.Stage, it.Hold = 50, &StageTrackerHold{Pill: "On hold"} })
	eachRuleMode(t, "its own hold", own, func(s StageTrackerSimple) string {
		if s.Marker != simpleMarkerHold {
			return "want its own hold shown"
		}
		return ""
	})
}

// After a restart: a file list that could not be read once is read again, not
// put to the owner.
func TestOneFailedReadAsksNobody(t *testing.T) {
	// The pull request has stood in its stage for a day: that says nothing
	// about how long its files could not be read.
	since := time.Now().Add(-24 * time.Hour)
	it := rowPR(reviewStateApproved, func(it *StageTrackerItem) {
		it.Repo, it.Stage, it.StageSince, it.Reason = "acme/unreadable", 50, &since, "contributor-lane:files-evidence"
	})
	eachRuleMode(t, "the first failure", it, func(s StageTrackerSimple) string {
		if s.NeedsDecision || s.Outcome.State == string(askpolicy.StateAsks) {
			return "want no ask"
		}
		return ""
	})
	key := readFailureKey(it)
	readFailures.clear(key)
	readFailures.stands(key, time.Now().Add(-readFailureAsksAfter))
	eachRuleMode(t, "failing for half an hour", it, func(s StageTrackerSimple) string {
		if !s.NeedsDecision || s.NoDelegate || !strings.Contains(s.wholeWhy(), "the changed files") {
			return "want the ask, its button and the cause"
		}
		return ""
	})
	read := it
	read.Reason = ""
	settledRow(ruleModes[0], time.Now(), read)
	eachRuleMode(t, "failing again after a read that worked", it, func(s StageTrackerSimple) string {
		if s.NeedsDecision {
			return "want no ask"
		}
		return ""
	})
}

// An approval that did not reach GitHub is a failed action, and the pull
// request is not approved: the row asks again.
func TestAnApprovalThatDidNotReachGitHubFails(t *testing.T) {
	outcome, detail, _, record := operatorActionOutcome(200, []byte(`{"ok":true,"status":"`+approvalIncompleteStatus+`","result":{"outcome":"Approval of #7 recorded in hive, but NOT applied on GitHub."}}`))
	if !record || outcome != operatorActionOutcomeFailed || !strings.Contains(detail, "NOT applied on GitHub") {
		t.Fatalf("outcome = %q %q", outcome, detail)
	}
	it := readyContributorPR()
	it.AdmittedBy = "operator-approval:ann"
	it.LastOperatorAction = &StageTrackerOperatorAction{Action: operatorActionApprove, Outcome: operatorActionOutcomeFailed, HeadSHA: it.Head}
	if stageTrackerOwnerApproved(it) {
		t.Fatal("an approval GitHub never got counts as approved")
	}
}

// A blocked issue offers "Unblock" in its menu, the approval that takes the
// label off; no other row does.
func TestABlockedIssueOffersUnblock(t *testing.T) {
	blocked := StageTrackerItem{Repo: "acme/api", Number: 27827, Kind: "issue", Stage: 5, Labels: []string{ghpkg.BlockedLabel}, Modifiers: []string{modBlocked},
		BlockedOnPR: &StageTrackerBlockedOnPR{Repo: "acme/api", Number: 27822, State: blockedOnPRStateOpen}}
	free := StageTrackerItem{Repo: "acme/api", Number: 3, Kind: "issue", Stage: 10}
	for name, tc := range map[string]struct {
		it   StageTrackerItem
		want bool
	}{"blocked": {blocked, true}, "not blocked": {free, false}} {
		eachRuleMode(t, name, tc.it, func(s StageTrackerSimple) string {
			first := s.Surface.Menu[0]
			if got := first.Verb == askpolicy.VerbApprove && first.Label == askpolicy.LabelUnblock; got != tc.want {
				return "menu opens with " + first.Label
			}
			return ""
		})
	}
}

// hivecommons/hive#27861, hivecommons/forager#765: an informational notice on a
// trusted author's pull request blocks no merge, so it asks nobody, wherever the
// head stands. The same finding with the blocking label asks.
func TestAnInformationalSecurityNoticeAsksNobody(t *testing.T) {
	heads := map[string]StageTrackerItem{
		"draft":     rowPR(reviewStateNotStarted, func(it *StageTrackerItem) { it.Modifiers = append(it.Modifiers, modDraft) }),
		"in review": rowPR(reviewStateNotStarted, func(*StageTrackerItem) {}),
		"approved":  rowPR(reviewStateApproved, func(*StageTrackerItem) {}),
	}
	for name, it := range heads {
		for _, notice := range []bool{true, false} {
			it.SentinelAlert, it.SentinelNotice = true, notice
			it.SentinelReason = "changes 2 sensitive path(s)"
			eachRuleMode(t, fmt.Sprintf("%s, notice %v", name, notice), it, func(s StageTrackerSimple) string {
				asks := s.NeedsDecision && s.Security
				if asks != (!notice && name == "approved") {
					return "want an ask only for the blocking flag, once the review has passed"
				}
				if notice && (s.Outcome.Ask != "" || strings.Contains(s.wholeWhy(), "security")) {
					return "an informational notice is worded as an ask"
				}
				return ""
			})
		}
	}
}

// The review of hivecommons/hive#27861 ended on a decision for a person (security
// "requires a person", documentation "changes requested", risk high) beside an
// informational notice. The verdict asks, whatever the notice says: the question
// whole, with its risk and both buttons. It passed unless a reviewer wants changes.
func TestAReviewVerdictForAPersonAsksItsQuestion(t *testing.T) {
	const question = "@sam should decide whether running the default agent with --dangerously-skip-permissions, keyed on one environment variable and enforced by convention rather than by code, is acceptable with the task pod as the sole permission boundary."
	const said = "High risk: sam should decide whether running the default agent with --dangerously-skip-permissions, keyed on one environment variable and enforced by convention rather than by code, is acceptable with the task pod as the sole permission boundary."
	verdict := func(security, docs, question string, notice bool) StageTrackerItem {
		return rowPR(reviewStateHumanDecision, func(it *StageTrackerItem) {
			since := time.Now().Add(-time.Hour)
			a := it.ReviewActivity
			a.Since, a.Blocker, a.askedQuestion, a.askedRiskHigh = &since, question, question, question != ""
			a.Perspectives = []StageTrackerPerspective{{Name: "correctness", Verdict: "approve"}, {Name: reviewPerspectiveSecurity, Verdict: security}, {Name: "docs-currency", Verdict: docs}}
			a.PerspectivesDone, a.PerspectivesTotal = len(a.Perspectives), len(a.Perspectives)
			it.NeedsHuman, it.SentinelAlert, it.SentinelNotice = true, notice, notice
			it.HumanGate = &StageTrackerHumanGate{Reasons: []string{gateReasonReview}}
		})
	}
	for name, tc := range map[string]struct {
		it   StageTrackerItem
		kind askpolicy.AskKind
		why  string
	}{
		"as on 27861, with changes": {verdict(reviewVerdictRequiresHuman, reviewStateChangesRequested, question, true), askpolicy.AskPRSecurity, said},
		"changes, without notice":   {verdict(reviewVerdictRequiresHuman, reviewStateChangesRequested, question, false), askpolicy.AskPRSecurity, said},
		"security alone":            {verdict(reviewVerdictRequiresHuman, "approve", question, true), askpolicy.AskPRSecurity, said},
		"security, no question":     {verdict(reviewVerdictRequiresHuman, "approve", "", true), askpolicy.AskPRSecurity, "The hive's security review wants a person to look before this merges."},
		"a question, not security":  {verdict("approve", reviewVerdictRequiresHuman, "Should this page a person?", true), askpolicy.AskIssueChoice, "High risk: Should this page a person?"},
		"a question beside changes": {verdict("approve", reviewStateChangesRequested, "Should this page a person?", false), askpolicy.AskIssueChoice, "High risk: Should this page a person?"},
	} {
		word := simpleFactPassed
		if strings.Contains(name, "changes") {
			word = simpleFactChangesRequested
		}
		eachRuleMode(t, name, tc.it, func(s StageTrackerSimple) string {
			switch {
			case !s.NeedsDecision || s.Outcome.Ask != string(tc.kind) || s.Marker != "" || s.WaitsFor != "":
				return "want it to ask " + string(tc.kind)
			case s.Approve == "" || s.NoDelegate:
				return "want both buttons"
			case s.Why != tc.why:
				return "want the reviewer's question, whole"
			case s.Stage != simpleStageReview || s.Fact != word || s.Actor == nil || s.Actor.Kind != actorYou:
				return "want Review · " + word + ", with the reader's face"
			case s.Security != (tc.kind == askpolicy.AskPRSecurity):
				return "want the security icon on a security ask only"
			}
			return ""
		})
	}
}
