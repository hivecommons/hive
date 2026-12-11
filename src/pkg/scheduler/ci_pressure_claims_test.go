package scheduler

import (
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

func newCIPressureScheduler(mode string) *Scheduler {
	cfg := &config.Config{
		Project: config.ProjectConfig{Org: "test-org", Repos: []string{"test-org/busy", "test-org/calm"}},
	}
	cfg.Agents = map[string]config.AgentConfig{
		"worker":  {Mode: "ISSUES_AND_PRS"},
		"scanner": {Mode: "ISSUES_ONLY"},
	}
	cfg.Governor.CIPressureSetting = config.CIPressureConfig{Mode: mode}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	return New(cfg, logger)
}

func publishCIPressure(t *testing.T) {
	t.Helper()
	github.SetCIPressure(map[string]github.CIPressureStatus{
		"busy": {Level: github.CIPressureLevelBusy, Queued: 12, QueuedJobs: 258, RunningJobs: 61},
		"calm": {Level: github.CIPressureLevelNormal},
	})
	t.Cleanup(func() { github.SetCIPressure(nil) })
}

func ciPressureIssues() []github.Issue {
	return []github.Issue{{Repo: "busy", Number: 1}, {Repo: "calm", Number: 2}, {Repo: "busy", Number: 3}}
}

func TestDeferIssuesForCIPressure_Enforce(t *testing.T) {
	publishCIPressure(t)
	s := newCIPressureScheduler(config.CIPressureModeEnforce)
	got := s.deferIssuesForCIPressure("worker", "worker", ciPressureIssues())
	if len(got) != 1 || got[0].Repo != "calm" {
		t.Fatalf("enforce must keep only the calm repo's issue, got %+v", got)
	}
	// A kick that cannot open PRs (the scanner's filing kick) is unchanged.
	if got := s.deferIssuesForCIPressure("scanner", "scanner", ciPressureIssues()); len(got) != 3 {
		t.Fatalf("a filing kick must keep every issue, got %d", len(got))
	}
	notice := s.ciPressureClaimNotice("worker")
	for _, want := range []string{"CI PRESSURE", "busy (busy, 12 queued runs, org-wide 258 queued / 61 running jobs)", "Do NOT claim new issues", "Keep working your open PRs"} {
		if !strings.Contains(notice, want) {
			t.Errorf("notice lacks %q:\n%s", want, notice)
		}
	}
	if strings.Contains(notice, "calm") {
		t.Errorf("notice names a normal repo:\n%s", notice)
	}
	if s.ciPressureClaimNotice("scanner") != "" {
		t.Error("a filing kick must carry no CI pressure notice")
	}
}

func TestDeferIssuesForCIPressure_ObserveAndOffChangeNothing(t *testing.T) {
	publishCIPressure(t)
	for _, mode := range []string{config.CIPressureModeObserve, config.CIPressureModeOff} {
		s := newCIPressureScheduler(mode)
		if got := s.deferIssuesForCIPressure("worker", "worker", ciPressureIssues()); len(got) != 3 {
			t.Errorf("mode %s: issues changed, got %d", mode, len(got))
		}
		if n := s.ciPressureClaimNotice("worker"); n != "" {
			t.Errorf("mode %s: notice rendered:\n%s", mode, n)
		}
	}
}

// The rendered issue list of an implementing kick carries the notice in
// enforce, and is unchanged in observe.
func TestFormatIssueList_CIPressureNotice(t *testing.T) {
	publishCIPressure(t)
	issues := []github.Issue{{Repo: "calm", Number: 2, Title: "calm work"}}
	enforced, _ := newCIPressureScheduler(config.CIPressureModeEnforce).formatIssueListForAgent("worker", issues, false)
	observed, _ := newCIPressureScheduler(config.CIPressureModeObserve).formatIssueListForAgent("worker", issues, false)
	if !strings.Contains(enforced, "CI PRESSURE") {
		t.Errorf("enforce list lacks the notice:\n%s", enforced)
	}
	if strings.Contains(observed, "CI PRESSURE") {
		t.Errorf("observe list carries the notice:\n%s", observed)
	}
}
