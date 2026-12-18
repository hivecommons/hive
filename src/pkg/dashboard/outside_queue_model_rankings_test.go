package dashboard

import (
	"fmt"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/modelfamily"
)

// TestOutsideQueueRouterAliasPRStaysOutOfRankedModels is the regression test
// for hivecommons/hive#24055: a merged PR by a registered contributor with no
// claim or run, whose registered model is a router alias, must never count in
// any ranked model row (prs, merged_prs, or reverted_14d), and must appear
// only under the unattributed "router alias (model not resolved)" row with its
// outside-the-queue share.
func TestOutsideQueueRouterAliasPRStaysOutOfRankedModels(t *testing.T) {
	t.Setenv("HIVE_CONTRIBUTORS_DIR", t.TempDir())
	if err := saveContributorProfile(&ContributorProfile{
		GitHubUsername: "repires",
		ContributorID:  "c-repires",
		TrustTier:      "trusted",
		CLIBackend:     "omp",
		Model:          "9router/hive-free",
		ModelSource:    modelSourceRouterAlias,
	}); err != nil {
		t.Fatalf("saveContributorProfile: %v", err)
	}

	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	oldMerge := now.Add(-20 * 24 * time.Hour)

	var prs []ghpkg.PullRequest
	var runs []TaskRunRecord
	for i := 1; i <= 5; i++ {
		prs = append(prs, ghpkg.PullRequest{
			Repo:           "org/repo",
			Number:         i,
			Title:          fmt.Sprintf("ranked work %d", i),
			Author:         "alice",
			HiveAttributed: true,
			HiveModel:      "claude-opus-5.5",
			HiveBackend:    "claude",
			State:          "closed",
			CreatedAt:      oldMerge.Add(-time.Hour),
			MergedAt:       oldMerge,
		})
		runs = append(runs, TaskRunRecord{
			TS:          oldMerge.Add(-30 * time.Minute).Format(time.RFC3339),
			Username:    "alice",
			Backend:     "claude",
			Model:       "claude-opus-5.5",
			ModelSource: modelSourceObserved,
			Outcome:     outcomeCompleted,
			PRVerified:  true,
			DurationS:   60,
			PRURL:       fmt.Sprintf("https://github.com/org/repo/pull/%d", i),
		})
	}
	// Registered contributor PR opened outside the queue (no trailer, no claim,
	// no run), plus its revert merged 2 days later.
	prs = append(prs,
		ghpkg.PullRequest{
			Repo:         "org/repo",
			Number:       40,
			Title:        "outside-queue feature",
			Author:       "repires",
			OutsideQueue: true,
			State:        "closed",
			CreatedAt:    oldMerge.Add(-time.Hour),
			MergedAt:     oldMerge,
		},
		ghpkg.PullRequest{
			Repo:         "org/repo",
			Number:       41,
			Title:        `Revert "outside-queue feature"`,
			Author:       "repires",
			OutsideQueue: true,
			State:        "closed",
			Reverts:      "#40",
			CreatedAt:    oldMerge.Add(24 * time.Hour),
			MergedAt:     oldMerge.Add(48 * time.Hour),
		},
	)

	projectedPRs, projectedRuns := (*Server)(nil).modelStatsEfforts(prs, runs)
	prAgg := aggregateGovernorPRModels(projectedPRs, "all", now)

	var concreteBucket, aliasBucket *governorPRModelBucket
	for i := range prAgg.Buckets {
		b := &prAgg.Buckets[i]
		switch b.Model {
		case "claude-opus-5.5":
			concreteBucket = b
		case modelStatsUnresolvedAlias:
			aliasBucket = b
		case "9router/hive-free", "hive-free":
			t.Fatalf("router alias name leaked into model buckets: %+v", *b)
		}
	}
	if concreteBucket == nil {
		t.Fatalf("missing concrete model bucket in %+v", prAgg.Buckets)
	}
	if concreteBucket.PRs != 5 || concreteBucket.Merged != 5 || concreteBucket.Quality.Reverted14d != 0 {
		t.Fatalf("concrete bucket polluted: %+v", *concreteBucket)
	}
	if concreteBucket.OutsideQueuePRs != 0 || concreteBucket.OutsideQueueShare != 0 {
		t.Fatalf("concrete bucket outside-queue = %d/%v, want 0/0", concreteBucket.OutsideQueuePRs, concreteBucket.OutsideQueueShare)
	}
	if aliasBucket == nil {
		t.Fatalf("missing unresolved router-alias bucket in %+v", prAgg.Buckets)
	}
	if aliasBucket.PRs != 2 || aliasBucket.Merged != 2 || aliasBucket.OutsideQueuePRs != 2 || !revertApprox(aliasBucket.OutsideQueueShare, 1.0) {
		t.Fatalf("unresolved alias bucket = %+v, want 2 PRs, 2 merged, 2 outside-queue (1.0)", *aliasBucket)
	}
	if aliasBucket.Quality.RevertEligible14d != 2 || aliasBucket.Quality.Reverted14d != 1 {
		t.Fatalf("unresolved alias revert quality = %+v, want 1 of 2", aliasBucket.Quality)
	}

	eff := aggregateContributeEffectiveModelsSuperseded(
		projectedPRs, projectedRuns, "all", effectiveModelsFilterAll,
		effectiveModelsSample{MinMergedPRs: 1}, effectiveModelsSortRaw,
		nil, now, effectiveModelsFailureAttributionModel, effectiveModelsOptions{},
	)
	if len(eff.Ranked) != 1 || eff.Ranked[0].Model != "claude-opus-5.5" {
		t.Fatalf("ranked rows = %+v, want only claude-opus-5.5", eff.Ranked)
	}
	if eff.Ranked[0].PRs != 5 || eff.Ranked[0].MergedPRs != 5 || eff.Ranked[0].Reverted14d != 0 || eff.Ranked[0].OutsideQueuePRs != 0 || eff.Ranked[0].OutsideQueueShare != 0 {
		t.Fatalf("ranked row polluted by outside-queue PR: %+v", eff.Ranked[0])
	}
	var foundAlias *contributeEffectiveModelRow
	for i := range eff.Insufficient {
		if eff.Insufficient[i].Model == modelStatsUnresolvedAlias {
			foundAlias = &eff.Insufficient[i]
		}
	}
	if foundAlias == nil {
		t.Fatalf("unresolved router-alias row missing from Insufficient: %+v", eff.Insufficient)
	}
	if !foundAlias.Unattributed || foundAlias.EffectivenessRank != 0 {
		t.Fatalf("unresolved router-alias row must be unattributed and unranked: %+v", *foundAlias)
	}
	if foundAlias.Heading != modelStatsUnresolvedAliasLabel {
		t.Fatalf("unresolved router-alias heading = %q, want %q", foundAlias.Heading, modelStatsUnresolvedAliasLabel)
	}
	if foundAlias.OutsideQueuePRs != 2 || !revertApprox(foundAlias.OutsideQueueShare, 1.0) {
		t.Fatalf("unresolved router-alias outside-queue = %d/%v, want 2/1.0", foundAlias.OutsideQueuePRs, foundAlias.OutsideQueueShare)
	}

	// Contributor filter keeps outside-queue PRs; hive filter excludes them.
	contribEff := aggregateContributeEffectiveModelsSuperseded(
		projectedPRs, projectedRuns, "all", effectiveModelsFilterContributor,
		effectiveModelsSample{MinMergedPRs: 1}, effectiveModelsSortRaw,
		nil, now, effectiveModelsFailureAttributionModel, effectiveModelsOptions{},
	)
	seenInContrib := false
	for _, r := range contribEff.Insufficient {
		if r.Model == modelStatsUnresolvedAlias && r.OutsideQueuePRs == 2 {
			seenInContrib = true
		}
	}
	if !seenInContrib {
		t.Fatalf("filter=contributor dropped outside-queue router-alias row: %+v", contribEff.Insufficient)
	}
	hiveEff := aggregateContributeEffectiveModelsSuperseded(
		projectedPRs, projectedRuns, "all", effectiveModelsFilterHive,
		effectiveModelsSample{MinMergedPRs: 1}, effectiveModelsSortRaw,
		nil, now, effectiveModelsFailureAttributionModel, effectiveModelsOptions{},
	)
	for _, r := range append(hiveEff.Ranked, hiveEff.Insufficient...) {
		if r.OutsideQueuePRs > 0 {
			t.Fatalf("filter=hive included outside-queue PRs: %+v", r)
		}
	}
}

func TestOutsideQueuePRNeverEntersConcreteModelBucket(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	pr := ghpkg.PullRequest{
		Repo:         "org/repo",
		Number:       77,
		Author:       "bob",
		OutsideQueue: true,
		HiveModel:    "claude-opus-5.5",
		State:        "closed",
		CreatedAt:    now.Add(-2 * time.Hour),
		MergedAt:     now.Add(-time.Hour),
	}
	resp := aggregateGovernorPRModels([]ghpkg.PullRequest{pr}, "all", now)
	if len(resp.Buckets) != 1 || resp.Buckets[0].Model != modelfamily.Unknown {
		t.Fatalf("outside-queue PR bucket = %+v, want only %q", resp.Buckets, modelfamily.Unknown)
	}
	if resp.Buckets[0].OutsideQueuePRs != 1 || !revertApprox(resp.Buckets[0].OutsideQueueShare, 1.0) {
		t.Fatalf("outside-queue stats = %d/%v, want 1/1.0", resp.Buckets[0].OutsideQueuePRs, resp.Buckets[0].OutsideQueueShare)
	}
}
