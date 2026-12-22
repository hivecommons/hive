package config

import (
	"slices"
	"strings"
	"testing"
)

func TestClankerAgentAllowedDefaultsToDeny(t *testing.T) {
	var h HubConfig
	for _, role := range []string{"scanner", "quality", "outreach", "reviewer", "architect"} {
		if ok, reason := h.ClankerAgentAllowed("alice", role); ok {
			t.Fatalf("empty config admitted %q for alice: %s", role, reason)
		}
	}
	// A role being delegatable to contributor relays is a different path and
	// must not make it runnable by a Clanker.
	if !h.IsContributeRoleDelegatable("scanner") {
		t.Fatal("precondition: scanner should be delegatable to contributor relays by default")
	}
	if ok, _ := h.ClankerAgentAllowed("alice", "scanner"); ok {
		t.Fatal("scanner is delegatable but must not be runnable by a Clanker without an explicit grant")
	}
}

func TestClankerAgentAllowedPerRoleAndPerIdentity(t *testing.T) {
	h := HubConfig{
		ClankerAgentRoles:  []string{"scanner"},
		ClankerAgentGrants: []ClankerAgentGrant{{Login: "Alice", Role: "scanner"}},
	}
	if ok, reason := h.ClankerAgentAllowed("alice", "scanner"); !ok {
		t.Fatalf("granted scanner refused: %s", reason)
	}
	if ok, _ := h.ClankerAgentAllowed("alice", "reviewer"); ok {
		t.Fatal("a scanner grant must not admit reviewer")
	}
	if ok, _ := h.ClankerAgentAllowed("bob", "scanner"); ok {
		t.Fatal("one identity's grant must not admit another identity")
	}
}

func TestClankerAgentAllowedTwoRolesStillRefusesOthers(t *testing.T) {
	h := HubConfig{
		ClankerAgentRoles: []string{"scanner", "reviewer"},
		ClankerAgentGrants: []ClankerAgentGrant{
			{Login: "alice", Role: "scanner"},
			{Login: "alice", Role: "reviewer"},
		},
	}
	for _, role := range []string{"scanner", "reviewer"} {
		if ok, reason := h.ClankerAgentAllowed("alice", role); !ok {
			t.Fatalf("%q refused: %s", role, reason)
		}
	}
	if ok, _ := h.ClankerAgentAllowed("alice", "architect"); ok {
		t.Fatal("architect must stay refused when only scanner and reviewer are granted")
	}
}

func TestClankerAgentAllowedTakesEffectOnNextResolution(t *testing.T) {
	h := HubConfig{
		ClankerAgentRoles:  []string{"scanner"},
		ClankerAgentGrants: []ClankerAgentGrant{{Login: "alice", Role: "scanner"}},
	}
	if ok, _ := h.ClankerAgentAllowed("alice", "scanner"); !ok {
		t.Fatal("precondition: scanner should be admitted")
	}
	// Removing the grant stops admission on the next call: nothing is cached.
	h.ClankerAgentGrants = nil
	if ok, _ := h.ClankerAgentAllowed("alice", "scanner"); ok {
		t.Fatal("scanner admitted after its grant was removed")
	}
	// Removing the role stops admission even while the grant remains.
	h.ClankerAgentRoles = nil
	h.ClankerAgentGrants = []ClankerAgentGrant{{Login: "alice", Role: "scanner"}}
	if ok, _ := h.ClankerAgentAllowed("alice", "scanner"); ok {
		t.Fatal("scanner admitted after its role was removed")
	}
}

func TestClankerAgentAllowedNeverSupervisor(t *testing.T) {
	h := HubConfig{
		ClankerAgentRoles:  []string{"supervisor", "scanner"},
		ClankerAgentGrants: []ClankerAgentGrant{{Login: "alice", Role: "supervisor"}},
	}
	if h.ClankerAgentRoleSet()["supervisor"] {
		t.Fatal("supervisor must be dropped from the Clanker role set")
	}
	if ok, _ := h.ClankerAgentAllowed("alice", "supervisor"); ok {
		t.Fatal("supervisor must never be runnable by a Clanker")
	}
}

