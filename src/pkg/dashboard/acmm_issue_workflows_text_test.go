package dashboard

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/adminmcp"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// #28864: the gap issue text says agents cannot push workflow files only when
// that is so or not known, and a batch deadline grows with its size.

func TestACMMIssueDoNotChangeWorkflowClaim(t *testing.T) {
	onlyWF := &ACMMCriterion{ID: "x:wf", Patterns: []string{".github/workflows/a.yml", ".github/workflows/b.yml"}}
	mixed := &ACMMCriterion{ID: "x:mixed", Patterns: []string{".github/workflows/a.yml", "docs/a.md"}}
	for _, c := range []*ACMMCriterion{onlyWF, mixed} {
		granted := acmmIssueDoNotChange(c, true)
		if strings.Contains(granted, "cannot push") || strings.Contains(granted, "may not be able") ||
			strings.Contains(granted, "a person") {
			t.Errorf("%s granted text still warns: %q", c.ID, granted)
		}
		if !strings.Contains(granted, "Do not edit any existing workflow") {
			t.Errorf("%s granted text lost the no-edit advice: %q", c.ID, granted)
		}
		unknown := acmmIssueDoNotChange(c, false)
		if !strings.Contains(unknown, "may not be able to push") {
			t.Errorf("%s unknown text lost its warning: %q", c.ID, unknown)
		}
	}
	if got := acmmIssueDoNotChange(onlyWF, true); strings.Contains(got, "Anything under") {
		t.Errorf("workflow-only criterion rules out its own files: %q", got)
	}
}

func TestACMMAppGrantsWorkflowsWriteProbe(t *testing.T) {
	for _, tc := range []struct {
		perms map[string]string
		err   error
		want  bool
	}{
		{map[string]string{"workflows": "write"}, nil, true},
		{map[string]string{"workflows": "read"}, nil, false},
		{nil, context.DeadlineExceeded, false},
	} {
		countingInstallationProbe(t, tc.perms, tc.err)
		if got := appGrantsWorkflowsWrite(context.Background(), &ghpkg.AppAuth{}); got != tc.want {
			t.Errorf("perms %v err %v: got %v want %v", tc.perms, tc.err, got, tc.want)
		}
	}
	if appGrantsWorkflowsWrite(context.Background(), nil) {
		t.Error("no App must read as unknown")
	}
}

func TestACMMBatchTimeoutGrowsWithBatch(t *testing.T) {
	if got := acmmBatchTimeout(22); got <= 30*time.Second || got < 22*acmmEvalTimeout {
		t.Errorf("22 issues at ~2s each must fit; got %v", got)
	}
	if acmmBatchTimeout(0) < acmmEvalTimeout {
		t.Error("an empty batch keeps the base limit")
	}
}

// The confirmed batch runs under the deadline that grows with it: three issues
// that need more than one per-issue limit together are all worked on.
func TestACMMBatchOutlivesOnePerIssueLimit(t *testing.T) {
	s, owner, _, _ := acmmMCPFixture(t)
	id := confirmationID(t, owner(codeScanningMCPCall("write_preview", `{"operation":"acmm.file_issues","args":{"repo":"myorg/repo1","all_recommended":true,"levels":[2]}}`)))
	s.deps.GHAppAuth = &ghpkg.AppAuth{}
	prev, prevProbe := acmmEvalTimeout, installationPermissionProbe
	t.Cleanup(func() { acmmEvalTimeout, installationPermissionProbe = prev, prevProbe })
	acmmEvalTimeout = time.Second
	installationPermissionProbe = func(ctx context.Context, _ *ghpkg.AppAuth) (*ghpkg.InstallationInfo, error) {
		select { // a slow GitHub: 3 x 0.5 s is more than one issue may take
		case <-time.After(500 * time.Millisecond):
		case <-ctx.Done():
		}
		return nil, context.DeadlineExceeded
	}
	out := owner(codeScanningMCPCall("write_confirm", `{"confirmation_id":"`+id+`"}`))
	if strings.Contains(out, "deadline exceeded") || !strings.Contains(out, `"issue_number":42`) {
		t.Fatalf("the last issue of the batch was cut off: %s", out)
	}
}

// The permission read may answer differently at the preview and at the confirm.
// The approved text is filed all the same.
func TestACMMBatchSurvivesAFailedPermissionRead(t *testing.T) {
	s, owner, _, _ := acmmMCPFixture(t)
	s.deps.GHAppAuth = &ghpkg.AppAuth{}
	countingInstallationProbe(t, map[string]string{"workflows": "write"}, nil)
	id := confirmationID(t, owner(codeScanningMCPCall("write_preview", `{"operation":"acmm.file_issues","args":{"repo":"myorg/repo1","all_recommended":true,"levels":[2]}}`)))
	countingInstallationProbe(t, nil, context.DeadlineExceeded)
	if out := owner(codeScanningMCPCall("write_confirm", `{"confirmation_id":"`+id+`"}`)); strings.Contains(out, "preview the gap again") || !strings.Contains(out, `"issue_number":42`) {
		t.Fatalf("confirm after a failed permission read = %s", out)
	}
}

// The standalone admin MCP waits at least as long as the hive may work on the
// largest batch there is.
func TestACMMFilingClientWaitsForTheLargestBatch(t *testing.T) {
	if longest := acmmBatchTimeout(len(universalCriteria)); adminmcp.ACMMFilingTimeout <= longest {
		t.Fatalf("the client gives up after %s, the hive works up to %s", adminmcp.ACMMFilingTimeout, longest)
	}
}
