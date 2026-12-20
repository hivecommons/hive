package review

import (
	"strings"
	"testing"
	"time"
)

func stallCandidate(n int, sha string) StallCandidate {
	return StallCandidate{Repo: "acme/widget", Number: n, HeadSHA: sha, CIState: "success", Green: true}
}

func TestPlanReviewStallsDispatchDisabled(t *testing.T) {
	prs := []StallCandidate{stallCandidate(1, "a"), stallCandidate(2, "b")}
	stalls := PlanReviewStalls(false, prs, DispatchPlan{}, DefaultReviewStallSelfReportCycles)
	if len(stalls) != 1 {
		t.Fatalf("stalls = %+v, want one per repository", stalls)
	}
	s := stalls[0]
	if s.Cause != ReviewStallCauseDispatchDisabled || s.Repo != "acme/widget" || len(s.PRs) != 2 {
		t.Fatalf("stall = %+v", s)
	}
	if got, want := s.Fingerprint(), "review-stall:review-dispatch-disabled"; got != want {
		t.Fatalf("fingerprint = %q, want %q", got, want)
	}
	// Stable across cycles: same cause, same fingerprint, so the publisher
	// joins one fleet issue instead of filing another.
	again := PlanReviewStalls(false, prs, DispatchPlan{}, DefaultReviewStallSelfReportCycles)
	if again[0].Fingerprint() != s.Fingerprint() {
		t.Fatalf("fingerprint changed between cycles: %q vs %q", again[0].Fingerprint(), s.Fingerprint())
	}
}

func TestPlanReviewStallsDispatchDisabledIgnoresNonGreen(t *testing.T) {
	prs := []StallCandidate{
		{Repo: "acme/widget", Number: 1, HeadSHA: "a", CIState: "pending"},
		{Repo: "acme/widget", Number: 2, HeadSHA: "b", CIState: "failure"},
	}
	if stalls := PlanReviewStalls(false, prs, DispatchPlan{}, 6); len(stalls) != 0 {
		t.Fatalf("stalls = %+v, want none for non-green PRs", stalls)
	}
}

func TestPlanReviewStallsNoFreeReviewerThreshold(t *testing.T) {
	head := "abc123"
	wait := ReviewWait{Repo: "acme/widget", Number: 7, HeadSHA: head, Reason: ReviewWaitNoFreeReviewer}
	plan := DispatchPlan{
		Waiting: []ReviewWait{wait},
		State: DispatchState{Waits: []ReviewWaitRecord{{
			Repo: "acme/widget", Number: 7, HeadSHA: head,
			Reason: ReviewWaitNoFreeReviewer, Cycles: 5, FirstAt: time.Now(),
		}}},
	}
	if stalls := PlanReviewStalls(true, nil, plan, 6); len(stalls) != 0 {
		t.Fatalf("stalls = %+v, want none below the threshold", stalls)
	}
	plan.State.Waits[0].Cycles = 6
	stalls := PlanReviewStalls(true, nil, plan, 6)
	if len(stalls) != 1 || stalls[0].Cause != ReviewStallCauseNoReviewer || len(stalls[0].PRs) != 1 {
		t.Fatalf("stalls = %+v, want one no-free-reviewer stall at threshold", stalls)
	}
	if got, want := stalls[0].Fingerprint(), "review-stall:no-free-reviewer"; got != want {
		t.Fatalf("fingerprint = %q, want %q", got, want)
	}
	// A head with a different wait reason is not a capacity stall.
	plan.Waiting[0].Reason = ReviewWaitNoParallelSlot
	if stalls := PlanReviewStalls(true, nil, plan, 6); len(stalls) != 0 {
		t.Fatalf("stalls = %+v, want none for a parallel-slot wait", stalls)
	}
}

func TestPlanReviewStallsRecovery(t *testing.T) {
	// The condition clearing means plan.Waiting is empty, so no stall is
	// returned and the observation ledger reclaims the issue.
	plan := DispatchPlan{State: DispatchState{Waits: []ReviewWaitRecord{{
		Repo: "acme/widget", Number: 7, HeadSHA: "abc", Cycles: 9,
	}}}}
	if stalls := PlanReviewStalls(true, nil, plan, 6); len(stalls) != 0 {
		t.Fatalf("stalls = %+v, want none when nothing is waiting", stalls)
	}
}

func TestReviewStallEvidenceNamesAction(t *testing.T) {
	disp := ReviewStall{Cause: ReviewStallCauseDispatchDisabled, Repo: "acme/widget", DispatchOff: true,
		PRs: []ReviewStallPR{{Number: 1, HeadSHA: "abcdef1234567890", CIState: "success"}}}
	ev := disp.ReviewStallEvidence(false, 3)
	for _, want := range []string{"review-dispatch-disabled", "dispatch enabled: false", "review queue depth: 3", "#1", "review.fan_out", "action:"} {
		if !strings.Contains(ev, want) {
			t.Fatalf("evidence missing %q:\n%s", want, ev)
		}
	}
	starved := ReviewStall{Cause: ReviewStallCauseNoReviewer, Repo: "acme/widget",
		PRs: []ReviewStallPR{{Number: 2, HeadSHA: "beef", WaitReason: ReviewWaitNoFreeReviewer, WaitCycles: 7}}}
	ev = starved.ReviewStallEvidence(true, 5)
	for _, want := range []string{"no-review-bundle", "cycles=7", "review.reviewers.autoscale.enabled,", "set review.reviewers.autoscale.enabled: true"} {
		if !strings.Contains(ev, want) {
			t.Fatalf("starved evidence missing %q:\n%s", want, ev)
		}
	}
	// The no-free-reviewer action names every remedy, including the one that
	// costs no reviewer capacity: a trusted maintainer's approval standing in
	// for the verdict under review.trusted_approval_satisfies (#24888). The
	// action predates that knob, so it used to advise capacity alone
	// (hivecommons/hive#25614).
	if !strings.Contains(ev, "review.trusted_approval_satisfies: true") {
		t.Fatalf("starved evidence does not name the trusted-approval remedy:\n%s", ev)
	}
	if !strings.Contains(starved.ReviewStallAction(), "review.trusted_approval_satisfies: true") {
		t.Fatalf("next step does not name the trusted-approval remedy: %q", starved.ReviewStallAction())
	}
}

