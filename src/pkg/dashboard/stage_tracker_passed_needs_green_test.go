package dashboard

import (
	"slices"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// "Passed" and an approval need positive knowledge that the checks on the
// current head are green (hivecommons/hive#27736): a row that read
// "Review, passed" with Approve while its checks were running, missing, stale
// or another head's.

const passedTestOtherHead = "0000000000000000000000000000000000000001"

// passedRow is a hive-authored pull request whose review approved and whose
// row an upstream derivation resolved to "Review, passed" with an approval.
func passedRow(ci *StageTrackerActivity) StageTrackerItem {
	return StageTrackerItem{Repo: "acme/api", Number: 7, Kind: "pr", Head: consistencyHead, hiveAuthored: true,
		CIActivity: ci, ReviewActivity: consistencyActivity(reviewStateApproved),
		Simple: &StageTrackerSimple{Stage: simpleStageReview, Fact: simpleFactPassed, NeedsDecision: true, Approve: decisionActionApprove}}
}

func applyOneRule(mode string, passedNeedsGreen *bool, items ...StageTrackerItem) (StageTrackerResponse, map[int][]string) {
	cfg := &config.Config{}
	cfg.Decisions.OneRule = &config.OneRuleConfig{Mode: mode, PassedNeedsGreenCI: passedNeedsGreen}
	resp := StageTrackerResponse{Items: items}
	broke := (&Server{deps: &Dependencies{Config: cfg}}).stageTrackerApplyAskPolicy(&resp)
	return resp, broke
}

func TestPassedAndApproveNeedKnownGreenCI(t *testing.T) {
	const passedOf, totalOf = 3, 5
	running := consistencyActivity("running")
	running.ChecksPassed, running.ChecksTotal = passedOf, totalOf
	otherHead := &StageTrackerActivity{Head: passedTestOtherHead, State: "passing"}
	allReported := &StageTrackerActivity{Head: consistencyHead, State: "unknown", ChecksTotal: totalOf, ChecksPassed: totalOf}
	onePending := &StageTrackerActivity{Head: consistencyHead, State: "unknown", ChecksTotal: totalOf, ChecksPassed: totalOf, ChecksPending: []string{"deploy"}}
	cases := []struct {
		name     string
		ci       *StageTrackerActivity
		stage    string
		fact     string
		withheld bool
		checking bool
	}{
		{"no CI activity", nil, simpleStageReview, simpleFactChecking, true, true},
		{"CI activity of another head", otherHead, simpleStageReview, simpleFactChecking, true, true},
		{"inconclusive checks", consistencyActivity("missing"), simpleStageReview, simpleFactChecking, true, true},
		{"a check that has not reported", onePending, simpleStageReview, simpleFactChecking, true, true},
		{"CI running", running, simpleStageCI, simpleCount(passedOf, totalOf), true, false},
		{"CI queued", consistencyActivity("queued"), simpleStageCI, simpleCount(0, 0), true, false},
		{"required checks green", consistencyActivity("passing"), simpleStageReview, simpleFactPassed, false, false},
		{"no required set, every check passed", allReported, simpleStageReview, simpleFactPassed, false, false},
	}
	for _, mode := range []string{config.OneRuleModeReport, config.OneRuleModeEnforce} {
		for _, tc := range cases {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				resp, broke := applyOneRule(mode, nil, passedRow(tc.ci))
				row := resp.Items[0].Simple
				if got := slices.Contains(broke[0], conflictRulePassedWithoutGreenCI); got != tc.withheld {
					t.Fatalf("counted under %s = %v, want %v (rules %v)", conflictRulePassedWithoutGreenCI, got, tc.withheld, broke[0])
				}
				if row.Stage != tc.stage || row.Fact != tc.fact {
					t.Fatalf("row reads %q, %q; want %q, %q", row.Stage, row.Fact, tc.stage, tc.fact)
				}
				if tc.withheld && (row.NeedsDecision || row.Approve != "") {
					t.Fatalf("an approval is offered on a head not known to be green: %+v", *row)
				}
				if row.Outcome == nil || row.Outcome.Checking != tc.checking {
					t.Fatalf("outcome = %+v, want checking %v", row.Outcome, tc.checking)
				}
				if tc.withheld && row.Fact == simpleFactPassed {
					t.Fatal("the row still reads passed")
				}
			})
		}
	}

	t.Run("report mode leaves a known green row as it was", func(t *testing.T) {
		resp, _ := applyOneRule(config.OneRuleModeReport, nil, passedRow(consistencyActivity("passing")))
		if row := resp.Items[0].Simple; !row.NeedsDecision || row.Approve != decisionActionApprove {
			t.Fatalf("report mode changed a row whose checks are green: %+v", *row)
		}
	})
	t.Run("switched off, the row is counted and left alone", func(t *testing.T) {
		no := false
		resp, broke := applyOneRule(config.OneRuleModeReport, &no, passedRow(nil))
		row := resp.Items[0].Simple
		if !slices.Contains(broke[0], conflictRulePassedWithoutGreenCI) {
			t.Fatalf("not counted: %v", broke[0])
		}
		if row.Fact != simpleFactPassed || !row.NeedsDecision || row.Approve != decisionActionApprove {
			t.Fatalf("the setting is off and the row changed: %+v", *row)
		}
	})
	t.Run("the rule off", func(t *testing.T) {
		resp, broke := applyOneRule(config.OneRuleModeOff, nil, passedRow(nil))
		if row := resp.Items[0].Simple; broke != nil || row.Fact != simpleFactPassed || row.Outcome != nil {
			t.Fatalf("the rule is off and the row was read: %+v (rules %v)", *row, broke)
		}
	})
	t.Run("a security flag keeps its ask and never reads passed", func(t *testing.T) {
		it := passedRow(nil)
		it.SentinelAlert = true
		resp, _ := applyOneRule(config.OneRuleModeEnforce, nil, it)
		row := resp.Items[0].Simple
		if row.Outcome == nil || row.Outcome.Ask != string(askpolicy.AskPRSecurity) || !row.NeedsDecision {
			t.Fatalf("a security flag asks as soon as it stands: %+v (outcome %+v)", *row, row.Outcome)
		}
		if row.Fact != simpleFactChecking || !row.Outcome.Unproven || !row.Outcome.Checking {
			t.Fatalf("fact = %q, outcome %+v; want %q on a row marked unproven", row.Fact, row.Outcome, simpleFactChecking)
		}
	})
	t.Run("an issue's row that shows the pull request", func(t *testing.T) {
		pr := passedRow(nil)
		issue := StageTrackerItem{Repo: pr.Repo, Number: 3, Kind: "issue",
			Simple: &StageTrackerSimple{Stage: simpleStageReview, Fact: simpleFactPassed, NeedsDecision: true, Approve: decisionActionApprove, PR: pr.Number}}
		resp, broke := applyOneRule(config.OneRuleModeReport, nil, issue, pr)
		row := resp.Items[0].Simple
		if !slices.Contains(broke[0], conflictRulePassedWithoutGreenCI) || row.NeedsDecision || row.Approve != "" || row.Fact != simpleFactChecking {
			t.Fatalf("the issue's row still offers the approval: %+v (rules %v)", *row, broke[0])
		}
	})
}

