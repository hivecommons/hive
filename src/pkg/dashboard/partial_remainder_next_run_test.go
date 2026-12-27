package dashboard

import (
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// The rest of a partly done issue is a person's question only when no workflow
// answers it. On a self-closing workflow issue the next run does: until it
// reports, the issue waits; once it fails again, the issue is work.
func TestPartialMergeOnSelfClosingIssueAsksNobody(t *testing.T) {
	merged := time.Now().Add(-24 * time.Hour)
	refsClaim := func(_ string, number int) (ghpkg.IssueClaim, bool) {
		return ghpkg.IssueClaim{
			Issue: 601, PRNumber: 133, PRRepo: "projectbluefin/dakota", Reference: true,
			MergedPR: true, MergedAt: merged, ObservedAt: merged, FirstObservedAt: merged,
		}, number == 601
	}
	noClaim := func(string, int) (ghpkg.IssueClaim, bool) { return ghpkg.IssueClaim{}, false }
	partial := func(labels []any, decorate func(map[string]any)) func(map[string]any) {
		return func(issue map[string]any) {
			issue["labels"] = labels
			if decorate != nil {
				decorate(issue)
			}
		}
	}
	label := []any{ghpkg.PartiallyAddressedLabel}
	cases := []struct {
		name   string
		issue  func(map[string]any)
		claim  func(string, int) (ghpkg.IssueClaim, bool)
		reason string // "" when the issue must be offered
	}{
		{"no report since the merge", partial(label, closesOnNextRunIssue(time.Time{})), refsClaim, contributorAdmissionReasonClosesOnNextRun},
		{"the workflow failed again", partial(label, closesOnNextRunIssue(merged.Add(time.Hour))), refsClaim, ""},
		{"merge forgotten, no report ever", partial(label, closesOnNextRunIssue(time.Time{})), noClaim, contributorAdmissionReasonClosesOnNextRun},
		{"merge forgotten, a failure was reported", partial(label, closesOnNextRunIssue(merged)), noClaim, ""},
		{"issue without the marker", partial(label, nil), refsClaim, withheldReasonPartiallyAddressed},
		{"evidence that nothing is left", partial([]any{ghpkg.PartiallyAddressedLabel, ghpkg.AlreadyDoneLabel}, closesOnNextRunIssue(merged.Add(time.Hour))), refsClaim, withheldReasonPartiallyAddressed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hub, s := withheldHub(t, tc.issue)
			s.deps.IssueClaimed = tc.claim
			if tc.reason == "" {
				assertQueue(t, hub, 601, 700)
				assertAssigns(t, hub, 601)
				return
			}
			if got := withheldReasonFor601(t, hub).Reason; got != tc.reason {
				t.Fatalf("reason = %q, want %q", got, tc.reason)
			}
		})
	}
}
