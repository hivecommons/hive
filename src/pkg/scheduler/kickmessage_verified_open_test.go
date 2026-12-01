package scheduler

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/github"
)

func TestFormatIssueList_VerifiedOpenCompletionHandoff(t *testing.T) {
	s := newScheduler()
	result, _ := s.formatIssueListWithPolicy([]github.Issue{{
		Repo: "widgets", Number: 7, Title: "Implement the remaining criteria",
		Labels: []string{github.PartiallyAddressedLabel, github.VerifiedOpenLabel},
		ClaimContext: &github.IssueClaimContext{
			PRRepo: "widgets", PRNumber: 21, MergedPR: true, Reference: true,
		},
	}})
	for _, want := range []string{
		"do NOT re-verify, implement the rest",
		"once ALL remaining acceptance criteria are satisfied",
		"end the completion note with `" + github.VerificationMarker(github.VerificationVerdictComplete, 21) + "`",
		"include the PRs that delivered the remainder in prs",
		"hive closes it after they merge, or parks it for a person to close",
	} {
		if !strings.Contains(result, want) {
			t.Errorf("missing %q in verified-open kick: %s", want, result)
		}
	}
	if strings.Contains(result, "verify once") || strings.Contains(result, github.VerificationMarker(github.VerificationVerdictPartial, 21)) {
		t.Errorf("the completion handoff must not repeat the initial verification: %s", result)
	}
}
