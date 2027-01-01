package review

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPerspectivesForHookPerRepo(t *testing.T) {
	alphaSet, err := NewPerspectiveSet([]string{"correctness"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	betaSet, err := NewPerspectiveSet([]string{"security", "style"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	forRepo := func(repo string) PerspectiveSet {
		switch repo {
		case "acme/alpha":
			return alphaSet
		case "acme/beta":
			return betaSet
		default:
			return PerspectiveSet{}
		}
	}

	now := time.Date(2026, 8, 7, 1, 2, 3, 0, time.UTC)
	prs := []PullRequest{
		{Repo: "acme/alpha", Number: 1, Title: "alpha", Author: "hive-bot[bot]", HeadSHA: "sha-a", URL: "https://example.invalid/alpha/1", Lane: "quality"},
		{Repo: "acme/beta", Number: 2, Title: "beta", Author: "hive-bot[bot]", HeadSHA: "sha-b", URL: "https://example.invalid/beta/2", Lane: "quality"},
	}
	plan := PlanDispatch(prs, Artifact{}, DispatchState{}, DispatchOptions{
		RequireApproval:    true,
		FanOut:             true,
		MaxParallelReviews: 5,
		ProjectOrg:         "acme",
		Now:                now,
		Agents:             []AgentCapability{reviewer("r1"), reviewer("r2"), reviewer("r3")},
		PerspectivesFor:    forRepo,
	})
	var alphaPersp, betaPersp []Perspective
	for _, k := range plan.ReviewKicks {
		switch k.Repo {
		case "acme/alpha":
			alphaPersp = append(alphaPersp, k.Perspective)
		case "acme/beta":
			betaPersp = append(betaPersp, k.Perspective)
		}
	}
	if len(alphaPersp) != 1 || alphaPersp[0] != PerspectiveCorrectness {
		t.Fatalf("acme/alpha kicks = %v, want [correctness]", alphaPersp)
	}
	if len(betaPersp) != 2 || betaPersp[0] != PerspectiveSecurity || betaPersp[1] != PerspectiveStyle {
		t.Fatalf("acme/beta kicks = %v, want [security style]", betaPersp)
	}

	alphaApprove := baseReport(PerspectiveCorrectness, VerdictApprove)
	alphaApprove.Repo = "acme/alpha"
	alphaApprove.Number = 1
	alphaApprove.HeadSHA = "sha-a"

	betaSecurity := baseReport(PerspectiveSecurity, VerdictApprove)
	betaSecurity.Repo = "acme/beta"
	betaSecurity.Number = 2
	betaSecurity.HeadSHA = "sha-b"

	aopts := AggregateOptions{PerspectivesFor: forRepo}
	if got := AggregateReports([]PerspectiveReport{alphaApprove}, aopts); got.Verdict != VerdictApprove || !got.MergeEligible {
		t.Fatalf("alpha aggregate = %+v, want approve+mergeable", got)
	}
	if got := AggregateReports([]PerspectiveReport{betaSecurity}, aopts); got.Verdict != VerdictIncomplete || got.MergeEligible {
		t.Fatalf("beta partial aggregate = %+v, want incomplete", got)
	}

	reportDir := t.TempDir()
	artifactPath := filepath.Join(t.TempDir(), "artifact.json")
	for name, rep := range map[string]PerspectiveReport{
		ReviewReportFilePrefix + "alpha-correctness" + ReviewReportFileSuffix: alphaApprove,
		ReviewReportFilePrefix + "beta-security" + ReviewReportFileSuffix:     betaSecurity,
	} {
		raw, err := json.Marshal(rep)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(reportDir, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	merged, err := CollectAndMerge(reportDir, artifactPath, aopts, now)
	if err != nil {
		t.Fatalf("CollectAndMerge failed: %v", err)
	}
	if len(merged.Items) != 2 {
		t.Fatalf("CollectAndMerge items = %d, want 2", len(merged.Items))
	}
}
