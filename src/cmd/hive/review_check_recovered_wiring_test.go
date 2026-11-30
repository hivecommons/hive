package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/outputschema"
	"github.com/hivecommons/hive/pkg/review"
)

// The planner re-asks another bot's changes_requested head once when a check
// the base requires was red at the verdict and has passed since. The cycle
// hands it the required runs from the CI snapshot (reviewRequiredChecks):
// only checks the base requires, so a check it does not require that went
// red and then green asks nothing. These tests run the eval cycle's order:
// the CI snapshot, then refreshReviewVerdictsForPRs over report files on
// disk (which restamps every verdict's recorded_at), then the planner, with
// the dispatch state written between cycles.

const recoveredRequired, recoveredOptional = "PR image build", "lint"

// recoveredAsker is the perspective whose review asked for changes. It is
// the last perspective a one-reviewer re-review asks, and not security,
// which is never re-asked this way.
const recoveredAsker = review.PerspectiveDocsCurrency

// recoveredWiringPR is another bot's PR whose CI snapshot, observed at
// observed, holds the given checks on its head, with "PR image build"
// required.
func recoveredWiringPR(observed time.Time, checks ...github.PRActivityCheck) *github.ActionableResult {
	actionable := actionableWithPR("depbot[bot]")
	pr := &actionable.PRs.Items[0]
	at := observed
	pr.CIActivity = &github.PRCIActivity{Head: reviewTestSHA, Source: "github-check-runs", ObservedAt: &at, RequiredKnown: true, Required: []string{recoveredRequired}, Checks: checks}
	return actionable
}

func recoveredWiringCheck(name, conclusion string, completed time.Time) github.PRActivityCheck {
	at := completed
	return github.PRActivityCheck{Name: name, State: "completed", Conclusion: conclusion, Head: reviewTestSHA, Since: &at}
}

// writeRecoveredReport records perspective p's review of the PR's head,
// from the reviewer's dispatch at dispatched, reaching the relay at
// received: recoveredAsker asks for changes, every other perspective
// approves.
func writeRecoveredReport(t *testing.T, dir string, p review.Perspective, received, dispatched time.Time) {
	t.Helper()
	verdict := review.VerdictApprove
	if p == recoveredAsker {
		verdict = review.VerdictChangesRequested
	}
	writeRecoveredReportVerdict(t, dir, p, verdict, received, dispatched)
}

// recoveredReportPath is where perspective p's report on the PR is kept.
func recoveredReportPath(dir string, p review.Perspective) string {
	return filepath.Join(dir, review.ReportFilePrefix("hivecommons/hive", 4321)+string(p)+".json")
}

