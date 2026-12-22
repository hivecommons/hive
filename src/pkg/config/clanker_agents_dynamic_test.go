package config

import (
	"strings"
	"testing"
)

// dynamicClankerConfig is a hive with the shipped shapes that matter here: a
// role-named agent, an agent named after its function whose Role is another
// agent's (adjudicator runs the reviewer role), and supervisor.
func dynamicClankerConfig() *Config {
	return &Config{
		AgentRuntimeConfig: AgentRuntimeConfig{
			Agents: map[string]AgentConfig{
				"scanner":     {Enabled: true},
				"reviewer":    {Enabled: true},
				"adjudicator": {Role: "reviewer", Enabled: true},
				"supervisor":  {Enabled: true},
			},
		},
	}
}

func clankerHas(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

// An agent named after its function is offered under its own name: the
// adjudicator Deployment that prompted this claimed role "adjudicator" and no
// settings surface listed it, because the list held only effective roles.
func TestClankerCandidatesOfferAgentNamedAfterItsFunction(t *testing.T) {
	got := dynamicClankerConfig().ClankerAgentRoleCandidates()
	for _, want := range []string{"adjudicator", "reviewer", "scanner"} {
		if !clankerHas(got, want) {
			t.Fatalf("candidates = %v, want %s listed", got, want)
		}
	}
	if clankerHas(got, ClankerRoleSupervisor) {
		t.Fatalf("candidates = %v, supervisor is never runnable", got)
	}
}

// Adding an agent makes its role available and nothing more: it is neither
// permitted nor granted until an operator does both, and removing the agent
// takes the role away again and refuses the gate with a reason naming it.
func TestClankerRoleFollowsConfiguredAgents(t *testing.T) {
	cfg := dynamicClankerConfig()
	const role = "release-notes"
	const login = "alice"
	if clankerHas(cfg.ClankerAgentRoleCandidates(), role) {
		t.Fatalf("%s is a candidate before its agent exists", role)
	}
	if err := cfg.ValidateClankerAgentSettings([]string{role}, nil); err == nil {
		t.Fatalf("permitting %s before its agent exists must be refused", role)
	}

	cfg.Agents[role] = AgentConfig{Enabled: true}
	if !clankerHas(cfg.ClankerAgentRoleCandidates(), role) {
		t.Fatalf("candidates = %v, want the added agent %s", cfg.ClankerAgentRoleCandidates(), role)
	}
	if ok, reason := cfg.ClankerAgentAllowedOnHive(login, role); ok || !strings.Contains(reason, "hub.clanker_agent_roles") {
		t.Fatalf("an added agent must not be permitted by default: ok=%v reason=%q", ok, reason)
	}

	roles := []string{role}
	if err := cfg.ValidateClankerAgentSettings(roles, nil); err != nil {
		t.Fatalf("permitting the added agent: %v", err)
	}
	cfg.Hub.ClankerAgentRoles = roles
	if ok, reason := cfg.ClankerAgentAllowedOnHive(login, role); ok || !strings.Contains(reason, "hub.clanker_agent_grants") {
		t.Fatalf("a permitted role must still need a grant: ok=%v reason=%q", ok, reason)
	}

	grants := []ClankerAgentGrant{{Login: login, Role: role}}
	if err := cfg.ValidateClankerAgentSettings(roles, grants); err != nil {
		t.Fatalf("granting the added agent: %v", err)
	}
	cfg.Hub.ClankerAgentGrants = grants
	if ok, reason := cfg.ClankerAgentAllowedOnHive(login, role); !ok {
		t.Fatalf("permitted and granted must pass: %q", reason)
	}
	if ok, _ := cfg.ClankerAgentAllowedOnHive("bob", role); ok {
		t.Fatalf("a grant for %s must not admit another login", login)
	}

	delete(cfg.Agents, role)
	if clankerHas(cfg.ClankerAgentRoleCandidates(), role) {
		t.Fatalf("candidates = %v, a removed agent must not be offered", cfg.ClankerAgentRoleCandidates())
	}
	ok, reason := cfg.ClankerAgentAllowedOnHive(login, role)
	if ok || !strings.Contains(reason, role) || !strings.Contains(reason, "not configured on this hive") {
		t.Fatalf("removed agent: ok=%v reason=%q, want a refusal naming the role and that it is not configured", ok, reason)
	}
}

// A removed agent leaves its permission and grants in place as orphans: the
// config still loads, the leftovers are reported, live entries are not, and
// the external hive-doctor role is never called an orphan.
func TestClankerAgentOrphansLoadAndAreReported(t *testing.T) {
	cfg := dynamicClankerConfig()
	cfg.Hub.ClankerAgentRoles = []string{"scanner", "gone", ClankerRoleHiveDoctor}
	cfg.Hub.ClankerAgentGrants = []ClankerAgentGrant{
		{Login: "alice", Role: "scanner"},
		{Login: "Bob", Role: "gone", MaxRunners: 3},
		{Login: "carol", Role: ClankerRoleHiveDoctor},
	}
	if err := cfg.validateClankerAgents(); err != nil {
		t.Fatalf("a config holding a removed agent's role must still load: %v", err)
	}
	orphans := cfg.ClankerAgentOrphans()
	if len(orphans.Roles) != 1 || orphans.Roles[0] != "gone" {
		t.Fatalf("orphan roles = %v, want [gone]", orphans.Roles)
	}
	if len(orphans.Grants) != 1 || orphans.Grants[0].Login != "bob" || orphans.Grants[0].Role != "gone" || orphans.Grants[0].MaxRunners != 3 {
		t.Fatalf("orphan grants = %+v, want bob/gone max 3", orphans.Grants)
	}

	clean := dynamicClankerConfig()
	clean.Hub.ClankerAgentRoles = []string{"scanner"}
	if got := clean.ClankerAgentOrphans(); got.Roles == nil || got.Grants == nil || len(got.Roles) != 0 || len(got.Grants) != 0 {
		t.Fatalf("no orphans must be two empty, non-nil lists, got %+v", got)
	}
	var none *Config
	if got := none.ClankerAgentOrphans(); len(got.Roles) != 0 || len(got.Grants) != 0 {
		t.Fatalf("nil config orphans = %+v, want empty", got)
	}
}

// An operator write carries a stored orphan (so an unrelated save is not
// blocked by a deleted agent) but refuses to ADD an unconfigured role or a new
// grant for one.
func TestClankerWriteCarriesStoredOrphansButAddsNone(t *testing.T) {
	cfg := dynamicClankerConfig()
	cfg.Hub.ClankerAgentRoles = []string{"scanner", "gone"}
	cfg.Hub.ClankerAgentGrants = []ClankerAgentGrant{{Login: "bob", Role: "gone"}}

	if err := cfg.ValidateClankerAgentSettings([]string{"scanner", "gone", "reviewer"}, cfg.Hub.ClankerAgentGrants); err != nil {
		t.Fatalf("a write carrying the stored orphan must pass: %v", err)
	}
	if err := cfg.ValidateClankerAgentSettings([]string{"scanner"}, nil); err != nil {
		t.Fatalf("a write clearing the orphan must pass: %v", err)
	}
	err := cfg.ValidateClankerAgentSettings([]string{"scanner", "gone", "ghost"}, nil)
	if err == nil || !strings.Contains(err.Error(), "ghost") {
		t.Fatalf("adding an unconfigured role: err = %v, want one naming ghost", err)
	}
	err = cfg.ValidateClankerAgentSettings([]string{"scanner", "gone"}, []ClankerAgentGrant{{Login: "bob", Role: "gone"}, {Login: "dave", Role: "gone"}})
	if err == nil || !strings.Contains(err.Error(), "dave") {
		t.Fatalf("a new grant for an orphaned role: err = %v, want one naming dave", err)
	}
}

// The exclusion is a named rule with a reason, and editing the returned copy
// cannot widen it.
func TestClankerNeverRunnableRuleIsNamedAndImmutable(t *testing.T) {
	rule := ClankerNeverRunnableRoles()
	if rule[ClankerRoleSupervisor] == "" {
		t.Fatalf("never-runnable rule = %v, want supervisor with a reason", rule)
	}
	delete(rule, ClankerRoleSupervisor)
	if !ClankerRoleNeverRunnable(" Supervisor ") {
		t.Fatal("deleting from the returned copy must not make supervisor runnable")
	}
	if ClankerRoleNeverRunnable("adjudicator") {
		t.Fatal("adjudicator is not on the never-runnable rule")
	}
	cfg := dynamicClankerConfig()
	cfg.Hub.ClankerAgentRoles = []string{"supervisor"}
	cfg.Hub.ClankerAgentGrants = []ClankerAgentGrant{{Login: "alice", Role: "supervisor"}}
	if ok, reason := cfg.ClankerAgentAllowedOnHive("alice", "supervisor"); ok || !strings.Contains(reason, "never runnable") {
		t.Fatalf("supervisor: ok=%v reason=%q, want never runnable", ok, reason)
	}
	var none *Config
	if ok, reason := none.ClankerAgentAllowedOnHive("alice", "scanner"); ok || reason == "" {
		t.Fatalf("nil config must fail closed with a reason, got ok=%v reason=%q", ok, reason)
	}
}
