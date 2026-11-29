package review

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/outputschema"
)

// Review coverage counts each owed perspective by name, and a delta
// re-review is anchored only on a prior verdict every owed perspective
// reported on.

func coverageReport(sha string, p Perspective, v Verdict, findings ...outputschema.Finding) PerspectiveReport {
	return PerspectiveReport{Repo: "acme/hive", Number: 7, HeadSHA: sha, Perspective: p, Verdict: v,
		AgentReport: outputschema.AgentReport{Summary: string(p) + " review", Findings: findings}}
}

// assertFullReview fails unless plan reviews the head in full: at least one
// kick, none of them a delta, and no re-stamp.
func assertFullReview(t *testing.T, plan DispatchPlan) {
	t.Helper()
	if len(plan.DeltaRestamps) != 0 {
		t.Fatalf("prior verdict re-stamped onto the new head: %+v", plan.DeltaRestamps)
	}
	if len(plan.ReviewKicks) == 0 {
		t.Fatal("no review kick for the new head")
	}
	for _, k := range plan.ReviewKicks {
		if k.DeltaPreviousHead != "" || strings.Contains(k.Message, "DELTA RE-REVIEW") {
			t.Fatalf("kick is a delta re-review, want a full review: previous=%q\n%s", k.DeltaPreviousHead, k.Message)
		}
	}
	for _, e := range plan.State.Pending {
		if e.DeltaPreviousHead != "" {
			t.Fatalf("pending row stamped as a delta: %+v", e)
		}
	}
}

// Four perspectives settle the head (one asks for changes) while the fifth,
// asked like the others, never reports: its report was set aside. The
// settled head drops every pending row, the fifth's included, so it is never
// asked on that head. The next head is reviewed in full, so that perspective
// reads the whole change rather than the delta since a head it never read.
func TestSettledHeadWithAnUnreportedPerspectiveGetsAFullReviewOnTheNextHead(t *testing.T) {
	nilDerefFinding := outputschema.Finding{Title: "nil deref on empty input", Severity: outputschema.SeverityMedium, Summary: "Load returns nil", File: "pkg/a/a.go", Line: 12, ReviewScope: "in-scope"}
	prior := AggregateReports([]PerspectiveReport{
		coverageReport("sha1", PerspectiveCorrectness, VerdictChangesRequested, nilDerefFinding),
		coverageReport("sha1", PerspectiveSecurity, VerdictApprove),
		coverageReport("sha1", PerspectiveIntentAlignment, VerdictApprove),
		coverageReport("sha1", PerspectiveStyle, VerdictApprove),
	}, AggregateOptions{})
	if prior.Verdict != VerdictChangesRequested {
		t.Fatalf("fixture verdict = %s, want changes_requested", prior.Verdict)
	}
	if _, ok := prior.Perspectives[PerspectiveDocsCurrency]; ok {
		t.Fatalf("fixture holds docs-currency: %v", prior.Perspectives)
	}
	prior.RecordedAt = deltaNow.Add(-time.Hour)
	artifact := Artifact{Items: []Aggregate{prior}}

	var pending []PendingReview
	for _, p := range DefaultPerspectives {
		pending = append(pending, PendingReview{Repo: "acme/hive", Number: 7, HeadSHA: "sha1", Perspective: p, Agent: "r1", Dispatched: deltaNow.Add(-10 * time.Minute)})
	}
	settled := PlanDispatch([]PullRequest{dispatchPR("sha1")}, artifact, DispatchState{Pending: pending}, deltaOpts(reviewer("r1")))
	for _, e := range settled.State.Pending {
		if SameHeadSHA(e.HeadSHA, "sha1") {
			t.Fatalf("settled head kept a pending row: %+v", e)
		}
	}

	pr := dispatchPR("sha2")
	pr.DeltaDiff = knownDelta("sha1", DeltaFile{Path: "pkg/a/a.go", Additions: 6, Deletions: 2})

	// Split dispatch: each perspective that reported at sha1 gets a delta,
	// and docs-currency, which never did, reads the whole change.
	split := deltaOpts(reviewer("r1"), reviewer("r2"), reviewer("r3"), reviewer("r4"), reviewer("r5"))
	plan := PlanDispatch([]PullRequest{pr}, artifact, settled.State, split)
	if len(plan.DeltaRestamps) != 0 || len(plan.ReviewKicks) != len(DefaultPerspectives) {
		t.Fatalf("kicks=%d restamps=%d, want %d/0", len(plan.ReviewKicks), len(plan.DeltaRestamps), len(DefaultPerspectives))
	}
	for _, k := range plan.ReviewKicks {
		delta := k.DeltaPreviousHead != "" || strings.Contains(k.Message, "DELTA RE-REVIEW")
		if k.Perspective == PerspectiveDocsCurrency && delta {
			t.Fatalf("docs-currency never reported at sha1 but got a delta re-review:\n%s", k.Message)
		}
		if k.Perspective != PerspectiveDocsCurrency && (!delta || k.DeltaPreviousHead != "sha1") {
			t.Fatalf("%s reported at sha1 but got a full review: previous=%q", k.Perspective, k.DeltaPreviousHead)
		}
	}
	for _, e := range plan.State.Pending {
		if e.Perspective == PerspectiveDocsCurrency && e.DeltaPreviousHead != "" {
			t.Fatalf("docs-currency pending row stamped as a delta: %+v", e)
		}
	}

	// Combined: one prompt for every perspective, so a full review.
	combined := deltaOpts(reviewer("r1"))
	combined.CombinedPerspectives = true
	plan = PlanDispatch([]PullRequest{pr}, artifact, settled.State, combined)
	assertFullReview(t, plan)
	if got := len(plan.ReviewKicks[0].Perspectives); got != len(DefaultPerspectives) {
		t.Fatalf("combined kick covers %d perspectives, want all %d", got, len(DefaultPerspectives))
	}
}

