package scheduler

import (
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// The branch-freeze NOTICE is prompt text pinned by these tests the same way
// the issue-filter notice is: enforcement lives in the PR relay
// (pkg/github pr_request_freeze.go) and the dispatched task prompt
// (pkg/dashboard contribute_task_prompt.go). What these pin is that a kick
// states the active freeze so an agent meets it BEFORE doing the work, not
// as a refusal afterwards, and that an unfrozen hive's prompts are
// unchanged.

func newSchedulerWithFrozenBranches(repos []string, policies []config.RepoPolicy) *Scheduler {
	cfg := &config.Config{
		Project: config.ProjectConfig{
			Org:          "test-org",
			Repos:        repos,
			RepoPolicies: policies,
		},
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	return New(cfg, logger)
}

func TestFrozenBranchNotice_ListsFrozenLines(t *testing.T) {
	s := newSchedulerWithFrozenBranches([]string{"test-org/common"}, []config.RepoPolicy{
		{Repo: "test-org/common", FrozenBranches: []string{"v5"}},
	})
	notice := s.frozenBranchNotice()
	if !strings.Contains(notice, "BRANCH FREEZE") {
		t.Errorf("notice missing its header:\n%s", notice)
	}
	if !strings.Contains(notice, "test-org/common: branch v5 is feature-frozen") {
		t.Errorf("notice does not name the repo and frozen branch:\n%s", notice)
	}
	for _, label := range []string{"security", "agent/security", "priority/critical-urgent", "v5-freeze-exempt"} {
		if !strings.Contains(notice, label) {
			t.Errorf("notice does not name the exempt label %q:\n%s", label, notice)
		}
	}
	if !strings.Contains(notice, "Do NOT open a feature PR against a frozen branch") {
		t.Errorf("notice does not tell agents where feature work belongs:\n%s", notice)
	}
}

func TestFrozenBranchNotice_EmptyWhenNothingFrozen(t *testing.T) {
	s := newSchedulerWithFrozenBranches([]string{"test-org/common"}, nil)
	if got := s.frozenBranchNotice(); got != "" {
		t.Errorf("notice on an unfrozen hive = %q, want empty", got)
	}
}

func TestScannerMessage_FrozenBranchNoticePresent(t *testing.T) {
	s := newSchedulerWithFrozenBranches([]string{"test-org/common"}, []config.RepoPolicy{
		{Repo: "test-org/common", FrozenBranches: []string{"v5"}},
	})
	msg := s.buildScannerMessage(nil, emptyActionable())
	if !strings.Contains(msg, "BRANCH FREEZE") {
		t.Errorf("scanner kick missing the branch-freeze notice:\n%s", msg)
	}
}

func TestFormatIssueListLeased_FrozenBranchNoticePresent(t *testing.T) {
	s := newSchedulerWithFrozenBranches([]string{"test-org/common"}, []config.RepoPolicy{
		{Repo: "test-org/common", FrozenBranches: []string{"v5"}},
	})
	out, _ := s.formatIssueListLeased("quality", nil, false, nil)
	if !strings.Contains(out, "BRANCH FREEZE") {
		t.Errorf("issue list missing the branch-freeze notice:\n%s", out)
	}
}
