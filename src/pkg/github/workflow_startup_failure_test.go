package github

import (
	"slices"
	"strings"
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

	// A run still queued on the head may yet report the missing required
	// check: an unrelated startup failure must not mark it as never reporting.
	for _, status := range []string{"queued", "waiting", "in_progress", "pending", "requested"} {
		active := run(8, 50, "e2e", "pull_request", "", t0)
		active.Status = gh.Ptr(status)
		if got := workflowStartupFailuresFromRuns(append(slices.Clone(runs), active)); got != nil {
			t.Fatalf("%s run on head: got %+v, want nil", status, got)
		}
	}
	// A run held behind the approve-workflows gate is not still on its way
	// by itself; it does not hide the startup failure.
	held := run(9, 60, "fork", "pull_request", "", t0)
	held.Status = gh.Ptr(WorkflowApprovalStatus)
	if got := workflowStartupFailuresFromRuns(append(slices.Clone(runs), held)); len(got) != 1 {
		t.Fatalf("approval-held run: got %+v, want the canary failure", got)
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

// hivecommons/hive#22916: a required check whose workflow ended
// startup_failure on the head never reports. The PR must read CI failing
// (so it routes to ci-failing.json and the fixer), not pending.
func TestApplyWorkflowStartupFailureCIRoutesRed(t *testing.T) {
	startup := []PRWorkflowStartupFailure{{RunID: 7, Name: "Canary", Path: ".github/workflows/canary.yml", URL: "https://example.test/runs/7"}}
	pr := func(status string, realRuns int) PullRequest {
		return PullRequest{CIStatus: status, CIRealCheckRuns: realRuns,
			CIActivity: &PRCIActivity{WorkflowStartupFailures: startup},
			Protection: &ProtectionFacts{RequiredChecksKnown: true, MissingRequiredChecks: []string{"Canary"}}}
	}
	for _, tc := range []struct {
		status   string
		realRuns int
	}{{"success", 2}, {"pending", 0}} {
		got := pr(tc.status, tc.realRuns)
		applyWorkflowStartupFailureCI(&got)
		if got.CIStatus != "failure" || !slices.Equal(got.FailingChecks, []string{"Canary"}) || !got.HasFailingRequiredCheck() {
			t.Fatalf("%s: status=%q failing=%v", tc.status, got.CIStatus, got.FailingChecks)
		}
		if !slices.Equal(got.Protection.FailingRequiredChecks, []string{"Canary"}) || len(got.Protection.MissingRequiredChecks) != 0 {
			t.Fatalf("%s: protection=%+v", tc.status, got.Protection)
		}
		if !strings.Contains(got.CIFailureExcerpt, "startup_failure") || !strings.Contains(got.CIFailureExcerpt, "Canary (.github/workflows/canary.yml)") {
			t.Fatalf("%s: excerpt=%q", tc.status, got.CIFailureExcerpt)
		}
	}

	// Checks still running on the head: the verdict stays pending.
	running := pr("pending", 1)
	applyWorkflowStartupFailureCI(&running)
	if running.CIStatus != "pending" {
		t.Fatalf("running: %q", running.CIStatus)
	}
	// Runs held behind the approve-workflows gate stay neutral.
	held := pr("pending", 0)
	held.CIActivity.WorkflowApproval = &PRWorkflowApproval{Pending: 1, RunIDs: []int64{8}}
	applyWorkflowStartupFailureCI(&held)
	if held.CIStatus != "pending" {
		t.Fatalf("approval-held: %q", held.CIStatus)
	}
	// No startup-failure evidence (a pull_request_target zero-job block is
	// filtered out before this): a missing check keeps waiting.
	none := pr("success", 2)
	none.CIActivity.WorkflowStartupFailures = nil
	applyWorkflowStartupFailureCI(&none)
	if none.CIStatus != "success" || len(none.Protection.MissingRequiredChecks) != 1 {
		t.Fatalf("no evidence: %q", none.CIStatus)
	}
	// Every required check reported: nothing to turn red.
	green := pr("success", 3)
	green.Protection.MissingRequiredChecks = nil
	applyWorkflowStartupFailureCI(&green)
	if green.CIStatus != "success" {
		t.Fatalf("green: %q", green.CIStatus)
	}
}
