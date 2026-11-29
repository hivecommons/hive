package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A PR GitHub refused to merge for a missing approving review parks at
// stage/085-needs-decision under merge-refused:review-required. It waits on
// a person's approval, as a PR the hive has not tried to merge yet does, so
// both read the review rule's decision and the Overview card's Approve band.
// Every other 085 reason stays Decide, and a sentinel flag still wins.

var parkedNeedsDecisionRefusal = want11565{OwnershipVerbDecide, OwnershipReasonParkedNeedsDecision}

const refusalApprovalReason = "Waiting on a person's review: an approving review is required by branch protection (0 given)"

func refusalEnv(reason string) ownershipEnv {
	env := ownershipEnv11565(5)
	env.prParkReason = func(github.PullRequest) string { return reason }
	return env
}

func refusalPR(labels ...string) github.PullRequest {
	return withProtection12378(personPR11565(labels...), &github.ProtectionFacts{ReviewDecision: github.ReviewDecisionReviewRequired})
}

func refusalCardBand(t *testing.T, o Ownership) string {
	t.Helper()
	band, ok := cardOwnershipBand(&o, ownershipKindPR)
	if !ok {
		t.Fatalf("no your-turn card band for %+v", o)
	}
	return band.Key
}

func TestRefusedForMissingApprovalAt085ReadsApprove(t *testing.T) {
	cfg := config.DashboardIssueBandsConfig{}
	refused := decidePROwnershipGated(refusalPR(config.PRNeedsDecisionStageLabel), nil, false, cfg, refusalEnv(stageengineprstage.AutoMergeReasonMergeRefusedReview))
	checkOwnership11565(t, refused, reviewDecision12378)
	if refused.Reason != refusalApprovalReason {
		t.Fatalf("reason = %q, want %q", refused.Reason, refusalApprovalReason)
	}
	if got := refusalCardBand(t, refused); got != cardBandApprove {
		t.Fatalf("card band = %q, want %q", got, cardBandApprove)
	}

	// The same PR before the hive tried to merge it: no 085 label, so the
	// store has no park reason. Unchanged, and the same decision as above.
	fresh := decidePROwnershipGated(refusalPR(), nil, false, cfg, refusalEnv(""))
	checkOwnership11565(t, fresh, reviewDecision12378)
	if fresh.Reason != refused.Reason {
		t.Fatalf("reason without 085 = %q, with the refusal = %q; want the same", fresh.Reason, refused.Reason)
	}
	if got := refusalCardBand(t, fresh); got != cardBandApprove {
		t.Fatalf("card band without 085 = %q, want %q", got, cardBandApprove)
	}
}

