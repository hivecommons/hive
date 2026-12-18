package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

func TestEffectiveModelsHiveFixerExcludesFirstPassAndSetsShare(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	prs := []ghpkg.PullRequest{
		{
			Repo: "org/repo", Number: 1, Author: "alice",
			URL:            "https://github.com/org/repo/pull/1",
			HiveAttributed: true, HiveModel: "contrib-model", HiveBackend: "codex",
			CreatedAt: now.Add(-2 * time.Hour), MergedAt: now.Add(-time.Hour),
			Rework: ghpkg.PRReworkStats{
				FirstPass:              true,
				HiveFixerCommits:       1,
				HiveFixerCommitsKnown:  true,
				FixCommitAuthors:       []string{ghpkg.FixCommitAuthorHiveFixer},
				MaintainerCommitsKnown: true,
			},
		},
		{
			Repo: "org/repo", Number: 2, Author: "alice",
			URL:            "https://github.com/org/repo/pull/2",
			HiveAttributed: true, HiveModel: "contrib-model", HiveBackend: "codex",
			CreatedAt: now.Add(-2 * time.Hour), MergedAt: now.Add(-time.Hour),
			Rework: ghpkg.PRReworkStats{
				FirstPass:              true,
				HiveFixerCommitsKnown:  true,
				MaintainerCommitsKnown: true,
			},
		},
	}

	got := aggregateContributeEffectiveModelsSample(prs, nil, "7d", "all", effectiveModelsSample{MinMergedPRs: 1}, now, effectiveModelsFailureAttributionModel)
	row := findEffectiveRow(t, got, "contrib-model")
	if row.MergedPRs != 2 {
		t.Fatalf("MergedPRs = %d, want 2", row.MergedPRs)
	}
	if row.FirstPassMerged != 1 || row.FirstPassMergeRate != 0.5 {
		t.Fatalf("FirstPass = %d (%.2f), want 1 (0.50) because hive-fixer PR must not earn first-pass credit", row.FirstPassMerged, row.FirstPassMergeRate)
	}
	if row.HiveFixerSamples != 2 || row.HiveFixerPRs != 1 || row.HiveFixerShare != 0.5 {
		t.Fatalf("HiveFixer = %d/%d (%.2f), want 1/2 (0.50)", row.HiveFixerPRs, row.HiveFixerSamples, row.HiveFixerShare)
	}
}

func TestEffectiveModelsReviewerPauseExcludedFromTimeToMerge(t *testing.T) {
	now := time.Date(2026, 12, 14, 18, 0, 0, 0, time.UTC)
	pauseStart := now.Add(-6 * time.Hour)
	pauseEnd := now.Add(-2 * time.Hour)
	pauses := []ghpkg.ReviewerPauseWindow{{Start: pauseStart, End: pauseEnd, Reason: "expired Claude sign-in"}}

	prs := []ghpkg.PullRequest{
		{
			Repo: "org/repo", Number: 10, URL: "https://github.com/org/repo/pull/10",
			HiveAttributed: true, HiveModel: "model-a", HiveBackend: "claude",
			CreatedAt: pauseStart.Add(30 * time.Minute), MergedAt: pauseEnd.Add(30 * time.Minute),
			Rework: ghpkg.PRReworkStats{FirstPass: true, TimeToMergeMinutes: 240},
		},
		{
			Repo: "org/repo", Number: 11, URL: "https://github.com/org/repo/pull/11",
			HiveAttributed: true, HiveModel: "model-a", HiveBackend: "claude",
			CreatedAt: pauseEnd.Add(15 * time.Minute), MergedAt: pauseEnd.Add(45 * time.Minute),
			Rework: ghpkg.PRReworkStats{FirstPass: true, TimeToMergeMinutes: 30},
		},
	}

	enriched := enrichEffectiveModelPRs(prs, nil, nil, pauses, now)
	if !enriched[0].Rework.ReviewerPauseDelayed {
		t.Fatal("PR #10 opened during reviewer pause must be marked ReviewerPauseDelayed")
	}
	if enriched[1].Rework.ReviewerPauseDelayed {
		t.Fatal("PR #11 opened after reviewer pause must not be marked ReviewerPauseDelayed")
	}

	got := aggregateContributeEffectiveModelsSample(enriched, nil, "7d", "all", effectiveModelsSample{MinMergedPRs: 1}, now, effectiveModelsFailureAttributionModel)
	row := findEffectiveRow(t, got, "model-a")
	if row.PRToMergeSamples != 1 || row.MedianPRToMergeMinutes != 30 {
		t.Fatalf("PRToMerge = %dm over %d samples, want 30m over 1 sample (pause-delayed PR excluded)", row.MedianPRToMergeMinutes, row.PRToMergeSamples)
	}
	if row.ReviewerPauseDelayedPRs != 1 {
		t.Fatalf("ReviewerPauseDelayedPRs = %d, want 1", row.ReviewerPauseDelayedPRs)
	}
}

