package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// #21648, #21649: an agent named launch would be added to hive-launch, the
// group that gates the setuid-root su-exec helper, at the next boot.
func TestValidateRejectsReservedAgentNames(t *testing.T) {
	for _, name := range []string{"launch", "transcribe"} {
		cfg := &Config{Project: ProjectConfig{Org: "acme", Repos: []string{"widgets"}}, GitHub: GitHubConfig{Token: "ghp_test"}, AgentRuntimeConfig: AgentRuntimeConfig{Agents: map[string]AgentConfig{name: {Enabled: true, Backend: "claude"}}}}
		err := cfg.Validate()
		if err == nil || !strings.Contains(err.Error(), "reserved") {
			t.Fatalf("Validate() with agent %q = %v, want a reserved-name error", name, err)
		}
	}
}

func TestValidateAgentNameNotReservedAllowsOrdinaryNames(t *testing.T) {
	for _, name := range []string{"scanner", "launcher", "launch-2", "relaunch", "transcriber"} {
		if err := ValidateAgentNameNotReserved(name); err != nil {
			t.Fatalf("ValidateAgentNameNotReserved(%q) = %v, want nil", name, err)
		}
	}
}

// An existing hive with a reserved agent must still load after an upgrade.
func TestLoadDropsReservedAgentNames(t *testing.T) {
	dir := t.TempDir()
	agentsDir := filepath.Join(dir, "agents")
	if err := os.MkdirAll(agentsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentsDir, "transcribe.yaml"), []byte("backend: claude\nenabled: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, others := range map[string]string{"with others": "  scanner: {backend: claude, enabled: true}\n", "only reserved": ""} {
		path := filepath.Join(dir, "hive.yaml")
		data := "project: {org: acme, repos: [widgets]}\ngithub: {token: ghp_test}\ndata: {agents_dir: " + agentsDir + "}\nagents:\n  launch: {backend: claude, enabled: true}\n" + others
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadWithOverrides(path, "-")
		if err != nil {
			t.Fatalf("%s: LoadWithOverrides() = %v", name, err)
		}
		for _, reserved := range []string{"launch", "transcribe"} {
			if _, ok := cfg.Agents[reserved]; ok {
				t.Fatalf("%s: agent %q was not dropped", name, reserved)
			}
		}
	}
}

func TestWritePathsRejectReservedAgentNames(t *testing.T) {
	if err := SaveAgentFile(t.TempDir(), "launch", AgentConfig{Backend: "claude"}); err == nil {
		t.Fatal("SaveAgentFile(launch) = nil, want error")
	}
	cfg := &Config{Project: ProjectConfig{Org: "acme"}, AgentRuntimeConfig: AgentRuntimeConfig{Agents: map[string]AgentConfig{"launch": {Backend: "claude"}}}}
	if err := cfg.validateSaveGuard(); err == nil {
		t.Fatal("validateSaveGuard() = nil, want error")
	}
}