func TestClankerAgentAllowedRefusalNamesTheSetting(t *testing.T) {
	h := HubConfig{ClankerAgentRoles: []string{"scanner"}}
	_, reason := h.ClankerAgentAllowed("alice", "scanner")
	if !strings.Contains(reason, "hub.clanker_agent_grants") {
		t.Fatalf("refusal for a missing grant should name hub.clanker_agent_grants, got %q", reason)
	}
	h2 := HubConfig{}
	_, reason = h2.ClankerAgentAllowed("alice", "scanner")
	if !strings.Contains(reason, "hub.clanker_agent_roles") {
		t.Fatalf("refusal for an unlisted role should name hub.clanker_agent_roles, got %q", reason)
	}
}

func TestValidateClankerAgents(t *testing.T) {
	base := func() *Config {
		return &Config{
			AgentRuntimeConfig: AgentRuntimeConfig{
				Agents: map[string]AgentConfig{
					"scanner":  {Enabled: true},
					"reviewer": {Enabled: true},
				},
			},
		}
	}
	cases := []struct {
		name      string
		mutate    func(*Config)
		wantErr   string
		wantRoles []string
	}{
		{name: "empty is valid", mutate: func(c *Config) {}},
		{name: "known role valid", mutate: func(c *Config) { c.Hub.ClankerAgentRoles = []string{"scanner"} }},
		// A permitted role with no agent is an orphan left by a removed agent:
		// it loads (and admits nobody) instead of failing the whole config.
		// TestClankerAgentOrphansLoadAndAreReported pins the report.
		{name: "role of a removed agent loads as an orphan", mutate: func(c *Config) { c.Hub.ClankerAgentRoles = []string{"nope"} }, wantRoles: []string{"nope"}},
		{name: "supervisor rejected", mutate: func(c *Config) { c.Hub.ClankerAgentRoles = []string{"supervisor"} }, wantErr: "never runnable"},
		// Spelling is cosmetic on load: it is normalized, not refused. The
		// strict refusal belongs to the dashboard write path (an operator is
		// there to fix it) and is pinned by
		// TestValidateClankerAgentSettingsWriteRefusesMixedCase.
		{name: "mixed case normalized", mutate: func(c *Config) { c.Hub.ClankerAgentRoles = []string{"Scanner", " reviewer "} }, wantRoles: []string{"scanner", "reviewer"}},
		{name: "grant without login rejected", mutate: func(c *Config) {
			c.Hub.ClankerAgentRoles = []string{"scanner"}
			c.Hub.ClankerAgentGrants = []ClankerAgentGrant{{Role: "scanner"}}
		}, wantErr: "needs a login"},
		{name: "grant for unpermitted role rejected", mutate: func(c *Config) {
			c.Hub.ClankerAgentRoles = []string{"scanner"}
			c.Hub.ClankerAgentGrants = []ClankerAgentGrant{{Login: "alice", Role: "reviewer"}}
		}, wantErr: "does not permit"},
		{name: "grant for permitted role valid", mutate: func(c *Config) {
			c.Hub.ClankerAgentRoles = []string{"scanner", "reviewer"}
			c.Hub.ClankerAgentGrants = []ClankerAgentGrant{{Login: "alice", Role: "reviewer"}}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := base()
			tc.mutate(c)
			err := c.validateClankerAgents()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("validateClankerAgents() = %v, want nil", err)
				}
				if tc.wantRoles != nil && !slices.Equal(c.Hub.ClankerAgentRoles, tc.wantRoles) {
					t.Fatalf("roles = %v, want normalized %v", c.Hub.ClankerAgentRoles, tc.wantRoles)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("validateClankerAgents() = %v, want error containing %q", err, tc.wantErr)
			}
		})
	}
}
