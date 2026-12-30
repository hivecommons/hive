package dashboard

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/delegatedecision"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/scheduler"
)

// hivecommons/hive#28783: the delegated decider must see the adjudicator's
// hand-off that still stands for the head — the reviewer-handoff label plus
// a ruling the lane recorded for exactly this head — instead of answering
// the red head with "make CI green".

const handoffTestHead = "1111111111111111111111111111111111111111"
const handoffOldHead = "2222222222222222222222222222222222222222"

func handoffLabels() []string {
	return []string{"needs-human", "reviewer-handoff", "stage/085-needs-decision"}
}

// A ruling the lane recorded on this head, with the label on, is a standing
// hand-off carrying the verdict's named step; a ruling on an older head, a
// label a person took off, an unfinished ruling and no ruling at all are not.
func TestDelegatedReviewerHandoff(t *testing.T) {
	s := localClankerTestServer(t)
	step := "re-run the failed timing job, because the hive was refused"
	s.clankerLaneClaims().recordRuling(adjTestRepo, 130, clankerLaneRuling{
		HeadSHA: handoffTestHead, Outcome: "hand-off", Holder: "alice", NextStep: step,
	})

	if got, confirm, ok := s.delegatedReviewerHandoff(adjTestRepo, 130, handoffTestHead, handoffLabels()); !ok || got != step || confirm {
		t.Fatalf("standing hand-off = (%q, %v, %v), want (%q, false, true)", got, confirm, ok, step)
	}
	// The label spelling is what the forge writes; a person taking it off
	// voids the hand-off wherever the branch is.
	if _, _, ok := s.delegatedReviewerHandoff(adjTestRepo, 130, handoffTestHead, []string{"needs-human"}); ok {
		t.Error("a pull request without the hand-off label must not match")
	}
	if _, _, ok := s.delegatedReviewerHandoff(adjTestRepo, 130, handoffOldHead, handoffLabels()); ok {
		t.Error("a ruling recorded on an older head must not stand for this one")
	}

	// A repair or de-escalation that kept needs-human names the maintainer's
	// confirmation as its step: the one hand-off the delegate can carry out.
	s.clankerLaneClaims().recordRuling(adjTestRepo, 131, clankerLaneRuling{
		HeadSHA: handoffTestHead, Outcome: "repair", Holder: "alice", NextStep: "confirm the adjudicator's REPAIR below",
	})
	if got, confirm, ok := s.delegatedReviewerHandoff(adjTestRepo, 131, handoffTestHead, handoffLabels()); !ok || got != "confirm the adjudicator's REPAIR below" || !confirm {
		t.Fatalf("confirmable hand-off = (%q, %v, %v), want the repair step, confirmable", got, confirm, ok)
	}

	// An unfinished ruling (its labels still to write) and a missing one
	// read as no hand-off: the ordinary rules apply.
	s.clankerLaneClaims().recordRuling(adjTestRepo, 132, clankerLaneRuling{
		HeadSHA: handoffTestHead, Outcome: "hand-off", Holder: "alice", NextStep: step,
		Pending: &clankerLanePendingRuling{AddLabels: []string{"reviewer-handoff"}},
	})
	if _, _, ok := s.delegatedReviewerHandoff(adjTestRepo, 132, handoffTestHead, handoffLabels()); ok {
		t.Error("a pending ruling must not stand as a hand-off")
	}
	if _, _, ok := s.delegatedReviewerHandoff(adjTestRepo, 133, handoffTestHead, handoffLabels()); ok {
		t.Error("a pull request with no recorded ruling must not match")
	}
}

// The gather feeds the standing hand-off to the decider: the same input a
// red worker-facing head used to produce fix-then-merge from now carries
// the maintainer's step instead, and a head the ruling does not cover keeps
// the ordinary rules.
func TestGatherDelegatedRecordedParkReadsTheHandoff(t *testing.T) {
	s := localClankerTestServer(t)
	s.clankerLaneClaims().recordRuling(adjTestRepo, 130, clankerLaneRuling{
		HeadSHA: handoffTestHead, Outcome: "hand-off", Holder: "alice", NextStep: "re-run the failed timing job",
	})

	in := delegatedecision.Input{Repo: adjTestRepo, Number: 130, Kind: delegatedecision.KindPR, Labels: handoffLabels()}
	s.gatherDelegatedRecordedPark(adjTestRepo, 130, handoffTestHead, &in)
	if !in.ReviewerHandoff || in.ReviewerHandoffStep != "re-run the failed timing job" || in.ReviewerHandoffConfirm {
		t.Fatalf("input = handoff:%v step:%q confirm:%v, want the standing step, not confirmable", in.ReviewerHandoff, in.ReviewerHandoffStep, in.ReviewerHandoffConfirm)
	}

	older := delegatedecision.Input{Repo: adjTestRepo, Number: 130, Kind: delegatedecision.KindPR, Labels: handoffLabels()}
	s.gatherDelegatedRecordedPark(adjTestRepo, 130, handoffOldHead, &older)
	if older.ReviewerHandoff {
		t.Error("a head the ruling does not cover must leave the hand-off void")
	}

	issue := delegatedecision.Input{Repo: adjTestRepo, Number: 130, Kind: delegatedecision.KindIssue, Labels: handoffLabels()}
	s.gatherDelegatedRecordedPark(adjTestRepo, 130, handoffTestHead, &issue)
	if issue.ReviewerHandoff {
		t.Error("an issue must not carry a PR hand-off")
	}
}

