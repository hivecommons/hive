package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/evidence"
	"github.com/hivecommons/hive/pkg/review"
)

// noteRequestState is the Review track of a head whose bundle holds one change
// request with findings of the given severities, newer than agg. A nil agg is a
// head with no aggregate yet.
func noteRequestState(agg *review.Aggregate, severities ...string) string {
	now := time.Date(2026, 12, 29, 4, 0, 29, 0, time.UTC)
	pr, _, status := trackerActivityFixture(now)
	var findings []evidence.Finding
	for _, s := range severities {
		findings = append(findings, evidence.Finding{Severity: s, Summary: "the API row does not name the draft read"})
	}
	bundle := &evidence.Bundle{Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, UpdatedAt: now,
		Verdicts: []evidence.Verdict{{Perspective: "docs-currency", Verdict: "changes_requested", RecordedAt: now, Findings: findings}}}
	if agg != nil {
		agg.Repo, agg.Number, agg.HeadSHA, agg.Verdict = pr.Repo, pr.Number, pr.HeadSHA, review.Verdict("incomplete")
	}
	return stageTrackerReviewActivity(pr, bundle, agg, review.DispatchState{}, status, now).State
}

// A request made only of low or info notes does not block once the aggregate
// reads it, so it must not read as a block before that either. Observed
// 2026-12-29 on hivecommons/hive#27865 (hive v6): the pull request was handed
// out for such a request one second before the same head was approved.
func TestStageTrackerNoteOnlyRequestIsNotABlock(t *testing.T) {
	for _, severities := range [][]string{{"low"}, {"info"}, {"low", "info"}} {
		if got := noteRequestState(&review.Aggregate{HiveAuthoredKnown: true}, severities...); got == "changes_requested" {
			t.Fatalf("a request with only %v findings reads as changes_requested", severities)
		}
	}
}

// Every other request still blocks at once. This test passes before and after
// the fix.
func TestStageTrackerNoteRequestStillBlocksWhereItShould(t *testing.T) {
	for _, tc := range []struct {
		name       string
		agg        *review.Aggregate
		severities []string
	}{
		{"medium finding", &review.Aggregate{HiveAuthoredKnown: true}, []string{"low", "medium"}},
		{"no finding", &review.Aggregate{HiveAuthoredKnown: true}, nil},
		{"hive authored", &review.Aggregate{HiveAuthoredKnown: true, HiveAuthored: true}, []string{"low"}},
		{"authorship unknown", &review.Aggregate{}, []string{"low"}},
		{"block_at P3", &review.Aggregate{HiveAuthoredKnown: true, BlockAt: "P3"}, []string{"low"}},
		{"no aggregate", nil, []string{"low"}},
	} {
		if got := noteRequestState(tc.agg, tc.severities...); got != "changes_requested" {
			t.Errorf("%s: review state = %q, want changes_requested", tc.name, got)
		}
	}
}
