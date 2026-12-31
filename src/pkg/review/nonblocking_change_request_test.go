package review

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/outputschema"
)

// hivecommons/hive#23644: a reviewer called its only finding "Low,
// non-blocking ... That doesn't block the merge" and still handed in
// changes_requested, which parked a dependency bot's PR on the owner.
func TestNonBlockingChangeRequestAggregatesAsApprove(t *testing.T) {
	low := outputschema.Finding{Title: "two notes still say fedora:44", Severity: outputschema.SeverityLow, Summary: "fix on main", ReviewScope: "in-scope"}
	info := outputschema.Finding{Title: "consider a comment", Severity: outputschema.SeverityInfo, Summary: "optional", ReviewScope: "in-scope"}
	medium := outputschema.Finding{Title: "base image digest unpinned", Severity: outputschema.SeverityMedium, Summary: "pin it", ReviewScope: "in-scope"}

	tests := []struct {
		name         string
		findings     []outputschema.Finding
		hiveAuthored bool
		blockAt      string
		want         Verdict
	}{
		{name: "all low or info is approve", findings: []outputschema.Finding{low, info}, want: VerdictApprove},
		{name: "one blocking finding keeps changes_requested", findings: []outputschema.Finding{low, medium}, want: VerdictChangesRequested},
		{name: "unknown severity keeps changes_requested", findings: []outputschema.Finding{low, {Title: "x", Severity: "required", Summary: "s", ReviewScope: "in-scope"}}, want: VerdictChangesRequested},
		{name: "hive-authored low finding still goes to the fixer", findings: []outputschema.Finding{low}, hiveAuthored: true, want: VerdictChangesRequested},
		{name: "block_at P3 makes low blocking", findings: []outputschema.Finding{low, info}, blockAt: "P3", want: VerdictChangesRequested},
		{name: "block_at p3 is matched without regard to case", findings: []outputschema.Finding{low}, blockAt: "p3", want: VerdictChangesRequested},
		{name: "block_at P2 leaves low below the line", findings: []outputschema.Finding{low, info}, blockAt: "P2", want: VerdictApprove},
		{name: "block_at P1 does not downgrade medium", findings: []outputschema.Finding{low, medium}, blockAt: "P1", want: VerdictChangesRequested},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := baseReport(PerspectiveDocsCurrency, VerdictChangesRequested, tt.findings...)
			r.HiveAuthored = tt.hiveAuthored
			reports := withApprovingSiblings(r)
			for i := range reports {
				reports[i].HiveAuthored = tt.hiveAuthored
			}
			got := AggregateReports(reports, AggregateOptions{BlockAt: tt.blockAt})
			if got.Perspectives[PerspectiveDocsCurrency] != tt.want || got.Verdict != tt.want {
				t.Fatalf("aggregate verdict = %s (docs-currency %s), want %s: %+v", got.Verdict, got.Perspectives[PerspectiveDocsCurrency], tt.want, got)
			}
			if len(got.Findings) != len(tt.findings) {
				t.Fatalf("aggregate findings = %+v, want the %d notes kept", got.Findings, len(tt.findings))
			}
		})
	}
}

// hivecommons/hive#29138: a review asked for a change "before merge" that the
// hive then recorded as approve, so nobody knew it did not block.
func TestNonBlockingFindingsGuidanceAsksTheReviewToSaySo(t *testing.T) {
	const want = "does not block the merge"
	if !strings.Contains(nonBlockingFindingsGuidanceFor(""), want) || strings.Contains(nonBlockingFindingsGuidanceFor("P3"), want) {
		t.Fatalf("guidance must ask for %q exactly when low findings do not block", want)
	}
}

// Under block_at P3 the reviewer must not be told to approve a low-only
// change request: the aggregation keeps such a verdict, but an approve the
// reviewer hands in directly could not be blocked again.
func TestNonBlockingFindingsGuidanceFollowsBlockAt(t *testing.T) {
	pr := PullRequest{Repo: "o/r", Number: 1, HeadSHA: "abc"}
	for _, blockAt := range []string{"", "P1", "P2", "P3", "p3"} {
		p3 := strings.EqualFold(blockAt, "P3")
		prompts := map[string]string{
			"perspective": BuildPerspectivePromptWith(PerspectiveCorrectness, pr, PromptOptions{BlockAt: blockAt}),
			"combined":    BuildCombinedPrompt(pr, []Perspective{PerspectiveCorrectness, PerspectiveSecurity}, PromptOptions{BlockAt: blockAt}),
		}
		for name, prompt := range prompts {
			if got := strings.Contains(prompt, nonBlockingFindingsGuidance); got == p3 {
				t.Errorf("block_at %q %s prompt: approve-low guidance present = %v, want %v", blockAt, name, got, !p3)
			}
			if got := strings.Contains(prompt, nonBlockingFindingsGuidanceAtP3); got != p3 {
				t.Errorf("block_at %q %s prompt: P3 guidance present = %v, want %v", blockAt, name, got, p3)
			}
		}
	}
}
