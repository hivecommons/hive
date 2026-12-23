package main

import (
	"context"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

// A review fix for a PR that edits .github/workflows/** is planned onto a
// lane whose token can push workflow files (config.AgentPushesWorkflows),
// reading the PR's files through the planner's GitHub client in owner/repo
// form. The configured fixer here is a contributor-tier lane that cannot.
// resetReviewFixFilesMemo empties the planner's per-head changed-files memo
// for this test and again after it, so tests sharing a PR and head do not
// see each other's answers.
func resetReviewFixFilesMemo(t *testing.T) {
	t.Helper()
	reviewFixFiles.reset()
	t.Cleanup(reviewFixFiles.reset)
}

func workflowsFixConfig(fixer string) *config.Config {
	cfg := reviewSwarmConfig()
	cfg.Project.Org = "acme"
	cfg.Review.FixerAgent = fixer
	cfg.Agents["guide"] = config.AgentConfig{Enabled: true, Role: "docs", Mode: "ISSUES_AND_PRS"}
	cfg.Agents["scanner"] = config.AgentConfig{Enabled: true, Role: "scanner", Mode: "ISSUES_PRS_MERGE"}
	return cfg
}

func workflowsFixActionable() *github.ActionableResult {
	a := actionableWithPR("hive-bot[bot]")
	a.PRs.Items[0].Repo = "widgets"
	return a
}

func seedWorkflowsFixVerdict(t *testing.T) {
	t.Helper()
	redirectReviewPaths(t)
	resetReviewFixFilesMemo(t)
	artifact := review.Artifact{GeneratedAt: time.Now().UTC(), Items: []review.Aggregate{{
		Repo: "acme/widgets", Number: 4321, HeadSHA: reviewTestSHA, Verdict: review.VerdictChangesRequested,
	}}}
	if err := review.WriteArtifact("", artifact); err != nil {
		t.Fatalf("seed verdict artifact: %v", err)
	}
}

func TestPlanReviewDispatch_WorkflowFixGoesToWorkflowsCapableLane(t *testing.T) {
	seedWorkflowsFixVerdict(t)
	lister := &fakeChangedFilesLister{files: []string{".github/workflows/build.yml"}, known: true}
	plan := planReviewDispatchWith(context.Background(), workflowsFixConfig("guide"), workflowsFixActionable(), nil, nil, lister, nil, restoreTestLogger())

	if len(plan.FixKicks) != 1 {
		t.Fatalf("fix kicks = %+v, want one", plan.FixKicks)
	}
	if k := plan.FixKicks[0]; k.Agent != "scanner" || !k.WorkflowsRouted || k.WorkflowsRoutedFrom != "guide" {
		t.Fatalf("fix kick = agent %q routed %v from %q, want scanner routed from guide", k.Agent, k.WorkflowsRouted, k.WorkflowsRoutedFrom)
	}
	if lister.calls != 1 || len(lister.repos) != 1 || lister.repos[0] != "acme/widgets" {
		t.Fatalf("changed-files reads = %d for %q, want one for acme/widgets", lister.calls, lister.repos)
	}
}

func TestPlanReviewDispatch_NonWorkflowFixKeepsConfiguredFixer(t *testing.T) {
	seedWorkflowsFixVerdict(t)
	lister := &fakeChangedFilesLister{files: []string{"docs/build.md"}, known: true}
	plan := planReviewDispatchWith(context.Background(), workflowsFixConfig("guide"), workflowsFixActionable(), nil, nil, lister, nil, restoreTestLogger())
	if len(plan.FixKicks) != 1 || plan.FixKicks[0].Agent != "guide" || plan.FixKicks[0].WorkflowsRouted {
		t.Fatalf("fix kicks = %+v, want one unrouted kick to guide", plan.FixKicks)
	}

	// A fixer that already pushes workflow files needs no file read.
	seedWorkflowsFixVerdict(t)
	lister = &fakeChangedFilesLister{files: []string{".github/workflows/build.yml"}, known: true}
	plan = planReviewDispatchWith(context.Background(), workflowsFixConfig("scanner"), workflowsFixActionable(), nil, nil, lister, nil, restoreTestLogger())
	if len(plan.FixKicks) != 1 || plan.FixKicks[0].Agent != "scanner" || lister.calls != 0 {
		t.Fatalf("fix kicks = %+v reads = %d, want one kick to scanner and no read", plan.FixKicks, lister.calls)
	}
}

// A fix kick that was planned but never delivered (or suppressed) is planned
// again next cycle: the PR's files for that head are read once, not every
// cycle, and a new head is read again. An unknown answer is not remembered.
func TestPlanReviewDispatch_WorkflowFixFilesReadOncePerHead(t *testing.T) {
	seedWorkflowsFixVerdict(t)
	cfg := workflowsFixConfig("guide")
	lister := &fakeChangedFilesLister{files: []string{".github/workflows/build.yml"}, known: true}
	for cycle := 0; cycle < 2; cycle++ {
		plan := planReviewDispatchWith(context.Background(), cfg, workflowsFixActionable(), nil, nil, lister, nil, restoreTestLogger())
		if len(plan.FixKicks) != 1 || plan.FixKicks[0].Agent != "scanner" {
			t.Fatalf("cycle %d fix kicks = %+v, want one to scanner", cycle, plan.FixKicks)
		}
	}
	if lister.calls != 1 {
		t.Fatalf("changed-files reads over two cycles at one head = %d, want 1", lister.calls)
	}

	// The PR moved to a new head: its files are read again.
	const newHead = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	artifact := review.Artifact{GeneratedAt: time.Now().UTC(), Items: []review.Aggregate{{
		Repo: "acme/widgets", Number: 4321, HeadSHA: newHead, Verdict: review.VerdictChangesRequested,
	}}}
	if err := review.WriteArtifact("", artifact); err != nil {
		t.Fatalf("seed verdict artifact: %v", err)
	}
	moved := workflowsFixActionable()
	moved.PRs.Items[0].HeadSHA = newHead
	plan := planReviewDispatchWith(context.Background(), cfg, moved, nil, nil, lister, nil, restoreTestLogger())
	if len(plan.FixKicks) != 1 || lister.calls != 2 {
		t.Fatalf("new head: fix kicks = %+v reads = %d, want one kick and a second read", plan.FixKicks, lister.calls)
	}

	// A failed read is asked again next cycle.
	seedWorkflowsFixVerdict(t)
	unknown := &fakeChangedFilesLister{known: false}
	for cycle := 0; cycle < 2; cycle++ {
		planReviewDispatchWith(context.Background(), cfg, workflowsFixActionable(), nil, nil, unknown, nil, restoreTestLogger())
	}
	if unknown.calls != 2 {
		t.Fatalf("unknown-answer reads over two cycles = %d, want 2", unknown.calls)
	}
}

// A merge-tier lane scoped to other repositories cannot push this repo's
// workflow files: the proxy refuses its push outside its repos: scope.
func TestReviewFixerPushesWorkflowsChecksRepoScope(t *testing.T) {
	cfg := workflowsFixConfig("guide")
	cfg.Agents["scanner"] = config.AgentConfig{Enabled: true, Role: "scanner", Mode: "ISSUES_PRS_MERGE", Repos: []string{"acme/infra"}}
	cfg.Agents["ops"] = config.AgentConfig{Enabled: true, Role: "ops", Mode: "ISSUES_PRS_MERGE"}
	pushes := reviewFixerPushesWorkflows(cfg)
	for _, tc := range []struct {
		agent, repo string
		want        bool
	}{
		{"scanner", "acme/infra", true},
		{"scanner", "acme/widgets", false},
		{"ops", "acme/widgets", true},
		{"guide", "acme/widgets", false},
	} {
		if got := pushes(tc.agent, tc.repo); got != tc.want {
			t.Errorf("pushes(%q, %q) = %v, want %v", tc.agent, tc.repo, got, tc.want)
		}
	}

	// End to end: the out-of-scope scanner is passed over for ops.
	seedWorkflowsFixVerdict(t)
	lister := &fakeChangedFilesLister{files: []string{".github/workflows/build.yml"}, known: true}
	plan := planReviewDispatchWith(context.Background(), cfg, workflowsFixActionable(), nil, nil, lister, nil, restoreTestLogger())
	if len(plan.FixKicks) != 1 || plan.FixKicks[0].Agent != "ops" {
		t.Fatalf("fix kicks = %+v, want one to the in-scope ops", plan.FixKicks)
	}
}
