package dashboard

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/scheduler"
)

// The doctor role must be accepted wherever agent roles are validated, and the
// ClankeR gate must default-deny it without an explicit per-contributor grant
// (hivecommons/hive#24939).

func TestAgentRoleValidationAcceptsHiveDoctor(t *testing.T) {
	if !knownRoles[scheduler.RoleHiveDoctor] {
		t.Fatalf("knownRoles is missing %q; the dashboard would refuse the role", scheduler.RoleHiveDoctor)
	}
	if err := validateAgentGeneralInput(map[string]interface{}{"role": scheduler.RoleHiveDoctor}, config.DefaultMaxAgentReplicas); err != nil {
		t.Errorf("validateAgentGeneralInput(role=hive-doctor) = %v, want nil", err)
	}
}

func TestHiveDoctorClaimRequiresAllowListAndGrant(t *testing.T) {
	cfg := &config.Config{}
	s := &Server{deps: &Dependencies{Config: cfg}, logger: slog.Default()}
	hub := NewContributeWSHub(s.logger, s)
	conn := &ContributorConnection{profile: &ContributorProfile{TrustTier: "trusted"}}

	// Not allow-listed: refused before the grant is even considered.
	ok, reason := hub.roleClaimAllowed(conn, scheduler.RoleHiveDoctor)
	if ok {
		t.Fatal("hive-doctor must be refused when the hive does not allow-list it")
	}
	if !strings.Contains(reason, "delegation") {
		t.Errorf("refusal = %q, want it to name contributor delegation", reason)
	}

	cfg.Hub.ContributeDelegatableRoles = []string{scheduler.RoleHiveDoctor}
	ok, reason = hub.roleClaimAllowed(conn, scheduler.RoleHiveDoctor)
	if ok {
		t.Fatal("hive-doctor must be refused without a per-contributor grant")
	}
	if !strings.Contains(reason, "grant") {
		t.Errorf("refusal = %q, want it to name the missing grant", reason)
	}

	conn.profile.AgentRoleGrants = []string{scheduler.RoleHiveDoctor}
	if ok, reason := hub.roleClaimAllowed(conn, scheduler.RoleHiveDoctor); !ok {
		t.Fatalf("granted hive-doctor was refused: %s", reason)
	}

	// The grant is per role, not a blanket: the same contributor still cannot
	// claim another privileged role.
	if ok, _ := hub.roleClaimAllowed(conn, "architect"); ok {
		t.Error("a hive-doctor grant must not grant any other role")
	}
}

func TestHiveDoctorClaimDefaultsDenyWithoutConfig(t *testing.T) {
	hub := NewContributeWSHub(slog.Default(), &Server{})
	conn := &ContributorConnection{profile: &ContributorProfile{TrustTier: "trusted"}}
	if ok, _ := hub.roleClaimAllowed(conn, scheduler.RoleHiveDoctor); ok {
		t.Fatal("hive-doctor must default-deny when the hive has no configuration")
	}
}

// A relay that asks to RUN the doctor in a Clanker is authorized by the
// Clanker allow-list and per-identity grant (hub.clanker_agent_roles /
// hub.clanker_agent_grants), the same path every Clanker-run role takes, so
// the base dashboard's Hive Doctors section lists it. No resident agent named
// hive-doctor is needed, and the trust-tier floor still applies.
func TestHiveDoctorClankerClaimUsesClankerGrant(t *testing.T) {
	cfg := &config.Config{}
	s := &Server{deps: &Dependencies{Config: cfg}, logger: slog.Default()}
	hub := NewContributeWSHub(s.logger, s)
	conn := &ContributorConnection{profile: &ContributorProfile{GitHubUsername: "doc", TrustTier: "trusted"}}

	if ok, _ := hub.roleClaimAllowedForRunner(conn, scheduler.RoleHiveDoctor, true); ok {
		t.Fatal("Clanker-run hive-doctor must be refused without the Clanker allow-list and grant")
	}

	// The ordinary-relay authorization does not stand in for the Clanker one.
	cfg.Hub.ContributeDelegatableRoles = []string{scheduler.RoleHiveDoctor}
	conn.profile.AgentRoleGrants = []string{scheduler.RoleHiveDoctor}
	if ok, _ := hub.roleClaimAllowedForRunner(conn, scheduler.RoleHiveDoctor, true); ok {
		t.Fatal("a contribute-delegation grant must not authorize a Clanker-run hive-doctor")
	}

	path := filepath.Join(t.TempDir(), "hive.yaml")
	data := `project:
  org: acme
  repos: [widgets]
github:
  token: ghp_test
agents:
  bot:
    backend: claude
hub:
  clanker_agent_roles: [hive-doctor]
  clanker_agent_grants:
    - login: doc
      role: hive-doctor
`
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.LoadWithOverrides(path, "-")
	if err != nil {
		t.Fatalf("load ClankeR doctor config: %v", err)
	}
	if _, exists := loaded.Agents[scheduler.RoleHiveDoctor]; exists {
		t.Fatal("doctor grant must not create a resident doctor")
	}
	s.deps.Config = loaded
	if ok, reason := hub.roleClaimAllowedForRunner(conn, scheduler.RoleHiveDoctor, true); !ok {
		t.Fatalf("granted Clanker-run hive-doctor was refused: %s", reason)
	}

	conn.profile.TrustTier = "contributor"
	if ok, _ := hub.roleClaimAllowedForRunner(conn, scheduler.RoleHiveDoctor, true); ok {
		t.Fatal("the trust-tier floor must still apply to a Clanker-run hive-doctor")
	}
}
