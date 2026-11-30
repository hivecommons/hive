package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Only GitHub's own "changes requested" review decision names anyone, and
// only the reviewers that decision counts (an OWNER, MEMBER or COLLABORATOR
// of the repository); a review from anyone else is listed by GitHub but
// does not block the merge.
func TestStageTrackerChangesRequestedBy(t *testing.T) {
	facts := func(decision github.ReviewDecision, all, writers []string) github.PullRequest {
		return github.PullRequest{Number: 7, Protection: &github.ProtectionFacts{ReviewDecision: decision, ChangesRequestedBy: all, ChangesRequestedByWriters: writers}}
	}
	cr := github.ReviewDecisionChangesRequested
	for _, tc := range []struct {
		name string
		pr   github.PullRequest
		want string
	}{
		{name: "writer's change request stands", pr: facts(cr, []string{"contrib1"}, []string{"contrib1"}), want: "contrib1"},
		{name: "outsider's review is not counted", pr: facts(cr, []string{"contrib1", "outsider1"}, []string{"contrib1"}), want: "contrib1"},
		{name: "only an outsider asked for changes", pr: facts(cr, []string{"outsider1"}, nil)},
		{name: "blank and prefixed logins", pr: facts(cr, []string{"contrib1", "contrib2"}, []string{"\x40contrib1", " ", "contrib2"}), want: "contrib1,contrib2"},
		{name: "review required, nobody asked for changes", pr: facts(github.ReviewDecisionReviewRequired, []string{"contrib1"}, []string{"contrib1"})},
		{name: "approved", pr: facts(github.ReviewDecisionApproved, nil, nil)},
		{name: "no protection facts", pr: github.PullRequest{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := strings.Join(stageTrackerChangesRequestedBy(tc.pr), ","); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// A 090 row whose requires_human verdict a maintainer's approval answered
// can still be held on GitHub by another reviewer's change request on an
// older head: the card names that review as what blocks the merge, and a
// row with no such review says nothing of the kind.
func TestDecisionForHumanMergeNamesChangeRequest(t *testing.T) {
	since := time.Date(2026, 11, 30, 14, 0, 0, 0, time.UTC)
	it := StageTrackerItem{Repo: "acme/widgets", Number: 7, Kind: "pr", Author: "contrib2", AuthorKind: authorKindHuman, BaseRef: "main",
		Stage: stagelabels.ReadyForHumanMerge.Number(), StageSince: &since,
		Reason: "reviewer-verdict:requires_human:human-approved\x40maint1", ChangesRequestedBy: []string{"contrib1"}}
	d := decisionForHumanMerge(it, false)
	want := "GitHub will not merge it yet: \x40contrib1 requested changes, and that review blocks the merge until they re-review or a maintainer dismisses it."
	if d == nil || !strings.Contains(d.Detail, want) || !strings.Contains(d.Detail, "Approved by \x40maint1.") {
		t.Fatalf("detail = %q, want it to name the approval and %q", d.Detail, want)
	}

	// An admitted head keeps the line: the admission replaces the other
	// details, but GitHub still refuses the merge.
	admitted := it
	admitted.AdmittedBy = stagelabels.OperatorApprovalAdmission("maint1")
	if d := decisionForHumanMerge(admitted, false); !strings.Contains(d.Detail, want) {
		t.Fatalf("admitted detail = %q, want %q", d.Detail, want)
	}

	two := it
	two.ChangesRequestedBy = []string{"contrib1", "contrib3"}
	if d := decisionForHumanMerge(two, false); !strings.Contains(d.Detail, "\x40contrib1 and \x40contrib3 requested changes") {
		t.Fatalf("two reviewers detail = %q", d.Detail)
	}

	plain := it
	plain.ChangesRequestedBy = nil
	if d := decisionForHumanMerge(plain, false); strings.Contains(d.Detail, "GitHub will not merge it yet") {
		t.Fatalf("detail without a change request = %q", d.Detail)
	}
	if decisionChangeRequestBlocker(nil) != "" {
		t.Fatal("blocker for no reviewers is not empty")
	}
}
