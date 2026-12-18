package dashboard

import (
	"strconv"
	"strings"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

func TestAnnotateProbableDuplicatesFlagsOnlyWeakerSpelling(t *testing.T) {
	parent := &contributeEffectiveModelRow{Model: "ornith-1.5-35b-a3b", MergedPRs: 38, RunCount: 40}
	child := &contributeEffectiveModelRow{Model: "ornith-1.5-35b", MergedPRs: 1, RunCount: 1}
	equalA := &contributeEffectiveModelRow{Model: "gpt-6.2-sol", MergedPRs: 3, RunCount: 3}
	equalB := &contributeEffectiveModelRow{Model: "gpt-6.2-sol-pro", MergedPRs: 3, RunCount: 3}
	flagged := annotateProbableDuplicates([]*contributeEffectiveModelRow{parent, child, equalA, equalB})

	if child.ProbableDuplicateOf != "ornith-1.5-35b-a3b" || !flagged[child] {
		t.Errorf("child probable duplicate = %q flagged=%v, want ornith-1.5-35b-a3b", child.ProbableDuplicateOf, flagged[child])
	}
	for _, row := range []*contributeEffectiveModelRow{parent, equalA, equalB} {
		if row.ProbableDuplicateOf != "" {
			t.Errorf("%s probable duplicate = %q, want unset", row.Model, row.ProbableDuplicateOf)
		}
	}
}

func TestEffectiveModelsRollupDoesNotRankProbableDuplicate(t *testing.T) {
	resp := governorPRModelsResponse{Window: "30d", Buckets: []governorPRModelBucket{
		{Model: "ornith-1.5-35b-a3b", PRs: 38, Merged: 38},
		// Meets the sample on its own, so only the probable-duplicate
		// rule keeps it out of the ranked list (#24041).
		{Model: "ornith-1.5-35b", PRs: 6, Merged: 6},
	}}
	got := aggregateEffectiveModelsFromPRAggregationSample(resp, nil, effectiveModelsFilterAll,
		effectiveModelsSample{MinMergedPRs: 5}, effectiveModelsFailureAttributionAll, effectiveModelsOptions{})
	for _, row := range got.Ranked {
		if row.Model == "ornith-1.5-35b" {
			t.Fatalf("probable duplicate ranked separately: %+v", row)
		}
	}
	found := false
	for _, row := range got.Insufficient {
		if row.Model == "ornith-1.5-35b" {
			found = true
			if row.ProbableDuplicateOf != "ornith-1.5-35b-a3b" {
				t.Errorf("insufficient row probable duplicate = %q, want ornith-1.5-35b-a3b", row.ProbableDuplicateOf)
			}
		}
	}
	if !found {
		t.Fatalf("probable duplicate row missing from insufficient list: ranked=%+v insufficient=%+v", got.Ranked, got.Insufficient)
	}
}

func TestGovernorSummaryProbableDuplicateNotJudged(t *testing.T) {
	resp := governorPRModelsResponse{Window: "7d", Buckets: []governorPRModelBucket{
		{Model: "ornith-1.5-35b-a3b", Configurations: []governorPRModelConfiguration{summaryConfig("solo", 10, 10, 0)}},
		{Model: "ornith-1.5-35b", Configurations: []governorPRModelConfiguration{summaryConfig("solo", 6, 6, 0)}},
	}}
	got := buildGovernorPRModelsSummary(resp, effectiveModelsSample{MinMergedPRs: 5})

	child := summaryRow(t, got, "ornith-1.5-35b", "solo")
	if child.ProbableDuplicateOf != "ornith-1.5-35b-a3b" {
		t.Errorf("child probable duplicate = %q, want ornith-1.5-35b-a3b", child.ProbableDuplicateOf)
	}
	if child.Verdict != prModelVerdictInsufficient {
		t.Errorf("child verdict = %q, want %q", child.Verdict, prModelVerdictInsufficient)
	}
	if !strings.Contains(child.Reason, "Probable duplicate of ornith-1.5-35b-a3b") {
		t.Errorf("child reason = %q, want it to name the probable duplicate", child.Reason)
	}
	if parent := summaryRow(t, got, "ornith-1.5-35b-a3b", "solo"); parent.ProbableDuplicateOf != "" {
		t.Errorf("parent probable duplicate = %q, want unset", parent.ProbableDuplicateOf)
	}
}

// A producing run whose executor canonicalizes to a different model than
// the bucket its PR trailer keyed (#24041): its spelling must not label
// the bucket's configuration row, while a matching spelling still does.
func TestGovernorConfigurationsSpellingsStayWithinBucketModel(t *testing.T) {
	now := time.Now().UTC()
	pr := func(n int) ghpkg.PullRequest {
		return ghpkg.PullRequest{
			Repo: "org/repo", Number: n, URL: "https://github.com/org/repo/pull/" + strconv.Itoa(n),
			HiveAttributed: true, HiveModel: "claude-sonnet-5.5", HiveBackend: "omp", HiveEffort: "high",
			CreatedAt: now, MergedAt: now,
		}
	}
	run := func(n int, model string) TaskRunRecord {
		return TaskRunRecord{
			TS: now.Format(time.RFC3339), Username: "rc-user", Backend: "omp", Model: model,
			Outcome: outcomeCompleted, PRVerified: true,
			PRURL: "https://github.com/org/repo/pull/" + strconv.Itoa(n),
		}
	}
	prs := []ghpkg.PullRequest{pr(7), pr(8)}
	runs := []TaskRunRecord{run(7, "gpt-5.6-luna"), run(8, "claude-sonnet-5-5")}
	resp := aggregateGovernorPRModels(prs, "7d", now)
	applyGovernorPRModelConfigurations(&resp, prs, runs, effectiveModelsSample{MinMergedPRs: 1}, now, effectiveModelsFailureAttributionAll)

	if len(resp.Buckets) != 1 || resp.Buckets[0].Model != "claude-sonnet-5.5" {
		t.Fatalf("buckets = %+v, want the one claude-sonnet-5.5 bucket", resp.Buckets)
	}
	seen := map[string]bool{}
	for _, c := range resp.Buckets[0].Configurations {
		for _, s := range c.ModelSpellings {
			seen[s] = true
		}
	}
	if seen["gpt-5.6-luna"] {
		t.Errorf("gpt-5.6-luna spelling leaked into the claude-sonnet-5.5 row: %v", seen)
	}
	if !seen["claude-sonnet-5-5"] {
		t.Errorf("matching spelling claude-sonnet-5-5 was dropped: %v", seen)
	}
}
