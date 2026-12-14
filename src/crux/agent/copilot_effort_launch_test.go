package agent

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux/config"
)

// TestCopilotLaunchCmd_ReasoningEffort pins hivecommons/hive#23087 on both
// launch paths: a concrete Copilot model carries --reasoning-effort when an
// effort is configured, Copilot Fusion (Auto) and an unset effort carry none,
// and the GitHub-MCP write-deny contract is unchanged.
func TestCopilotLaunchCmd_ReasoningEffort(t *testing.T) {
	tools := &config.ToolsConfig{}
	builders := map[string]func(model, effort string) string{
		"default": func(model, effort string) string {
			return backendLaunchCmd("copilot", model, "copilot", false, effort)
		},
		"tools": func(model, effort string) string {
			return toolRulesToLaunchCmd("copilot", model, "copilot", tools, false, effort)
		},
	}
	for name, build := range builders {
		got := build("claude-sonnet-5.5", "high")
		if !strings.Contains(got, "--model claude-sonnet-5.5") || !strings.Contains(got, " --reasoning-effort high") {
			t.Errorf("%s: concrete model with effort = %q, want --reasoning-effort high", name, got)
		}
		if name == "default" && !strings.Contains(got, copilotGitHubWriteDenyFlags) {
			t.Errorf("%s: write-deny flags lost: %q", name, got)
		}
		for _, c := range []struct{ model, effort string }{
			{"claude-sonnet-5.5", ""},
			{"auto", "high"},
			{"claude-sonnet-5.5", "turbo"},
		} {
			if got := build(c.model, c.effort); strings.Contains(got, "--reasoning-effort") {
				t.Errorf("%s: model %q effort %q must not carry --reasoning-effort: %q", name, c.model, c.effort, got)
			}
		}
	}
}
