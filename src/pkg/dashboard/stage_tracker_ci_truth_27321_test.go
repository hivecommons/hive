package dashboard

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#27321: #27285 read "Review · passed" with Needs decision
// while five test checks were red on its head and nobody was fixing them.

const ciTruthHead = "27285head"

// ciTruthFailing are the checks GitHub showed red on #27285's head. The last
// one is a policy verdict, not a test.
var ciTruthFailing = []string{"runtime-tests", "test (dashboard 5/7)", "build-and-test", "coverage", "test", ghpkg.NativeQueuePolicyCheck}

const ciTruthPassing = 78

// ciTruthActivity is the head's CI as the forge reported it on a base branch
// whose policy was read and requires no check by name (v6: merges go through
// labels). red names the failing checks, pending the ones still running.
func ciTruthActivity(passing int, red, pending []string) *ghpkg.PRCIActivity {
	at := time.Date(2026, 12, 27, 1, 40, 0, 0, time.UTC)
	a := &ghpkg.PRCIActivity{Head: ciTruthHead, Source: "github-graphql-cache", ObservedAt: &at, RequiredKnown: true, RequiredSource: "branch"}
	add := func(name, state, conclusion string) {
		a.Checks = append(a.Checks, ghpkg.PRActivityCheck{Name: name, State: state, Conclusion: conclusion, Head: ciTruthHead, Since: &at})
	}
	for i := 0; i < passing; i++ {
		add(fmt.Sprintf("unit (%d)", i), "completed", "success")
	}
	for _, name := range red {
		add(name, "completed", "failure")
	}
	for _, name := range pending {
		add(name, "in_progress", "")
	}
	// Prow's merge bot is pending on every pull request until it is labelled.
	a.Checks = append(a.Checks, ghpkg.PRActivityCheck{Name: "tide", Kind: "commit_status", State: "pending", Head: ciTruthHead})
	return a
}

func ciTruthCI(passing int, red, pending []string) *StageTrackerActivity {
	return stageTrackerCIActivity(ghpkg.PullRequest{Repo: "hivecommons/hive", Number: 27285, HeadSHA: ciTruthHead, BaseRef: "v6", CIActivity: ciTruthActivity(passing, red, pending)}, time.Date(2026, 12, 27, 2, 0, 0, 0, time.UTC))
}

// One CI truth where the base requires no check by name: the checks on the
// head are CI. Red when a real check is red, green when all passed, running
// while any still runs, unknown only when none was observed.
func TestCIWithNoRequiredChecksIsReadFromTheHead(t *testing.T) {
	for _, tc := range []struct {
		name          string
		passing       int
		red, pending  []string
		state, gate   string
		caption       string
		rowRed        bool
		failed, total int
	}{
		{name: "the #27285 head: five tests and the policy verdict red", passing: ciTruthPassing, red: ciTruthFailing,
			state: "failing", gate: gateCIRed, caption: "CI red · 'runtime-tests' and 4 more red · no required checks", rowRed: true, failed: 6, total: ciTruthPassing + 6},
		{name: "one test red", passing: 3, red: []string{"build-and-test"},
			state: "failing", gate: gateCIRed, caption: "CI red · 'build-and-test' red · no required checks", rowRed: true, failed: 1, total: 4},
		{name: "a timed-out check is red too", passing: 3, red: nil, pending: nil,
			state: "failing", gate: gateCIRed, caption: "CI red · 'e2e' red · no required checks", rowRed: true, failed: 1, total: 4},
		{name: "every observed check passed", passing: 5,
			state: "passing", gate: gateCIGreen, caption: "CI green · all 5 checks observed on the head passed · no required checks", total: 5},
		{name: "a check that never gates a merge is red alone", passing: 5, red: []string{"Playwright"},
			state: "passing", gate: gateCIGreen, caption: "CI green · 5 of 6 checks observed on the head passed, 'Playwright' advisory · no required checks", total: 6},
		// hivecommons/docs#975: everything green but the advisory mutation job,
		// cancelled by its own timeout on three heads in a row.
		{name: "the advisory mutation job cancelled by its own timeout", passing: 9, red: nil,
			state: "passing", gate: gateCIGreen, caption: "CI green · 9 of 10 checks observed on the head passed, 'Mutation score of changed files' advisory · no required checks", total: 10},
		{name: "still running beside a red check", passing: 2, red: []string{"build-and-test"}, pending: []string{"coverage"},
			state: "running", gate: gateCIRunning, caption: "CI running · 'coverage' pending · 1 failing", failed: 1, total: 4},
		{name: "no check observed yet", state: "unknown", gate: gateCIInconclusive, caption: stageTrackerCINoDataCaption(ciTruthHead)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			activity := ciTruthActivity(tc.passing, tc.red, tc.pending)
			if strings.HasPrefix(tc.name, "a timed-out") {
				activity.Checks = append(activity.Checks, ghpkg.PRActivityCheck{Name: "e2e", State: "completed", Conclusion: "timed_out", Head: ciTruthHead})
			}
			if strings.HasPrefix(tc.name, "the advisory mutation job") {
				activity.Checks = append(activity.Checks, ghpkg.PRActivityCheck{Name: "Mutation score of changed files", State: "completed", Conclusion: "cancelled", Head: ciTruthHead})
			}
			got := stageTrackerCIActivity(ghpkg.PullRequest{HeadSHA: ciTruthHead, BaseRef: "v6", CIActivity: activity}, time.Date(2026, 12, 27, 2, 0, 0, 0, time.UTC))
			if got.State != tc.state || stageTrackerCIGateState(got) != tc.gate {
				t.Fatalf("state = %q gate = %q (caption %q), want %q / %q", got.State, stageTrackerCIGateState(got), got.Caption, tc.state, tc.gate)
			}
			if tc.caption != "" && got.Caption != tc.caption {
				t.Errorf("caption = %q, want %q", got.Caption, tc.caption)
			}
			if stageTrackerActivityRed(*got) != tc.rowRed {
				t.Errorf("row red = %v, want %v", !tc.rowRed, tc.rowRed)
			}
			if got.ChecksFailed != tc.failed || got.ChecksTotal != tc.total {
				t.Errorf("tally failed=%d total=%d, want %d / %d (tide is not a test)", got.ChecksFailed, got.ChecksTotal, tc.failed, tc.total)
			}
			if strings.Contains(got.Caption, "\u2014") {
				t.Errorf("caption has an em-dash: %q", got.Caption)
			}
		})
	}
}

