package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

var ruleModes = []string{config.OneRuleModeReport, config.OneRuleModeEnforce}

// readyContributorPR is hivecommons/hive#27832: an outside contributor's pull
// request, reviewed and green, that no earlier signal made ask.
func readyContributorPR() StageTrackerItem {
	it := consistencyPR(80, "passing", reviewStateApproved)
	it.CIActivity.ChecksPassed, it.CIActivity.ChecksTotal = 70, 70
	it.Author = "sam"
	return it
}

func wantWholeAsk(t *testing.T, name string, s StageTrackerSimple, why string) {
	t.Helper()
	if !s.NeedsDecision || s.Approve == "" || s.NoDelegate || s.Stage != simpleStageReview || s.Fact != simpleFactPassed {
		t.Errorf("%s: %+v, want Review, passed, with the pill, an approval and Let hive decide", name, s)
	}
	if !strings.Contains(s.wholeWhy(), why) || strings.HasPrefix(s.Why, simpleAskUnknown) {
		t.Errorf("%s: why %q, want it to say %q", name, s.Why, why)
	}
	if s.Outcome == nil || s.Outcome.State != string(askpolicy.StateAsks) {
		t.Errorf("%s: outcome %+v, want the same ask", name, s.Outcome)
	}
	if s.Surface == nil || len(s.Surface.Buttons) == 0 || len(s.Surface.Menu) == 0 {
		t.Errorf("%s: surface %+v, want the buttons and the menu", name, s.Surface)
	}
}

func TestAnAllowedAskHasItsControlsInEveryMode(t *testing.T) {
	flagged := readyContributorPR()
	flagged.authorTrusted, flagged.SentinelAlert = true, true
	for _, mode := range ruleModes {
		wantWholeAsk(t, "outside contributor, "+mode, settledRow(mode, time.Now(), readyContributorPR()), "outside contributor")
		wantWholeAsk(t, "security flag, "+mode, settledRow(mode, time.Now(), flagged), "ecurity")
	}
}

// Nothing asks before the head can be decided, nor after a person approved it.
func TestARowTheRuleDoesNotAskAboutHasNoAsk(t *testing.T) {
	edit := func(change func(*StageTrackerItem)) StageTrackerItem {
		it := readyContributorPR()
		change(&it)
		it.MidFlight = stageTrackerMidFlightFor(it)
		return it
	}
	worker := "A worker found nothing it could change here. Send it back, adopt it, or close it?"
	hives := func(review string) StageTrackerItem {
		return edit(func(it *StageTrackerItem) {
			// hivecommons/hive#27792 at 01:45 UTC on 2026-12-29.
			it.Stage, it.hiveAuthored, it.workerFinding = trackerNumberFixing, true, worker
			it.ReviewActivity = consistencyActivity(review)
			it.DecisionNeeded = decisionForWorkerFinding(*it, worker, false)
		})
	}
	for name, it := range map[string]StageTrackerItem{
		"still in review":             edit(func(it *StageTrackerItem) { it.ReviewActivity = consistencyActivity("reviewing") }),
		"checks running":              edit(func(it *StageTrackerItem) { it.CIActivity = consistencyActivity("running") }),
		"admitted by the owner":       edit(func(it *StageTrackerItem) { it.AdmittedBy = stagelabels.OperatorApprovalAdmission("ann") }),
		"approved in a GitHub review": edit(func(it *StageTrackerItem) { it.HumanApprover = "ann" }),
		"approval on its way":         edit(func(it *StageTrackerItem) { it.Decided = &StageTrackerDecided{Effect: decidedEffectPending} }),
		"no verdict yet (27793)":      edit(func(it *StageTrackerItem) { it.hiveAuthored, it.Reason = true, "contributor-lane:no-verdict" }),
		"27792, review not started":   hives(reviewStateNotStarted),
		"27792, review under way":     hives("reviewing"),
		"27792, review passed":        hives(reviewStateApproved),
	} {
		for _, mode := range ruleModes {
			s := settledRow(mode, time.Now(), it)
			if s.NeedsDecision || s.Approve != "" || s.Outcome == nil || s.Outcome.State == string(askpolicy.StateAsks) {
				t.Errorf("%s, %s: %+v (outcome %+v), want no ask", name, mode, s, s.Outcome)
			}
		}
	}
}