// A stored approve that a perspective the PR is owed never reported on (as
// a count-based collect recorded it) is never re-stamped, not even across an
// identical tree: the next head gets a full review. Under combined
// perspectives every perspective is owed whatever max_perspectives_per_pr
// says.
func TestApproveMissingAnOwedPerspectiveIsNeverRestamped(t *testing.T) {
	approve := Aggregate{Repo: "acme/hive", Number: 7, HeadSHA: "sha1", Verdict: VerdictApprove, MergeEligible: true, RecordedAt: deltaNow.Add(-time.Hour),
		Perspectives: map[Perspective]Verdict{PerspectiveCorrectness: VerdictApprove, PerspectiveSecurity: VerdictApprove, PerspectiveIntentAlignment: VerdictApprove, PerspectiveStyle: VerdictApprove}}
	for name, diff := range map[string]*DeltaDiff{
		"identical tree": knownDelta("sha1"),
		"small delta":    knownDelta("sha1", DeltaFile{Path: "README.md", Additions: 2}),
		"unknown diff":   nil,
	} {
		t.Run(name, func(t *testing.T) {
			pr := dispatchPR("sha2")
			pr.DeltaDiff = diff
			opts := deltaOpts(reviewer("r1"))
			opts.CombinedPerspectives = true
			opts.MaxPerspectivesPerPR = 3
			plan := PlanDispatch([]PullRequest{pr}, Artifact{Items: []Aggregate{approve}}, DispatchState{}, opts)
			assertFullReview(t, plan)
		})
	}
}

// Guard: under split dispatch with a cap, the cap still decides what a head
// is owed. A prior holding as many perspectives as the cap anchors a delta
// (here an identical tree re-stamps) exactly as before.
func TestSplitCappedPriorWithItsCapStillAnchorsADelta(t *testing.T) {
	approve := Aggregate{Repo: "acme/hive", Number: 7, HeadSHA: "sha1", Verdict: VerdictApprove, MergeEligible: true, RecordedAt: deltaNow.Add(-time.Hour),
		Perspectives: map[Perspective]Verdict{PerspectiveCorrectness: VerdictApprove, PerspectiveSecurity: VerdictApprove, PerspectiveIntentAlignment: VerdictApprove}}
	pr := dispatchPR("sha2")
	pr.DeltaDiff = knownDelta("sha1")
	opts := deltaOpts(reviewer("r1"))
	opts.MaxPerspectivesPerPR = 3
	plan := PlanDispatch([]PullRequest{pr}, Artifact{Items: []Aggregate{approve}}, DispatchState{}, opts)
	if len(plan.ReviewKicks) != 0 || len(plan.DeltaRestamps) != 1 {
		t.Fatalf("kicks=%d restamps=%d, want 0/1", len(plan.ReviewKicks), len(plan.DeltaRestamps))
	}
	// Short of the cap, the same prior is not re-stamped: correctness,
	// which reported there, gets a delta.
	short := approve
	short.Perspectives = map[Perspective]Verdict{PerspectiveCorrectness: VerdictApprove, PerspectiveSecurity: VerdictApprove}
	plan = PlanDispatch([]PullRequest{pr}, Artifact{Items: []Aggregate{short}}, DispatchState{}, opts)
	if len(plan.DeltaRestamps) != 0 || len(plan.ReviewKicks) != 1 || plan.ReviewKicks[0].DeltaPreviousHead != "sha1" {
		t.Fatalf("short prior: kicks=%+v restamps=%d, want one delta kick and no re-stamp", plan.ReviewKicks, len(plan.DeltaRestamps))
	}
}