// A policy verdict that is red alone is not a failing test: the head does not
// read "CI red", and the blocker a red head names is a real check.
func TestPolicyVerdictAloneIsNotCIRed(t *testing.T) {
	got := ciTruthCI(4, []string{ghpkg.NativeQueuePolicyCheck}, nil)
	if got.State == "failing" || stageTrackerCIGateState(got) == gateCIRed {
		t.Fatalf("policy verdict alone = %q (%q), want it not read as CI red", got.State, got.Caption)
	}
	got = ciTruthCI(4, []string{ghpkg.NativeQueuePolicyCheck, "lint"}, nil)
	if got.State != "failing" || got.Blocker != "lint" || strings.Contains(got.Caption, ghpkg.NativeQueuePolicyCheck) {
		t.Fatalf("policy verdict beside a red test = %q blocker %q caption %q, want red on 'lint'", got.State, got.Blocker, got.Caption)
	}
	if names := stageTrackerRedChecks(*got); len(names) != 1 || names[0] != "lint" {
		t.Fatalf("red checks = %v, want the test alone", names)
	}
}

// The row agrees with the CI track: an approved head whose only red is the
// policy verdict, with no needs-human on it, is not moved to PR in progress
// and is never told "CI is red on this head (native-queue-policy)".
func TestPolicyVerdictAloneDoesNotTurnTheRowRed(t *testing.T) {
	ci := ciTruthCI(4, []string{ghpkg.NativeQueuePolicyCheck}, nil)
	if stageTrackerActivityRed(*ci) || len(stageTrackerRedChecks(*ci)) != 0 {
		t.Fatalf("policy verdict alone reads red on the row: %+v", ci)
	}
	unread := &StageTrackerActivity{Head: ciTruthHead, State: "unknown", ChecksFailing: []string{"tide", ghpkg.NativeQueuePolicyCheck}, ChecksFailed: 2}
	if stageTrackerActivityRed(*unread) {
		t.Fatal("policy verdicts alone read red with the required set unread")
	}
	for _, stage := range []int{trackerNumberReviewPending, stagelabels.Reviewed.Number()} {
		it := StageTrackerItem{Repo: "hivecommons/hive", Number: 1, Kind: "pr", Head: ciTruthHead, Stage: stage, CIActivity: ci,
			ReviewActivity: &StageTrackerActivity{Head: ciTruthHead, State: reviewStateApproved}}
		resp := consistencyApply(it)
		s := resp.Items[0].Simple
		if s.Stage == simpleStagePR || s.Fact == simpleFactRed || strings.Contains(s.Why, simpleRedLead) || resp.Consistency.ByRule[conflictRuleRedPastPR] != 0 {
			t.Fatalf("stage %d: row = %+v rules = %v, want it left where the review put it", stage, *s, resp.Consistency.ByRule)
		}
	}
}