func TestOther085ReasonsStayDecide(t *testing.T) {
	cfg := config.DashboardIssueBandsConfig{}
	approved := withProtection12378(personPR11565(config.PRNeedsDecisionStageLabel), &github.ProtectionFacts{ReviewDecision: github.ReviewDecisionApproved, ApprovalsGiven: 2})
	unknown := personPR11565(config.PRNeedsDecisionStageLabel)
	draft := refusalPR(config.PRNeedsDecisionStageLabel)
	draft.Draft = true
	// The refusal's matcher also takes GitHub's "N reviews requesting
	// changes" wording: approving is not the step, so it stays a decision.
	changes := withProtection12378(personPR11565(config.PRNeedsDecisionStageLabel), &github.ProtectionFacts{ReviewDecision: github.ReviewDecisionChangesRequested, ChangesRequestedBy: []string{"bob"}})
	cases := []struct {
		name   string
		pr     github.PullRequest
		reason string
	}{
		{"fork guard", refusalPR(config.PRNeedsDecisionStageLabel), stageengineprstage.StageReasonForkGuard + "Canary"},
		{"held workflow runs", refusalPR(config.PRNeedsDecisionStageLabel), stageengineprstage.WorkflowRunsHeldReason([]int64{101, 102})},
		{"reviewer asked for a person", refusalPR(config.PRNeedsDecisionStageLabel), "reviewer-verdict:requires_human"},
		{"merge method refused", refusalPR(config.PRNeedsDecisionStageLabel), stageengineprstage.AutoMergeReasonMergeRefusedMethod},
		{"no reason recorded", refusalPR(config.PRNeedsDecisionStageLabel), ""},
		{"refusal, but another park label holds it", refusalPR(config.PRNeedsDecisionStageLabel, config.LegacyNeedsDecisionLabel), stageengineprstage.AutoMergeReasonMergeRefusedReview},
		{"refusal, but 2-discussing holds it", refusalPR(config.PRNeedsDecisionStageLabel, prDiscussingLabel), stageengineprstage.AutoMergeReasonMergeRefusedReview},
		{"refusal, but GitHub now reports it approved", approved, stageengineprstage.AutoMergeReasonMergeRefusedReview},
		{"refusal, but no review decision was read", unknown, stageengineprstage.AutoMergeReasonMergeRefusedReview},
		{"refusal on a draft", draft, stageengineprstage.AutoMergeReasonMergeRefusedReview},
		{"refusal under a change request", changes, stageengineprstage.AutoMergeReasonMergeRefusedReview},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := decidePROwnershipGated(tc.pr, nil, false, cfg, refusalEnv(tc.reason))
			checkOwnership11565(t, got, parkedNeedsDecisionRefusal)
			if band := refusalCardBand(t, got); band != cardBandDecide {
				t.Fatalf("card band = %q, want %q", band, cardBandDecide)
			}
		})
	}
}

// An approval GitHub still counts short of its rule (two required, one
// given) records the approver on the reason; the PR still waits on an
// approval.
func TestRefusalWithAnApprovalShortOfTheRuleReadsApprove(t *testing.T) {
	pr := withProtection12378(personPR11565(config.PRNeedsDecisionStageLabel), &github.ProtectionFacts{ReviewDecision: github.ReviewDecisionReviewRequired, ApprovalsGiven: 1})
	reason := stageengineprstage.AutoMergeReasonMergeRefusedReview + stagelabels.HumanApprovedReasonSuffix + "carol"
	got := decidePROwnershipGated(pr, nil, false, config.DashboardIssueBandsConfig{}, refusalEnv(reason))
	checkOwnership11565(t, got, reviewDecision12378)
	if want := "Waiting on a person's review: an approving review is required by branch protection (1 given)"; got.Reason != want {
		t.Fatalf("reason = %q, want %q", got.Reason, want)
	}
}

// GitHub reports a null review decision while it waits on a code owner when
// the rule asks for no other approvals; HumanReviewBlocksMerge names that
// review, and the refused PR waits on it like any other approval.
func TestRefusalWaitingOnACodeOwnerReadsApprove(t *testing.T) {
	pr := withProtection12378(personPR11565(config.PRNeedsDecisionStageLabel), &github.ProtectionFacts{CodeOwnerReviewRequired: true})
	pr.MergeableState = "blocked"
	pr.CIStatus = "success"
	pr.RequestedReviewers = []string{"carol"}
	got := decidePROwnershipGated(pr, nil, false, config.DashboardIssueBandsConfig{}, refusalEnv(stageengineprstage.AutoMergeReasonMergeRefusedReview))
	checkOwnership11565(t, got, reviewDecision12378)
	if want := "Waiting on a person's review: code-owner review required by branch protection"; got.Reason != want {
		t.Fatalf("reason = %q, want %q", got.Reason, want)
	}
	if band := refusalCardBand(t, got); band != cardBandApprove {
		t.Fatalf("card band = %q, want %q", band, cardBandApprove)
	}
}

func TestSentinelFlagOutranksTheRefusal(t *testing.T) {
	pr := refusalPR(config.PRNeedsDecisionStageLabel, config.DefaultSentinelLabel)
	got := decidePROwnershipGated(pr, nil, false, config.DashboardIssueBandsConfig{}, refusalEnv(stageengineprstage.AutoMergeReasonMergeRefusedReview))
	checkOwnership11565(t, got, want11565{OwnershipVerbInspect, OwnershipReasonSentinelFlagged})
	if band := refusalCardBand(t, got); band != cardBandInspect {
		t.Fatalf("card band = %q, want %q", band, cardBandInspect)
	}
}

