package config

import (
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