// splitCapPrior is H1 under split dispatch with a cap of 3: correctness,
// security and intent-alignment were asked; intent-alignment never
// reported (its report was set aside); a queue-mode style report filled the
// cap's count; correctness asked for changes, so the head settled.
func splitCapPrior(t *testing.T) Aggregate {
	t.Helper()
	finding := outputschema.Finding{Title: "nil deref on empty input", Severity: outputschema.SeverityMedium, Summary: "Load returns nil", File: "pkg/a/a.go", Line: 12, ReviewScope: "in-scope"}
	var asked []AskedPerspective
	for _, p := range []Perspective{PerspectiveCorrectness, PerspectiveSecurity, PerspectiveIntentAlignment} {
		asked = append(asked, AskedPerspective{Repo: "acme/hive", Number: 7, HeadSHA: "sha1", Perspective: p})
	}
	prior := AggregateReports([]PerspectiveReport{
		coverageReport("sha1", PerspectiveCorrectness, VerdictChangesRequested, finding),
		coverageReport("sha1", PerspectiveSecurity, VerdictApprove),
		coverageReport("sha1", PerspectiveStyle, VerdictApprove),
	}, AggregateOptions{MaxPerspectivesPerPR: 3, Asked: asked})
	if prior.Verdict != VerdictChangesRequested {
		t.Fatalf("fixture verdict = %s, want changes_requested", prior.Verdict)
	}
	want := []Perspective{PerspectiveCorrectness, PerspectiveSecurity, PerspectiveIntentAlignment}
	if len(prior.Owed) != len(want) {
		t.Fatalf("owed = %v, want %v", prior.Owed, want)
	}
	for i := range want {
		if prior.Owed[i] != want[i] {
			t.Fatalf("owed = %v, want %v", prior.Owed, want)
		}
	}
	prior.RecordedAt = deltaNow.Add(-time.Hour)
	return prior
}

// Under a split cap the prior meets the cap's count (correctness, security,
// style) without intent-alignment, which it was owed by name. It is never
// re-stamped, and intent-alignment gets a full review on the next head.
func TestSplitCapPriorMissingAnOwedPerspectiveAnchorsNoRestamp(t *testing.T) {
	artifact := Artifact{Items: []Aggregate{splitCapPrior(t)}}
	opts := deltaOpts(reviewer("r1"), reviewer("r2"), reviewer("r3"))
	opts.MaxPerspectivesPerPR = 3
	for name, diff := range map[string]*DeltaDiff{
		"identical tree": knownDelta("sha1"),
		"real change":    knownDelta("sha1", DeltaFile{Path: "pkg/a/a.go", Additions: 6, Deletions: 2}),
	} {
		t.Run(name, func(t *testing.T) {
			pr := dispatchPR("sha2")
			pr.DeltaDiff = diff
			plan := PlanDispatch([]PullRequest{pr}, artifact, DispatchState{}, opts)
			if len(plan.DeltaRestamps) != 0 {
				t.Fatalf("prior re-stamped without intent-alignment: %+v", plan.DeltaRestamps)
			}
			var sawIntent bool
			for _, k := range plan.ReviewKicks {
				if k.Perspective != PerspectiveIntentAlignment {
					continue
				}
				sawIntent = true
				if k.DeltaPreviousHead != "" || strings.Contains(k.Message, "DELTA RE-REVIEW") {
					t.Fatalf("intent-alignment never reported at sha1 but got a delta:\n%s", k.Message)
				}
			}
			if !sawIntent {
				t.Fatalf("intent-alignment not asked on sha2: %+v", plan.ReviewKicks)
			}
		})
	}
}