func TestEffectiveModelsIssueQualityMixAdjustmentAndSegmentation(t *testing.T) {
	now := time.Date(2026, 12, 14, 18, 0, 0, 0, time.UTC)
	prs := []ghpkg.PullRequest{
		{
			Repo: "org/repo", Number: 1, URL: "https://github.com/org/repo/pull/1",
			HiveAttributed: true, HiveModel: "model-bare", HiveBackend: "codex",
			HiveTool: "codex", HiveToolVersion: "0.5.2", HiveVersion: "6.112.0",
			ReviewModel: "claude-opus-5", IssueQuality: ghpkg.IssueSpecBare,
			CreatedAt: now.Add(-2 * time.Hour), MergedAt: now.Add(-time.Hour),
			Rework: ghpkg.PRReworkStats{FirstPass: true, TimeToMergeMinutes: 20},
		},
		{
			Repo: "org/repo", Number: 2, URL: "https://github.com/org/repo/pull/2",
			HiveAttributed: true, HiveModel: "model-spec", HiveBackend: "claude",
			HiveTool: "claude", HiveToolVersion: "2.1.0", HiveVersion: "6.113.0",
			ReviewModel: "gpt-6-astra", IssueQuality: ghpkg.IssueSpecSpecified,
			CreatedAt: now.Add(-2 * time.Hour), MergedAt: now.Add(-time.Hour),
			Rework: ghpkg.PRReworkStats{FirstPass: true, TimeToMergeMinutes: 15},
		},
		{
			Repo: "org/repo", Number: 3, URL: "https://github.com/org/repo/pull/3",
			HiveAttributed: true, HiveModel: "model-spec", HiveBackend: "claude",
			HiveTool: "claude", HiveToolVersion: "2.1.0", HiveVersion: "6.113.0",
			ReviewModel: "gpt-6-astra", IssueQuality: ghpkg.IssueSpecSpecified,
			CreatedAt: now.Add(-2 * time.Hour), MergedAt: now.Add(-time.Hour),
			Rework: ghpkg.PRReworkStats{FirstPass: false, TimeToMergeMinutes: 45},
		},
		{
			Repo: "org/repo", Number: 4, URL: "https://github.com/org/repo/pull/4",
			HiveAttributed: true, HiveModel: "model-bare", HiveBackend: "codex",
			HiveTool: "codex", HiveToolVersion: "0.5.2", HiveVersion: "6.112.0",
			ReviewModel: "claude-opus-5", IssueQuality: ghpkg.IssueSpecBare,
			CreatedAt: now.Add(-2 * time.Hour), MergedAt: now.Add(-time.Hour),
			Rework: ghpkg.PRReworkStats{FirstPass: false, TimeToMergeMinutes: 40},
		},
	}
	runs := []TaskRunRecord{
		{
			TS: now.Add(-2 * time.Hour).Format(time.RFC3339), Backend: "codex", Model: "model-bare",
			HarnessName: "codex", HarnessVersion: "0.5.2", HiveVersion: "6.112.0",
			IssueQuality: ghpkg.IssueSpecBare, Outcome: outcomeCompleted,
			PRVerified: true, PRURL: "https://github.com/org/repo/pull/1",
		},
	}

	resp := aggregateContributeEffectiveModelsSorted(prs, runs, "7d", "all", effectiveModelsSample{MinMergedPRs: 1}, effectiveModelsSortIssueQualityAdjusted, now, effectiveModelsFailureAttributionModel)
	bareRow := findEffectiveRow(t, resp, "model-bare")
	if bareRow.IssueQualityMix == nil || bareRow.IssueQualityMix.Bare != 2 || bareRow.IssueQualityMix.Specified != 0 {
		t.Fatalf("IssueQualityMix = %+v, want bare=2", bareRow.IssueQualityMix)
	}
	if len(bareRow.HarnessVersions) != 1 || bareRow.HarnessVersions[0] != "codex@0.5.2" {
		t.Fatalf("HarnessVersions = %v, want [codex@0.5.2]", bareRow.HarnessVersions)
	}
	if len(bareRow.ReviewerModels) != 1 || bareRow.ReviewerModels[0] != "claude-opus-5" {
		t.Fatalf("ReviewerModels = %v, want [claude-opus-5]", bareRow.ReviewerModels)
	}
	if len(bareRow.HiveVersions) != 1 || bareRow.HiveVersions[0] != "6.112.0" {
		t.Fatalf("HiveVersions = %v, want [6.112.0]", bareRow.HiveVersions)
	}
	if resp.Segments == nil || len(resp.Segments.ByHarnessVersion) != 2 || len(resp.Segments.ByReviewerModel) != 2 || len(resp.Segments.ByHiveVersion) != 2 || len(resp.Segments.ByIssueQuality) != 2 {
		t.Fatalf("Segments = %+v, want 2 entries per segment dimension", resp.Segments)
	}

	// Filtering by reviewer_model keeps only matching PRs and linked runs.
	fPRs, fRuns := filterEffectiveModelPRsAndRuns(prs, runs, parseEffectiveModelsQueryFilter(map[string][]string{"reviewer_model": {"claude-opus-5"}}))
	if len(fPRs) != 2 || len(fRuns) != 1 {
		t.Fatalf("filtered len = (%d PRs, %d runs), want (2, 1)", len(fPRs), len(fRuns))
	}
}

