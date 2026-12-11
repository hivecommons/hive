package github

import (
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
)

func TestWorkflowStartupFailuresFromRuns(t *testing.T) {
	t0 := time.Date(2026, 12, 4, 2, 20, 0, 0, time.UTC)
	run := func(id, workflow int64, name, event, conclusion string, at time.Time) *gh.WorkflowRun {
		return &gh.WorkflowRun{ID: gh.Ptr(id), WorkflowID: gh.Ptr(workflow), Name: gh.Ptr(name), Path: gh.Ptr(".github/workflows/" + name + ".yml"),
			Event: gh.Ptr(event), Status: gh.Ptr("completed"), Conclusion: gh.Ptr(conclusion), HTMLURL: gh.Ptr("https://example.test/runs"),
			CreatedAt: &gh.Timestamp{Time: at}}
	}
	runs := []*gh.WorkflowRun{
		nil,
		run(1, 10, "canary", "pull_request", "startup_failure", t0),
		run(2, 10, "canary", "workflow_dispatch", "startup_failure", t0.Add(time.Minute)),
		run(3, 20, "unit", "pull_request", "success", t0),
		// A later run of the same workflow that did start supersedes the
		// earlier startup failure.
		run(4, 30, "lint", "pull_request", "startup_failure", t0),
		run(5, 30, "lint", "pull_request", "success", t0.Add(time.Hour)),
		// GitHub's default block of pull_request_target is not a broken file.
		run(6, 40, "target", "pull_request_target", "startup_failure", t0),
	}
	got := workflowStartupFailuresFromRuns(runs)
	if len(got) != 1 {
		t.Fatalf("got %+v, want only the canary workflow", got)
	}
	if got[0].RunID != 2 || got[0].WorkflowID != 10 || got[0].Name != "canary" || got[0].Path != ".github/workflows/canary.yml" || got[0].URL == "" {
		t.Fatalf("got %+v", got[0])
	}
	if got[0].At == nil || !got[0].At.Equal(t0.Add(time.Minute)) {
		t.Fatalf("at = %v", got[0].At)
	}
	if workflowStartupFailuresFromRuns(runs[3:4]) != nil {
		t.Fatal("no startup failures must yield nil")
	}
}

func TestCloneCIActivityCopiesWorkflowStartupFailures(t *testing.T) {
	src := &PRCIActivity{Head: "abc", WorkflowStartupFailures: []PRWorkflowStartupFailure{{RunID: 7}}}
	out := cloneCIActivity(src)
	out.WorkflowStartupFailures[0].RunID = 9
	if src.WorkflowStartupFailures[0].RunID != 7 {
		t.Fatal("clone shares startup failures with its source")
	}
}
