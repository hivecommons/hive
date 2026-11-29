package review

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/outputschema"
)

// A delta re-review reads only the compare from the previous head and treats
// the code outside it as judged. A stored requires_human whose summary says
// only that a rate limit or the hive's own plumbing kept the reviewer from
// reading the PR (UnreadableReviewReason) judged nothing, so it is never
// that previous head: after a base merge the compare holds only the base's
// commits. (A session the proxy cap cut short is set aside at the relay and
// never stored; this guard reads only the stored summaries.)

const (
	unreadPriorRepo = "acme/hive"
	unreadPriorNum  = 7
	unreadPriorHead = "sha1"
	unreadPriorNext = "sha2"
)

func unreadPriorReport(p Perspective, v Verdict, summary string, findings ...outputschema.Finding) PerspectiveReport {
	r := baseReport(p, v, findings...)
	r.Repo, r.Number, r.HeadSHA = unreadPriorRepo, unreadPriorNum, unreadPriorHead
	r.Summary = summary
	return r
}

func allUnreadPriorReports(summaryFor func(Perspective) string) []PerspectiveReport {
	var reports []PerspectiveReport
	for _, p := range DefaultPerspectives {
		reports = append(reports, unreadPriorReport(p, VerdictRequiresHuman, summaryFor(p)))
	}
	return reports
}

// unreadPriorArtifact is the stored verdict for the previous head as the
// aggregate of reports, with no report file left on disk to set aside: the
// files are one per perspective and the next head's reports replace them,
// and they are pruned on the artifact's own horizon.
func unreadPriorArtifact(t *testing.T, reports []PerspectiveReport) Artifact {
	t.Helper()
	agg := AggregateReports(reports, AggregateOptions{})
	agg.RecordedAt = deltaNow.Add(-2 * time.Hour)
	return Artifact{Items: []Aggregate{agg}}
}

// baseMergeHead is the PR at a new head that only merged the base in: the
// compare from the previous head holds the base's commits, none of the PR's
// own files.
func baseMergeHead() PullRequest {
	pr := dispatchPR(unreadPriorNext)
	pr.DeltaDiff = knownDelta(unreadPriorHead, DeltaFile{Path: "docs/unrelated.md", Additions: 40, Deletions: 2}, DeltaFile{Path: "pkg/other/other.go", Additions: 12})
	return pr
}

func assertFullReview(t *testing.T, plan DispatchPlan) {
	t.Helper()
	if len(plan.DeltaRestamps) != 0 {
		t.Fatalf("a verdict nobody read for was carried to the new head: %+v", plan.DeltaRestamps)
	}
	if len(plan.ReviewKicks) == 0 {
		t.Fatal("the new head was not reviewed at all")
	}
	for _, k := range plan.ReviewKicks {
		if k.DeltaPreviousHead != "" || strings.Contains(k.Message, "DELTA RE-REVIEW") {
			t.Fatalf("review anchored a delta on a verdict nobody read for (previous head %q):\n%s", k.DeltaPreviousHead, k.Message)
		}
	}
	for _, p := range plan.State.Pending {
		if p.DeltaPreviousHead != "" {
			t.Fatalf("pending entry stamped a previous head: %+v", p)
		}
	}
}

func assertDeltaReview(t *testing.T, plan DispatchPlan) {
	t.Helper()
	if len(plan.ReviewKicks) == 0 {
		t.Fatalf("no review kick: %+v", plan)
	}
	for _, k := range plan.ReviewKicks {
		if k.DeltaPreviousHead != unreadPriorHead || !strings.Contains(k.Message, "DELTA RE-REVIEW") {
			t.Fatalf("a real requires_human no longer anchors a delta (previous head %q):\n%s", k.DeltaPreviousHead, k.Message)
		}
	}
}

func TestPlanDeltaUnreadPriorVerdictGetsFullReview(t *testing.T) {
	cases := []struct {
		name    string
		summary func(Perspective) string
	}{
		{"hive plumbing refused every read", func(Perspective) string { return plumbingRefusedSummary }},
		{"rate limit", func(p Perspective) string { return testsuite1116Summaries[p] }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			art := unreadPriorArtifact(t, allUnreadPriorReports(tc.summary))
			if art.Items[0].Verdict != VerdictRequiresHuman {
				t.Fatalf("test premise: stored verdict = %s, want requires_human", art.Items[0].Verdict)
			}
			plan := PlanDispatch([]PullRequest{baseMergeHead()}, art, DispatchState{}, deltaOpts(reviewer("r1")))
			assertFullReview(t, plan)
		})
	}
}

// The PR has no diff against its base, which re-stamps the previous verdict
// without a session (hivecommons/hive#15499). A verdict nobody read for is
// not carried that way either: the head is reviewed.
func TestPlanDeltaUnreadPriorVerdictIsNotRestampedAcrossEmptyBaseDiff(t *testing.T) {
	art := unreadPriorArtifact(t, allUnreadPriorReports(func(Perspective) string { return plumbingRefusedSummary }))
	pr := baseMergeHead()
	pr.BaseDiffEmpty = true
	plan := PlanDispatch([]PullRequest{pr}, art, DispatchState{}, deltaOpts(reviewer("r1")))
	assertFullReview(t, plan)
}

