package review

import (
	"testing"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A review fix for a PR that edits .github/workflows/** has to go to an agent
// whose token can push workflow files. GitHub refuses that push from any
// other token, so a fix kicked to the classifier lane (a docs lane picked
// from the PR's labels) was done and then lost with nothing recorded.

const workflowsRouteLane = "guide"

func workflowsRoutePR() PullRequest {
	req := HumanChangeRequest{Repo: "acme/widgets", Number: 41, HeadSHA: "abc1234", Source: HumanChangeRequestSourceReview, SourceID: 7, Actor: "maintainer", Body: "Pin the action to a commit."}
	return PullRequest{
		Repo: "acme/widgets", Number: 41, Title: "docs: build workflow notes", Author: "hive-bot[bot]",
		AuthorAgent: workflowsRouteLane, HeadSHA: "abc1234", Lane: workflowsRouteLane,
		Labels: []string{"area/docs"}, HumanChangeRequest: &req,
	}
}

func workflowsRouteOpts(files []string, known bool, calls *int) DispatchOptions {
	return DispatchOptions{
		RequireApproval: true, FanOut: true, ProjectOrg: "acme",
		Agents: []AgentCapability{
			reviewer(DefaultFixerAgent),
			{Name: workflowsRouteLane, Enabled: true, UsesKick: true},
		},
		FixerPushesWorkflows: func(agent, _ string) bool { return agent == DefaultFixerAgent },
		PRChangedFiles: func(PullRequest) ([]string, bool) {
			if calls != nil {
				*calls++
			}
			return files, known
		},
	}
}

func onlyFixKick(t *testing.T, plan DispatchPlan) DispatchKick {
	t.Helper()
	if len(plan.FixKicks) != 1 {
		t.Fatalf("fix kicks = %+v, want one", plan.FixKicks)
	}
	return plan.FixKicks[0]
}

func TestFixForWorkflowPRGoesToWorkflowsCapableFixer(t *testing.T) {
	calls := 0
	plan := PlanDispatch([]PullRequest{workflowsRoutePR()}, Artifact{}, DispatchState{}, workflowsRouteOpts([]string{"README.md", ".github/workflows/build.yml"}, true, &calls))

	k := onlyFixKick(t, plan)
	if k.Agent != DefaultFixerAgent {
		t.Fatalf("fix kick agent = %q, want %q: the lane agent cannot push .github/workflows/build.yml", k.Agent, DefaultFixerAgent)
	}
	if !k.WorkflowsRouted || k.WorkflowsRoutedFrom != workflowsRouteLane {
		t.Fatalf("kick routed=%v from=%q, want routed from %q", k.WorkflowsRouted, k.WorkflowsRoutedFrom, workflowsRouteLane)
	}
	if len(plan.State.Fixes) != 1 || plan.State.Fixes[0].Agent != DefaultFixerAgent {
		t.Fatalf("pending fixes = %+v, want one for %q", plan.State.Fixes, DefaultFixerAgent)
	}
	if calls != 1 {
		t.Fatalf("changed-files reads = %d, want 1", calls)
	}
}

func TestFixForPRWithoutWorkflowFilesKeepsLaneAgent(t *testing.T) {
	plan := PlanDispatch([]PullRequest{workflowsRoutePR()}, Artifact{}, DispatchState{}, workflowsRouteOpts([]string{"docs/build.md", "workflows/notes.md", ".github/CODEOWNERS"}, true, nil))

	k := onlyFixKick(t, plan)
	if k.Agent != workflowsRouteLane || k.WorkflowsRouted {
		t.Fatalf("fix kick = agent %q routed %v, want %q unrouted", k.Agent, k.WorkflowsRouted, workflowsRouteLane)
	}
}

func TestFixWithUnknownChangedFilesKeepsLaneAgent(t *testing.T) {
	plan := PlanDispatch([]PullRequest{workflowsRoutePR()}, Artifact{}, DispatchState{}, workflowsRouteOpts([]string{".github/workflows/build.yml"}, false, nil))
	if k := onlyFixKick(t, plan); k.Agent != workflowsRouteLane || k.WorkflowsRouted {
		t.Fatalf("fix kick = agent %q routed %v, want %q unrouted", k.Agent, k.WorkflowsRouted, workflowsRouteLane)
	}

	// No reader wired at all reads the same as unknown.
	opts := workflowsRouteOpts(nil, false, nil)
	opts.PRChangedFiles = nil
	plan = PlanDispatch([]PullRequest{workflowsRoutePR()}, Artifact{}, DispatchState{}, opts)
	if k := onlyFixKick(t, plan); k.Agent != workflowsRouteLane {
		t.Fatalf("fix kick agent = %q with no reader, want %q", k.Agent, workflowsRouteLane)
	}
}

func TestFixWithNoWorkflowsCapableCandidateKeepsLaneAgent(t *testing.T) {
	opts := workflowsRouteOpts([]string{".github/workflows/build.yml"}, true, nil)
	opts.FixerPushesWorkflows = func(string, string) bool { return false }
	plan := PlanDispatch([]PullRequest{workflowsRoutePR()}, Artifact{}, DispatchState{}, opts)

	if k := onlyFixKick(t, plan); k.Agent != workflowsRouteLane || k.WorkflowsRouted {
		t.Fatalf("fix kick = agent %q routed %v, want %q unrouted", k.Agent, k.WorkflowsRouted, workflowsRouteLane)
	}
	if len(plan.NewHuman) != 0 {
		t.Fatalf("new human holds = %+v, want none", plan.NewHuman)
	}

	// A capable candidate that is not available right now is skipped the
	// same way, and the lane agent keeps the fix.
	opts = workflowsRouteOpts([]string{".github/workflows/build.yml"}, true, nil)
	opts.FixerAvailable = func(agent string) bool { return agent != DefaultFixerAgent }
	plan = PlanDispatch([]PullRequest{workflowsRoutePR()}, Artifact{}, DispatchState{}, opts)
	if k := onlyFixKick(t, plan); k.Agent != workflowsRouteLane {
		t.Fatalf("fix kick agent = %q with the capable fixer unavailable, want %q", k.Agent, workflowsRouteLane)
	}
}

func TestFixForWorkflowPRTriesRepoWorkflowsLaneLast(t *testing.T) {
	opts := workflowsRouteOpts([]string{".github/workflows/build.yml"}, true, nil)
	// Only the repo's workflows lane can push workflow files; the default
	// fixer is not kick-driven here.
	opts.Agents = []AgentCapability{
		{Name: DefaultFixerAgent, Enabled: true},
		{Name: workflowsRouteLane, Enabled: true, UsesKick: true},
		{Name: "ops", Enabled: true, UsesKick: true},
	}
	opts.FixerPushesWorkflows = func(agent, _ string) bool { return agent == "ops" }
	var asked string
	opts.WorkflowsLanes = func(repo string) []string { asked = repo; return []string{"ops"} }
	plan := PlanDispatch([]PullRequest{workflowsRoutePR()}, Artifact{}, DispatchState{}, opts)

	if k := onlyFixKick(t, plan); k.Agent != "ops" || k.WorkflowsRoutedFrom != workflowsRouteLane {
		t.Fatalf("fix kick = agent %q from %q, want ops from %q", k.Agent, k.WorkflowsRoutedFrom, workflowsRouteLane)
	}
	if asked != "acme/widgets" {
		t.Fatalf("workflows lane asked for repo %q, want the owner/repo form", asked)
	}

	// The lane is held to the same checks as every other candidate.
	opts.Agents[2].Paused = true
	plan = PlanDispatch([]PullRequest{workflowsRoutePR()}, Artifact{}, DispatchState{}, opts)
	if k := onlyFixKick(t, plan); k.Agent != workflowsRouteLane {
		t.Fatalf("fix kick agent = %q with the workflows lane paused, want %q", k.Agent, workflowsRouteLane)
	}
}

func TestFixForWorkflowPRTriesNextWorkflowsLaneWhenFirstIsUnusable(t *testing.T) {
	opts := workflowsRouteOpts([]string{".github/workflows/build.yml"}, true, nil)
	opts.Agents = []AgentCapability{
		{Name: DefaultFixerAgent, Enabled: true},
		{Name: workflowsRouteLane, Enabled: true, UsesKick: true},
		{Name: "alpha", Enabled: true, UsesKick: true, OnDemand: true},
		{Name: "ops", Enabled: true, UsesKick: true},
	}
	opts.FixerPushesWorkflows = func(agent, _ string) bool { return agent == "alpha" || agent == "ops" }
	opts.WorkflowsLanes = func(string) []string { return []string{"alpha", "ops"} }
	plan := PlanDispatch([]PullRequest{workflowsRoutePR()}, Artifact{}, DispatchState{}, opts)

	if k := onlyFixKick(t, plan); k.Agent != "ops" || k.WorkflowsRoutedFrom != workflowsRouteLane {
		t.Fatalf("fix kick = agent %q from %q, want ops (alpha is on demand) from %q", k.Agent, k.WorkflowsRoutedFrom, workflowsRouteLane)
	}
}

func TestFixForWorkflowPRSkipsCapableFixerScopedToOtherRepos(t *testing.T) {
	opts := workflowsRouteOpts([]string{".github/workflows/build.yml"}, true, nil)
	opts.Agents = append(opts.Agents, AgentCapability{Name: "ops", Enabled: true, UsesKick: true})
	// scanner's token can push workflow files but it serves only another
	// repository; ops serves this one.
	opts.FixerPushesWorkflows = func(agent, repo string) bool {
		switch agent {
		case DefaultFixerAgent:
			return repo == "acme/infra"
		case "ops":
			return repo == "acme/widgets"
		}
		return false
	}
	opts.WorkflowsLanes = func(string) []string { return []string{"ops"} }
	plan := PlanDispatch([]PullRequest{workflowsRoutePR()}, Artifact{}, DispatchState{}, opts)
	if k := onlyFixKick(t, plan); k.Agent != "ops" || k.WorkflowsRoutedFrom != workflowsRouteLane {
		t.Fatalf("fix kick = agent %q from %q, want the in-scope ops from %q", k.Agent, k.WorkflowsRoutedFrom, workflowsRouteLane)
	}

	// The configured fixer itself is capable but out of scope: it is not
	// kept as if it could push, and the in-scope lane takes the fix.
	opts.FixerAgent = DefaultFixerAgent
	plan = PlanDispatch([]PullRequest{workflowsRoutePR()}, Artifact{}, DispatchState{}, opts)
	if k := onlyFixKick(t, plan); k.Agent != "ops" || k.WorkflowsRoutedFrom != DefaultFixerAgent {
		t.Fatalf("fix kick = agent %q from %q, want ops from %q", k.Agent, k.WorkflowsRoutedFrom, DefaultFixerAgent)
	}
}

func TestFixWorkflowCheckReadsFilesOnlyWhenItCanChangeTheFixer(t *testing.T) {
	// The PR's own listing is reused when the planner already has it.
	pr := workflowsRoutePR()
	pr.ChangedFiles, pr.ChangedFilesKnown = []string{".github/workflows/build.yml"}, true
	calls := 0
	plan := PlanDispatch([]PullRequest{pr}, Artifact{}, DispatchState{}, workflowsRouteOpts(nil, false, &calls))
	if k := onlyFixKick(t, plan); k.Agent != DefaultFixerAgent {
		t.Fatalf("fix kick agent = %q from the PR's known files, want %q", k.Agent, DefaultFixerAgent)
	}
	if calls != 0 {
		t.Fatalf("changed-files reads = %d with the files already known, want 0", calls)
	}

	// The first candidate already pushes workflow files: nothing to read.
	calls = 0
	opts := workflowsRouteOpts([]string{".github/workflows/build.yml"}, true, &calls)
	opts.FixerAgent = DefaultFixerAgent
	plan = PlanDispatch([]PullRequest{workflowsRoutePR()}, Artifact{}, DispatchState{}, opts)
	if k := onlyFixKick(t, plan); k.Agent != DefaultFixerAgent || k.WorkflowsRouted {
		t.Fatalf("fix kick = agent %q routed %v, want %q unrouted", k.Agent, k.WorkflowsRouted, DefaultFixerAgent)
	}
	if calls != 0 {
		t.Fatalf("changed-files reads = %d with a workflows-capable first fixer, want 0", calls)
	}

	// No fix planned (no change request, no verdict): nothing to read.
	calls = 0
	quiet := workflowsRoutePR()
	quiet.HumanChangeRequest = nil
	plan = PlanDispatch([]PullRequest{quiet}, Artifact{}, DispatchState{}, workflowsRouteOpts([]string{".github/workflows/build.yml"}, true, &calls))
	if len(plan.FixKicks) != 0 || calls != 0 {
		t.Fatalf("fix kicks = %d, changed-files reads = %d without a fix to plan, want 0/0", len(plan.FixKicks), calls)
	}
}

func TestTouchesWorkflowFiles(t *testing.T) {
	for _, tc := range []struct {
		paths []string
		want  bool
	}{
		{[]string{".github/workflows/build.yml"}, true},
		{[]string{"src/a.go", "./.github/workflows/sub/x.yaml"}, true},
		{[]string{".github/workflows/README.md"}, true},
		{[]string{".github/CODEOWNERS", ".github/actions/setup/action.yml"}, false},
		{[]string{"docs/.github/workflows/x.yml"}, false},
		{nil, false},
	} {
		if got := touchesWorkflowFiles(tc.paths); got != tc.want {
			t.Errorf("touchesWorkflowFiles(%q) = %v, want %v", tc.paths, got, tc.want)
		}
	}
}

// A contributor PR the hive adopted in place keeps its usual fixer even when
// it edits a workflow file: a token that can push workflow files never
// republishes a contributor's workflow changes. Its files are not read.
func TestFixForAdoptedWorkflowPRKeepsLaneAgent(t *testing.T) {
	calls := 0
	pr := workflowsRoutePR()
	pr.Author = "contributor"
	pr.Labels = append(pr.Labels, stagelabels.AdoptedByHive.Label())
	plan := PlanDispatch([]PullRequest{pr}, Artifact{}, DispatchState{}, workflowsRouteOpts([]string{".github/workflows/build.yml"}, true, &calls))

	k := onlyFixKick(t, plan)
	if k.Agent != workflowsRouteLane || k.WorkflowsRouted {
		t.Fatalf("fix kick agent = %q routed=%v, want %q unrouted for an adopted PR", k.Agent, k.WorkflowsRouted, workflowsRouteLane)
	}
	if calls != 0 {
		t.Fatalf("changed files read %d times for an adopted PR, want 0", calls)
	}
}
