package agent

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux/config"
)

// GHSA-4gvf-ww8h-xwq9: every process the manager runs as an agent user — the
// tmux server a client cold-starts, the tmux clients themselves, the su-exec
// helpers — must hold an environment with the hive's credentials subtracted.
// The dashboard token is owner-equivalent on the API, and the agent owns
// /proc/<pid>/environ of its own uid's processes, so anything less leaves it
// readable where the agent can see it.
func TestScrubAgentEnvRemovesCredentials(t *testing.T) {
	config.AddExtraCredentialEnvVars("CUSTOM_FORGE_PAT")
	environ := append(os.Environ(),
		"DASHBOARD_AUTH_TOKEN=dash_auth_leaked",
		"HIVE_DASHBOARD_TOKEN=hive_dash_leaked",
		"HIVE_TTYD_CREDENTIAL=hive:ttyd_leaked",
		"HIVE_TERMINAL_KEY=terminal_key_leaked",
		"HIVE_CLAUDE_OAUTH_TOKEN=sk-ant-oat01-operator_leaked",
		"HIVE_GITHUB_TOKEN=ghs_full_token_leaked",
		"GITHUB_TOKEN=ghs_inherited_leaked",
		"GITLAB_TOKEN=gitlab_leaked",
		"CUSTOM_FORGE_PAT=custom_forge_leaked",
	)
	scrubbed := scrubAgentEnv(environ)
	for _, kv := range scrubbed {
		k, _, _ := strings.Cut(kv, "=")
		switch k {
		case "DASHBOARD_AUTH_TOKEN", "HIVE_DASHBOARD_TOKEN", "HIVE_TTYD_CREDENTIAL", "HIVE_TERMINAL_KEY",
			"HIVE_CLAUDE_OAUTH_TOKEN", "HIVE_GITHUB_TOKEN", "GITHUB_TOKEN", "GITLAB_TOKEN", "CUSTOM_FORGE_PAT":
			t.Errorf("%s survived the agent-user env scrub", k)
		}
	}
	// Non-credential variables the panes rely on (PATH, locale, CA bundles,
	// GH_HOST on GHE hives) must survive: the scrub subtracts credentials,
	// it is not an allowlist.
	for _, want := range []string{"PATH", "GH_HOST", "SSL_CERT_FILE", "NODE_EXTRA_CA_CERTS"} {
		if _, ok := os.LookupEnv(want); !ok {
			continue
		}
		found := false
		for _, kv := range scrubbed {
			if strings.HasPrefix(kv, want+"=") {
				found = true
			}
		}
		if !found {
			t.Errorf("%s was dropped from the agent-user env; only credentials may be subtracted", want)
		}
	}
}

// The tmux commands the manager builds carry the scrubbed environment, so a
// client that cold-starts a server never hands it the hive's credentials.
func TestTmuxCommandsCarryScrubbedEnv(t *testing.T) {
	t.Setenv("DASHBOARD_AUTH_TOKEN", "dash_auth_leaked")
	t.Setenv("HIVE_DASHBOARD_TOKEN", "hive_dash_leaked")
	m := NewManager(map[string]config.AgentConfig{
		"scrub": {Backend: "claude", Mode: "ISSUES_ONLY"},
	}, discardLogger(), ProjectContext{ACMMLevel: 3})
	m.mu.Lock()
	agent := m.agents["scrub"]
	agent.UID = 0
	agent.tmuxSocket = "scrubcheck"
	agent.tmuxSession = "hive-scrub"
	m.mu.Unlock()

	for name, cmd := range map[string]*exec.Cmd{
		"tmuxCmd":        m.tmuxCmd(agent, "has-session", "-t", "hive-scrub"),
		"tmuxNewSession": m.tmuxNewSessionCmd(agent, t.TempDir()),
	} {
		if cmd.Env == nil {
			t.Fatalf("%s: command inherits the process environment wholesale", name)
		}
		for _, kv := range cmd.Env {
			if strings.HasPrefix(kv, "DASHBOARD_AUTH_TOKEN=") || strings.HasPrefix(kv, "HIVE_DASHBOARD_TOKEN=") {
				t.Fatalf("%s: command env still carries %q", name, kv)
			}
		}
		if !envHas(cmd.Env, "PATH") {
			t.Errorf("%s: command env lost PATH", name)
		}
	}
}