// With the required set not read at all the old refusal stands: a red check
// there may or may not gate the merge.
func TestUnreadRequiredSetStillFailsClosed(t *testing.T) {
	a := ciTruthActivity(3, []string{"build-and-test"}, nil)
	a.RequiredKnown, a.RequiredSource = false, ""
	got := stageTrackerCIActivity(ghpkg.PullRequest{HeadSHA: ciTruthHead, CIActivity: a}, time.Now())
	if got.State != "unknown" || !strings.Contains(got.Caption, "required set unknown") {
		t.Fatalf("unread set = %q (%q), want unknown", got.State, got.Caption)
	}
	if !stageTrackerActivityRed(*got) {
		t.Fatal("the row must still read the red check as a push somebody owes")
	}
}

// ciTruthRow27285 is the #27285 row as /api/stage-tracker carried it at
// 2026-12-27 02:00Z: returned to its contributor, review approved on the
// head, the loop guard's finding after five turns without a commit, a
// decision asked, nobody working.
func ciTruthRow27285() StageTrackerItem {
	finding := simpleUnmovedFinding("new commit")
	ci := ciTruthCI(ciTruthPassing, ciTruthFailing, nil)
	it := StageTrackerItem{Repo: "hivecommons/hive", Number: 27285, Kind: "pr", Head: ciTruthHead, BaseRef: "v6",
		Title:  "OpenHands relays copy every past conversation into the container",
		Stage:  stagelabels.ReturnedToContributor.Number(),
		Labels: []string{"needs-human"}, Modifiers: []string{modNeedsHuman},
		CIActivity:     ci,
		ReviewActivity: &StageTrackerActivity{Head: ciTruthHead, State: reviewStateApproved, Caption: "Review approved", PerspectivesDone: 5, PerspectivesTotal: 5},
		NeedsHuman:     true, WaitingOnYou: true, WaitKind: waitKindOther,
		Work: &StageTrackerWork{Idle: workIdleNobody, Review: &StageTrackerWork{Idle: workIdleNoReviewer}},
	}
	it.workerFinding = simpleRedWhy(*ci, finding)
	it.DecisionNeeded = decisionForWorkerFinding(it, it.workerFinding, false)
	it.HumanGate = &StageTrackerHumanGate{Reasons: []string{gateReasonDecision}, CI: stageTrackerHumanGateCIState(it)}
	return it
}

func TestRow27285ReadsPRInProgressRedNotReviewPassed(t *testing.T) {
	resp := consistencyApply(ciTruthRow27285())
	it := resp.Items[0]
	s := it.Simple
	// Its turns are spent, so it asks, in the one state that may: stuck.
	if s.Stage != simpleStagePR || s.Fact != simpleFactStuck || s.stuckOn != simpleFactRed {
		t.Fatalf("row = %+v, want %q with the fact %q on a red head, never Review · passed", *s, simpleStagePR, simpleFactStuck)
	}
	if it.CIActivity.State != "failing" || it.HumanGate.CI != gateCIRed {
		t.Fatalf("ci = %q gate = %q, want failing / red", it.CIActivity.State, it.HumanGate.CI)
	}
	// The five turns are spent, so the row asks; the question says CI is red
	// and names the failing tests, not that the review passed.
	if want := simpleWhyRedChecks + "runtime-tests and 4 more."; s.Why != want {
		t.Fatalf("why = %q, want %q", s.Why, want)
	}
	why := s.wholeWhy()
	if !s.NeedsDecision || !strings.HasPrefix(why, simpleRedLead+" (runtime-tests, test (dashboard 5/7), build-and-test and 2 more). ") {
		t.Fatalf("why = %q (asks %v), want it to open with the red checks", why, s.NeedsDecision)
	}
	if !strings.Contains(why, fmt.Sprintf("%d worker turns ended here without a new commit", config.SimpleWorkflowMaxUnmovedTurns)) {
		t.Fatalf("why = %q, want the spent turns kept", why)
	}
	if strings.Contains(why, ghpkg.NativeQueuePolicyCheck) || strings.Contains(strings.ToLower(why), "passed") {
		t.Fatalf("why = %q: a policy verdict is not a failing check, and nothing passed", why)
	}
	if q := it.DecisionNeeded.Question; !strings.HasPrefix(q, simpleRedLead) {
		t.Fatalf("decision question = %q, want the red checks first", q)
	}
	if resp.Consistency.ByRule[conflictRuleRedPastPR] != 1 || resp.Consistency.ByRule[conflictRuleApprovedRed] != 1 {
		t.Fatalf("rules = %v, want the rewrite counted", resp.Consistency.ByRule)
	}

	// The same head once CI is green: the review's approval, remembered for
	// that head, is what the row reads again.
	green := ciTruthRow27285()
	green.CIActivity = ciTruthCI(ciTruthPassing+5, nil, nil)
	green.workerFinding, green.DecisionNeeded, green.HumanGate = "", nil, nil
	green.NeedsHuman, green.WaitingOnYou, green.WaitKind, green.Labels, green.Modifiers = false, false, "", nil, nil
	green.Stage = stagelabels.Reviewed.Number()
	if s := consistencyApply(green).Items[0].Simple; s.Stage != simpleStageMerge {
		t.Fatalf("green head = %+v, want the approval to stand (%q)", *s, simpleStageMerge)
	}
	// A new head has no verdict yet: it is reviewed again.
	moved := green
	moved.Head = "newhead"
	moved.CIActivity = &StageTrackerActivity{Head: "newhead", State: "passing"}
	moved.Stage = trackerNumberReviewPending
	if s := consistencyApply(moved).Items[0].Simple; s.Stage != simpleStageReview || s.Fact == simpleFactPassed {
		t.Fatalf("new head = %+v, want a review owed, not the old approval", *s)
	}
}

