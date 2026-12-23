package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// failedRunStageReason1580 is the stage record's reason on
// projectbluefin/utah-packages#1580 (knuckle, 2026-12-21).
const failedRunStageReason1580 = "ci-failed-run:Canary=failure"

// mergeGateFailedRunPR is projectbluefin/utah-packages#1580: a trusted
// dependency bot's PR, every required check green, one job of a workflow run
// no required check reports red, at stage 080.
func mergeGateFailedRunPR(labels ...string) github.PullRequest {
	return github.PullRequest{
		Repo: "o/r", Number: 1580, Author: "mergeraptor[bot]", HeadRef: "mergeraptor/dakota-repin", HeadSHA: "6f047c11",
		Labels:   append([]string{"stage/080-awaiting-merge-admission", "stage/stalled", "role/trusted", "no-dco"}, labels...),
		CIStatus: "failure", FailingChecks: []string{"pass4 / publish0 / publish"},
		Mergeable: github.MergeableYes, MergeableState: "unstable",
		Protection: &github.ProtectionFacts{RequiredChecksKnown: true, RequiredChecksAllReported: true},
		CreatedAt:  ownershipNow11565.Add(-7 * time.Hour), UpdatedAt: ownershipNow11565.Add(-4 * time.Hour),
	}
}

// mergeGateFailedRunEnv answers reason for any PR from the stage store's 080
// read ("" stands for no 080 record on the PR's head).
func mergeGateFailedRunEnv(reason string) ownershipEnv {
	env := ownershipEnv11565(5)
	env.prMergeGateReason = func(github.PullRequest) string { return reason }
	return env
}

var mergeGateFailedRunVerdict = &github.MergeVerdict{State: github.MergeVerdictOutstanding, Reason: "CI failing: pass4 / publish0 / publish"}

// The incident: the merge gate holds the PR on a failed run no required
// check reports, and the row was "Will merge on its own" with nobody asked.
func TestMergeGateFailedRunIsYourTurn(t *testing.T) {
	o := decidePROwnershipGated(mergeGateFailedRunPR(), mergeGateFailedRunVerdict, false, config.DashboardIssueBandsConfig{}, mergeGateFailedRunEnv(failedRunStageReason1580))
	if !o.YourTurn || o.Verb != OwnershipVerbReview || o.ReasonCode != "merge_gate_failed_run" {
		t.Fatalf("merge gate holds a failed run: your turn %v, verb %q, reason code %q; want your turn, verb %q, reason code %q", o.YourTurn, o.Verb, o.ReasonCode, OwnershipVerbReview, "merge_gate_failed_run")
	}
	for _, want := range []string{"`Canary=failure`", "re-run its failed jobs", "push a fix"} {
		if !strings.Contains(o.Reason, want) {
			t.Fatalf("reason %q does not say %q", o.Reason, want)
		}
	}
}

// The row is on the Overview card's Other reason row, not Review.
func TestMergeGateFailedRunCardBand(t *testing.T) {
	if got := cardTurnBand(OwnershipVerbReview, "merge_gate_failed_run", ownershipKindPR); got != cardBandTurnOther {
		t.Fatalf("card band for merge_gate_failed_run = %q, want %q", got, cardBandTurnOther)
	}
}

// Every other 080 row, a run still in flight, a draft and a held or
// needs-human PR keep their own decision.
func TestMergeGateFailedRunLeavesOtherRowsAlone(t *testing.T) {
	draft := mergeGateFailedRunPR()
	draft.Draft = true
	cases := []struct {
		name   string
		pr     github.PullRequest
		reason string
	}{
		{"no 080 record on this head", mergeGateFailedRunPR(), ""},
		{"a run still in flight", mergeGateFailedRunPR(), "ci-in-flight:Canary"},
		{"another 080 reason", mergeGateFailedRunPR(), "trusted-bot-lane"},
		{"a reason with no runs named", mergeGateFailedRunPR(), "ci-failed-run:"},
		{"a draft", draft, failedRunStageReason1580},
		{"a hold label", mergeGateFailedRunPR("hold"), failedRunStageReason1580},
		{"a needs-human label", mergeGateFailedRunPR("needs-human"), failedRunStageReason1580},
	}
	for _, c := range cases {
		o := decidePROwnershipGated(c.pr, mergeGateFailedRunVerdict, false, config.DashboardIssueBandsConfig{}, mergeGateFailedRunEnv(c.reason))
		if o.ReasonCode == "merge_gate_failed_run" {
			t.Fatalf("%s: got the merge-gate failed-run row: %+v", c.name, o)
		}
	}
}

// prMergeGateReasonFor reads the stage store's reason for a PR at 080 on its
// current head, with a short repository name qualified by the org, and
// nothing at another stage, on another head or for an unknown PR.
func TestPRMergeGateReasonForReadsTheStageStore(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	st := stagelabels.NewStore("", func() time.Time { return now })
	st.ObserveHead(stagelabels.Key("example/testrepo", 7), "aaa", stagelabels.AwaitingMergeAdmission, failedRunStageReason1580)
	st.NoteActivity(stagelabels.Key("example/testrepo", 7), stagelabels.Activity{Head: "aaa"})
	st.ObserveHead(stagelabels.Key("example/testrepo", 8), "bbb", stagelabels.NeedsDecision, failedRunStageReason1580)

	prev := adoptedPushStore
	adoptedPushStore = func() *stagelabels.Store { return st }
	t.Cleanup(func() { adoptedPushStore = prev })

	read := prMergeGateReasonFor("example")
	if got := read(github.PullRequest{Repo: "testrepo", Number: 7, HeadSHA: "AAA"}); got != failedRunStageReason1580 {
		t.Fatalf("080 PR at the stage pass's head: reason = %q, want %q", got, failedRunStageReason1580)
	}
	if got := read(github.PullRequest{Repo: "testrepo", Number: 7, HeadSHA: "ccc"}); got != "" {
		t.Fatalf("080 PR at a newer head read a reason: %q", got)
	}
	if got := read(github.PullRequest{Repo: "example/testrepo", Number: 8}); got != "" {
		t.Fatalf("a PR at another stage read a merge-gate reason: %q", got)
	}
	if got := read(github.PullRequest{Repo: "example/testrepo", Number: 99}); got != "" {
		t.Fatalf("an unknown PR read a merge-gate reason: %q", got)
	}
}
