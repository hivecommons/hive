package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fleetreport"
)

func clankerTestHub(t *testing.T) (*ContributeWSHub, *Server) {
	t.Helper()
	hub, s := roleTestHub(t)
	cfg := s.deps.Config
	cfg.Agents["reviewer"] = config.AgentConfig{Role: "reviewer", Enabled: true}
	cfg.Agents["architect"] = config.AgentConfig{Role: "architect", Enabled: true}
	// The two Clanker dimensions start empty, exactly as they ship.
	cfg.Hub.ClankerAgentRoles = nil
	cfg.Hub.ClankerAgentGrants = nil
	return hub, s
}

func clankerClaim(hub *ContributeWSHub, login, tier, role string) (bool, string) {
	conn := &ContributorConnection{profile: &ContributorProfile{
		GitHubUsername: login,
		ContributorID:  "c-" + login,
		TrustTier:      tier,
	}}
	return hub.roleClaimAllowedForRunner(conn, role, true)
}

func TestClankerAgentClaimsAreDeniedByDefault(t *testing.T) {
	hub, _ := clankerTestHub(t)
	for _, role := range []string{"scanner", "quality", "outreach", "reviewer", "architect"} {
		if ok, reason := clankerClaim(hub, "alice", "trusted", role); ok {
			t.Fatalf("empty Clanker config admitted %q: %s", role, reason)
		}
	}
	// The ordinary contributor-relay path is unchanged by this setting: with
	// no Clanker grant, scanner is still admitted there for a contributor.
	plain := &ContributorConnection{profile: &ContributorProfile{GitHubUsername: "alice", TrustTier: "contributor"}}
	if ok, reason := hub.roleClaimAllowed(plain, "scanner"); !ok {
		t.Fatalf("ordinary scanner claim should still be admitted: %s", reason)
	}
}

func TestClankerAgentGrantOfScannerAdmitsOnlyScanner(t *testing.T) {
	hub, s := clankerTestHub(t)
	s.deps.Config.Hub.ClankerAgentRoles = []string{"scanner"}
	s.deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "scanner"}}
	if ok, reason := clankerClaim(hub, "alice", "trusted", "scanner"); !ok {
		t.Fatalf("granted scanner refused: %s", reason)
	}
	if ok, _ := clankerClaim(hub, "alice", "trusted", "reviewer"); ok {
		t.Fatal("a scanner grant must not admit reviewer")
	}
	if ok, _ := clankerClaim(hub, "bob", "trusted", "scanner"); ok {
		t.Fatal("another identity must not inherit alice's grant")
	}
}

func TestClankerAgentGrantsOfScannerAndReviewerStillRefuseArchitect(t *testing.T) {
	hub, s := clankerTestHub(t)
	s.deps.Config.Hub.ClankerAgentRoles = []string{"scanner", "reviewer"}
	s.deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{
		{Login: "alice", Role: "scanner"},
		{Login: "alice", Role: "reviewer"},
	}
	for _, role := range []string{"scanner", "reviewer"} {
		if ok, reason := clankerClaim(hub, "alice", "trusted", role); !ok {
			t.Fatalf("%q refused: %s", role, reason)
		}
	}
	if ok, _ := clankerClaim(hub, "alice", "trusted", "architect"); ok {
		t.Fatal("architect must stay refused")
	}
}

func TestClankerAgentGrantRemovalStopsAdmissionOnNextResolution(t *testing.T) {
	hub, s := clankerTestHub(t)
	s.deps.Config.Hub.ClankerAgentRoles = []string{"scanner"}
	s.deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "scanner"}}
	if ok, _ := clankerClaim(hub, "alice", "trusted", "scanner"); !ok {
		t.Fatal("precondition: granted scanner should be admitted")
	}
	s.deps.Config.Hub.ClankerAgentGrants = nil
	if ok, _ := clankerClaim(hub, "alice", "trusted", "scanner"); ok {
		t.Fatal("scanner admitted after its grant was removed")
	}
	// And removing the role stops admission even with the grant restored.
	s.deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "scanner"}}
	s.deps.Config.Hub.ClankerAgentRoles = nil
	if ok, _ := clankerClaim(hub, "alice", "trusted", "scanner"); ok {
		t.Fatal("scanner admitted after its role was removed")
	}
}

func TestClankerAgentTrustStillApplies(t *testing.T) {
	hub, s := clankerTestHub(t)
	s.deps.Config.Hub.ClankerAgentRoles = []string{"reviewer"}
	s.deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "reviewer"}}
	// The grant widens which role is offered; it does not grant trust.
	if ok, reason := clankerClaim(hub, "alice", "contributor", "reviewer"); ok {
		t.Fatalf("a contributor-tier identity must not claim a trusted-tier role: %s", reason)
	}
	if ok, reason := clankerClaim(hub, "alice", "trusted", "reviewer"); !ok {
		t.Fatalf("trusted identity with a grant should be admitted: %s", reason)
	}
	if ok, _ := clankerClaim(hub, "alice", "", "reviewer"); ok {
		t.Fatal("an unknown trust tier must fail closed")
	}
}

func TestClankerAgentRequiresNamedRole(t *testing.T) {
	hub, s := clankerTestHub(t)
	s.deps.Config.Hub.ClankerAgentRoles = []string{"scanner"}
	s.deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "scanner"}}
	if ok, _ := hub.roleClaimAllowedForRunner(
		&ContributorConnection{profile: &ContributorProfile{GitHubUsername: "alice", TrustTier: "trusted"}}, "", true); ok {
		t.Fatal("a Clanker claim with no role must be refused")
	}
}