func TestWithholdPassedSaysWhatIsKnown(t *testing.T) {
	asked := func() *StageTrackerSimple {
		return &StageTrackerSimple{Stage: simpleStageReview, Fact: simpleFactPassed, NeedsDecision: true, Approve: decisionActionApprove, SendBack: true, Security: true}
	}
	red := asked()
	stageTrackerWithholdPassed(red, askpolicy.CIRed, nil, false)
	if red.Stage != simpleStagePR || red.Fact != simpleFactRed || red.NeedsDecision || red.SendBack || red.Security {
		t.Fatalf("red head: %+v", *red)
	}
	pending := asked()
	stageTrackerWithholdPassed(pending, askpolicy.CIPending, nil, false)
	if pending.Stage != simpleStageCI || pending.Fact != "" {
		t.Fatalf("running checks with no count: %+v", *pending)
	}
	kept := asked()
	stageTrackerWithholdPassed(kept, askpolicy.CIPending, nil, true)
	if !kept.NeedsDecision || kept.Approve == "" || kept.Fact != "" || kept.Stage != simpleStageReview {
		t.Fatalf("an ask the rule makes keeps its buttons without the word passed: %+v", *kept)
	}
	if stageTrackerCIKnownGreen(nil) || stageTrackerCIKnownGreen(&StageTrackerActivity{State: "unknown"}) {
		t.Fatal("no checks at all is not knowledge of green")
	}
	if (*Server)(nil).onePassedNeedsGreenCI() {
		t.Fatal("a server with no configuration consults nothing")
	}
}

