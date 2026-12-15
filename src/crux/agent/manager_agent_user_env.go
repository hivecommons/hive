package agent

import (
	"context"
	"os"
	"os/exec"
	"strings"
)

// scrubAgentEnv returns environ with every credential the hive process holds
// subtracted: the inherited credential list (which includes the dashboard's
// owner-equivalent shared token, the terminal/invite/heartbeat signing keys
// and the operator's Claude token) plus the GitHub token spellings.
//
// Why subtraction and not an allowlist: processes run as an agent user fall
// into two classes with different needs. The tmux SERVER is the environment
// every pane inherits as its global baseline, and panes legitimately rely on
// non-credential hive variables (PATH, locale, CA bundles, GH_HOST on GHE
// hives); an allowlist here would silently drop them. The su-exec helpers
// need even less, but subtracting the credentials is the one change that is
// safe for both. Sanctioned per-agent credentials are NOT delivered through
// this path at all: they are set as tmux SESSION environment entries by
// applySessionEnv after the server has started.
//
// GHSA-4gvf-ww8h-xwq9: the agent user owns /proc/<pid>/environ of every
// process of its own uid, so any command the manager runs as an agent user —
// above all the tmux server a client cold-starts, which then persists for
// the container's lifetime — must never be handed the hive's credentials.
func scrubAgentEnv(environ []string) []string {
	forbidden := make(map[string]bool, len(inheritedCredentialEnvVars)+len(githubTokenEnvVars)+4)
	for _, k := range credentialEnvVars() {
		forbidden[k] = true
	}
	for _, k := range githubTokenEnvVars {
		forbidden[k] = true
	}
	out := make([]string, 0, len(environ))
	for _, kv := range environ {
		k, _, ok := strings.Cut(kv, "=")
		if ok && forbidden[k] {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// agentUserEnv is the hive process environment with the credentials scrubbed
// (see scrubAgentEnv): the environment every process executed as an agent
// user starts from.
func agentUserEnv() []string {
	return scrubAgentEnv(os.Environ())
}

// agentUserCommand builds a command that runs as an agent user with the
// scrubbed hive environment, so its /proc/<pid>/environ never holds a
// credential the agent could read (GHSA-4gvf-ww8h-xwq9).
func agentUserCommand(name string, args ...string) *exec.Cmd {
	cmd := exec.Command(name, args...)
	cmd.Env = agentUserEnv()
	return cmd
}

// agentUserCommandContext is agentUserCommand bound to ctx.
func agentUserCommandContext(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = agentUserEnv()
	return cmd
}
