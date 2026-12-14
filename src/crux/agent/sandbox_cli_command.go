package agent

import (
	"fmt"
	"strings"
)

func sandboxCommand(cfg configSnapshot, promptRel string) ([]string, error) {
	cmd, err := sandboxCLICommand(cfg, false)
	if err != nil {
		return nil, err
	}
	return []string{"sh", "-lc", cmd + " < " + shellQuote(promptRel)}, nil
}

// sandboxCLICommand is the shell command line that runs the agent CLI, before
// its stdin redirect. stream asks a claude CLI for stream-json output, which
// the Job runtime tees to the agent log while it runs (#22527).
//
// cfg.ReasoningEffort is honoured for every sandbox kick, not only for
// HeadlessPromptCommandWithEffort callers (the Spektacular hub executor and
// meetings launches): a sandbox kick whose agent configures an effort now
// passes it exactly as a tmux launch does (#23861). Efforts the
// backend/model does not accept are dropped by the per-backend helpers
// below, never passed through to break the launch.
func sandboxCLICommand(cfg configSnapshot, stream bool) (string, error) {
	if cfg.Backend == "cline" {
		return "", fmt.Errorf("Cline requires scoped provider-file staging or Job Secret references through the canonical sandbox kick path; direct command overrides are unsupported")
	}
	if strings.TrimSpace(cfg.LaunchCmd) != "" {
		return cfg.LaunchCmd, nil
	}
	backend := cfg.Backend
	if backend == "" {
		backend = "claude"
	}
	binary, err := sandboxBackendBinary(backend)
	if err != nil {
		return "", err
	}
	var cmd string
	switch backend {
	case "goose":
		cmd = binary + " run -s"
		if cfg.Model != "" {
			cmd += " --model " + shellQuote(cfg.Model)
		}
	case "copilot":
		cmd = binary + " --no-auto-update --allow-all"
		if cfg.Model != "" {
			// Canonicalize separator drift (claude-fable.5 -> claude-fable-5)
			// so a stored bad id never reaches --model (#4262).
			cmd += " --model " + shellQuote(CopilotLaunchModel(cfg.Model))
		}
		cmd += copilotEffortFlag(cfg.Model, cfg.ReasoningEffort)
		// Same denylist the tmux launch path applies (#10054): this launch
		// pre-approves every tool, so the GitHub MCP write denies must come
		// with it — an unattended CLI must author through the App-gated gh
		// wrapper, never as the logged-in user via the MCP.
		cmd += copilotGitHubWriteDenyFlags
	case codexBackend:
		// The interactive codex TUI refuses a non-terminal stdin; `exec` is
		// its non-interactive mode and reads the prompt from stdin.
		cmd = codexUnattendedLaunchCmd(binary + " exec")
		if cfg.Model != "" {
			cmd += " --model " + shellQuote(cfg.Model)
		}
		cmd += codexEffortFlag(cfg.ReasoningEffort)
	case "agy":
		cmd = binary
		if cfg.Model != "" {
			cmd += " --model " + shellQuote(cfg.Model)
			if e := agyLaunchEffort(cfg.Model, cfg.ReasoningEffort); cfg.ReasoningEffort != "" && e != "" {
				cmd += " --effort " + e
			}
		}
	case "omp":
		cmd = binary
		if cfg.Model != "" {
			cmd += " --model " + shellQuote(cfg.Model)
		}
		if cfg.ReasoningEffort != "" && ompThinkingLevels[cfg.ReasoningEffort] {
			cmd += " --thinking " + shellQuote(cfg.ReasoningEffort)
		}
	default:
		cmd = binary
		if cfg.Model != "" {
			cmd += " --model " + shellQuote(cfg.Model)
		}
		if backend == "claude" {
			cmd += claudeEffortFlag(cfg.ReasoningEffort)
		}
		if backend == "claude" || IsInferenceBackend(backend) {
			// The same denies backendLaunchCmd applies: permissions are
			// skipped wholesale here, so the GitHub MCP write tools and the
			// host-state commands stay denied (#10054). Denials still apply
			// under --dangerously-skip-permissions.
			cmd += " --dangerously-skip-permissions --settings " + shellQuote(claudeAttributionSettingsJSON) + claudeGitHubWriteDenyFlags + claudeHostStateDenyFlags()
			if stream {
				cmd += sandboxClaudeStreamFlags
			}
		}
	}
	return cmd, nil
}