// The invariant, over every review state and every CI state, for each road
// that used to end in a review-stage answer: a plain row at each stage, a
// worker's finding, a park no fixer is offered, a hold, and a blocked row.
func TestNoRowReadsReviewOrMergeQueueWhileCIIsRed(t *testing.T) {
	reviews := []string{"", reviewStateNotStarted, "unassigned", "assigned", "reviewing", "adjudicating", "waiting_ci",
		reviewStateApproved, reviewStateChangesRequested, reviewStateHumanDecision, "unknown"}
	type ciCase struct {
		name string
		ci   func() *StageTrackerActivity
		red  bool
	}
	cis := []ciCase{
		{"failing", func() *StageTrackerActivity { return consistencyActivity("failing") }, true},
		{"no required checks, a test red", func() *StageTrackerActivity {
			a := ciTruthCI(3, []string{"build-and-test"}, nil)
			a.Head = consistencyHead
			return a
		}, true},
		{"required set unread, a test red", func() *StageTrackerActivity {
			a := consistencyActivity("unknown")
			a.ChecksFailing, a.ChecksFailed, a.ChecksTotal, a.ChecksPassed = []string{"build-and-test"}, 1, 4, 3
			return a
		}, true},
		{"passing", func() *StageTrackerActivity { return consistencyActivity("passing") }, false},
		{"running", func() *StageTrackerActivity { return consistencyActivity("running") }, false},
		{"queued", func() *StageTrackerActivity { return consistencyActivity("queued") }, false},
		{"missing", func() *StageTrackerActivity { return consistencyActivity("missing") }, false},
		{"unknown", func() *StageTrackerActivity { return consistencyActivity("unknown") }, false},
		{"only an advisory check red", func() *StageTrackerActivity {
			a := consistencyActivity("unknown")
			a.ChecksFailing, a.ChecksFailed = []string{"Playwright"}, 1
			return a
		}, false},
	}
	stages := []int{stagelabels.PRInProgress.Number(), trackerNumberFixing, trackerNumberReturned, trackerNumberReviewPending,
		trackerNumberNeedsDecision, stagelabels.Reviewed.Number(), stagelabels.ReadyForHumanMerge.Number(), stagelabels.MergeQueue.Number()}
	roads := []struct {
		name string
		edit func(*StageTrackerItem)
	}{
		{"plain", func(*StageTrackerItem) {}},
		{"a worker's finding", func(it *StageTrackerItem) {
			it.workerFinding = "A worker found nothing it could change here: the same checks fail on the base branch. Send it back, adopt it, or close it?"
			it.DecisionNeeded = decisionForWorkerFinding(*it, it.workerFinding, false)
		}},
		{"parked on a person, no fixer offered", func(it *StageTrackerItem) {
			it.NeedsHuman, it.WaitingOnYou, it.WaitKind = true, true, waitKindOther
			it.Modifiers = []string{modNeedsHuman}
			it.HumanGate = &StageTrackerHumanGate{Reasons: []string{gateReasonDecision}}
			it.DecisionNeeded = decisionForOwed(*it, "Is the retry budget right?")
		}},
		{"on hold", func(it *StageTrackerItem) { it.OnHold, it.Modifiers = true, []string{modHold} }},
		{"blocked on another pull request", func(it *StageTrackerItem) {
			it.BlockedOnPR = &StageTrackerBlockedOnPR{Repo: "acme/api", Number: 3}
		}},
	}
	rows := 0
	for _, stage := range stages {
		for _, review := range reviews {
			for _, ci := range cis {
				for _, road := range roads {
					it := consistencyPR(stage, "", review)
					it.CIActivity = ci.ci()
					if review == "" {
						it.ReviewActivity = nil
					}
					road.edit(&it)
					name := fmt.Sprintf("stage %d, review %q, CI %s, %s", stage, review, ci.name, road.name)
					s := consistencyApply(it).Items[0].Simple
					rows++
					if s == nil {
						t.Fatalf("%s: not resolved", name)
					}
					if !ci.red {
						continue
					}
					if s.Stage != simpleStagePR {
						t.Errorf("%s: reads %q · %q, want %q on a red head", name, s.Stage, s.Fact, simpleStagePR)
					}
					if s.Fact == simpleFactPassed || s.Fact == simpleFactTrainSlot || simpleReviewCountRE.MatchString(s.Fact) {
						t.Errorf("%s: the fact is %q on a red head", name, s.Fact)
					}
					if s.Marker == "" && !s.Blocked && !strings.HasPrefix(s.Fact, simpleFactRed) && s.Fact != simpleFactConflicts && s.Fact != simpleFactFixOwed && s.Fact != simpleFactStuck {
						t.Errorf("%s: fact %q, want %q", name, s.Fact, simpleFactRed)
					}
					if s.NeedsDecision && !strings.HasPrefix(s.wholeWhy(), simpleRedLead) {
						t.Errorf("%s: asks %q, want the question to say CI is red first", name, s.wholeWhy())
					}
				}
			}
		}
	}
	if want := len(stages) * len(reviews) * len(cis) * len(roads); rows != want {
		t.Fatalf("resolved %d rows, want %d", rows, want)
	}
}

