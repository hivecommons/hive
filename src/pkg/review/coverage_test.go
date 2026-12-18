package review

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Review coverage counts each owed perspective by name (reviewCoverage).

func approvesAt(sha string, ps ...Perspective) []PerspectiveReport {
	var out []PerspectiveReport
	for _, p := range ps {
		out = append(out, coverageReport(sha, p, VerdictApprove))
	}
	return out
}

// A combined kick asks every perspective, whatever max_perspectives_per_pr
// says. With five perspectives and a cap of 3, four approves and a fifth
// whose report was set aside are not coverage: the fifth is owed by name.
func TestCombinedPerspectivesOweEveryPerspectiveWhateverTheCap(t *testing.T) {
	four := approvesAt("sha1", PerspectiveCorrectness, PerspectiveSecurity, PerspectiveIntentAlignment, PerspectiveStyle)
	opts := AggregateOptions{MaxPerspectivesPerPR: 3, CombinedPerspectives: true}
	got := AggregateReports(four, opts)
	if got.Verdict != VerdictIncomplete || got.MergeEligible || got.RequiresHuman {
		t.Fatalf("aggregate = %s merge=%v human=%v, want incomplete (reasons %v)", got.Verdict, got.MergeEligible, got.RequiresHuman, got.Reasons)
	}
	if len(got.Reasons) != 1 || got.Reasons[0] != "review coverage incomplete: missing docs-currency" {
		t.Fatalf("reasons = %v, want the owed perspective named", got.Reasons)
	}
	all := AggregateReports(append(four, coverageReport("sha1", PerspectiveDocsCurrency, VerdictApprove)), opts)
	if all.Verdict != VerdictApprove || !all.MergeEligible {
		t.Fatalf("five approves = %s (%v), want approve", all.Verdict, all.Reasons)
	}
}

// The advisory approves that read a requires_human as no hold need the same
// coverage: the contributor rule's hands-free approve, and a hive PR's
// non-risk requires_human.
func TestAdvisoryApprovesNeedEveryCombinedPerspective(t *testing.T) {
	opts := AggregateOptions{MaxPerspectivesPerPR: 3, CombinedPerspectives: true}
	ask := coverageReport("sha1", PerspectiveCorrectness, VerdictRequiresHuman)
	ask.Summary = "the naming of the new flag is a matter of taste"
	reports := append([]PerspectiveReport{ask}, approvesAt("sha1", PerspectiveSecurity, PerspectiveIntentAlignment, PerspectiveStyle)...)

	contributor := AggregateReports(reports, opts)
	if contributor.Verdict != VerdictIncomplete || contributor.MergeEligible {
		t.Fatalf("contributor aggregate = %s (%v), want incomplete", contributor.Verdict, contributor.Reasons)
	}

	hive := append([]PerspectiveReport(nil), reports...)
	for i := range hive {
		hive[i].HiveAuthored = true
	}
	self := AggregateReports(hive, opts)
	if self.Verdict == VerdictApprove || self.MergeEligible {
		t.Fatalf("hive aggregate = %s (%v), want no approve while docs-currency is owed", self.Verdict, self.Reasons)
	}
}

// Under split dispatch with a cap, each perspective the planner asked for
// on the head is owed by name: another perspective's report (a queue-mode
// review nobody asked for) does not stand in for it, even once the cap's
// count is met.
func TestSplitCapOwesEachAskedPerspectiveByName(t *testing.T) {
	reports := approvesAt("sha1", PerspectiveCorrectness, PerspectiveSecurity, PerspectiveStyle)
	asked := []AskedPerspective{
		{Repo: "acme/hive", Number: 7, HeadSHA: "sha1", Perspective: PerspectiveCorrectness},
		{Repo: "acme/hive", Number: 7, HeadSHA: "sha1", Perspective: PerspectiveSecurity},
		{Repo: "acme/hive", Number: 7, HeadSHA: "sha1", Perspective: PerspectiveIntentAlignment},
		// Another head's ask is not this head's.
		{Repo: "acme/hive", Number: 7, HeadSHA: "sha0", Perspective: PerspectiveDocsCurrency},
	}
	got := AggregateReports(reports, AggregateOptions{MaxPerspectivesPerPR: 3, Asked: asked})
	if got.Verdict != VerdictIncomplete || got.MergeEligible {
		t.Fatalf("aggregate = %s (%v), want incomplete", got.Verdict, got.Reasons)
	}
	if len(got.Reasons) != 1 || got.Reasons[0] != "review coverage incomplete: missing intent-alignment" {
		t.Fatalf("reasons = %v", got.Reasons)
	}
	reported := AggregateReports(append(reports, coverageReport("sha1", PerspectiveIntentAlignment, VerdictApprove)), AggregateOptions{MaxPerspectivesPerPR: 3, Asked: asked})
	if reported.Verdict != VerdictApprove || !reported.MergeEligible {
		t.Fatalf("aggregate once it reports = %s (%v), want approve", reported.Verdict, reported.Reasons)
	}
}

