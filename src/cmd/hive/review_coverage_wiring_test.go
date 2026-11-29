package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/outputschema"
	"github.com/hivecommons/hive/pkg/review"
)

// The verdict refresh counts each owed perspective by name: under combined
// perspectives every configured one, and under split dispatch with a cap
// every perspective the dispatch state says was asked.

func writeCoverageReport(t *testing.T, dir string, p review.Perspective, verdict review.Verdict, summary string) {
	t.Helper()
	report := review.PerspectiveReport{
		AgentReport: outputschema.AgentReport{
			Lane: "review-swarm", Kind: outputschema.KindReview, Summary: summary,
			Findings: []outputschema.Finding{}, PRsOpened: []outputschema.PROpened{}, BeadsFiled: []outputschema.BeadFiled{},
		},
		Repo: "hivecommons/hive", Number: 4321, HeadSHA: reviewTestSHA, Perspective: p, Verdict: verdict,
	}
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, review.ReportFilePrefix(report.Repo, report.Number)+string(p)+".json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// unreadSummary is a report the collect sets aside as no verdict
// (review.UnreadableReviewReason).
const unreadSummary = "Not reviewed: could not read the PR, every GitHub read returned HTTP 429"

func refreshedCoverageVerdict(t *testing.T, mutate func(*config.Config)) review.Aggregate {
	t.Helper()
	c := reviewSwarmConfig()
	mutate(c)
	refreshReviewVerdictsForPRs(c, []review.PullRequest{{Repo: "hivecommons/hive", Number: 4321}}, restoreTestLogger())
	artifact, err := review.LoadArtifact("")
	if err != nil {
		t.Fatal(err)
	}
	agg, ok := artifact.AggregateFor("hivecommons/hive", 4321, reviewTestSHA)
	if !ok {
		t.Fatalf("no verdict collected: %+v", artifact)
	}
	return agg
}

func TestRefreshReviewVerdictsCombinedCapOwesEveryPerspective(t *testing.T) {
	dir := redirectReviewPaths(t)
	for _, p := range []review.Perspective{review.PerspectiveCorrectness, review.PerspectiveSecurity, review.PerspectiveIntentAlignment, review.PerspectiveStyle} {
		writeCoverageReport(t, dir, p, review.VerdictApprove, string(p)+" review")
	}
	writeCoverageReport(t, dir, review.PerspectiveDocsCurrency, review.VerdictRequiresHuman, unreadSummary)
	agg := refreshedCoverageVerdict(t, func(c *config.Config) {
		c.Review.CombinedPerspectives = true
		c.Review.MaxPerspectivesPerPR = 3
	})
	if agg.Verdict == review.VerdictApprove || agg.MergeEligible {
		t.Fatalf("head approved without docs-currency: %+v", agg)
	}
	if agg.Verdict != review.VerdictIncomplete || !strings.Contains(strings.Join(agg.Reasons, " "), "docs-currency") {
		t.Fatalf("verdict = %s (%v), want incomplete naming docs-currency", agg.Verdict, agg.Reasons)
	}
}

func TestRefreshReviewVerdictsSplitCapOwesEachAskedPerspective(t *testing.T) {
	dir := redirectReviewPaths(t)
	asked := time.Now().UTC().Add(-10 * time.Minute)
	var pending []review.PendingReview
	for _, p := range []review.Perspective{review.PerspectiveCorrectness, review.PerspectiveSecurity, review.PerspectiveDocsCurrency} {
		pending = append(pending, review.PendingReview{Repo: "hivecommons/hive", Number: 4321, HeadSHA: reviewTestSHA, Perspective: p, Agent: "reviewer", Dispatched: asked})
	}
	if err := review.WriteDispatchState("", review.DispatchState{Pending: pending}); err != nil {
		t.Fatal(err)
	}
	writeCoverageReport(t, dir, review.PerspectiveCorrectness, review.VerdictApprove, "correctness review")
	writeCoverageReport(t, dir, review.PerspectiveSecurity, review.VerdictApprove, "security review")
	// A report for a perspective nobody asked for fills the cap's count.
	writeCoverageReport(t, dir, review.PerspectiveStyle, review.VerdictApprove, "style review")
	writeCoverageReport(t, dir, review.PerspectiveDocsCurrency, review.VerdictRequiresHuman, unreadSummary)
	agg := refreshedCoverageVerdict(t, func(c *config.Config) {
		c.Review.MaxPerspectivesPerPR = 3
	})
	if agg.Verdict == review.VerdictApprove || agg.MergeEligible {
		t.Fatalf("head approved without docs-currency: %+v", agg)
	}
	if agg.Verdict != review.VerdictIncomplete || !strings.Contains(strings.Join(agg.Reasons, " "), "docs-currency") {
		t.Fatalf("verdict = %s (%v), want incomplete naming docs-currency", agg.Verdict, agg.Reasons)
	}
}