// Green CI changes nothing: the rows the invariant must leave alone.
func TestGreenRowsKeepTheirReviewAnswer(t *testing.T) {
	approved := consistencyPR(stagelabels.Reviewed.Number(), "passing", reviewStateApproved)
	if s := consistencyApply(approved).Items[0].Simple; s.Stage != simpleStageMerge {
		t.Fatalf("approved and green = %+v, want %q", *s, simpleStageMerge)
	}
	asks := consistencyPR(trackerNumberNeedsDecision, "passing", reviewStateHumanDecision)
	asks.NeedsHuman, asks.WaitingOnYou, asks.WaitKind = true, true, waitKindOther
	asks.HumanGate = &StageTrackerHumanGate{Reasons: []string{gateReasonDecision}}
	if s := consistencyApply(asks).Items[0].Simple; s.Stage != simpleStageReview || s.Fact != simpleFactPassed || !s.NeedsDecision || strings.HasPrefix(s.Why, simpleRedLead) {
		t.Fatalf("sign-off on a green head = %+v, want Review · passed and an ask, with no word about red CI", *s)
	}
}

// The finding a spent or reported head carries, on the row and in the comment
// the hive posts, names the red checks first.
func TestSpentRedHeadAsksWithTheFailingChecksNamed(t *testing.T) {
	s := stallFallbackServer(t, &stallFallbackGH{})
	simpleMode(s, true)
	store := stagelabels.NewStore("", nil)
	s.stageStore = store
	ci := ciTruthCI(3, []string{"build-and-test", "coverage"}, nil)
	it := StageTrackerItem{Kind: "pr", Repo: "myorg/repo1", Number: 7, Head: ciTruthHead, Stage: stagelabels.ReturnedToContributor.Number(),
		Reason: "check-failing:build-and-test", CIActivity: ci,
		ReviewActivity: &StageTrackerActivity{Head: ciTruthHead, State: reviewStateApproved}}
	key := stagelabels.Key(it.Repo, it.Number)
	store.Observe(key, stagelabels.ReturnedToContributor, it.Reason)

	// Red CI is on offer to a fixer without anybody pressing a button.
	if v := s.simpleReworkLaneVerdict(it, s.clankerLaneClaims()); !v.admitted {
		t.Fatalf("red head before any turn = %+v, want it on offer", v)
	}
	store.SetReworkRequeue(key, stagelabels.ReworkRequeue{Head: it.Head, Count: config.SimpleWorkflowMaxUnmovedTurns - 1, At: time.Now(), PushChecked: true})
	if v := s.simpleReworkLaneVerdict(it, s.clankerLaneClaims()); !v.admitted {
		t.Fatalf("one turn short of the cap = %+v, want it still on offer", v)
	}
	// Only the bounded turns, spent, make it a person's.
	store.SetReworkRequeue(key, stagelabels.ReworkRequeue{Head: it.Head, Count: config.SimpleWorkflowMaxUnmovedTurns, At: time.Now(), PushChecked: true})
	v := s.simpleReworkLaneVerdict(it, s.clankerLaneClaims())
	want := simpleRedLead + " (build-and-test, coverage). " + simpleUnmovedFinding("new commit")
	if v.withheldReason != completionVerdictNeedsDecision || v.detail != want {
		t.Fatalf("spent red head = %+v, want the question %q", v, want)
	}
	items := []StageTrackerItem{it}
	s.stageTrackerApplyWorkerFindings(items, time.Now())
	row, _ := stageTrackerResolveRow(items[0])
	// A spent red head asks in the one state that may: stuck, on its red checks.
	if row.Stage != simpleStagePR || row.Fact != simpleFactStuck || row.stuckOn != simpleFactRed || !row.NeedsDecision || row.Why != want {
		t.Fatalf("row = %+v, want %q · %q on a red head asking %q", row, simpleStagePR, simpleFactStuck, want)
	}
}

