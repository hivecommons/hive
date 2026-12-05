package dashboard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/scheduler"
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

	got := hub.roleKickPrompt("scanner")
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

	got := hub.roleKickPrompt("scanner")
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

// A contributor assigned an agent role gets the policy template too, and that
// text (embedded default or operator override) names in-pod relay commands in
// free text. None may reach the contributor; file names stay intact.
func TestRoleKickPromptPolicyTemplateOmitsInPodCommands(t *testing.T) {
	userSaved := t.TempDir()
	t.Cleanup(scheduler.SetPolicyDirsForTest(userSaved, t.TempDir()))
	const override = "Operator rules.\n" +
		"File findings with `hive-open-issue --repo x/y`, open PRs with hive-open-pr, " +
		"merge with hive-merge, read through `hive-gh api`, credit with issue-coauthor --amend 1.\n" +
		"See bin/hive-open-pr.sh and docs/hive-merge.md. Run hive-step-done.\n"
	if err := os.WriteFile(filepath.Join(userSaved, "scanner-operator.md"), []byte(override), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, tmpl := range []string{"scanner-operator.md", "scanner-full.md"} {
		t.Run(tmpl, func(t *testing.T) {
			hub, s := roleTestHub(t)
			agent := s.deps.Config.Agents["scanner"]
			agent.Mode = "ISSUES_AND_PRS"
			agent.KickTemplate = tmpl
			s.deps.Config.Agents["scanner"] = agent

			if got := s.deps.Scheduler.BuildAgentMessageFromLastActionable("scanner"); !strings.Contains(got, "hive-open-issue") {
				t.Fatalf("in-pod kick names no in-pod command, so this test proves nothing: %q", got)
			}

			got := hub.roleKickPrompt("scanner")
			for _, cmd := range []string{"`hive-open-issue", " hive-open-pr", "hive-merge ", "`hive-gh", "issue-coauthor --amend", "hive-step-done"} {
				if strings.Contains(got, cmd) {
					t.Errorf("contributor role prompt still names in-pod command %q: %q", cmd, got)
				}
			}
			if !strings.Contains(got, scheduler.InPodCommandMarker) || !strings.Contains(got, "a hive pod command that your container does not have") {
				t.Errorf("contributor role prompt does not explain the in-pod command marker: %q", got)
			}
			prompt := wrapRoleTaskPrompt("ASSIGNED", "scanner", got)
			if strings.Contains(prompt, "hive-open-pr ") || strings.Contains(prompt, "`hive-open-pr`") {
				t.Errorf("role task prompt still names hive-open-pr: %q", prompt)
			}
			if tmpl == "scanner-operator.md" {
				for _, want := range []string{"Operator rules.", "bin/hive-open-pr.sh", "docs/hive-merge.md", "`" + scheduler.InPodCommandMarker + " --repo x/y`"} {
					if !strings.Contains(got, want) {
						t.Errorf("contributor role prompt is missing %q: %q", want, got)
					}
				}
			}
		})
	}
}
