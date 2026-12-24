package dashboard

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/delegatedecision"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#26669 on 2026-12-24: the hive's own pull request, parked by
// the loop guard, 95 of 96 checks green and the one red check
// native-queue-policy, which reported "held by label needs-human". Let hive
// decide answered "make CI green", the workers sent to it had nothing to push,
// and it was parked a second time.
var heldPolicyLabels = []string{"needs-human", "stage/085-needs-decision", "author/hive", "dco"}

const (
	heldPolicyGreen     = 95
	heldPolicyNumber    = 26669
	heldPolicyRealCheck = "unit"
	heldPolicyAsk       = "make CI green"
)

// heldPolicyPlan is the rules' answer for that pull request with the given CI.
func heldPolicyPlan(ci delegatedHeadCIState) (delegatedecision.Decision, string) {
	in := delegatedecision.Input{
		Kind: delegatedecision.KindPR, Repo: "hivecommons/hive", Number: heldPolicyNumber,
		Title: "Offer a conflicting PR's rebase regardless of a pending decision", Labels: heldPolicyLabels,
		HiveAuthored: true, TrustedAuthor: true, ContributorOnline: true, OwnerConfirmed: true,
		Reasons: []string{simpleUnmovedReason},
		CIGreen: ci.green, CIPending: ci.pending, RedChecks: ci.red,
	}
	d := delegatedecision.Run(in)
	summary, _ := delegatedPlanWordingWith(in, d, false)
	return d, summary
}

func TestDelegatedPlanDoesNotCountTheCheckNeedsHumanKeepsRed(t *testing.T) {
	held := []string{ghpkg.NativeQueuePolicyCheck}
	for name, ci := range map[string]delegatedHeadCIState{
		"read live":      delegatedHeadCIOf(heldPolicyLabels, ghpkg.CommitChecksSummary{Total: heldPolicyGreen + 1, Green: heldPolicyGreen, Red: held}),
		"from the board": boardCI(t, ghpkg.PullRequest{Labels: heldPolicyLabels, FailingChecks: held, CIStatus: "failure"}),
	} {
		t.Run(name, func(t *testing.T) {
			if !ci.green || ci.pending || len(ci.red) != 0 {
				t.Fatalf("ci = %+v, want green: the only red check is the one the park itself keeps red", ci)
			}
			d, summary := heldPolicyPlan(ci)
			if strings.Contains(summary, heldPolicyAsk) || strings.Contains(d.Text, heldPolicyAsk) {
				t.Fatalf("plan = %q (%s), want no %q: there is nothing to push", summary, d.Text, heldPolicyAsk)
			}
			// What it answers instead: the policy's ordinary answer for a green
			// head, which a person still has to press.
			if d.Verdict != delegatedecision.VerdictApprove || d.Rule != "default-release" {
				t.Fatalf("plan = %s/%s %q, want the green-head rule", d.Verdict, d.Rule, summary)
			}
			t.Logf("plan: %s/%s: %s", d.Verdict, d.Rule, summary)
		})
	}
}

// Everything else about the head's CI reads as before.
func TestDelegatedPlanStillCountsEveryOtherRedCheck(t *testing.T) {
	held := ghpkg.NativeQueuePolicyCheck
	for name, tc := range map[string]struct {
		ci      delegatedHeadCIState
		red     []string
		green   bool
		pending bool
	}{
		"a real red check beside it":            {delegatedHeadCIOf(heldPolicyLabels, ghpkg.CommitChecksSummary{Green: heldPolicyGreen, Red: []string{held, heldPolicyRealCheck}}), []string{heldPolicyRealCheck}, false, false},
		"without needs-human it is a red check": {delegatedHeadCIOf([]string{"dco"}, ghpkg.CommitChecksSummary{Green: heldPolicyGreen, Red: []string{held}}), []string{held}, false, false},
		"checks still running":                  {delegatedHeadCIOf(heldPolicyLabels, ghpkg.CommitChecksSummary{Green: 1, Pending: 1, Red: []string{held}}), nil, false, true},
		"nothing else reported":                 {delegatedHeadCIOf(heldPolicyLabels, ghpkg.CommitChecksSummary{Red: []string{held}}), nil, false, false},
		"board: a real red check beside it":     {boardCI(t, ghpkg.PullRequest{Labels: heldPolicyLabels, FailingChecks: []string{held, heldPolicyRealCheck}, CIStatus: "failure"}), []string{heldPolicyRealCheck}, false, false},
		"board: without needs-human":            {boardCI(t, ghpkg.PullRequest{FailingChecks: []string{held}, CIStatus: "failure"}), []string{held}, false, false},
		"board: checks still running":           {boardCI(t, ghpkg.PullRequest{Labels: heldPolicyLabels, FailingChecks: []string{held}, CIStatus: "failure", CIChecksRunning: true}), nil, false, true},
		"board: red with no check named":        {boardCI(t, ghpkg.PullRequest{Labels: heldPolicyLabels, CIStatus: "failure"}), nil, false, false},
		"board: green":                          {boardCI(t, ghpkg.PullRequest{Labels: heldPolicyLabels, CIStatus: "success"}), nil, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			if strings.Join(tc.ci.red, ",") != strings.Join(tc.red, ",") || tc.ci.green != tc.green || tc.ci.pending != tc.pending {
				t.Fatalf("ci = %+v, want red %v green %v pending %v", tc.ci, tc.red, tc.green, tc.pending)
			}
		})
	}
	// A real red check still gets the mechanical direction.
	if _, summary := heldPolicyPlan(delegatedHeadCIState{red: []string{heldPolicyRealCheck}}); !strings.Contains(summary, heldPolicyAsk) {
		t.Fatalf("plan = %q, want %q for a real red check", summary, heldPolicyAsk)
	}
}

func boardCI(t *testing.T, row ghpkg.PullRequest) delegatedHeadCIState {
	t.Helper()
	ci, known := delegatedBoardCI(row)
	if !known {
		t.Fatalf("the board does not know the checks of %+v", row)
	}
	return ci
}
