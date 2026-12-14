package dashboard

import (
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// #22734: PR number from a merge-group head branch.
func TestParseMergeQueuePR(t *testing.T) {
	tests := []struct {
		branch string
		want   int
		ok     bool
	}{
		{"gh-readonly-queue/main/pr-123-0123456789abcdef", 123, true},
		{"gh-readonly-queue/release/v6/pr-7-abc", 7, true},
		{"gh-readonly-queue/main/pr-x-abc", 0, false},
		{"gh-readonly-queue/main/pr-0-abc", 0, false},
		{"gh-readonly-queue/main", 0, false},
		{"feature/pr-12-x", 0, false},
		{"", 0, false},
	}
	for _, tc := range tests {
		got, ok := parseMergeQueuePR(tc.branch)
		if got != tc.want || ok != tc.ok {
			t.Errorf("parseMergeQueuePR(%q) = %d, %v; want %d, %v", tc.branch, got, ok, tc.want, tc.ok)
		}
	}
}

func TestBuildCICostMergeQueueNoMergeGroups(t *testing.T) {
	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	runs := []ciCostRun{
		{Event: "pull_request", HeadBranch: "a", HeadSHA: "s1", Status: "completed", Conclusion: "failure", CreatedAt: since.Add(time.Minute)},
		// A merge group before the window is ignored.
		{Event: "merge_group", HeadBranch: "gh-readonly-queue/main/pr-1-a", HeadSHA: "g0", Status: "completed", Conclusion: "failure", CreatedAt: since.Add(-time.Minute)},
	}
	if got := buildCICostMergeQueue(runs, since); got != nil {
		t.Fatalf("buildCICostMergeQueue = %+v, want nil without merge_group runs in the window", got)
	}
}

func TestBuildCICostMergeQueue(t *testing.T) {
	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	at := func(m int) time.Time { return since.Add(time.Duration(m) * time.Minute) }
	mg := func(pr, sha, wf, status, conclusion string, m int) ciCostRun {
		return ciCostRun{
			Event:        "merge_group",
			HeadBranch:   "gh-readonly-queue/main/pr-" + pr + "-" + sha,
			HeadSHA:      sha,
			WorkflowName: wf,
			Status:       status,
			Conclusion:   conclusion,
			CreatedAt:    at(m),
		}
	}
	runs := []ciCostRun{
		// PR 1: one group, all green: passed.
		mg("1", "g1", "ci", "completed", "success", 0),
		mg("1", "g1", "lint", "completed", "skipped", 0),
		// PR 2: ci failed and lint was cancelled: ejected for failure, by ci.
		mg("2", "g2", "ci", "completed", "failure", 1),
		mg("2", "g2", "lint", "completed", "cancelled", 1),
		// PR 3: first group cancelled (rebuilt after PR 2 left), then a
		// second group that passed: requeued once, not ejected.
		mg("3", "g3a", "ci", "completed", "cancelled", 2),
		mg("3", "g3b", "ci", "completed", "success", 10),
		// PR 4: first group passed (listed out of order), last group
		// cancelled by hand: ejected for cancelled.
		mg("4", "g4b", "ci", "completed", "cancelled", 12),
		mg("4", "g4a", "ci", "completed", "success", 3),
		// PR 5: timed out on two workflows: one ejection, both named.
		mg("5", "g5", "ci", "completed", "timed_out", 4),
		mg("5", "g5", "e2e", "completed", "timed_out", 4),
		// PR 6: still running, nothing failed: pending.
		mg("6", "g6", "ci", "in_progress", "", 5),
		mg("6", "g6", "lint", "completed", "success", 5),
		// PR 7: failed while another run is still going: ejected.
		mg("7", "g7", "ci", "in_progress", "", 6),
		mg("7", "g7", "lint", "completed", "failure", 6),
		// PR 8: second failure via ci.
		mg("8", "g8", "ci", "completed", "failure", 7),
	}
	got := buildCICostMergeQueue(runs, since)
	if got == nil {
		t.Fatal("buildCICostMergeQueue = nil, want a report")
	}
	if got.Groups != 10 || got.PRs != 8 {
		t.Fatalf("groups = %d prs = %d, want 10 and 8", got.Groups, got.PRs)
	}
	if got.Ejections != 5 || got.Requeued != 1 || got.Pending != 1 {
		t.Fatalf("ejections = %d requeued = %d pending = %d, want 5, 1, 1", got.Ejections, got.Requeued, got.Pending)
	}
	// Finished PRs: 1, 2, 3, 4, 5, 7, 8 = 7; ejected 5.
	if got.EjectionShare == nil || *got.EjectionShare != 5.0/7.0 {
		t.Fatalf("ejection_share = %v, want 5/7", got.EjectionShare)
	}
	want := map[string]CICostEjectionReason{
		"failure":   {Ejections: 3, Workflows: map[string]int{"ci": 2, "lint": 1}},
		"timed_out": {Ejections: 1, Workflows: map[string]int{"ci": 1, "e2e": 1}},
		"cancelled": {Ejections: 1, Workflows: map[string]int{"ci": 1}},
	}
	if len(got.ByReason) != len(want) {
		t.Fatalf("by_reason = %+v, want %+v", got.ByReason, want)
	}
	for reason, w := range want {
		g, ok := got.ByReason[reason]
		if !ok || g.Ejections != w.Ejections || len(g.Workflows) != len(w.Workflows) {
			t.Fatalf("by_reason[%s] = %+v, want %+v", reason, g, w)
		}
		for wf, n := range w.Workflows {
			if g.Workflows[wf] != n {
				t.Fatalf("by_reason[%s].workflows[%s] = %d, want %d", reason, wf, g.Workflows[wf], n)
			}
		}
	}
}

func TestBuildCICostMergeQueueUnparsedBranch(t *testing.T) {
	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	runs := []ciCostRun{
		// Unparseable branches: each group stands for its own PR.
		{Event: "merge_group", HeadBranch: "gh-readonly-queue/main/odd", HeadSHA: "a", WorkflowID: 42, Status: "completed", Conclusion: "startup_failure", CreatedAt: since},
		{Event: "merge_group", HeadBranch: "gh-readonly-queue/main/odd", HeadSHA: "b", Status: "completed", Conclusion: "success", CreatedAt: since.Add(time.Minute)},
	}
	got := buildCICostMergeQueue(runs, since)
	if got == nil || got.PRs != 2 || got.Ejections != 1 || got.Requeued != 0 {
		t.Fatalf("got %+v, want 2 PRs, 1 ejection, 0 requeued", got)
	}
	if n := got.ByReason["startup_failure"].Workflows["workflow-42"]; n != 1 {
		t.Fatalf("startup_failure workflows = %+v, want workflow-42 once", got.ByReason["startup_failure"].Workflows)
	}
}

func TestCICostRunFromGitHubWorkflowName(t *testing.T) {
	r := ciCostRunFromGitHub(&gh.WorkflowRun{Name: gh.Ptr("ci"), Event: gh.Ptr("merge_group")})
	if r.WorkflowName != "ci" {
		t.Fatalf("WorkflowName = %q, want ci", r.WorkflowName)
	}
}