// hivecommons/docs#975: an approved pull request whose only red is the advisory
// mutation job is not sent back to "make CI green". The tracker's CI state, the
// row and the Let hive decide plan read the same list of advisory checks.
func TestAdvisoryRedIsNobodysFixAnywhere(t *testing.T) {
	const advisory = "Mutation score of changed files"
	a := ciTruthActivity(9, nil, nil)
	a.Checks = append(a.Checks, ghpkg.PRActivityCheck{Name: advisory, State: "completed", Conclusion: "cancelled", Head: ciTruthHead})
	ci := stageTrackerCIActivity(ghpkg.PullRequest{HeadSHA: ciTruthHead, CIActivity: a}, time.Now())
	if ci.State != "passing" || ci.ChecksFailed != 0 || len(ci.ChecksFailing) != 0 || len(ci.ChecksAdvisory) != 1 || ci.ChecksAdvisory[0] != advisory {
		t.Fatalf("ci = %+v, want green with the advisory job named apart", ci)
	}
	if !strings.Contains(ci.Detail, advisory) || !strings.Contains(ci.Detail, "advisory") {
		t.Fatalf("detail = %q, want the advisory job explained", ci.Detail)
	}
	it := StageTrackerItem{Repo: "hivecommons/docs", Number: 975, Kind: "pr", Head: ciTruthHead, Stage: stagelabels.Reviewed.Number(), CIActivity: ci,
		ReviewActivity: &StageTrackerActivity{Head: ciTruthHead, State: reviewStateApproved}}
	if simpleNeedsFix(it) || stageTrackerRedOnHead(it) {
		t.Fatal("an advisory red is no fix for a worker")
	}
	if s := consistencyApply(it).Items[0].Simple; s.Stage != simpleStageMerge || s.NeedsDecision {
		t.Fatalf("row = %+v, want the approved head in %q", *s, simpleStageMerge)
	}
	if !ghpkg.IsIgnorableCICheck(advisory) || !ghpkg.IsIgnorableCICheck("mutation") || ghpkg.IsIgnorableCICheck("build-and-test") {
		t.Fatal("the advisory list must name the mutation job under both names, and no test")
	}
	// A real red beside it is still red, and names the test alone.
	a.Checks = append(a.Checks, ghpkg.PRActivityCheck{Name: "build", State: "completed", Conclusion: "failure", Head: ciTruthHead})
	ci = stageTrackerCIActivity(ghpkg.PullRequest{HeadSHA: ciTruthHead, CIActivity: a}, time.Now())
	if ci.State != "failing" || ci.ChecksFailed != 1 || ci.Blocker != "build" {
		t.Fatalf("ci = %+v, want red on the test", ci)
	}
}
