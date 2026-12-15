package agent

import (
	"fmt"
	"strings"
)

// The sandbox kick's agent-CLI command builders: the shell command line that
// runs the backend CLI, its per-backend flags, and the review-kick lockdown
// that keeps agent-config discovery out of an untrusted PR-head checkout
// (GHSA-5vwv-36q6-63ww). Split from sandbox_executor.go when that file
// crossed the crux file-size ratchet.

func sandboxCommand(cfg configSnapshot, promptRel string, untrustedCheckout bool) ([]string, error) {
	cmd, err := sandboxCLICommand(cfg, false, untrustedCheckout)
	if err != nil {
		return nil, err
	}
	return []string{"sh", "-lc", cmd + " < " + shellQuote(promptRel)}, nil
}

// claudeUntrustedCheckoutFlags lock a claude CLI running inside an untrusted
// checkout (a review kick's PR head, GHSA-5vwv-36q6-63ww) out of repo-local
// agent configuration: --setting-sources user pins settings discovery to the
// user scope (the agent's hive-managed config dir), never the checkout's
// .claude/settings.json hooks or .claude/settings.local.json, and
// --strict-mcp-config refuses the checkout's .mcp.json servers (only an
// explicit --mcp-config is honoured, and the sandbox passes none).
const claudeUntrustedCheckoutFlags = " --setting-sources user --strict-mcp-config"

// codexNoProjectDocConfig disables AGENTS.md discovery for a codex CLI running
// inside an untrusted checkout: codex reads the repository's AGENTS.md into
// its instructions, and on a review kick that file is PR-authored content
// (GHSA-5vwv-36q6-63ww). project_doc_max_bytes=0 makes codex load none.
const codexNoProjectDocConfig = "project_doc_max_bytes=0"

// sandboxCLICommand is the shell command line that runs the agent CLI, before
// its stdin redirect. stream asks a claude CLI for stream-json output, which
// the Job runtime tees to the agent log while it runs (#22527).
// untrustedCheckout is true for review kicks, whose working directory is the
// PR head: the launch must then keep the CLI from discovering agent
// configuration (settings, hooks, MCP servers, instruction files) inside the
// reviewed checkout (GHSA-5vwv-36q6-63ww).
//
// cfg.ReasoningEffort is honoured for every sandbox kick, not only for
// HeadlessPromptCommandWithEffort callers (the Spektacular hub executor and
// meetings launches): a sandbox kick whose agent configures an effort now
// passes it exactly as a tmux launch does (#23861). Efforts the
// backend/model does not accept are dropped by the per-backend helpers
// below, never passed through to break the launch.
func sandboxCLICommand(cfg configSnapshot, stream, untrustedCheckout bool) (string, error) {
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
		if untrustedCheckout {
			cmd += " -c " + codexNoProjectDocConfig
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
			if untrustedCheckout {
				cmd += claudeUntrustedCheckoutFlags
			}
			if stream {
				cmd += sandboxClaudeStreamFlags
			}
		}
	}
	return cmd, nil
}