// The verdict comment's first line after the hand-off prefix is the
// maintainer's step the ruling records; a verdict that lifted needs-human
// posts no step.
func TestAdjudicationVerdictNextStep(t *testing.T) {
	for _, tc := range []struct {
		name, comment, want string
	}{
		{"a hand-off", "**Next step for a maintainer:** re-run the failed timing job\n\nReviewer adjudication: HAND-OFF — evidence: x", "re-run the failed timing job"},
		{"a repair awaiting confirmation", "**Next step for a maintainer:** confirm the adjudicator's REPAIR below, then reply /hive approve to return this pull request to the automated lane.\n\nReviewer adjudication: REPAIR (awaiting a maintainer's confirmation) — evidence: x", "confirm the adjudicator's REPAIR below, then reply /hive approve to return this pull request to the automated lane."},
		{"a verdict that lifted needs-human", "Reviewer adjudication: DE-ESCALATE — evidence: x", ""},
		{"an empty comment", "", ""},
	} {
		if got := adjudicationVerdictNextStep(tc.comment); got != tc.want {
			t.Errorf("%s: next step = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A delivered hand-off verdict records its named step in the ruling, so the
// delegate can show the step the adjudicator wrote.
func TestAdjudicationRulingRecordsNextStep(t *testing.T) {
	s, _ := adjudicationTestServer(t, adjRowAt(130, handoffTestHead))
	adjSetForge(t, handoffTestHead)
	adjClaim(t, s, 130)
	rec := adjPost(t, s, "release", "alice", 130, map[string]any{
		"outcome": "hand-off", "reason": "the timing job only a maintainer can re-run", "next_step": "re-run the failed timing job",
	})
	if rec.Code != 200 {
		t.Fatalf("verdict = %d %s", rec.Code, rec.Body.String())
	}
	ruling, ok := s.clankerLaneClaims().ruling(adjTestRepo, 130)
	if !ok || ruling.NextStep != "re-run the failed timing job" {
		t.Fatalf("ruling = %+v ok=%v, want the named step recorded", ruling, ok)
	}
}

// The prefix the extraction reads is the one the lane posts with; a rename
// in the scheduler contract must not silently break the ruling's step.
func TestAdjudicationNextStepPrefixMatchesLane(t *testing.T) {
	if got := adjudicationVerdictNextStep(scheduler.ReviewerHandoffNextStepPrefix + " x"); got != "x" {
		t.Fatalf("extracted %q from the lane's own prefix", got)
	}
}

// The confirmation applies its label transition before the approval lifts
// needs-human (the failure ordering of releaseHiveNeedsHumanOnPR): a label
// write that fails leaves the park standing and nothing approved, so the
// next decision retries the whole transition.
func TestDelegatedHandoffConfirmationWritesLabelsBeforeTheApproval(t *testing.T) {
	prev := repoItemDecisionChangeRequests
	t.Cleanup(func() { repoItemDecisionChangeRequests = prev })
	path := filepath.Join(t.TempDir(), "approvals.json")
	repoItemDecisionChangeRequests = func() review.HumanChangeRequestStore { return review.NewHumanChangeRequests(path) }
	// removeError refuses the reviewer-handoff removal, the second label
	// write of the transition, after reviewer-passed was added.
	mock := &repoItemDecisionMock{removeError: http.StatusForbidden, prLabels: []string{"needs-human", "reviewer-handoff"}}
	s := newDelegatedServer(t, mock)
	in := delegatedecision.Input{Repo: "testorg/testrepo", Number: 8, Kind: delegatedecision.KindPR,
		HeadSHA: delegatedOrderingHead, Author: "hive[bot]", HiveAuthored: true,
		Labels: []string{"needs-human", "reviewer-handoff"}}
	d := delegatedecision.Decision{Verdict: delegatedecision.VerdictApprove, Rule: delegatedecision.RuleReviewerHandoffConfirmed, Text: "approve",
		Actions: []delegatedecision.Action{
			{Kind: delegatedecision.ActionCommentDecision},
			{Kind: delegatedecision.ActionLabelsAdd, Labels: []string{delegatedecision.LabelReviewerPassed}},
			{Kind: delegatedecision.ActionLabelsRemove, Labels: []string{delegatedecision.LabelReviewerHandoff}},
			{Kind: delegatedecision.ActionApproveReview},
		}}
	if _, err := s.executeDelegatedDecision(context.Background(), in, d, "writer", true); err == nil {
		t.Fatal("a failed label write must fail the confirmation")
	}
	if len(mock.added) != 1 || mock.added[0] != delegatedecision.LabelReviewerPassed {
		t.Fatalf("reviewer-passed was not applied first: %v", mock.added)
	}
	if _, ok := repoItemDecisionChangeRequests().For("testorg/testrepo", 8, delegatedOrderingHead); ok {
		t.Fatal("the approval was recorded although the label transition failed")
	}
	all := strings.Join(mock.comments, "\n")
	if strings.Contains(all, "/lgtm") || strings.Contains(all, "/approve") {
		t.Fatalf("approval commands were posted over a failed label transition: %v", mock.comments)
	}
}