// Guard: split dispatch with a cap of 3 asks 3 perspectives and needs 3.
func TestSplitCapAsksAndNeedsItsCount(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	opts := DispatchOptions{RequireApproval: true, FanOut: true, ProjectOrg: "acme", Now: now, MaxParallelReviews: 10, MaxPerspectivesPerPR: 3,
		Agents: []AgentCapability{reviewer("r1"), reviewer("r2"), reviewer("r3"), reviewer("r4"), reviewer("r5")}}
	plan := PlanDispatch([]PullRequest{dispatchPR("sha1")}, Artifact{}, DispatchState{}, opts)
	var askedNames []Perspective
	for _, k := range plan.ReviewKicks {
		askedNames = append(askedNames, k.Perspective)
	}
	want := []Perspective{PerspectiveCorrectness, PerspectiveSecurity, PerspectiveIntentAlignment}
	if len(askedNames) != len(want) {
		t.Fatalf("asked %v, want %v", askedNames, want)
	}
	for i := range want {
		if askedNames[i] != want[i] {
			t.Fatalf("asked %v, want %v", askedNames, want)
		}
	}
	state := ConfirmDelivered(plan.State, plan.ReviewKicks, plan.ReviewKicks)
	aggOpts := AggregateOptions{MaxPerspectivesPerPR: 3, Asked: AskedFromState(state)}
	if got := AggregateReports(approvesAt("sha1", want...), aggOpts); got.Verdict != VerdictApprove || !got.MergeEligible {
		t.Fatalf("three of three asked = %s (%v), want approve", got.Verdict, got.Reasons)
	}
	if got := AggregateReports(approvesAt("sha1", want[:2]...), aggOpts); got.Verdict != VerdictIncomplete {
		t.Fatalf("two of three asked = %s (%v), want incomplete", got.Verdict, got.Reasons)
	}
	// Without a dispatch record the cap's count still decides.
	if got := AggregateReports(approvesAt("sha1", want...), AggregateOptions{MaxPerspectivesPerPR: 3}); got.Verdict != VerdictApprove {
		t.Fatalf("three under a cap of 3 = %s (%v), want approve", got.Verdict, got.Reasons)
	}
}

// Guard: a full set of approves still approves, combined or not, capped or
// not.
func TestFullSetOfApprovesStillApproves(t *testing.T) {
	for name, opts := range map[string]AggregateOptions{
		"default":       {},
		"capped":        {MaxPerspectivesPerPR: 3},
		"combined":      {CombinedPerspectives: true},
		"combined cap":  {CombinedPerspectives: true, MaxPerspectivesPerPR: 3},
		"cap over set":  {MaxPerspectivesPerPR: 9},
		"combined cap1": {CombinedPerspectives: true, MaxPerspectivesPerPR: 1},
	} {
		got := AggregateReports(approvesAt("sha1", DefaultPerspectives...), opts)
		if got.Verdict != VerdictApprove || !got.MergeEligible || len(got.Reasons) != 0 {
			t.Fatalf("%s: full set = %s merge=%v reasons=%v, want approve", name, got.Verdict, got.MergeEligible, got.Reasons)
		}
	}
}