// writeRecoveredReportVerdict records perspective p's verdict on the PR's
// head, from the reviewer's dispatch at dispatched, reaching the relay at
// received.
func writeRecoveredReportVerdict(t *testing.T, dir string, p review.Perspective, verdict review.Verdict, received, dispatched time.Time) {
	t.Helper()
	report := review.PerspectiveReport{
		AgentReport: outputschema.AgentReport{
			Lane: "review-swarm", Kind: outputschema.KindReview, Summary: string(p) + " review",
			Findings: []outputschema.Finding{}, PRsOpened: []outputschema.PROpened{}, BeadsFiled: []outputschema.BeadFiled{},
		},
		Repo: "hivecommons/hive", Number: 4321, HeadSHA: reviewTestSHA, Perspective: p, Verdict: verdict,
		ReporterAgent: "reviewer", DispatchedAt: dispatched, ReceivedAt: received,
	}
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recoveredReportPath(dir, p), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// writeRecoveredReports records the review that asked for changes: every
// default perspective, reaching the relay at received.
func writeRecoveredReports(t *testing.T, dir string, received time.Time) {
	t.Helper()
	for _, p := range review.DefaultPerspectives {
		writeRecoveredReport(t, dir, p, received, received.Add(-20*time.Minute))
	}
}

// recoveredWiringCycle takes the CI snapshot, collects the reports as the
// eval cycle does, plans one cycle, and writes the state back.
func recoveredWiringCycle(t *testing.T, checks ...github.PRActivityCheck) review.DispatchPlan {
	t.Helper()
	cfg := reviewSwarmConfig()
	actionable := recoveredWiringPR(time.Now().UTC(), checks...)
	refreshReviewVerdictsForPRs(cfg, []review.PullRequest{{Repo: "hivecommons/hive", Number: 4321}}, restoreTestLogger())
	plan := planReviewDispatch(cfg, actionable, nil, nil, restoreTestLogger())
	if err := review.WriteDispatchState("", plan.State); err != nil {
		t.Fatal(err)
	}
	return plan
}

// recoveredAnswerKicks has the reviewer answer each review kick of plan:
// the kicked perspective's report, for the dispatch row the kick wrote,
// reaching the relay now. It keeps each perspective's verdict, or approves
// every one when approve is set. It returns the perspectives answered.
func recoveredAnswerKicks(t *testing.T, dir string, plan review.DispatchPlan, approve bool) []review.Perspective {
	t.Helper()
	var answered []review.Perspective
	for _, k := range plan.ReviewKicks {
		i := slices.IndexFunc(plan.State.Pending, func(p review.PendingReview) bool {
			return p.Number == k.Number && p.Perspective == k.Perspective && p.Agent == k.Agent
		})
		if i < 0 {
			t.Fatalf("no dispatch row for kick %+v", k)
		}
		if approve {
			writeRecoveredReportVerdict(t, dir, k.Perspective, review.VerdictApprove, time.Now().UTC(), plan.State.Pending[i].Dispatched)
		} else {
			writeRecoveredReport(t, dir, k.Perspective, time.Now().UTC(), plan.State.Pending[i].Dispatched)
		}
		answered = append(answered, k.Perspective)
	}
	return answered
}

func TestPlanReviewDispatch_RequiredCheckRecoveredAsksOnce(t *testing.T) {
	dir := redirectReviewPaths(t)
	verdictAt := time.Now().UTC().Add(-4 * time.Hour)
	writeRecoveredReports(t, dir, verdictAt)
	red := recoveredWiringCheck(recoveredRequired, "failure", verdictAt.Add(-10*time.Minute))

	if plan := recoveredWiringCycle(t, red); len(plan.ReviewKicks) != 0 {
		t.Fatalf("red cycle: review kicks %d, want none", len(plan.ReviewKicks))
	}
	if plan := recoveredWiringCycle(t, red); len(plan.ReviewKicks) != 0 {
		t.Fatalf("second red cycle: review kicks %d, want none", len(plan.ReviewKicks))
	}

	green := recoveredWiringCheck(recoveredRequired, "success", time.Now().UTC().Add(-time.Minute))
	plan := recoveredWiringCycle(t, green)
	if len(plan.ReviewKicks) != 1 || len(plan.CheckRecoveredRevisits) != 1 {
		t.Fatalf("green cycle: review kicks %d, revisits %+v; want the re-review's first kick", len(plan.ReviewKicks), plan.CheckRecoveredRevisits)
	}
	if got := plan.CheckRecoveredRevisits[0].Checks; len(got) != 1 || got[0] != recoveredRequired {
		t.Fatalf("revisit checks = %v, want only the required check", got)
	}
	if again := recoveredWiringCycle(t, green); len(again.ReviewKicks) != 0 {
		t.Fatalf("cycle with the re-review in flight: review kicks %d, want none", len(again.ReviewKicks))
	}

	// One reviewer, one perspective per kick: the re-review asks each
	// perspective once, the one that asked for changes included, and the
	// ask stays open until the last one answers. Every answer keeps the
	// verdict: docs-currency still asks for changes.
	var asked []review.Perspective
	for round := 0; len(plan.ReviewKicks) > 0; round++ {
		if round > 2*len(review.DefaultPerspectives) {
			t.Fatalf("re-review never ended: asked %v", asked)
		}
		asked = append(asked, recoveredAnswerKicks(t, dir, plan, false)...)
		plan = recoveredWiringCycle(t, green)
		if len(plan.ReviewKicks) > 0 && (len(plan.State.CheckRecovered) != 1 || !plan.State.CheckRecovered[0].AnsweredAt.IsZero()) {
			t.Fatalf("round %d: the ask ended with perspectives still to ask (asked %v): %+v", round, asked, plan.State.CheckRecovered)
		}
	}
	if !slices.Equal(asked, review.DefaultPerspectives) {
		t.Fatalf("perspectives asked after the recovery = %v, want each of %v once", asked, review.DefaultPerspectives)
	}
	if len(plan.State.CheckRecovered) != 1 || plan.State.CheckRecovered[0].AnsweredAt.IsZero() {
		t.Fatalf("record = %+v, want the ask ended after the last perspective", plan.State.CheckRecovered)
	}
	for i := 0; i < 3; i++ {
		if plan := recoveredWiringCycle(t, green); len(plan.ReviewKicks) != 0 || len(plan.CheckRecoveredRevisits) != 0 {
			t.Fatalf("cycle %d after the re-review's changes_requested: review kicks %d, revisits %d; want none", i, len(plan.ReviewKicks), len(plan.CheckRecoveredRevisits))
		}
	}
}

// The re-review approves: every perspective answers approve, the one that
// asked for changes last. The test does not run the relay; it checks the
// relay's gate (review.KeepsPriorReport) on the reports written with the
// planner's dispatch time, which lets the softer answer replace the old one
// because the re-review was asked after it. The collect records approve for
// the head, the re-review ends with that verdict (one end event, AnsweredAt
// set), and the planner sends the head down its normal lane: no more kicks
// and no withheld fix. The dashboard's
// bot_pr_review_changes row reads the head's verdict and needs
// changes_requested, so it no longer applies; that row lives in
// pkg/dashboard and is not exercised here.
func TestPlanReviewDispatch_RequiredCheckRecoveredReReviewApproves(t *testing.T) {
	dir := redirectReviewPaths(t)
	verdictAt := time.Now().UTC().Add(-4 * time.Hour)
	writeRecoveredReports(t, dir, verdictAt)
	prior, priorAt, ok := review.ReadReportFile(recoveredReportPath(dir, recoveredAsker))
	if !ok || prior.Verdict != review.VerdictChangesRequested {
		t.Fatalf("prior %s report = %+v (ok %v), want changes_requested", recoveredAsker, prior, ok)
	}
	if plan := recoveredWiringCycle(t, recoveredWiringCheck(recoveredRequired, "failure", verdictAt.Add(-10*time.Minute))); len(plan.ReviewKicks) != 0 {
		t.Fatalf("red cycle: review kicks %d, want none", len(plan.ReviewKicks))
	}
	green := recoveredWiringCheck(recoveredRequired, "success", time.Now().UTC().Add(-time.Minute))
	plan := recoveredWiringCycle(t, green)
	if len(plan.ReviewKicks) != 1 {
		t.Fatalf("green cycle: review kicks %d, want the re-review's first kick", len(plan.ReviewKicks))
	}
	var asked []review.Perspective
	var ended []review.CheckRecoveredEnd
	for round := 0; len(plan.ReviewKicks) > 0; round++ {
		if round > 2*len(review.DefaultPerspectives) {
			t.Fatalf("re-review never ended: asked %v", asked)
		}
		asked = append(asked, recoveredAnswerKicks(t, dir, plan, true)...)
		plan = recoveredWiringCycle(t, green)
		ended = append(ended, plan.CheckRecoveredEnded...)
	}
	if !slices.Equal(asked, review.DefaultPerspectives) {
		t.Fatalf("perspectives asked after the recovery = %v, want each of %v once", asked, review.DefaultPerspectives)
	}

	next, _, ok := review.ReadReportFile(recoveredReportPath(dir, recoveredAsker))
	if !ok || next.Verdict != review.VerdictApprove {
		t.Fatalf("re-review %s report = %+v (ok %v), want approve", recoveredAsker, next, ok)
	}
	if review.KeepsPriorReport(prior, priorAt, next) {
		t.Fatalf("the relay would keep the prior changes_requested over the re-review's approve")
	}
	artifact, err := review.LoadArtifact("")
	if err != nil {
		t.Fatal(err)
	}
	agg, ok := artifact.AggregateFor("hivecommons/hive", 4321, reviewTestSHA)
	if !ok || agg.Verdict != review.VerdictApprove {
		t.Fatalf("head verdict after the re-review = %+v (ok %v), want approve", agg, ok)
	}
	for i := 0; i < 2; i++ {
		after := recoveredWiringCycle(t, green)
		if len(after.ReviewKicks) != 0 || len(after.FixKicks) != 0 || len(after.WithheldFixes) != 0 || len(after.CheckRecoveredRevisits) != 0 {
			t.Fatalf("cycle %d after the approve: review kicks %d, fix kicks %d, withheld %d, revisits %d; want none", i, len(after.ReviewKicks), len(after.FixKicks), len(after.WithheldFixes), len(after.CheckRecoveredRevisits))
		}
		ended = append(ended, after.CheckRecoveredEnded...)
		plan = after
	}
	if len(ended) != 1 || ended[0].Verdict != review.VerdictApprove {
		t.Fatalf("re-review ends = %+v, want exactly one, with verdict approve", ended)
	}
	if len(plan.State.CheckRecovered) != 1 || plan.State.CheckRecovered[0].AnsweredAt.IsZero() {
		t.Fatalf("record = %+v, want the re-review closed", plan.State.CheckRecovered)
	}
}

func TestPlanReviewDispatch_OptionalCheckRecoveredAsksNothing(t *testing.T) {
	dir := redirectReviewPaths(t)
	verdictAt := time.Now().UTC().Add(-4 * time.Hour)
	writeRecoveredReports(t, dir, verdictAt)
	required := recoveredWiringCheck(recoveredRequired, "success", verdictAt.Add(-time.Hour))
	if plan := recoveredWiringCycle(t, required, recoveredWiringCheck(recoveredOptional, "failure", verdictAt.Add(-10*time.Minute))); len(plan.ReviewKicks) != 0 {
		t.Fatalf("red cycle: review kicks %d, want none", len(plan.ReviewKicks))
	}
	plan := recoveredWiringCycle(t, required, recoveredWiringCheck(recoveredOptional, "success", time.Now().UTC().Add(-time.Minute)))
	if len(plan.ReviewKicks) != 0 || len(plan.State.CheckRecovered) != 0 {
		t.Fatalf("review kicks %d, records %+v; want neither for a check the base does not require", len(plan.ReviewKicks), plan.State.CheckRecovered)
	}
}

// reviewRequiredChecks reads only the base's required checks on the PR's
// own head, each with its completion time, and the snapshot's time.
func TestReviewRequiredChecksReadsRequiredRunsOnHead(t *testing.T) {
	now := time.Now().UTC()
	done := now.Add(-time.Hour)
	actionable := recoveredWiringPR(now,
		recoveredWiringCheck(recoveredRequired, "failure", done),
		recoveredWiringCheck(recoveredOptional, "failure", done),
		github.PRActivityCheck{Name: recoveredRequired, State: "in_progress", Head: reviewTestSHA, Since: &done},
	)
	pr := actionable.PRs.Items[0]
	runs, observed := reviewRequiredChecks(pr)
	if !observed.Equal(now) {
		t.Fatalf("observed = %v, want the snapshot's %v", observed, now)
	}
	if len(runs) != 2 || runs[0].Name != recoveredRequired || runs[1].Name != recoveredRequired {
		t.Fatalf("runs = %+v, want the two runs of the required check only", runs)
	}
	if !runs[0].CompletedAt.Equal(done) || !runs[1].CompletedAt.IsZero() {
		t.Fatalf("completion times = %v / %v, want the completed run's and none for the running one", runs[0].CompletedAt, runs[1].CompletedAt)
	}

	pr.CIActivity.Head = "0123456789abcdef0123456789abcdef01234567"
	if runs, observed := reviewRequiredChecks(pr); runs != nil || !observed.IsZero() {
		t.Fatalf("snapshot of another head: runs %+v observed %v, want none", runs, observed)
	}
}
