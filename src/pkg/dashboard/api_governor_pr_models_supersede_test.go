package dashboard

import (
	"strconv"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/modelfamily"
)

// hivecommons/hive#24969: an original PR and the replacement that supersedes
// it are one PR in the model and contributor stats. The original's model and
// author keep the chain's outcome (never first pass); the replacement is not
// counted as a PR of its own; a superseded close is never a loss.

func supersedePR(number int, model, author string, created time.Time) ghpkg.PullRequest {
	return ghpkg.PullRequest{
		Repo: "org/repo", Number: number, URL: "https://github.com/org/repo/pull/" + strconv.Itoa(number),
		HiveAttributed: true, HiveModel: model, HiveBackend: "claude", Author: author,
		CreatedAt: created, State: "open",
	}
}

func supersedeBucket(t *testing.T, resp governorPRModelsResponse, model string) (governorPRModelBucket, bool) {
	t.Helper()
	for _, b := range resp.Buckets {
		if b.Model == modelfamily.Canonical(model) {
			return b, true
		}
	}
	return governorPRModelBucket{}, false
}

func TestSupersededChainCountsAsOneMergedPRForTheOriginal(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	a := supersedePR(1, "opus", "alice", now.Add(-6*time.Hour))
	a.State, a.ClosedAt = "closed", now.Add(-3*time.Hour)
	a.Rework = ghpkg.PRReworkStats{FirstPass: true, ReviewRounds: 1}
	b := supersedePR(2, "sonnet", "hivecommons-hive[bot]", now.Add(-3*time.Hour))
	b.State, b.MergedAt, b.ClosedAt = "closed", now.Add(-1*time.Hour), now.Add(-1*time.Hour)
	b.Supersedes = 1
	b.Rework = ghpkg.PRReworkStats{FirstPass: true, ReviewRounds: 1, FixAttempts: 1}

	folded := foldSupersededPRChains([]ghpkg.PullRequest{a, b})
	if len(folded) != 1 || folded[0].Number != 1 {
		t.Fatalf("folded = %+v, want only the original #1", folded)
	}
	got := folded[0]
	if got.MergedAt.IsZero() || !got.MergedAt.Equal(b.MergedAt) {
		t.Fatalf("original should carry the replacement's merge, got MergedAt=%v", got.MergedAt)
	}
	if got.Rework.FirstPass {
		t.Fatal("a superseded chain is never first pass")
	}
	if got.Author != "alice" || got.HiveModel != "opus" {
		t.Fatalf("attribution must stay with the original: author=%q model=%q", got.Author, got.HiveModel)
	}
	if want := 5 * 60; got.Rework.TimeToMergeMinutes != want {
		t.Fatalf("time to merge = %d min, want %d (from the original opening)", got.Rework.TimeToMergeMinutes, want)
	}
	if got.Rework.ReviewRounds != 2 || got.Rework.FixAttempts < 1 {
		t.Fatalf("rework should add up across the chain: %+v", got.Rework)
	}

	resp := aggregateGovernorPRModels(folded, governorPRModelsWindow7d, now)
	opus, ok := supersedeBucket(t, resp, "opus")
	if !ok || opus.Merged != 1 || opus.ClosedUnmerged != 0 || opus.PRs != 1 {
		t.Fatalf("opus bucket = %+v, want 1 PR, 1 merged, 0 closed (merge rate 100%%, not 50%%)", opus)
	}
	if opus.Rework.FirstPassMerged != 0 {
		t.Fatalf("opus first-pass merged = %d, want 0", opus.Rework.FirstPassMerged)
	}
	if sonnet, ok := supersedeBucket(t, resp, "sonnet"); ok && sonnet.Merged != 0 {
		t.Fatalf("the replacement's model must not get a merged PR of its own: %+v", sonnet)
	}
}

func TestSupersededChainBothClosedIsOneClosedPR(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	a := supersedePR(1, "opus", "alice", now.Add(-6*time.Hour))
	a.State, a.ClosedAt = "closed", now.Add(-3*time.Hour)
	b := supersedePR(2, "sonnet", "bob", now.Add(-3*time.Hour))
	b.State, b.ClosedAt, b.Supersedes = "closed", now.Add(-1*time.Hour), 1

	folded := foldSupersededPRChains([]ghpkg.PullRequest{a, b})
	resp := aggregateGovernorPRModels(folded, governorPRModelsWindow7d, now)
	opus, _ := supersedeBucket(t, resp, "opus")
	if opus.PRs != 1 || opus.ClosedUnmerged != 1 {
		t.Fatalf("opus = %+v, want one closed-unmerged PR, not two", opus)
	}
	if _, ok := supersedeBucket(t, resp, "sonnet"); ok {
		t.Fatal("the replacement must not appear as a PR of its own")
	}
}

func TestOrdinaryClosedPRStillCountsAsClosed(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	a := supersedePR(1, "opus", "alice", now.Add(-6*time.Hour))
	a.State, a.ClosedAt = "closed", now.Add(-3*time.Hour)
	folded := foldSupersededPRChains([]ghpkg.PullRequest{a})
	if len(folded) != 1 || governorPRModelOutcome(folded[0]) != "closed_unmerged" {
		t.Fatalf("a PR closed for another reason must stay closed: %+v", folded)
	}
}

func TestSupersededChainOfThreeCreditsTheFirst(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	a := supersedePR(1, "opus", "alice", now.Add(-9*time.Hour))
	a.State, a.ClosedAt = "closed", now.Add(-6*time.Hour)
	b := supersedePR(2, "sonnet", "bob", now.Add(-6*time.Hour))
	b.State, b.ClosedAt, b.Supersedes = "closed", now.Add(-3*time.Hour), 1
	c := supersedePR(3, "gpt", "hivecommons-hive[bot]", now.Add(-3*time.Hour))
	c.State, c.MergedAt, c.ClosedAt, c.Supersedes = "closed", now, now, 2

	folded := foldSupersededPRChains([]ghpkg.PullRequest{c, b, a})
	if len(folded) != 1 || folded[0].Number != 1 || folded[0].MergedAt.IsZero() {
		t.Fatalf("folded = %+v, want only #1, merged", folded)
	}
}

func TestSupersededOriginalWhoseReplacementIsOutsideTheSampleStaysClosed(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	a := supersedePR(1, "opus", "alice", now.Add(-6*time.Hour))
	a.State, a.ClosedAt, a.Labels = "closed", now.Add(-3*time.Hour), []string{ghpkg.SupersededLabel}
	folded := foldSupersededPRChains([]ghpkg.PullRequest{a})
	if len(folded) != 1 || governorPRModelOutcome(folded[0]) != "closed_unmerged" {
		t.Fatalf("with no replacement in the sample the original keeps the #18719 treatment: %+v", folded)
	}
}

func TestOpenOriginalIsNotFolded(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	a := supersedePR(1, "opus", "alice", now.Add(-6*time.Hour))
	b := supersedePR(2, "sonnet", "bob", now.Add(-3*time.Hour))
	b.Supersedes = 1
	folded := foldSupersededPRChains([]ghpkg.PullRequest{a, b})
	if len(folded) != 2 {
		t.Fatalf("an original still open is not folded yet: %+v", folded)
	}
}