// prParkReasonFor reads the stage store's reason for a PR at 085, with a
// short repository name qualified by the org, and nothing at another stage.
func TestPRParkReasonForReadsTheStageStore(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	st := stagelabels.NewStore("", func() time.Time { return now })
	st.ObserveHead(stagelabels.Key("example/testrepo", 7), "aaa", stagelabels.NeedsDecision, stageengineprstage.AutoMergeReasonMergeRefusedReview)
	st.ObserveHead(stagelabels.Key("example/testrepo", 8), "bbb", stagelabels.Fixing, "check-failing:unit")
	st.NoteActivity(stagelabels.Key("example/testrepo", 7), stagelabels.Activity{Head: "aaa"})
	// A record whose pass noted no head: the reason is read whatever the
	// listed head.
	st.ObserveHead(stagelabels.Key("example/testrepo", 9), "", stagelabels.NeedsDecision, stageengineprstage.AutoMergeReasonMergeRefusedReview)

	prev := adoptedPushStore
	adoptedPushStore = func() *stagelabels.Store { return st }
	t.Cleanup(func() { adoptedPushStore = prev })

	read := prParkReasonFor("example")
	if got := read(github.PullRequest{Repo: "testrepo", Number: 7}); got != stageengineprstage.AutoMergeReasonMergeRefusedReview {
		t.Fatalf("085 PR reason = %q", got)
	}
	if got := read(github.PullRequest{Repo: "example/testrepo", Number: 8}); got != "" {
		t.Fatalf("a PR at another stage read a park reason: %q", got)
	}
	if got := read(github.PullRequest{Repo: "example/testrepo", Number: 99}); got != "" {
		t.Fatalf("an unknown PR read a park reason: %q", got)
	}
	// The reason is for the head the stage pass saw: the same head (in any
	// case) reads it, a newer listed head does not.
	if got := read(github.PullRequest{Repo: "testrepo", Number: 7, HeadSHA: "AAA"}); got != stageengineprstage.AutoMergeReasonMergeRefusedReview {
		t.Fatalf("085 PR at the stage pass's head: reason = %q", got)
	}
	if got := read(github.PullRequest{Repo: "testrepo", Number: 7, HeadSHA: "ccc"}); got != "" {
		t.Fatalf("a newer head read the older head's park reason: %q", got)
	}
	if got := read(github.PullRequest{Repo: "testrepo", Number: 9, HeadSHA: "ddd"}); got != stageengineprstage.AutoMergeReasonMergeRefusedReview {
		t.Fatalf("085 PR with no head on its record: reason = %q", got)
	}

	// Through the env the ownership pass builds: the 085 refusal reads
	// Approve.
	env := ownershipEnv11565(5)
	env.prParkReason = read
	pr := withProtection12378(github.PullRequest{Repo: "testrepo", Number: 7, Author: "dependency-bot", Labels: []string{config.PRNeedsDecisionStageLabel},
		CreatedAt: ownershipNow11565.Add(-time.Hour), UpdatedAt: ownershipNow11565.Add(-time.Hour)},
		&github.ProtectionFacts{ReviewDecision: github.ReviewDecisionReviewRequired})
	pr.HeadSHA = "aaa"
	checkOwnership11565(t, decidePROwnershipGated(pr, nil, false, config.DashboardIssueBandsConfig{}, env), reviewDecision12378)
	// Pushed past the refused head: the stale reason reads as none, and the
	// 085 label keeps its parking decision until the stage pass re-reads it.
	pr.HeadSHA = "ccc"
	checkOwnership11565(t, decidePROwnershipGated(pr, nil, false, config.DashboardIssueBandsConfig{}, env), parkedNeedsDecisionRefusal)
}