// The cap lowered after H1 settled: the current count (2) is met by the
// prior, but the prior was owed intent-alignment by name when it was
// recorded, so it is still not re-stamped.
func TestSplitCapLoweredAfterSettleStillAnchorsNoRestamp(t *testing.T) {
	artifact := Artifact{Items: []Aggregate{splitCapPrior(t)}}
	opts := deltaOpts(reviewer("r1"), reviewer("r2"))
	opts.MaxPerspectivesPerPR = 2
	pr := dispatchPR("sha2")
	pr.DeltaDiff = knownDelta("sha1")
	plan := PlanDispatch([]PullRequest{pr}, artifact, DispatchState{}, opts)
	if len(plan.DeltaRestamps) != 0 {
		t.Fatalf("prior re-stamped after the cap was lowered: %+v", plan.DeltaRestamps)
	}
	if len(plan.ReviewKicks) == 0 {
		t.Fatal("no review for sha2")
	}
}

// An aggregate recorded before Owed existed falls back to the delivered
// kicks the dispatch state still holds for the prior head, then to the
// configured rule.
func TestPriorWithoutOwedFallsBackToDeliveredKicks(t *testing.T) {
	prior := splitCapPrior(t)
	prior.Owed = nil
	artifact := Artifact{Items: []Aggregate{prior}}
	opts := deltaOpts(reviewer("r1"), reviewer("r2"), reviewer("r3"))
	opts.MaxPerspectivesPerPR = 3
	pr := dispatchPR("sha2")
	pr.DeltaDiff = knownDelta("sha1")

	// Wall-clock time: the planner prunes delivered-kick records against it.
	confirmed := time.Now().UTC().Add(-time.Hour)
	var recent []RecentReview
	for i, p := range []Perspective{PerspectiveCorrectness, PerspectiveSecurity, PerspectiveIntentAlignment} {
		recent = append(recent, RecentReview{Repo: "acme/hive", Number: 7, HeadSHA: "sha1", Perspective: p, Agent: fmt.Sprintf("r%d", i+1), Dispatched: confirmed, Confirmed: confirmed})
	}
	plan := PlanDispatch([]PullRequest{pr}, artifact, DispatchState{Recent: recent}, opts)
	if len(plan.DeltaRestamps) != 0 {
		t.Fatalf("prior re-stamped although the dispatch state shows intent-alignment was asked: %+v", plan.DeltaRestamps)
	}

	// With no record of what was asked, the cap's count decides.
	plan = PlanDispatch([]PullRequest{pr}, artifact, DispatchState{}, opts)
	if len(plan.DeltaRestamps) != 1 {
		t.Fatalf("restamps = %d, want the count rule's re-stamp", len(plan.DeltaRestamps))
	}
}

// Owed survives a collect whose dispatch record has expired: the merge keeps
// the union of what was recorded for the head.
func TestCollectKeepsTheOwedRecord(t *testing.T) {
	root := t.TempDir()
	reportDir := filepath.Join(root, "reports")
	artifactPath := filepath.Join(root, ReviewVerdictsFile)
	if err := os.MkdirAll(reportDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []Perspective{PerspectiveCorrectness, PerspectiveSecurity} {
		rep := baseReport(p, VerdictApprove)
		rep.Repo, rep.Number, rep.HeadSHA = "acme/hive", 7, "sha1"
		raw, err := json.Marshal(rep)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(reportDir, ReportFilePrefix(rep.Repo, rep.Number)+string(p)+ReviewReportFileSuffix), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	asked := []AskedPerspective{
		{Repo: "acme/hive", Number: 7, HeadSHA: "sha1", Perspective: PerspectiveCorrectness},
		{Repo: "acme/hive", Number: 7, HeadSHA: "sha1", Perspective: PerspectiveSecurity},
		{Repo: "acme/hive", Number: 7, HeadSHA: "sha1", Perspective: PerspectiveIntentAlignment},
	}
	now := time.Now().UTC().Truncate(time.Second)
	if _, err := CollectAndMerge(reportDir, artifactPath, AggregateOptions{MaxPerspectivesPerPR: 3, Asked: asked}, now); err != nil {
		t.Fatal(err)
	}
	// The dispatch record is gone by the next collect.
	art, err := CollectAndMerge(reportDir, artifactPath, AggregateOptions{MaxPerspectivesPerPR: 3}, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	agg, ok := art.AggregateFor("acme/hive", 7, "sha1")
	if !ok {
		t.Fatalf("no aggregate: %+v", art.Items)
	}
	owed := map[Perspective]bool{}
	for _, p := range agg.Owed {
		owed[p] = true
	}
	if !owed[PerspectiveIntentAlignment] || len(owed) != 3 {
		t.Fatalf("owed = %v, want correctness, security and intent-alignment kept", agg.Owed)
	}
}
