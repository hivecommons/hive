package dashboard

import (
	"context"
	"strings"
	"testing"
	"time"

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

func TestACMMAgentsPushWorkflowsProbe(t *testing.T) {
	s := &Server{deps: &Dependencies{GHAppAuth: &ghpkg.AppAuth{}}}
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
		if got := s.agentsPushWorkflows(context.Background()); got != tc.want {
			t.Errorf("perms %v err %v: got %v want %v", tc.perms, tc.err, got, tc.want)
		}
	}
	if (&Server{}).agentsPushWorkflows(context.Background()) {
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