// AskedFromState reads the open dispatch rows and the delivered kicks, and
// leaves out decision-step rows and rows with no time.
func TestAskedFromState(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	state := DispatchState{
		Pending: []PendingReview{
			{Repo: "acme/hive", Number: 7, HeadSHA: "sha1", Perspective: PerspectiveSecurity, Agent: "r1", Dispatched: now},
			{Repo: "acme/hive", Number: 7, HeadSHA: "sha1", Perspective: PerspectiveStyle, Agent: "cr", Decision: true, Dispatched: now},
			{Repo: "acme/hive", Number: 7, HeadSHA: "sha1", Perspective: PerspectiveDocsCurrency, Agent: "r2"},
		},
		Recent: []RecentReview{
			{Repo: "acme/hive", Number: 7, HeadSHA: "sha1", Perspective: PerspectiveSecurity, Agent: "r1", Confirmed: now},
			{Repo: "acme/hive", Number: 7, HeadSHA: "sha1", Perspective: PerspectiveCorrectness, Agent: "r2", Confirmed: now},
		},
	}
	got := AskedFromState(state)
	names := map[Perspective]int{}
	for _, a := range got {
		if a.Repo != "acme/hive" || a.Number != 7 || a.HeadSHA != "sha1" {
			t.Fatalf("asked entry keyed wrong: %+v", a)
		}
		names[a.Perspective]++
	}
	if len(names) != 2 || names[PerspectiveSecurity] != 1 || names[PerspectiveCorrectness] != 1 {
		t.Fatalf("asked = %+v, want security and correctness once each", got)
	}
}

// The planner re-asks a perspective it asked on this head, whose row
// expired with no report, even when the cap's budget is spent: here a
// queue-mode report for a perspective nobody was asked for filled it.
func TestSplitCapReasksAnOwedPerspectiveBeyondASpentBudget(t *testing.T) {
	// Wall-clock time: the planner prunes delivered-kick records against it
	// (RecentDispatchTTL).
	now := time.Now().UTC().Truncate(time.Second)
	opts := DispatchOptions{RequireApproval: true, FanOut: true, ProjectOrg: "acme", Now: now, MaxParallelReviews: 10, MaxPerspectivesPerPR: 3,
		Agents: []AgentCapability{reviewer("r1"), reviewer("r2"), reviewer("r3")}}
	asked := now.Add(-2 * time.Hour)
	state := DispatchState{Recent: []RecentReview{
		{Repo: "acme/hive", Number: 7, HeadSHA: "sha1", Perspective: PerspectiveCorrectness, Agent: "r1", Dispatched: asked, Confirmed: asked},
		{Repo: "acme/hive", Number: 7, HeadSHA: "sha1", Perspective: PerspectiveSecurity, Agent: "r2", Dispatched: asked, Confirmed: asked},
		{Repo: "acme/hive", Number: 7, HeadSHA: "sha1", Perspective: PerspectiveIntentAlignment, Agent: "r3", Dispatched: asked, Confirmed: asked},
	}}
	incomplete := AggregateReports(approvesAt("sha1", PerspectiveCorrectness, PerspectiveSecurity, PerspectiveStyle),
		AggregateOptions{MaxPerspectivesPerPR: 3, Asked: AskedFromState(state)})
	if incomplete.Verdict != VerdictIncomplete {
		t.Fatalf("fixture verdict = %s, want incomplete", incomplete.Verdict)
	}
	plan := PlanDispatch([]PullRequest{dispatchPR("sha1")}, Artifact{Items: []Aggregate{incomplete}}, state, opts)
	if len(plan.ReviewKicks) != 1 || plan.ReviewKicks[0].Perspective != PerspectiveIntentAlignment {
		t.Fatalf("kicks = %+v, want intent-alignment asked again", plan.ReviewKicks)
	}
	if !strings.Contains(plan.ReviewKicks[0].Message, "intent") {
		t.Fatalf("kick does not name its perspective:\n%s", plan.ReviewKicks[0].Message)
	}
}

