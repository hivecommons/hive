package review

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestRequestedChangesReviewTask(t *testing.T) {
	pr := groundedPR()
	pr.RequestedChanges = RequestedChanges{
		{ID: "5:body:1", ReviewID: 5, Reviewer: "maintainer", ReviewedHead: "old", Point: "Keep the original error"},
		{ID: "5:42:1", ReviewID: 5, Reviewer: "maintainer", ReviewedHead: "old", Point: "Cover the retry"},
	}
	perspectives := []Perspective{PerspectiveCorrectness, PerspectiveSecurity}
	for _, prompt := range []string{
		BuildPerspectivePromptWith(PerspectiveCorrectness, pr, PromptOptions{}),
		BuildCombinedPrompt(pr, perspectives, PromptOptions{}),
		BuildDecisionPrompt(pr, perspectives, Aggregate{}, PromptOptions{}),
	} {
		for _, want := range []string{"requested_changes", "5:body:1", "Keep the original error", "5:42:1", "Cover the retry", "evidence"} {
			if !strings.Contains(prompt, want) {
				t.Errorf("prompt lacks %q", want)
			}
		}
	}
	answers := RequestedChanges{
		{ID: "5:42:1", Done: true, Evidence: "retry_test.go:24 exercises the retry"},
		{ID: "5:body:1", Done: true, Evidence: "retry.go:19 returns err", Point: "changed by reviewer"},
	}
	points := pr.RequestedChanges.Bind(answers)
	if !points.Covers(pr.RequestedChanges) || points.Summary() != "2 of 2 requested changes done" {
		t.Fatalf("bound points = %+v", points)
	}
	for _, bad := range []RequestedChanges{
		nil, answers[:1], append(answers, answers[0]), {{ID: "5:42:1", Done: true, Evidence: " "}, answers[1]},
		{{ID: "extra", Done: true, Evidence: "retry.go:19"}, answers[0]},
	} {
		if got := pr.RequestedChanges.Bind(bad); got.Covers(pr.RequestedChanges) {
			t.Errorf("accepted incomplete answers %+v", bad)
		}
	}
	reports := allApprove()
	reports[0].DispatchedAt = time.Now()
	reports[0].RequestedChanges = points
	agg := AggregateReports(reports, AggregateOptions{})
	raw, err := json.Marshal(agg)
	if err != nil {
		t.Fatal(err)
	}
	var stored Aggregate
	if err := json.Unmarshal(raw, &stored); err != nil || !stored.RequestedChanges.Covers(pr.RequestedChanges) {
		t.Fatalf("stored checklist = %+v, error %v", stored.RequestedChanges, err)
	}
	reports[1].DispatchedAt = time.Now()
	reports[1].RequestedChanges = pr.RequestedChanges.Bind(answers[:1])
	negative := AggregateReports(reports, AggregateOptions{})
	if negative.Verdict != VerdictChangesRequested || negative.MergeEligible || !negative.FixCycle ||
		negative.RequestedChanges.Summary() != "1 of 2 requested changes done" {
		t.Fatalf("outstanding request = %+v", negative)
	}
	if msg := BuildFixPrompt(pr, negative, 1, 3); !strings.Contains(msg, "Keep the original error") || strings.Contains(msg, "Cover the retry") {
		t.Fatalf("fix prompt = %s", msg)
	}
	if carried := restampAggregate(agg, pr, DeltaContext{}, time.Now()); len(carried.RequestedChanges) != 0 {
		t.Fatal("carried a checklist to a different head")
	}
}

func TestRequestedChangesReopenReviewOnAnAlreadyApprovedHead(t *testing.T) {
	pr := dispatchPR(testSHA)
	pr.RequestedChanges = RequestedChanges{{ID: "4:body:1", ReviewID: 4, Reviewer: "amy", ReviewedHead: "old", Point: "Add a test"}}
	pr.Labels = []string{"lgtm"}
	now := time.Now()
	opts := DispatchOptions{RequireApproval: true, FanOut: true, Agents: []AgentCapability{reviewer("r1")}, ProjectOrg: "acme", Now: now}
	artifact := Artifact{Items: []Aggregate{{Repo: "acme/hive", Number: pr.Number, HeadSHA: pr.HeadSHA, Verdict: VerdictApprove, MergeEligible: true, RecordedAt: now.Add(-time.Hour)}}}
	plan := PlanDispatch([]PullRequest{pr}, artifact, DispatchState{}, opts)
	if len(plan.ReviewKicks) != 1 || !strings.Contains(plan.ReviewKicks[0].Message, "Add a test") || len(plan.State.Pending) != 1 || len(plan.State.Pending[0].RequestedChanges) != 1 {
		t.Fatalf("review task = %+v", plan)
	}
	delivered := ConfirmDelivered(plan.State, plan.ReviewKicks, plan.ReviewKicks)
	if len(delivered.Recent) != 1 || len(delivered.Recent[0].RequestedChanges) != 1 {
		t.Fatalf("recent dispatch = %+v", delivered.Recent)
	}
}
