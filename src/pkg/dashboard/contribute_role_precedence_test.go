package dashboard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#21713: contributor containers have no hive-open-pr, so the
// AGENTS.md block in a role-delegated task must not name it. The in-pod kick
// keeps the original wording.
func TestRoleKickPromptPrecedenceOmitsInPodPRTool(t *testing.T) {
	hub, s := roleTestHub(t)
	checkouts := t.TempDir()
	root := filepath.Join(checkouts, "repo1")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte("Run make verify.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s.deps.Config.Project.PrimaryRepo = "repo1"
	s.deps.Config.Project.CheckoutsDir = checkouts
	agent := s.deps.Config.Agents["scanner"]
	agent.KickTemplate = "scanner.md"
	s.deps.Config.Agents["scanner"] = agent

	const inPod = "never bypass a write gate or the `hive-open-pr` path"
	if got := s.deps.Scheduler.BuildAgentMessageFromLastActionable("scanner"); !strings.Contains(got, inPod) {
		t.Fatalf("in-pod kick lost its precedence wording: %q", got)
	}

	got := hub.roleKickPrompt("scanner", ghpkg.Issue{})
	if strings.Contains(got, "hive-open-pr") {
		t.Errorf("contributor role prompt still names hive-open-pr: %q", got)
	}
	if strings.Contains(got, inPod) {
		t.Errorf("contributor role prompt names the in-pod PR tool: %q", got)
	}
	for _, want := range []string{
		"never merge your own PR",
		"never bypass a write gate or the PR-opening path this assignment specifies",
		"never act as another agent",
		"Run make verify.",
		"Your mode cannot push or open PRs",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("contributor role prompt is missing %q: %q", want, got)
		}
	}
}

// The ${GH_AUTH} block of a role kick must not send a contributor to the in-pod
// PR tool either, while keeping the rules that apply to any PR.
func TestRoleKickPromptGHAuthOmitsInPodPRTool(t *testing.T) {
	hub, s := roleTestHub(t)
	agent := s.deps.Config.Agents["scanner"]
	agent.Mode = "ISSUES_AND_PRS"
	agent.KickTemplate = "scanner.md"
	s.deps.Config.Agents["scanner"] = agent

	if got := s.deps.Scheduler.BuildAgentMessageFromLastActionable("scanner"); !strings.Contains(got, "use `hive-open-pr`") {
		t.Fatalf("in-pod kick has no PR-opening bullet, so this test proves nothing: %q", got)
	}

	got := hub.roleKickPrompt("scanner", ghpkg.Issue{})
	if strings.Contains(got, "hive-open-pr") {
		t.Errorf("contributor role prompt still names hive-open-pr: %q", got)
	}
	for _, want := range []string{
		"use the PR-opening path this assignment specifies",
		"PR title rule",
		"Cite the issue correctly",
		"- Session notes:",
		"- gh CLI:",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("contributor role prompt is missing %q: %q", want, got)
		}
	}
}
