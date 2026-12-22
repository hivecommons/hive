package config

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// clankerAgentsConfig decodes agents through the real YAML path so the
// explicit-key markers (which decide "enabled" by default) are set the way a
// loaded config sets them.
func clankerAgentsConfig(t *testing.T) *Config {
	t.Helper()
	var cfg Config
	if err := yaml.Unmarshal([]byte(`
agents:
  scanner:
    role: scanner
    enabled: true
  quality-lab:
    role: quality
  helper:
    enabled: true
  off-agent:
    enabled: false
  supervisor:
    role: supervisor
    enabled: true
`), &cfg); err != nil {
		t.Fatalf("decode agents: %v", err)
	}
	return &cfg
}

// A role is configured when AgentConfig.Role names it, with the agent's key as
// the fallback, and an agent that never wrote `enabled` counts as enabled.
func TestClankerAgentRoleCandidates(t *testing.T) {
	cfg := clankerAgentsConfig(t)
	got := cfg.ClankerAgentRoleCandidates()
	// quality-lab is offered under its own name as well as its Role: the name
	// is what a Clanker puts in its role claim.
	want := []string{"helper", "quality", "quality-lab", "scanner"}
	if len(got) != len(want) {
		t.Fatalf("candidates = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("candidates = %v, want %v", got, want)
		}
	}
	for _, role := range got {
		if role == ClankerRoleSupervisor {
			t.Fatalf("candidates includes supervisor: %v", got)
		}
		if role == "off-agent" {
			t.Fatalf("candidates includes an explicitly disabled agent: %v", got)
		}
	}
}

// A role the hive calls configured is grantable even when the agent's key
// differs from its Role, and a role no agent runs is refused by name.
func TestValidateClankerAgentSettingsResolvesByRole(t *testing.T) {
	cfg := clankerAgentsConfig(t)
	if err := cfg.ValidateClankerAgentSettings([]string{"quality"}, nil); err != nil {
		t.Fatalf("quality should be a configured role: %v", err)
	}
	err := cfg.ValidateClankerAgentSettings([]string{"ghost"}, nil)
	if err == nil || !strings.Contains(err.Error(), "ghost") {
		t.Fatalf("unknown role: err = %v, want one naming ghost", err)
	}
}

// The write path and config load share one rule set: supervisor, empty and
// mixed-case roles, and grants for unpermitted roles are all refused with the
// offending value named.
func TestValidateClankerAgentSettingsRefusals(t *testing.T) {
	cfg := clankerAgentsConfig(t)
	cases := []struct {
		name   string
		roles  []string
		grants []ClankerAgentGrant
		want   string
	}{
		{"supervisor role", []string{"supervisor"}, nil, "supervisor"},
		{"mixed case role", []string{"Scanner"}, nil, "Scanner"},
		{"empty role", []string{""}, nil, "empty role"},
		{"grant without login", []string{"scanner"}, []ClankerAgentGrant{{Role: "scanner"}}, "login"},
		{"grant without role", []string{"scanner"}, []ClankerAgentGrant{{Login: "alice"}}, "role"},
		{
			"grant for unpermitted role",
			[]string{"scanner"},
			[]ClankerAgentGrant{{Login: "alice", Role: "quality"}},
			"quality",
		},
		{
			"grant for supervisor",
			[]string{"scanner"},
			[]ClankerAgentGrant{{Login: "alice", Role: "supervisor"}},
			"supervisor",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := cfg.ValidateClankerAgentSettings(tc.roles, tc.grants)
			if err == nil {
				t.Fatalf("want an error naming %q, got nil", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to name %q", err, tc.want)
			}
		})
	}
	if err := cfg.ValidateClankerAgentSettings([]string{"scanner"}, []ClankerAgentGrant{{Login: "alice", Role: "scanner"}}); err != nil {
		t.Fatalf("a permitted grant should validate: %v", err)
	}
}
