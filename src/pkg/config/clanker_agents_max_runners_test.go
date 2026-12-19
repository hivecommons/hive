package config

import (
	"strings"
	"testing"
)

// TestClankerAgentGrantMaxRunnersDefaultsToZero: an existing grant, written
// before max_runners existed, has no cap.
func TestClankerAgentGrantMaxRunnersDefaultsToZero(t *testing.T) {
	h := HubConfig{
		ClankerAgentRoles:  []string{"scanner"},
		ClankerAgentGrants: []ClankerAgentGrant{{Login: "alice", Role: "scanner"}},
	}
	if got := h.ClankerAgentGrantMaxRunners("alice", "scanner"); got != 0 {
		t.Fatalf("uncapped grant reports max_runners %d, want 0", got)
	}
	if got := h.ClankerAgentGrantMaxRunners("bob", "scanner"); got != 0 {
		t.Fatalf("a login with no grant reports max_runners %d, want 0", got)
	}
}

// TestClankerAgentGrantMaxRunnersIsPerLoginAndRole: the cap belongs to one
// (login, role) grant, so it never leaks to another login or role.
func TestClankerAgentGrantMaxRunnersIsPerLoginAndRole(t *testing.T) {
	h := HubConfig{
		ClankerAgentRoles: []string{"scanner", "reviewer"},
		ClankerAgentGrants: []ClankerAgentGrant{
			{Login: "Alice", Role: "Scanner", MaxRunners: 2},
			{Login: "alice", Role: "reviewer"},
			{Login: "bob", Role: "scanner", MaxRunners: 5},
		},
	}
	for _, tc := range []struct {
		login, role string
		want        int
	}{
		{"alice", "scanner", 2}, // case-insensitive
		{"ALICE", "scanner", 2},
		{"alice", "reviewer", 0}, // same login, different role
		{"bob", "scanner", 5},
		{"bob", "reviewer", 0},
	} {
		if got := h.ClankerAgentGrantMaxRunners(tc.login, tc.role); got != tc.want {
			t.Fatalf("MaxRunners(%q,%q) = %d, want %d", tc.login, tc.role, got, tc.want)
		}
	}
}

// TestClankerAgentMaxRunnersNegativeRefused: 0 is the documented "no cap", so
// only a negative is invalid, and it is refused on the operator write path.
func TestClankerAgentMaxRunnersNegativeRefused(t *testing.T) {
	c := &Config{AgentRuntimeConfig: AgentRuntimeConfig{Agents: map[string]AgentConfig{"scanner": {Enabled: true}}}}
	roles := []string{"scanner"}
	err := c.ValidateClankerAgentSettings(roles, []ClankerAgentGrant{{Login: "alice", Role: "scanner", MaxRunners: -1}})
	if err == nil {
		t.Fatal("a negative max_runners was accepted")
	}
	if !strings.Contains(err.Error(), "max_runners") {
		t.Fatalf("error %q does not name max_runners", err)
	}
	if err := c.ValidateClankerAgentSettings(roles, []ClankerAgentGrant{{Login: "alice", Role: "scanner"}}); err != nil {
		t.Fatalf("max_runners 0 (no cap) was refused: %v", err)
	}
	if err := c.ValidateClankerAgentSettings(roles, []ClankerAgentGrant{{Login: "alice", Role: "scanner", MaxRunners: 3}}); err != nil {
		t.Fatalf("a positive max_runners was refused: %v", err)
	}
}