// agentUserCommand wraps every su-exec the manager runs as an agent user.
func TestAgentUserCommandScrubsEnv(t *testing.T) {
	t.Setenv("DASHBOARD_AUTH_TOKEN", "dash_auth_leaked")
	t.Setenv("GITHUB_TOKEN", "ghs_inherited_leaked")
	cmd := agentUserCommand("su-exec", "2001:1000", "mkdir", "-p", "/tmp/x")
	for _, kv := range cmd.Env {
		if strings.HasPrefix(kv, "DASHBOARD_AUTH_TOKEN=") || strings.HasPrefix(kv, "GITHUB_TOKEN=") {
			t.Fatalf("agent-user command env still carries %q", kv)
		}
	}
	if !envHas(cmd.Env, "PATH") {
		t.Fatal("agent-user command env lost PATH")
	}
	ctxCmd := agentUserCommandContext(t.Context(), "su-exec", "2001:1000", "true")
	for _, kv := range ctxCmd.Env {
		if strings.HasPrefix(kv, "DASHBOARD_AUTH_TOKEN=") {
			t.Fatalf("agent-user context command env still carries %q", kv)
		}
	}
}

// Drives a REAL server cold-start through the manager's tmux path with the
// dashboard token planted in the manager's own environment, then reads the
// server's GLOBAL environment back: the token must not be there, because the
// agent user owns both `show-environment -g` and /proc/<server>/environ.
func TestTmuxServerStartsScrubbedOfDashboardToken(t *testing.T) {
	if !tmuxAvailable() {
		t.Skip("tmux not available")
	}
	t.Setenv("DASHBOARD_AUTH_TOKEN", "dash_auth_leaked")
	t.Setenv("HIVE_DASHBOARD_TOKEN", "hive_dash_leaked")
	socket := fmt.Sprintf("hss%d", os.Getpid())
	m := NewManager(map[string]config.AgentConfig{
		"scrub": {Backend: "claude", Mode: "ISSUES_ONLY"},
	}, discardLogger(), ProjectContext{ACMMLevel: 3})
	m.mu.Lock()
	agent := m.agents["scrub"]
	agent.UID = 0
	agent.tmuxSocket = socket
	agent.tmuxSession = "hive-scrub"
	m.mu.Unlock()
	t.Cleanup(func() { _ = exec.Command("tmux", "-L", socket, "kill-server").Run() })

	// A session-creating client through the manager's path cold-starts the
	// server (has-session alone exits without starting one).
	if out, err := m.tmuxCmd(agent, "new-session", "-d", "-s", "hive-scrub", "-c", t.TempDir(), "sleep", "60").CombinedOutput(); err != nil {
		t.Fatalf("cold-starting the server through tmuxCmd: %v: %s", err, out)
	}

	out, err := exec.Command("tmux", "-L", socket, "show-environment", "-g").CombinedOutput()
	if err != nil {
		t.Fatalf("show-environment -g: %v: %s", err, out)
	}
	if strings.Contains(string(out), "dash_auth_leaked") || strings.Contains(string(out), "DASHBOARD_AUTH_TOKEN") || strings.Contains(string(out), "HIVE_DASHBOARD_TOKEN") {
		t.Fatalf("the tmux server's global environment still carries the dashboard token:\n%s", out)
	}
	if !strings.Contains(string(out), "PATH=") {
		t.Fatalf("the tmux server's global environment lost PATH:\n%s", out)
	}
}

func envHas(env []string, key string) bool {
	for _, kv := range env {
		if strings.HasPrefix(kv, key+"=") {
			return true
		}
	}
	return false
}