// The issue such a pull request closes shows the same ask.
func TestAnIssueShowsItsPullRequestsRuleAsk(t *testing.T) {
	pr := readyContributorPR()
	issue := StageTrackerItem{Repo: pr.Repo, Number: 5, Kind: "issue", Stage: 40, LinkedPRs: []StageTrackerLinkedPR{{Number: pr.Number, Stage: pr.Stage, State: "open"}}}
	cfg := &config.Config{}
	resp := StageTrackerResponse{Items: []StageTrackerItem{issue, pr}}
	(&Server{deps: &Dependencies{Config: cfg}}).stageTrackerApplyConsistency(&resp)
	wantWholeAsk(t, "the issue's row", *resp.Items[0].Simple, "outside contributor")
	if resp.WaitingOnHuman.Count == 0 {
		t.Error("the ask is not in the count of decisions")
	}
}

// An issue the hive parked with a worker's question keeps the question until
// the park is lifted: nobody put it on hold (hivecommons/forager#137).
func TestAParkedQuestionIsNotAHold(t *testing.T) {
	park := stagelabels.IssueNeedsDecision.Label()
	parked := StageTrackerItem{Repo: "acme/api", Number: 137, Kind: "issue", Stage: stagelabels.IssueNeedsDecision.Number(), Labels: []string{park},
		DecisionNeeded: &StageTrackerDecision{Question: "A worker says this issue is blocked: the submission is maintainer-only. Say what to do next, or close it?"}}
	held := parked
	held.Hold = &StageTrackerHold{Pill: "On hold"}
	for _, mode := range ruleModes {
		if s := settledRow(mode, time.Now(), parked); !s.NeedsDecision || s.NoDelegate || s.Marker != "" || s.Outcome.State != string(askpolicy.StateParked) {
			t.Errorf("%s: %+v (outcome %+v), want the question with its buttons", mode, s, s.Outcome)
		}
		if s := settledRow(mode, time.Now(), held); s.NeedsDecision || s.Marker != simpleMarkerHold {
			t.Errorf("%s: %+v, want a person's hold to stay a hold", mode, s)
		}
	}
}

// An approved issue parked again with `needs-human` sits at its earlier stage,
// not at 045. What the worker reported is still a question with buttons; the
// same park with no report has nothing to answer and stays stuck, and a note
// that names its next step is no choice either
// (hivecommons/hive#26111).
func TestAnApprovedIssueParkedEarlyKeepsTheWorkersQuestion(t *testing.T) {
	report := "A worker says this issue is blocked: the two halves disagree. Say what to do next, or close it?"
	asked := StageTrackerItem{Repo: "acme/api", Number: 27251, Kind: "issue", Stage: 5, NeedsHuman: true,
		Labels: []string{askpolicy.LabelNeedsHuman, "approved-direction"}, workerFinding: report}
	asked.DecisionNeeded = decisionForWorkerFinding(asked, report, false)
	silent := asked
	silent.workerFinding = ""
	held := asked
	held.Hold = &StageTrackerHold{Pill: "On hold"}
	advised := asked
	advised.workerFinding = "A worker says a person has to decide: repeat the comparison?; recommended: yes."
	advised.DecisionNeeded = decisionForWorkerFinding(advised, advised.workerFinding, false)
	for _, mode := range ruleModes {
		s := settledRow(mode, time.Now(), asked)
		if !s.NeedsDecision || s.Outcome.State != string(askpolicy.StateParked) || s.Surface == nil || len(s.Surface.Buttons) == 0 {
			t.Errorf("%s: %+v (outcome %+v), want the question with its buttons", mode, s, s.Outcome)
		}
		if s := settledRow(mode, time.Now(), silent); s.NeedsDecision || s.Outcome.State != string(askpolicy.StateStuck) {
			t.Errorf("%s, no report: %+v (outcome %+v), want it stuck", mode, s, s.Outcome)
		}
		if s := settledRow(mode, time.Now(), held); s.NeedsDecision || s.Outcome.State == string(askpolicy.StateParked) {
			t.Errorf("%s, on hold: %+v (outcome %+v), want a person's hold to stay a hold", mode, s, s.Outcome)
		}
		if s := settledRow(mode, time.Now(), advised); s.NeedsDecision || s.Outcome.State != string(askpolicy.StateStuck) {
			t.Errorf("%s, note that names its step: %+v (outcome %+v), want it stuck", mode, s, s.Outcome)
		}
	}
}