// A stuck row is the hive's failure, never a question: under enforce it has
// no pill, no lead button and no "Let hive decide".
func TestStuckRowHasNoPillUnderEnforce(t *testing.T) {
	row := &StageTrackerSimple{Stage: simpleStageActionable, NeedsDecision: true, Approve: decisionActionApprove, SendBack: true, WaitsFor: "sam",
		Answer: "It stays blocked.", Actions: []StageTrackerSimpleAction{{decisionActionApprove, "Unblock"}}}
	stageTrackerSetRowFromOutcome(row, askpolicy.Outcome{State: askpolicy.StateStuck, Stuck: &askpolicy.Stuck{Obstacle: "CI is red"}})
	if row.NeedsDecision || row.Approve != "" || row.SendBack || row.WaitsFor != "" || row.Answer != "" || len(row.Actions) != 0 || !row.NoDelegate {
		t.Fatalf("a stuck row still asks: %+v", *row)
	}
	if row.Fact != simpleFactStuckHive {
		t.Fatalf("fact = %q, want %q", row.Fact, simpleFactStuckHive)
	}
}

// A repository with no CI has nothing left to pass: where the base's policy
// was read and requires no check, and the head was read and has none, a
// finished pull request reads as it did. Anything not read stays "checking".
func TestARepositoryWithoutCIIsNotCheckingForever(t *testing.T) {
	now := time.Now()
	bare := func() *github.PRCIActivity {
		return &github.PRCIActivity{Head: consistencyHead, Source: "github-check-runs", RequiredKnown: true, RequiredSource: "protection", StatusesKnown: true}
	}
	for _, tc := range []struct {
		name  string
		edit  func(*github.PRCIActivity)
		green bool
	}{
		{"no required check, no check, no status", func(*github.PRCIActivity) {}, true},
		{"only the merge bot's own status", func(a *github.PRCIActivity) {
			a.Checks = []github.PRActivityCheck{{Name: stageTrackerTideContext, State: "pending", Kind: "commit_status"}}
		}, true},
		{"the policy was not read", func(a *github.PRCIActivity) { a.RequiredKnown = false }, false},
		{"the statuses were not read", func(a *github.PRCIActivity) { a.StatusesKnown = false }, false},
		{"a required check has not reported", func(a *github.PRCIActivity) {
			a.Required, a.RequiredChecks = []string{"build"}, []github.PRRequiredCheck{{Name: "build", AppKnown: true}}
		}, false},
		{"a check still runs", func(a *github.PRCIActivity) {
			a.Checks = []github.PRActivityCheck{{Name: "build", State: "in_progress"}}
		}, false},
		{"GitHub holds a run for approval", func(a *github.PRCIActivity) { a.WorkflowApproval = &github.PRWorkflowApproval{Pending: 1} }, false},
		{"whether a run is held is not known", func(a *github.PRCIActivity) { a.WorkflowApprovalUnknown = true }, false},
		{"another head", func(a *github.PRCIActivity) { a.Head = passedTestOtherHead }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := bare()
			tc.edit(a)
			it := passedRow(stageTrackerCIActivity(github.PullRequest{HeadSHA: consistencyHead, CIActivity: a}, now))
			resp, broke := applyOneRule(config.OneRuleModeReport, nil, it)
			row := resp.Items[0].Simple
			if kept := row.Fact == simpleFactPassed && row.Approve != "" && !row.Outcome.Checking; kept != tc.green {
				t.Fatalf("row %+v outcome %+v (rules %v): kept its passed review = %v, want %v", *row, row.Outcome, broke[0], kept, tc.green)
			}
		})
	}
}