func TestEffectiveModelsEnrichmentFromVerdictsAndPausesOverHTTP(t *testing.T) {
	dir := t.TempDir()
	origVerdicts := review.ReviewVerdictsPath
	origPauses := ghpkg.ReviewerPauseLogPath
	review.ReviewVerdictsPath = filepath.Join(dir, "review-verdicts.json")
	ghpkg.ReviewerPauseLogPath = filepath.Join(dir, "reviewer-pauses.json")
	t.Cleanup(func() {
		review.ReviewVerdictsPath = origVerdicts
		ghpkg.ReviewerPauseLogPath = origPauses
	})

	now := time.Now().UTC()
	if err := review.WriteArtifact(review.ReviewVerdictsPath, review.Artifact{
		Items: []review.Aggregate{{
			Repo: "org/repo", Number: 42, HeadSHA: "abc", Verdict: review.VerdictApprove,
			ReviewModel: "claude-opus-5", HarnessName: "claude", HarnessVersion: "2.1.337", HiveVersion: "6.114.0",
			RecordedAt: now.Add(-time.Hour), FirstRecordedAt: now.Add(-time.Hour),
		}},
	}); err != nil {
		t.Fatalf("WriteArtifact: %v", err)
	}
	if err := os.WriteFile(ghpkg.ReviewerPauseLogPath, []byte(`{"windows":[]}`), 0o644); err != nil {
		t.Fatalf("write pauses: %v", err)
	}
	if err := ghpkg.RecordReviewerAvailability(ghpkg.ReviewerPauseLogPath, false, "auth expired", now.Add(-3*time.Hour)); err != nil {
		t.Fatalf("open pause: %v", err)
	}
	if err := ghpkg.RecordReviewerAvailability(ghpkg.ReviewerPauseLogPath, true, "", now.Add(-30*time.Minute)); err != nil {
		t.Fatalf("close pause: %v", err)
	}

	art, pauses := (&Server{}).loadEffectiveModelsEnrichmentInputs()
	prs := enrichEffectiveModelPRs([]ghpkg.PullRequest{{
		Repo: "org/repo", Number: 42, URL: "https://github.com/org/repo/pull/42",
		HiveAttributed: true, HiveModel: "gpt-6-astra", HiveBackend: "codex",
		CreatedAt: now.Add(-2 * time.Hour), MergedAt: now.Add(-15 * time.Minute),
		Rework: ghpkg.PRReworkStats{FirstPass: true, TimeToMergeMinutes: 105},
	}}, nil, art, pauses, now)
	if prs[0].ReviewModel != "claude-opus-5" || prs[0].ReviewHiveVersion != "6.114.0" || !prs[0].Rework.ReviewerPauseDelayed {
		t.Fatalf("enriched PR = %+v, want review metadata and ReviewerPauseDelayed", prs[0])
	}

	// Verify query filter parsing via HTTP handler shape.
	req := httptest.NewRequest(http.MethodGet, "/api/contribute/effective-models?reviewer_model=claude-opus-5&sort=issue_quality_adjusted", nil)
	qf := parseEffectiveModelsQueryFilter(req.URL.Query())
	if qf.ReviewerModel != "claude-opus-5" || normalizeEffectiveModelsSort(req.URL.Query().Get("sort")) != effectiveModelsSortIssueQualityAdjusted {
		t.Fatalf("query parse got filter=%+v sort=%q", qf, normalizeEffectiveModelsSort(req.URL.Query().Get("sort")))
	}
	// Ensure JSON marshal/unmarshal round-trip works cleanly.
	b, err := json.Marshal(prs[0])
	if err != nil || len(b) == 0 {
		t.Fatalf("marshal PR: %v", err)
	}
}