// One perspective could not read while the others read and approved: that
// perspective has never seen the PR, so the next head is reviewed in full.
func TestPlanDeltaPriorWithOneUnreadPerspectiveGetsFullReview(t *testing.T) {
	var reports []PerspectiveReport
	for _, p := range DefaultPerspectives {
		if p == PerspectiveSecurity {
			reports = append(reports, unreadPriorReport(p, VerdictRequiresHuman, plumbingRefusedSummary))
			continue
		}
		reports = append(reports, unreadPriorReport(p, VerdictApprove, "Read the diff; fine."))
	}
	plan := PlanDispatch([]PullRequest{baseMergeHead()}, unreadPriorArtifact(t, reports), DispatchState{}, deltaOpts(reviewer("r1")))
	assertFullReview(t, plan)
}

// With the report files still on disk, the collect sets them aside and the
// merge withdraws the stored verdict they alone produced; the next head then
// has no previous verdict and gets a first, full review.
func TestStoredUnreadPriorReleasedOnDiskThenNewHeadReviewedInFull(t *testing.T) {
	root := t.TempDir()
	reportDir := filepath.Join(root, "reports")
	artifactPath := filepath.Join(root, "data", ReviewVerdictsFile)
	reports := allUnreadPriorReports(func(Perspective) string { return plumbingRefusedSummary })
	seedPreUpgradeVerdict(t, reportDir, artifactPath, reports, deltaNow.Add(-2*time.Hour))

	artifact, err := CollectAndMerge(reportDir, artifactPath, AggregateOptions{}, deltaNow)
	if err != nil {
		t.Fatal(err)
	}
	if agg, ok := artifact.AggregateFor(unreadPriorRepo, unreadPriorNum, unreadPriorHead); ok {
		t.Fatalf("stored plumbing-refused verdict still stands for the previous head: %s %v", agg.Verdict, agg.Reasons)
	}
	plan := PlanDispatch([]PullRequest{baseMergeHead()}, artifact, DispatchState{}, deltaOpts(reviewer("r1")))
	assertFullReview(t, plan)
}

// A requires_human from a review that read the PR still anchors a delta, as
// before: a real reason, or the plumbing words with an in-scope finding
// (something was read and judged) while every other perspective read it.
func TestPlanDeltaRealRequiresHumanStillAnchorsDelta(t *testing.T) {
	cases := []struct {
		name    string
		reports func() []PerspectiveReport
	}{
		// The security perspective, so the hold stands on a contributor PR
		// too: the contributor rule resolves a non-security requires_human
		// hands-free, and the premise below needs a requires_human prior.
		{"a real reason", func() []PerspectiveReport {
			var out []PerspectiveReport
			for _, p := range DefaultPerspectives {
				if p == PerspectiveSecurity {
					out = append(out, unreadPriorReport(p, VerdictRequiresHuman, "Read the diff: the new job runs on pull_request_target with write permissions; a person must decide whether that is acceptable."))
					continue
				}
				out = append(out, unreadPriorReport(p, VerdictApprove, "Read the diff; fine."))
			}
			return out
		}},
		{"plumbing words with an in-scope finding", func() []PerspectiveReport {
			var out []PerspectiveReport
			for _, p := range DefaultPerspectives {
				if p == PerspectiveSecurity {
					out = append(out, unreadPriorReport(p, VerdictRequiresHuman, plumbingRefusedSummary, leakFinding))
					continue
				}
				out = append(out, unreadPriorReport(p, VerdictApprove, "Read the diff; fine."))
			}
			return out
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			art := unreadPriorArtifact(t, tc.reports())
			if art.Items[0].Verdict != VerdictRequiresHuman {
				t.Fatalf("test premise: stored verdict = %s, want requires_human", art.Items[0].Verdict)
			}
			plan := PlanDispatch([]PullRequest{baseMergeHead()}, art, DispatchState{}, deltaOpts(reviewer("r1")))
			assertDeltaReview(t, plan)
		})
	}
}

// PriorAnchorsDelta is what the sweep's compare fetch (reviewDeltaDiffFor)
// and the planner both ask, so a prior with an unread perspective costs no
// compare either.
func TestPriorAnchorsDeltaRefusesUnreadPrior(t *testing.T) {
	unread := unreadPriorArtifact(t, allUnreadPriorReports(func(Perspective) string { return plumbingRefusedSummary })).Items[0]
	if PriorAnchorsDelta(unread) {
		t.Fatalf("a prior nobody read for anchors a delta: %+v", unread)
	}
	var reports []PerspectiveReport
	for _, p := range DefaultPerspectives {
		if p == PerspectiveSecurity {
			reports = append(reports, unreadPriorReport(p, VerdictRequiresHuman, "Read the diff: the new job runs on pull_request_target with write permissions; a person must decide whether that is acceptable."))
			continue
		}
		reports = append(reports, unreadPriorReport(p, VerdictApprove, "Read the diff; fine."))
	}
	if real := unreadPriorArtifact(t, reports).Items[0]; !PriorAnchorsDelta(real) {
		t.Fatalf("a real requires_human no longer anchors a delta: %+v", real)
	}
}
