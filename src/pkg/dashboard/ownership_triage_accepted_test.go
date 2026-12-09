package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// A maintainer accepted triage on GitHub: the webhook put `triage/accepted`
// on the row while the enumeration still records reporter_triage. The row
// is not the reader's turn any more; it re-evaluates on the next pass
// (hivecommons/hive#22591).
func TestReporterTriageAcceptedLabelReadsReEvaluating(t *testing.T) {
	env := ownershipEnv11565(6)
	if got := decideIssueOwnershipGated(reporterTriageIssue(), env); !got.YourTurn || got.ReasonCode != OwnershipReasonUntrustedReporter {
		t.Fatalf("without the accept label: got %+v, want ADMIT", got)
	}
	got := decideIssueOwnershipGated(reporterTriageIssue("needs-triage", "Triage/Accepted"), env)
	if got.YourTurn || !got.WaitingElsewhere || got.Reason != ownershipReasonTriageAccepted {
		t.Fatalf("accepted: got %+v, want waiting elsewhere with %q", got, ownershipReasonTriageAccepted)
	}
	if strings.ContainsAny(got.Reason, "—–@") {
		t.Errorf("reason %q has a dash or an at sign", got.Reason)
	}

	// A configured accept label replaces the default.
	env.triageAcceptLabels = []string{"kind/approved"}
	if got := decideIssueOwnershipGated(reporterTriageIssue("triage/accepted"), env); !got.YourTurn {
		t.Errorf("default label under a configured list: got %+v, want ADMIT", got)
	}
	if got := decideIssueOwnershipGated(reporterTriageIssue("kind/approved"), env); got.YourTurn || got.Reason != ownershipReasonTriageAccepted {
		t.Errorf("configured label: got %+v, want re-evaluating", got)
	}
}

// The Overview card and the waiting partition name the same cause.
func TestReporterTriageAcceptedReachesTheCard(t *testing.T) {
	row := github.RepoWorkIssue{Repo: "o/r", Number: 22539, Author: "someone", AuthorIsHuman: true, Bucket: repoWorkBucketReporterTriage,
		Reason: "Awaiting maintainer triage label", Labels: []string{"triage/accepted"},
		CreatedAt: ownershipNow11565.Add(-time.Hour), UpdatedAt: ownershipNow11565.Add(-time.Minute)}
	repos := []FrontendRepo{{Name: "r", Full: "o/r", NonActionableIssues: []any{row}}}
	decideRepoOwnership(repos, config.DashboardIssueBandsConfig{}, ownershipEnv11565(6))
	o := ownershipFor(repos[0].Ownership, ownershipKindIssue, 22539)
	if o == nil || o.YourTurn || !o.WaitingElsewhere {
		t.Fatalf("#22539 = %+v, want waiting elsewhere", o)
	}
	in := cardTestInputs(nil)
	in.now = ownershipNow11565
	band := decideIssueCard(cardIssueRow{repoFull: "o/r", work: row, nonActionable: true, ownership: o}, in)
	if band.Key != cardBandWaitingOnItem || band.ReasonCode != "wait:"+cardWaitTriageAccepted {
		t.Fatalf("card band = %+v, want waiting-on-item wait:%s", band, cardWaitTriageAccepted)
	}
	part := overviewPartitionOf(&StatusPayload{Repos: repos}, "")
	if part.issues.waitingByCause[waitingCauseTriageAccepted] != 1 {
		t.Fatalf("waitingByCause = %+v, want one triage_accepted", part.issues.waitingByCause)
	}
}

func TestReporterTriageAccepted(t *testing.T) {
	for _, tc := range []struct {
		labels, accept []string
		want           bool
	}{
		{nil, nil, false},
		{[]string{"needs-triage"}, nil, false},
		{[]string{" triage/accepted "}, nil, true},
		{[]string{"triage/accepted"}, []string{"kind/approved"}, false},
		{[]string{"KIND/approved"}, []string{"", "kind/approved"}, true},
	} {
		if got := reporterTriageAccepted(tc.labels, tc.accept); got != tc.want {
			t.Errorf("reporterTriageAccepted(%q, %q) = %v, want %v", tc.labels, tc.accept, got, tc.want)
		}
	}
}

// A webhook patch put `triage/accepted` on a reporter_triage row after the
// snapshot's decisions were made: the stored decision is re-decided on the
// patched repo, in a copy of the map the previous snapshot still reads.
func TestRestageAcceptedTriageOwnership(t *testing.T) {
	row := func(n int, labels ...string) github.RepoWorkIssue {
		return github.RepoWorkIssue{Repo: "o/r", Number: n, Bucket: repoWorkBucketReporterTriage, Labels: labels}
	}
	repos := []FrontendRepo{{Name: "r", Full: "o/r", NonActionableIssues: []any{row(1), row(2)}}}
	decideRepoOwnership(repos, config.DashboardIssueBandsConfig{}, ownershipEnv11565(6))
	before := repos[0].Ownership
	if o := before[ownershipKey(ownershipKindIssue, 1)]; !o.YourTurn {
		t.Fatalf("#1 before the patch = %+v, want your turn", o)
	}
	repo := repos[0]
	repo.NonActionableIssues = []any{row(1, "triage/accepted"), row(2, "needs-triage")}
	if n := restageAcceptedTriageOwnership(&repo, nil); n != 1 {
		t.Fatalf("changed %d decisions, want 1", n)
	}
	if o := repo.Ownership[ownershipKey(ownershipKindIssue, 1)]; o.YourTurn || !o.WaitingElsewhere || o.Reason != ownershipReasonTriageAccepted {
		t.Errorf("#1 after the patch = %+v, want re-evaluating", o)
	}
	if o := repo.Ownership[ownershipKey(ownershipKindIssue, 2)]; !o.YourTurn {
		t.Errorf("#2 after the patch = %+v, want your turn unchanged", o)
	}
	if o := before[ownershipKey(ownershipKindIssue, 1)]; !o.YourTurn {
		t.Errorf("the previous snapshot's map was written: #1 = %+v", o)
	}
	if n := restageAcceptedTriageOwnership(&repo, nil); n != 0 {
		t.Errorf("second pass changed %d decisions, want 0", n)
	}
}
