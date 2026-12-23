package main

import (
	"testing"

	"github.com/hivecommons/hive/pkg/github"
)

// A head whose approval probe could not list the workflow runs (a GitHub
// error, or a read refused below the API critical reserve) has no answer
// about held runs. The index must say "unknown" (nil), so the stage pass
// keeps an existing held-runs park instead of moving the PR to 060.
func TestStageHeldWorkflowRunsUnknownWhenTheApprovalListingFailed(t *testing.T) {
	old := stageSharedCIIndex.Swap(nil)
	t.Cleanup(func() { stageSharedCIIndex.Store(old) })
	act := &github.ActionableResult{}
	act.PRs.Items = []github.PullRequest{
		{Repo: "acme/packages", Number: 1603, HeadSHA: "ddd", CIActivity: &github.PRCIActivity{Head: "ddd", WorkflowApprovalUnknown: true}},
		{Repo: "acme/packages", Number: 1604, HeadSHA: "eee", CIActivity: &github.PRCIActivity{Head: "eee"}},
	}
	publishStageSharedCIIncidents(act)

	if got := stageHeldWorkflowRuns("acme/packages", 1603, "ddd"); got != nil {
		t.Fatalf("held runs after a failed approval listing = %#v, want nil (unknown)", got)
	}
	if got := stageHeldWorkflowRuns("acme/packages", 1604, "eee"); got == nil || len(got) != 0 {
		t.Fatalf("head with a good listing and no held runs = %#v, want known empty", got)
	}
}