// TestGroupReviewStallsFilesOneIssuePerCause is the consolidation: two repos
// stalled for the same cause share one fingerprint and one aggregate report,
// while a different cause keeps its own issue.
func TestGroupReviewStallsFilesOneIssuePerCause(t *testing.T) {
	stalls := []ReviewStall{
		{Cause: ReviewStallCauseDispatchDisabled, Repo: "acme/widget", Hive: "hive-a",
			PRs: []ReviewStallPR{{Number: 1, HeadSHA: "aaa"}, {Number: 2, HeadSHA: "bbb"}}},
		{Cause: ReviewStallCauseDispatchDisabled, Repo: "acme/gadget", Hive: "hive-a",
			PRs: []ReviewStallPR{{Number: 3, HeadSHA: "ccc"}}},
		{Cause: ReviewStallCauseDispatchDisabled, Repo: "acme/widget", Hive: "hive-b"},
		{Cause: ReviewStallCauseNoReviewer, Repo: "acme/widget", Hive: "hive-a",
			PRs: []ReviewStallPR{{Number: 9, HeadSHA: "ddd", WaitReason: ReviewWaitNoFreeReviewer, WaitCycles: 8}}},
	}
	groups := GroupReviewStalls(stalls)
	if len(groups) != 2 {
		t.Fatalf("groups = %d, want one per cause", len(groups))
	}
	byCause := map[string]ReviewStallGroup{}
	for _, g := range groups {
		byCause[g.Cause] = g
	}
	disp, ok := byCause[ReviewStallCauseDispatchDisabled]
	if !ok {
		t.Fatalf("no dispatch-disabled group: %+v", groups)
	}
	if disp.Fingerprint() != "review-stall:review-dispatch-disabled" {
		t.Fatalf("dispatch fingerprint = %q", disp.Fingerprint())
	}
	if got := disp.PRCount(); got != 3 {
		t.Fatalf("held PRs = %d, want 3", got)
	}
	if got := len(disp.Repos()); got != 2 {
		t.Fatalf("affected repos = %d, want 2", got)
	}
	if got := disp.HiveCount(); got != 2 {
		t.Fatalf("affected hives = %d, want 2", got)
	}
	title := disp.ReviewStallTitle()
	for _, want := range []string{"3 green PR(s)", "2 repo(s)", "2 hive(s)", "review dispatch is disabled"} {
		if !strings.Contains(title, want) {
			t.Fatalf("title %q missing %q", title, want)
		}
	}
	body := disp.ReviewStallEvidence(false, 4)
	for _, want := range []string{
		"affected cause: review-dispatch-disabled",
		"affected hives: 2",
		"affected repos: 2",
		"held green PRs: 3",
		"per-repo breakdown:",
		"  - acme/gadget (hive hive-a): 1 held",
		"  - acme/widget (hive hive-a): 2 held",
		"  - acme/widget (hive hive-b): 0 held",
		"    - #1 @ aaa",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("body missing %q:\n%s", want, body)
		}
	}
	// Same cause, same fingerprint no matter which repo or hive reports first.
	if noRev, ok := byCause[ReviewStallCauseNoReviewer]; !ok || noRev.Fingerprint() != "review-stall:no-free-reviewer" {
		t.Fatalf("no-reviewer group = %+v", byCause[ReviewStallCauseNoReviewer])
	}
}

// TestReviewStallEvidenceUsesResolvedConfigValues pins #23198: the report must
// show the resolved values, not bare key names, and must not name the
// nonexistent review.reviewer_autoscale.enabled key.
func TestReviewStallEvidenceUsesResolvedConfigValues(t *testing.T) {
	disp := ReviewStall{Cause: ReviewStallCauseDispatchDisabled, Repo: "acme/widget", DispatchOff: true,
		PRs:            []ReviewStallPR{{Number: 1, HeadSHA: "abcdef1234567890", CIState: "success"}},
		ResolvedConfig: "review.require_approval=false, review.fan_out=false (effective=false), governor.review_gate.mode=enforce",
	}
	ev := disp.ReviewStallEvidence(false, 0)
	want := "resolved config: review.require_approval=false, review.fan_out=false (effective=false), governor.review_gate.mode=enforce"
	if !strings.Contains(ev, want) {
		t.Fatalf("evidence does not show the resolved values:\n%s", ev)
	}
	if strings.Contains(ev, "review.reviewer_autoscale.enabled") {
		t.Fatalf("evidence still names a key that does not exist:\n%s", ev)
	}
	if !strings.Contains(ev, "action: "+disp.ReviewStallAction()) {
		t.Fatalf("evidence action differs from ReviewStallAction:\n%s", ev)
	}
	if strings.Contains(disp.ReviewStallAction(), "\n") {
		t.Fatalf("next step is not one concise action: %q", disp.ReviewStallAction())
	}
}