// Review heads under a cap: an asked perspective whose head rows expired is
// sent again even when a queue-mode report for another perspective fills the
// cap's count, as on the split path.
func TestHeadsCapResendsAnOwedPerspectiveBeyondASpentBudget(t *testing.T) {
	opts := headsOpts()
	opts.MaxPerspectivesPerPR = 1
	opts.PendingTTL = time.Hour
	asked := opts.Now.Add(-2 * time.Hour)
	// Wall-clock time: the planner prunes delivered-kick records against it.
	confirmed := time.Now().UTC().Add(-2 * time.Hour)
	state := DispatchState{
		Pending: []PendingReview{
			{Repo: "acme/hive", Number: 7, HeadSHA: "sha1", Perspective: PerspectiveCorrectness, Agent: "cr-sol-1", Head: "cr-sol", Dispatched: asked},
			{Repo: "acme/hive", Number: 7, HeadSHA: "sha1", Perspective: PerspectiveCorrectness, Agent: "cr-sonnet-1", Head: "cr-sonnet", Dispatched: asked},
		},
		Recent: []RecentReview{
			{Repo: "acme/hive", Number: 7, HeadSHA: "sha1", Perspective: PerspectiveCorrectness, Agent: "cr-sol-1", Head: "cr-sol", Dispatched: asked, Confirmed: confirmed},
			{Repo: "acme/hive", Number: 7, HeadSHA: "sha1", Perspective: PerspectiveCorrectness, Agent: "cr-sonnet-1", Head: "cr-sonnet", Dispatched: asked, Confirmed: confirmed},
		},
	}
	queueMode := coverageReport("sha1", PerspectiveSecurity, VerdictApprove)
	agg := AggregateReports([]PerspectiveReport{queueMode}, AggregateOptions{Perspectives: opts.Perspectives, MaxPerspectivesPerPR: 1,
		ExpectedHeads: []string{"cr-sol", "cr-sonnet"}, Asked: AskedFromState(state)})
	if agg.Verdict != VerdictIncomplete {
		t.Fatalf("fixture verdict = %s (%v), want incomplete while correctness is owed", agg.Verdict, agg.Reasons)
	}
	plan := PlanDispatch([]PullRequest{dispatchPR("sha1")}, Artifact{Items: []Aggregate{agg}}, state, opts)
	resent := map[string]bool{}
	for _, k := range plan.ReviewKicks {
		if k.Perspective != PerspectiveCorrectness {
			t.Fatalf("kick for %s, want only correctness re-sent: %+v", k.Perspective, k)
		}
		resent[k.Head] = true
	}
	if !resent["cr-sol"] || !resent["cr-sonnet"] {
		t.Fatalf("kicks = %+v, want correctness re-sent to both heads", plan.ReviewKicks)
	}
}

// Asked records match the head whatever the repository's case.
func TestAskedMatchesRepoWithoutRegardToCase(t *testing.T) {
	reports := approvesAt("sha1", PerspectiveCorrectness, PerspectiveSecurity, PerspectiveStyle)
	asked := []AskedPerspective{{Repo: "Acme/Hive", Number: 7, HeadSHA: "sha1", Perspective: PerspectiveIntentAlignment}}
	got := AggregateReports(reports, AggregateOptions{MaxPerspectivesPerPR: 3, Asked: asked})
	if got.Verdict != VerdictIncomplete {
		t.Fatalf("aggregate = %s (%v), want incomplete: intent-alignment was asked", got.Verdict, got.Reasons)
	}
}

// A collect judges a head against what its stored verdict recorded it was
// owed, after the dispatch record has aged out.
func TestCollectFoldsTheRecordedOwedIntoCoverage(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, ReviewVerdictsFile)
	stored := Aggregate{Repo: "acme/hive", Number: 7, HeadSHA: "sha1", Verdict: VerdictIncomplete, RecordedAt: time.Now().UTC(),
		Perspectives: map[Perspective]Verdict{PerspectiveCorrectness: VerdictApprove},
		Owed:         []Perspective{PerspectiveCorrectness, PerspectiveSecurity, PerspectiveIntentAlignment}}
	if err := WriteArtifact(path, Artifact{Items: []Aggregate{stored}}); err != nil {
		t.Fatal(err)
	}
	opts := withRecordedOwed(AggregateOptions{MaxPerspectivesPerPR: 3}, path, []PullRequest{{Repo: "acme/hive", Number: 7}})
	got := AggregateReports(approvesAt("sha1", PerspectiveCorrectness, PerspectiveSecurity, PerspectiveStyle), opts)
	if got.Verdict != VerdictIncomplete || got.Reasons[0] != "review coverage incomplete: missing intent-alignment" {
		t.Fatalf("aggregate = %s (%v), want incomplete naming intent-alignment", got.Verdict, got.Reasons)
	}
	if other := withRecordedOwed(AggregateOptions{}, path, []PullRequest{{Repo: "acme/hive", Number: 8}}); len(other.Asked) != 0 {
		t.Fatalf("another PR's record folded in: %+v", other.Asked)
	}
}
