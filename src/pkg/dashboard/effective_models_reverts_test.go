package dashboard

import (
	"strconv"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// revertPR builds one attributed PR of the revert fixture. reverts is the
// reference the enumeration would have parsed out of the body ("#N" or
// "owner/repo#N"), as PullRequest.Reverts stores it.
func revertPR(repo string, n int, title, reverts string, created, merged time.Time) ghpkg.PullRequest {
	return ghpkg.PullRequest{
		Repo: repo, Number: n, Title: title, Reverts: reverts,
		URL:            "https://github.com/" + repo + "/pull/" + strconv.Itoa(n),
		HiveAttributed: true, HiveModel: "revert-model", HiveBackend: "omp",
		CreatedAt: created, MergedAt: merged, State: "closed",
	}
}

func TestRevertedPRKeysTitleBodyAndCrossRepo(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	old := now.Add(-20 * 24 * time.Hour)
	prs := []ghpkg.PullRequest{
		// Original 1: reverted by title form (GitHub's generated title, no
		// body reference).
		revertPR("org/repo", 1, "Add the widget", "", old, old.Add(time.Hour)),
		revertPR("org/repo", 2, `Revert "Add the widget"`, "", old.Add(2*time.Hour), old.Add(48*time.Hour)),
		// Original 3: reverted by the body's same-repo reference.
		revertPR("org/repo", 3, "Fix the widget", "", old, old.Add(time.Hour)),
		revertPR("org/repo", 4, `Revert "Fix the widget"`, "#3", old.Add(2*time.Hour), old.Add(72*time.Hour)),
		// Original 5 in org/other: reverted from org/repo by a cross-repo
		// body reference.
		revertPR("org/other", 5, "Break the widget", "", old, old.Add(time.Hour)),
		revertPR("org/repo", 6, `Revert "Break the widget"`, "org/other#5", old.Add(2*time.Hour), old.Add(96*time.Hour)),
		// Original 7: its revert merged 18 days after the merge, past the
		// 14-day window, so it is not recorded.
		revertPR("org/repo", 7, "Slow revert", "", old, old.Add(time.Hour)),
		revertPR("org/repo", 8, `Revert "Slow revert"`, "#7", old.Add(2*time.Hour), old.Add(18*24*time.Hour)),
		// A revert naming a PR that is not in the list: nothing to record.
		revertPR("org/repo", 9, `Revert "Unlisted"`, "#99", old.Add(2*time.Hour), old.Add(48*time.Hour)),
	}
	keys := revertedPRKeys(prs, effectiveModelsRevertWindow)
	want := map[string]bool{
		"org/repo#1":  true,
		"org/repo#3":  true,
		"org/other#5": true,
	}
	if len(keys) != len(want) {
		t.Fatalf("reverted keys = %+v, want exactly %v", keys, want)
	}
	for key := range want {
		if _, ok := keys[key]; !ok {
			t.Errorf("reverted keys missing %q: %+v", key, keys)
		}
	}
	if got := keys["org/repo#3"]; !got.Equal(prs[3].MergedAt) {
		t.Errorf("revert time for #3 = %v, want the revert PR's merge %v", got, prs[3].MergedAt)
	}
	if _, ok := keys["org/repo#7"]; ok {
		t.Error("a revert 18 days after the merge must not count within the 14-day window")
	}
	if _, ok := keys["org/repo#9"]; ok {
		t.Error("a revert naming an unlisted PR must record nothing")
	}
}

// The 14-day revert rate: a merged PR counts as reverted when the revert
// merged within 14 days of its merge; merged PRs younger than 14 days stay
// out of the denominator so a recent PR cannot look clean by default.
func TestEffectiveModelsRevertRate(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	old := now.Add(-20 * 24 * time.Hour)
	prs := []ghpkg.PullRequest{
		// Old and reverted within the window: numerator and denominator.
		revertPR("org/repo", 1, "one", "", old, old.Add(time.Hour)),
		revertPR("org/repo", 2, `Revert "one"`, "#1", old.Add(2*time.Hour), old.Add(5*24*time.Hour)),
		// Old and never reverted: denominator only.
		revertPR("org/repo", 3, "two", "", old, old.Add(time.Hour)),
		// Merged 5 days ago: too recent for the denominator even though it
		// was already reverted.
		revertPR("org/repo", 4, "three", "", now.Add(-5*24*time.Hour), now.Add(-5*24*time.Hour)),
		revertPR("org/repo", 5, `Revert "three"`, "#4", now.Add(-4*24*time.Hour), now.Add(-3*24*time.Hour)),
	}
	// All five PRs are attributed to revert-model, so one row carries the
	// whole fixture (the two reverts of its own PRs included).
	got := aggregateContributeEffectiveModelsSample(prs, nil, "all", "all", effectiveModelsSample{MinMergedPRs: 1}, now, effectiveModelsFailureAttributionModel)
	rows := append(append([]contributeEffectiveModelRow(nil), got.Ranked...), got.Insufficient...)
	if len(rows) != 1 {
		t.Fatalf("rows = %+v, want one revert-model row", rows)
	}
	q := rows[0].effectiveModelQualityColumns
	if q.RevertEligible14d != 3 || q.Reverted14d != 1 {
		t.Errorf("reverts = %d/%d, want 1 of 3 old merged PRs (the 5-day-old merge stays out of the denominator)", q.Reverted14d, q.RevertEligible14d)
	}
	if !revertApprox(q.RevertRate14d, 1.0/3) {
		t.Errorf("revert rate = %.3f, want 1/3", q.RevertRate14d)
	}
}

// The governor view must serialize the same revert figures as the
// effective-models row for the same model.
func TestGovernorPRModelEffectivenessMirrorsRevertColumns(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	old := now.Add(-20 * 24 * time.Hour)
	prs := []ghpkg.PullRequest{
		revertPR("org/repo", 1, "one", "", old, old.Add(time.Hour)),
		revertPR("org/repo", 2, `Revert "one"`, "#1", old.Add(2*time.Hour), old.Add(5*24*time.Hour)),
		revertPR("org/repo", 3, "two", "", old, old.Add(time.Hour)),
	}
	got := aggregateContributeEffectiveModelsSample(prs, nil, "all", "all", effectiveModelsSample{MinMergedPRs: 1}, now, effectiveModelsFailureAttributionModel)
	rows := append(append([]contributeEffectiveModelRow(nil), got.Ranked...), got.Insufficient...)
	if len(rows) != 1 {
		t.Fatalf("rows = %+v", rows)
	}
	resp := aggregateGovernorPRModels(prs, "all", now)
	if len(resp.Buckets) != 1 {
		t.Fatalf("buckets = %+v", resp.Buckets)
	}
	b := resp.Buckets[0]
	if b.Quality.Reverted14d != rows[0].Reverted14d || b.Quality.RevertEligible14d != rows[0].RevertEligible14d || b.Quality.RevertRate14d != rows[0].RevertRate14d {
		t.Fatalf("governor revert figures %+v != row %+v", b.Quality, rows[0].effectiveModelQualityColumns)
	}
}

// An outside-queue PR is not a model row, but its merge and its revert are
// still in the list the revert check scans: a registered contributor's
// trailer-less PR reverted within 14 days must be seen (#24053).
func TestRevertedPRKeysSeesOutsideQueuePRs(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	merged := now.Add(-5 * 24 * time.Hour)
	outside := ghpkg.PullRequest{
		Repo: "org/repo", Number: 40, Title: "contributor work", Author: "repires",
		OutsideQueue: true, State: "closed", CreatedAt: merged.Add(-time.Hour), MergedAt: merged,
	}
	revert := ghpkg.PullRequest{
		Repo: "org/repo", Number: 41, Title: `Revert "contributor work"`, Author: "repires",
		OutsideQueue: true, State: "closed", Reverts: "#40",
		CreatedAt: merged.Add(time.Hour), MergedAt: merged.Add(24 * time.Hour),
	}
	keys := revertedPRKeys([]ghpkg.PullRequest{outside, revert}, effectiveModelsRevertWindow)
	if got := keys["org/repo#40"]; !got.Equal(revert.MergedAt) {
		t.Fatalf("reverted keys = %+v, want org/repo#40 at the revert's merge", keys)
	}

	// Outside-queue PRs never produce a concrete/ranked model bucket: they
	// land only in an unattributed bucket with their outside-queue share (#24055).
	resp := aggregateGovernorPRModels([]ghpkg.PullRequest{outside, revert}, "all", now)
	for _, b := range resp.Buckets {
		if !unattributedStatsModel(b.Model) {
			t.Fatalf("outside-queue PRs produced concrete model bucket: %+v", b)
		}
		if b.OutsideQueuePRs != 2 || !revertApprox(b.OutsideQueueShare, 1.0) {
			t.Fatalf("unattributed bucket outside-queue stats = %d / %v, want 2 / 1.0", b.OutsideQueuePRs, b.OutsideQueueShare)
		}
	}
}

func revertApprox(a, b float64) bool {
	d := a - b
	return d < 1e-9 && d > -1e-9
}
