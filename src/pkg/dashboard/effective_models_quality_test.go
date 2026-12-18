package dashboard

import (
	"encoding/json"
	"reflect"
	"strconv"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

func qualityBool(v bool) *bool { return &v }

// qualityFixture is one model's PRs and runs covering every #22347 case:
// first-push pass/fail/unknown, maintainer vs bot-only vs unknown authorship,
// closed-unmerged with an existing close reason, and timing samples with
// missing data.
func qualityFixture(now time.Time) ([]ghpkg.PullRequest, []TaskRunRecord) {
	pr := func(n int, created time.Time, merged time.Time, closed bool, labels []string, rework ghpkg.PRReworkStats) ghpkg.PullRequest {
		p := ghpkg.PullRequest{
			Repo: "org/repo", Number: n, URL: "https://github.com/org/repo/pull/" + strconv.Itoa(n),
			HiveAttributed: true, HiveModel: "quality-model", HiveBackend: "pi",
			CreatedAt: created, MergedAt: merged, Labels: labels, Rework: rework,
		}
		if closed {
			p.State, p.ClosedAt = "closed", now.Add(-time.Hour)
		}
		return p
	}
	prs := []ghpkg.PullRequest{
		// Merged, CI passed on first push, no maintainer commits.
		pr(1, now.Add(-2*time.Hour), now.Add(-time.Hour), false, nil, ghpkg.PRReworkStats{TimeToMergeMinutes: 60, FirstPushCIPassed: qualityBool(true), MaintainerCommitsKnown: true}),
		// Merged, CI failed on first push, one maintainer commit.
		pr(2, now.Add(-4*time.Hour), now.Add(-time.Hour), false, nil, ghpkg.PRReworkStats{TimeToMergeMinutes: 180, FirstPushCIPassed: qualityBool(false), MaintainerCommits: 1, MaintainerCommitsKnown: true}),
		// Merged with nothing measured: unknown CI, unknown authorship, no time to merge.
		pr(3, now.Add(-3*time.Hour), now.Add(-time.Hour), false, nil, ghpkg.PRReworkStats{}),
		// Closed unmerged: one superseded (existing #18719 reason), one other.
		pr(4, now.Add(-5*time.Hour), time.Time{}, true, []string{ghpkg.SupersededLabel}, ghpkg.PRReworkStats{MaintainerCommitsKnown: true}),
		pr(5, now.Add(-5*time.Hour), time.Time{}, true, nil, ghpkg.PRReworkStats{MaintainerCommitsKnown: true}),
		// Open: its CI verdict counts, its maintainer commits do not (not decided yet).
		pr(6, now.Add(-time.Hour), time.Time{}, false, nil, ghpkg.PRReworkStats{FirstPushCIPassed: qualityBool(true), MaintainerCommits: 2, MaintainerCommitsKnown: true}),
	}
	run := func(ts time.Time, durS float64, prURL string) TaskRunRecord {
		return TaskRunRecord{TS: ts.Format(time.RFC3339), Backend: "pi", Model: "quality-model", Outcome: outcomeCompleted, PRVerified: prURL != "", PRURL: prURL, DurationS: durS}
	}
	runs := []TaskRunRecord{
		// Claimed 30m before PR 1 opened.
		run(now.Add(-90*time.Minute), 3600, prs[0].URL),
		// Claimed 60m before PR 2 opened.
		run(now.Add(-3*time.Hour), 7200, prs[1].URL),
		// No duration: claim time unknown, no sample.
		run(now.Add(-time.Hour), 0, prs[2].URL),
		// PR not in the list: no sample.
		run(now.Add(-time.Hour), 600, "https://github.com/org/repo/pull/999"),
		// Claimed after its PR opened (rework of an existing PR): no sample.
		run(now.Add(-30*time.Minute), 60, prs[5].URL),
		// No PR at all.
		run(now.Add(-time.Hour), 600, ""),
	}
	return prs, runs
}

func TestEffectiveModelsQualityColumns(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	prs, runs := qualityFixture(now)
	got := aggregateContributeEffectiveModelsSample(prs, runs, "7d", "all", effectiveModelsSample{MinMergedPRs: 1}, now, effectiveModelsFailureAttributionAll)
	rows := append(append([]contributeEffectiveModelRow(nil), got.Ranked...), got.Insufficient...)
	if len(rows) != 1 {
		t.Fatalf("rows = %+v, want one quality-model row", rows)
	}
	q := rows[0].effectiveModelQualityColumns
	if q.FirstPushCISamples != 3 || q.FirstPushCIPassed != 2 || !qualityApprox(q.FirstPushCIPassRate, 2.0/3) {
		t.Errorf("first-push CI = %d/%d (%.3f), want 2/3: unknown CI must stay out of the denominator", q.FirstPushCIPassed, q.FirstPushCISamples, q.FirstPushCIPassRate)
	}
	if q.MaintainerEditSamples != 4 || q.MaintainerEditedPRs != 1 || !qualityApprox(q.MaintainerEditRate, 0.25) {
		t.Errorf("maintainer edit = %d/%d (%.3f), want 1/4: unknown authorship and open PRs excluded", q.MaintainerEditedPRs, q.MaintainerEditSamples, q.MaintainerEditRate)
	}
	if q.ClosedUnmerged != 2 || !qualityApprox(q.ClosedUnmergedRate, 0.4) {
		t.Errorf("closed unmerged = %d (%.3f), want 2 of 5 decided PRs", q.ClosedUnmerged, q.ClosedUnmergedRate)
	}
	if want := (governorPRModelCloseReasons{Superseded: 1, Other: 1}); q.ClosedUnmergedReasons != want {
		t.Errorf("close reasons = %+v, want %+v (the existing #18719 split)", q.ClosedUnmergedReasons, want)
	}
	if q.ClaimToPRSamples != 2 || q.MedianClaimToPRMinutes != 45 {
		t.Errorf("claim→PR = %dm over %d, want 45m over 2 (missing duration, unknown PR, pre-claim PR skipped)", q.MedianClaimToPRMinutes, q.ClaimToPRSamples)
	}
	if q.PRToMergeSamples != 2 || q.MedianPRToMergeMinutes != 120 {
		t.Errorf("PR→merge = %dm over %d, want 120m over 2 (missing time to merge skipped)", q.MedianPRToMergeMinutes, q.PRToMergeSamples)
	}
}

// The governor view must serialize the same values as the effective-models
// row for the same model.
func TestGovernorPRModelEffectivenessMirrorsQualityColumns(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	prs, runs := qualityFixture(now)
	sample := effectiveModelsSample{MinMergedPRs: 1}
	superseded := governorPRModelsSupersededKeys(prs)

	contribute := aggregateContributeEffectiveModelsSuperseded(prs, runs, "7d", "all", sample, effectiveModelsSortRaw, superseded, now, effectiveModelsFailureAttributionAll, effectiveModelsOptions{Now: now})

	resp := aggregateGovernorPRModels(prs, "7d", now)
	applyGovernorPRModelCloseReasons(&resp, prs, superseded, now)
	runStats := aggregateEffectiveRunStats(runs, effectiveModelsFilterAll)
	addEffectiveClaimToPR(runStats, runs, prs, effectiveRunStatsModelKey)
	effective := aggregateEffectiveModelsFromPRAggregationSample(resp, runStats, effectiveModelsFilterAll, sample, effectiveModelsFailureAttributionAll, effectiveModelsOptions{Now: now})
	applyGovernorPRModelEffectiveness(&resp, effective, sample.MinMergedPRs)

	if len(resp.Buckets) != 1 {
		t.Fatalf("buckets = %+v, want one", resp.Buckets)
	}
	rows := append(append([]contributeEffectiveModelRow(nil), contribute.Ranked...), contribute.Insufficient...)
	if len(rows) != 1 {
		t.Fatalf("rows = %+v, want one", rows)
	}
	gov, row := resp.Buckets[0].Effectiveness.effectiveModelQualityColumns, rows[0].effectiveModelQualityColumns
	if !reflect.DeepEqual(gov, row) {
		t.Fatalf("governor quality %+v != effective-models quality %+v", gov, row)
	}

	// Both endpoints carry the columns under the same JSON names.
	var govJSON, rowJSON map[string]any
	b, _ := json.Marshal(resp.Buckets[0].Effectiveness)
	_ = json.Unmarshal(b, &govJSON)
	b, _ = json.Marshal(rows[0])
	_ = json.Unmarshal(b, &rowJSON)
	for _, key := range []string{"first_push_ci_pass_rate", "first_push_ci_samples", "maintainer_edit_rate", "maintainer_edit_samples", "closed_unmerged_rate", "closed_unmerged_reasons", "median_claim_to_pr_minutes", "claim_to_pr_samples", "median_pr_to_merge_minutes", "pr_to_merge_samples"} {
		if _, ok := govJSON[key]; !ok {
			t.Errorf("governor effectiveness JSON missing %q", key)
		}
		if !reflect.DeepEqual(govJSON[key], rowJSON[key]) {
			t.Errorf("%s: governor %v != effective-models %v", key, govJSON[key], rowJSON[key])
		}
	}
}

func TestEffectiveModelsQualityColumnsEmptyWhenUnmeasured(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	prs := []ghpkg.PullRequest{{Repo: "org/repo", Number: 1, HiveAttributed: true, HiveModel: "bare", HiveBackend: "pi", CreatedAt: now.Add(-time.Hour)}}
	got := aggregateContributeEffectiveModelsSample(prs, nil, "7d", "all", effectiveModelsSample{MinMergedPRs: 1}, now, effectiveModelsFailureAttributionAll)
	rows := append(append([]contributeEffectiveModelRow(nil), got.Ranked...), got.Insufficient...)
	if len(rows) != 1 {
		t.Fatalf("rows = %+v", rows)
	}
	if q := rows[0].effectiveModelQualityColumns; q != (effectiveModelQualityColumns{}) {
		t.Fatalf("unmeasured open PR produced quality %+v, want all zero samples", q)
	}
}

func qualityApprox(a, b float64) bool {
	d := a - b
	return d < 1e-9 && d > -1e-9
}
