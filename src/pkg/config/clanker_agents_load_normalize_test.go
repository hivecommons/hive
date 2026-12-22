package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// clankerLoadFixture writes a valid hive.yaml with the given persisted Clanker
// lists and loads it back through the real Load path. The base config is saved
// first so every required section is present; only the two Clanker lists are
// then replaced with the caller's (possibly mixed-case) spelling.
func clankerLoadFixture(t *testing.T, roles []string, grants []ClankerAgentGrant) (*Config, error) {
	t.Helper()
	dir := t.TempDir()
	hermeticPersistPaths(t, dir)
	path := filepath.Join(dir, "hive.yaml")
	base := &Config{
		SourcePath: path,
		Project:    ProjectConfig{Org: "testorg", Repos: []string{"repo1"}},
		GitHub:     GitHubConfig{AppID: 1234567},
		AgentRuntimeConfig: AgentRuntimeConfig{
			Agents: map[string]AgentConfig{
				"scanner": {Backend: "claude", Role: "scanner", Enabled: true},
				"quality": {Backend: "claude", Role: "quality", Enabled: true},
			},
		},
		Data: DataConfig{AgentsDir: filepath.Join(dir, "agent-configs")},
	}
	if err := base.Save(); err != nil {
		t.Fatalf("write base config: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read base config: %v", err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatalf("decode base config: %v", err)
	}
	hub, _ := doc["hub"].(map[string]any)
	if hub == nil {
		hub = map[string]any{}
	}
	if roles != nil {
		hub["clanker_agent_roles"] = roles
	}
	if grants != nil {
		raw := make([]map[string]any, 0, len(grants))
		for _, g := range grants {
			raw = append(raw, map[string]any{"login": g.Login, "role": g.Role})
		}
		hub["clanker_agent_grants"] = raw
	}
	doc["hub"] = hub
	rewritten, err := yaml.Marshal(doc)
	if err != nil {
		t.Fatalf("encode fixture: %v", err)
	}
	if err := os.WriteFile(path, rewritten, 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	return Load(path)
}

// A hand-edited "Scanner" or a space-padded login is cosmetic: the config must
// still load, normalize in memory, and admit exactly what the lower-case
// spelling admits. Aborting the load on upgrade would take the whole hive down
// over a spelling an operator can fix.
func TestClankerAgentSettingsLoadNormalizesMixedCase(t *testing.T) {
	mixed, err := clankerLoadFixture(t,
		[]string{"Scanner", " quality "},
		[]ClankerAgentGrant{{Login: " Alice ", Role: "Scanner"}},
	)
	if err != nil {
		t.Fatalf("a mixed-case config must load, got %v", err)
	}
	lower, err := clankerLoadFixture(t,
		[]string{"scanner", "quality"},
		[]ClankerAgentGrant{{Login: "alice", Role: "scanner"}},
	)
	if err != nil {
		t.Fatalf("lower-case config must load, got %v", err)
	}

	if want := []string{"scanner", "quality"}; !slices.Equal(mixed.Hub.ClankerAgentRoles, want) {
		t.Fatalf("normalized roles = %v, want %v", mixed.Hub.ClankerAgentRoles, want)
	}
	if len(mixed.Hub.ClankerAgentGrants) != 1 {
		t.Fatalf("normalized grants = %v, want one", mixed.Hub.ClankerAgentGrants)
	}
	if got := mixed.Hub.ClankerAgentGrants[0]; got.Login != "alice" || got.Role != "scanner" {
		t.Fatalf("normalized grant = %+v, want alice/scanner", got)
	}

	logins := []string{"alice", " Alice ", "ALICE", "bob", ""}
	roles := []string{"scanner", "Scanner", "quality", "reviewer", "supervisor", ""}
	for _, login := range logins {
		for _, role := range roles {
			mixedOK, mixedReason := mixed.Hub.ClankerAgentAllowed(login, role)
			lowerOK, lowerReason := lower.Hub.ClankerAgentAllowed(login, role)
			if mixedOK != lowerOK {
				t.Fatalf("admission differs for %q/%q: mixed=%v (%s) lower=%v (%s)",
					login, role, mixedOK, mixedReason, lowerOK, lowerReason)
			}
		}
	}
	if ok, reason := mixed.Hub.ClankerAgentAllowed("alice", "scanner"); !ok {
		t.Fatalf("normalized grant does not admit alice/scanner: %s", reason)
	}
}

// Genuinely invalid values are still refused at load: normalization is only
// about spelling.
func TestClankerAgentSettingsLoadStillRefusesInvalid(t *testing.T) {
	cases := []struct {
		name   string
		roles  []string
		grants []ClankerAgentGrant
		want   string
	}{
		{"supervisor role", []string{"supervisor"}, nil, "supervisor"},
		{"grant for unpermitted role", []string{"scanner"}, []ClankerAgentGrant{{Login: "alice", Role: "quality"}}, "quality"},
		{"grant for supervisor", []string{"scanner"}, []ClankerAgentGrant{{Login: "alice", Role: "supervisor"}}, "supervisor"},
		{"empty role", []string{"  "}, nil, "empty role"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := clankerLoadFixture(t, tc.roles, tc.grants)
			if err == nil {
				t.Fatalf("load accepted invalid settings, want an error naming %q", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("load error = %v, want it to name %q", err, tc.want)
			}
		})
	}
}

// The write path keeps the strict refusal: an operator is present to fix the
// spelling, and the message says what to fix and names the value.
func TestValidateClankerAgentSettingsWriteRefusesMixedCase(t *testing.T) {
	cfg := &Config{AgentRuntimeConfig: AgentRuntimeConfig{Agents: map[string]AgentConfig{
		"scanner": {Role: "scanner", Enabled: true},
	}}}
	err := cfg.ValidateClankerAgentSettings([]string{"Scanner"}, nil)
	if err == nil {
		t.Fatal("write path accepted a mixed-case role")
	}
	for _, want := range []string{"Scanner", "lower case"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("write refusal = %v, want it to contain %q", err, want)
		}
	}
	// A space-padded role is refused the same way, not silently trimmed.
	if err := cfg.ValidateClankerAgentSettings([]string{" scanner "}, nil); err == nil {
		t.Fatal("write path accepted a space-padded role")
	}
}

// A permitted role (and its grant) whose agent is not configured is what a
// removed agent leaves behind. Through the real load path it must not stop the
// hive loading: it is kept, reported as an orphan, and admits nobody.
func TestClankerAgentSettingsLoadKeepsRemovedAgentAsOrphan(t *testing.T) {
	cfg, err := clankerLoadFixture(t, []string{"scanner", "ghost"}, []ClankerAgentGrant{{Login: "alice", Role: "ghost"}})
	if err != nil {
		t.Fatalf("a config holding a removed agent's role must load: %v", err)
	}
	orphans := cfg.ClankerAgentOrphans()
	if len(orphans.Roles) != 1 || orphans.Roles[0] != "ghost" {
		t.Fatalf("orphan roles = %v, want [ghost]", orphans.Roles)
	}
	if len(orphans.Grants) != 1 || orphans.Grants[0].Login != "alice" || orphans.Grants[0].Role != "ghost" {
		t.Fatalf("orphan grants = %+v, want alice/ghost", orphans.Grants)
	}
	if ok, reason := cfg.ClankerAgentAllowedOnHive("alice", "ghost"); ok || !strings.Contains(reason, "not configured on this hive") {
		t.Fatalf("orphaned role: ok=%v reason=%q, want a not-configured refusal", ok, reason)
	}
}
