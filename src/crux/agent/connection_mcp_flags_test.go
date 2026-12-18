package agent

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux/config"
)

func TestConnectionMCPFlags_ClaudeMCPConfig(t *testing.T) {
	tests := []struct {
		name  string
		conns []config.ConnectionConfig
		want  string // JSON of the --mcp-config value; "" = no flag
	}{
		{
			name:  "http",
			conns: []config.ConnectionConfig{{Name: "docs", Type: "mcp", URI: "https://mcp.example.com/mcp"}},
			want:  `{"mcpServers":{"docs":{"type":"http","url":"https://mcp.example.com/mcp"}}}`,
		},
		{
			name: "http with env bearer token",
			conns: []config.ConnectionConfig{{Name: "tasks", Type: "mcp", URI: "http://tasks:8080/mcp",
				Auth: &config.ConnectionAuth{Type: "env", EnvVar: "TASKS_TOKEN"}}},
			want: `{"mcpServers":{"tasks":{"headers":{"Authorization":"Bearer ${TASKS_TOKEN}"},"type":"http","url":"http://tasks:8080/mcp"}}}`,
		},
		{
			name: "invalid env var name drops the header",
			conns: []config.ConnectionConfig{{Name: "tasks", Type: "mcp", URI: "https://t/mcp",
				Auth: &config.ConnectionAuth{Type: "env", EnvVar: "BAD}NAME"}}},
			want: `{"mcpServers":{"tasks":{"type":"http","url":"https://t/mcp"}}}`,
		},
		{
			name:  "stdio with args",
			conns: []config.ConnectionConfig{{Name: "github-mcp", Type: "mcp", URI: "stdio:///usr/local/bin/mcp-github --read-only stdio"}},
			want:  `{"mcpServers":{"github-mcp":{"args":["--read-only","stdio"],"command":"/usr/local/bin/mcp-github","type":"stdio"}}}`,
		},
		{
			name:  "stdio without args",
			conns: []config.ConnectionConfig{{Name: "gh", Type: "mcp", URI: "stdio:///usr/local/bin/mcp-github"}},
			want:  `{"mcpServers":{"gh":{"command":"/usr/local/bin/mcp-github","type":"stdio"}}}`,
		},
		{
			name: "several servers in one flag, non-mcp and unknown schemes skipped",
			conns: []config.ConnectionConfig{
				{Name: "a", Type: "mcp", URI: "https://a/mcp"},
				{Name: "api", Type: "api", URI: "https://api"},
				{Name: "ws", Type: "mcp", URI: "ws://w"},
				{Name: "empty", Type: "mcp", URI: "stdio://"},
				{Name: "b", Type: "mcp", URI: "stdio:///bin/b"},
			},
			want: `{"mcpServers":{"a":{"type":"http","url":"https://a/mcp"},"b":{"command":"/bin/b","type":"stdio"}}}`,
		},
		{
			name:  "nothing loadable",
			conns: []config.ConnectionConfig{{Name: "k", Type: "knowledge"}, {Name: "ws", Type: "mcp", URI: "ws://w"}},
			want:  "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			flags := connectionMCPFlags(tt.conns, "claude")
			if tt.want == "" {
				if flags != "" {
					t.Fatalf("flags = %q, want none", flags)
				}
				return
			}
			if want := " --mcp-config " + shellQuote(tt.want); flags != want {
				t.Fatalf("flags = %q\nwant    %q", flags, want)
			}
		})
	}
}

func TestConnectionMCPFlags_OtherBackendsEmit(t *testing.T) {
	conns := []config.ConnectionConfig{{Name: "a", Type: "mcp", URI: "https://a/mcp"}}
	for _, backend := range []string{"copilot", "codex", "gemini", "opencode", ""} {
		if flags := connectionMCPFlags(conns, backend); flags != "" {
			t.Errorf("%s: flags = %q, want none", backend, flags)
		}
	}
}

// The value is a shell string: a single quote in a URI must survive the
// shell intact, and ${VAR} must reach the CLI unexpanded.
func TestConnectionMCPFlags_ShellRoundTrip(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}
	conns := []config.ConnectionConfig{{Name: "q", Type: "mcp", URI: "https://h/it's?a=1&b=$HOME",
		Auth: &config.ConnectionAuth{Type: "env", EnvVar: "TOK"}}}
	flags := connectionMCPFlags(conns, "claude")
	out, err := exec.Command("sh", "-c", `TOK=leaked; printf '%s\n' `+strings.TrimPrefix(flags, " --mcp-config ")).Output()
	if err != nil {
		t.Fatalf("sh: %v", err)
	}
	var cfg struct {
		MCPServers map[string]struct {
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(out, &cfg); err != nil {
		t.Fatalf("parse %q: %v", out, err)
	}
	got := cfg.MCPServers["q"]
	if got.URL != conns[0].URI {
		t.Errorf("url = %q, want %q", got.URL, conns[0].URI)
	}
	if got.Headers["Authorization"] != "Bearer ${TOK}" {
		t.Errorf("Authorization = %q, want literal ${TOK}", got.Headers["Authorization"])
	}
}

// The bearer token behind an mcp connection's ${VAR} header reaches the pane
// as a Secret pair (tmux set-environment), never on the command line.
func TestAgentEnvPairs_MCPAuthEnvIsSecret(t *testing.T) {
	t.Setenv("TASKS_TOKEN", "tok-sentinel")
	m := NewManager(map[string]config.AgentConfig{
		"scanner": {
			Backend: "claude",
			Connections: []config.ConnectionConfig{{Name: "tasks", Type: "mcp", URI: "https://t/mcp",
				Auth: &config.ConnectionAuth{Type: "env", EnvVar: "TASKS_TOKEN"}}},
		},
	}, discardLogger(), ProjectContext{})
	m.mu.RLock()
	agent := m.agents["scanner"]
	m.mu.RUnlock()

	found := false
	for _, p := range m.agentEnvPairs(agent) {
		if p.Key == "TASKS_TOKEN" {
			found = true
			if !p.Secret || p.Value != "tok-sentinel" {
				t.Fatalf("TASKS_TOKEN pair = %+v, want secret with token value", p)
			}
		}
	}
	if !found {
		t.Fatal("TASKS_TOKEN not exported")
	}
	if prefix := m.buildEnvPrefix(agent); strings.Contains(prefix, "tok-sentinel") {
		t.Fatalf("env prefix carries the token: %q", prefix)
	}
	if flags := connectionMCPFlags(agent.Config.Connections, "claude"); strings.Contains(flags, "tok-sentinel") {
		t.Fatalf("launch flags carry the token: %q", flags)
	}
}
