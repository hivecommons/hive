package dashboard

import (
	"log/slog"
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
	if err := validateAgentGeneralInput(map[string]interface{}{"role": scheduler.RoleHiveDoctor}); err != nil {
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