func TestAnnotateAgentRunnersDefaultsToInHive(t *testing.T) {
	agents := []FrontendAgent{{Name: "scanner"}, {Name: "reviewer"}}
	annotateAgentRunners(agents, nil)
	for _, a := range agents {
		if a.Runner != "" {
			t.Fatalf("%s runner = %q, want empty (in-hive)", a.Name, a.Runner)
		}
	}
	hub, _ := clankerTestHub(t)
	annotateAgentRunners(agents, hub)
	for _, a := range agents {
		if a.Runner != "" {
			t.Fatalf("%s runner = %q with no admitted Clanker, want empty (in-hive)", a.Name, a.Runner)
		}
	}
}

func TestAnnotateAgentRunnersMarksOnlyAdmittedClankerConnections(t *testing.T) {
	hub, _ := clankerTestHub(t)
	now := time.Now()
	admitted := &ContributorConnection{
		profile:      &ContributorProfile{GitHubUsername: "alice", TrustTier: "trusted"},
		role:         "scanner",
		clankerAgent: true,
		lastPong:     now,
	}
	// A legacy contributor-relay role claim: same role, but NOT admitted
	// through the Clanker grant path, so it must never mark the agent.
	legacy := &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: "bob", TrustTier: "contributor"},
		role:     "reviewer",
		lastPong: now,
	}
	hub.mu.Lock()
	hub.connections["c-alice"] = admitted
	hub.connections["c-bob"] = legacy
	hub.mu.Unlock()

	agents := []FrontendAgent{{Name: "scanner"}, {Name: "reviewer"}, {Name: "quality"}}
	annotateAgentRunners(agents, hub)
	if agents[0].Runner != agentRunnerClanker {
		t.Fatalf("scanner runner = %q, want %q", agents[0].Runner, agentRunnerClanker)
	}
	if agents[1].Runner != "" {
		t.Fatalf("reviewer runner = %q; a legacy relay role claim must not mark a Clanker agent", agents[1].Runner)
	}
	if agents[2].Runner != "" {
		t.Fatalf("quality runner = %q, want empty", agents[2].Runner)
	}

	// A stale connection (dead socket) is not a runner any more, and the
	// stale label is cleared rather than kept.
	hub.mu.Lock()
	admitted.lastPong = now.Add(-2 * wsHeartbeatTimeout)
	hub.mu.Unlock()
	annotateAgentRunners(agents, hub)
	if agents[0].Runner != "" {
		t.Fatalf("scanner runner = %q after its Clanker went stale, want empty", agents[0].Runner)
	}
}

func TestClankerAgentRolesSpoofIsInert(t *testing.T) {
	// A connection can only become a Clanker-run agent by being admitted
	// through the grant gate; flipping the wire request on a refused claim
	// never produces a connection, and a connection that was not admitted
	// has clankerAgent false. Here we prove the reporting side: a connection
	// whose clankerAgent flag is false contributes nothing, whatever its role.
	hub, _ := clankerTestHub(t)
	hub.mu.Lock()
	hub.connections["c-x"] = &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: "alice", TrustTier: "trusted"},
		role:     "scanner",
		lastPong: time.Now(),
	}
	hub.mu.Unlock()
	if roles := hub.ClankerAgentRoles(time.Now()); roles["scanner"] {
		t.Fatal("a connection not admitted through the Clanker gate must not report a Clanker runner")
	}
}

func TestClankerDoctorsListPeopleNotAgentNames(t *testing.T) {
	hub, _ := clankerTestHub(t)
	now := time.Now()
	doctor := &ContributorConnection{
		profile:      &ContributorProfile{GitHubUsername: "alice", TrustTier: "trusted"},
		role:         clankerDoctorRole,
		clankerAgent: true,
		lastPong:     now,
		connectedAt:  now,
	}
	// The same person also running an ordinary agent role is an agent row,
	// never a doctor row: the two lists do not bleed into each other.
	runner := &ContributorConnection{
		profile:      &ContributorProfile{GitHubUsername: "alice", TrustTier: "trusted"},
		role:         "scanner",
		clankerAgent: true,
		lastPong:     now,
	}
	// A role claim that never cleared the Clanker gate cannot be a doctor.
	legacy := &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: "bob", TrustTier: "trusted"},
		role:     clankerDoctorRole,
		lastPong: now,
	}
	hub.mu.Lock()
	hub.connections["doctor"] = doctor
	hub.connections["runner"] = runner
	hub.connections["legacy"] = legacy
	hub.mu.Unlock()

	got := hub.ClankerDoctors(now)
	if len(got) != 1 || got[0].Login != "alice" || got[0].Role != clankerDoctorRole {
		t.Fatalf("ClankerDoctors = %+v, want exactly alice as %s", got, clankerDoctorRole)
	}

	hub.mu.Lock()
	doctor.lastPong = now.Add(-2 * wsHeartbeatTimeout)
	hub.mu.Unlock()
	if got := hub.ClankerDoctors(now); len(got) != 0 {
		t.Fatalf("stale doctor connection still listed: %+v", got)
	}
}

func TestHiveDoctorIdentityRowsUseTheSelfReportFields(t *testing.T) {
	_, s := clankerTestHub(t)
	rows := s.hiveDoctorIdentityRows()
	want := []string{
		fleetreport.HiveField,
		fleetreport.HiveNameField,
		fleetreport.SpokeField,
		fleetreport.AnonymousInstanceField,
		fleetreport.OwnersField,
		fleetreport.HiveVersionField,
		fleetreport.HiveCommitField,
		fleetreport.ClusterField,
		fleetreport.ModeField,
	}
	if len(rows) != len(want) {
		t.Fatalf("identity rows = %d, want %d: %+v", len(rows), len(want), rows)
	}
	for i, label := range want {
		if rows[i].Label != label {
			t.Fatalf("row %d label = %q, want %q", i, rows[i].Label, label)
		}
	}
}
