package dashboard

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fleetreport"
	"github.com/hivecommons/hive/pkg/governor"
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

func TestClankerAgentsAreConnectionKeyedNotRoleNamed(t *testing.T) {
	hub, s := clankerTestHub(t)
	s.deps.Config.Hub.ClankerAgentRoles = []string{"scanner"}
	s.deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "scanner"}}
	now := time.Now()
	admitted := &ContributorConnection{
		profile:      &ContributorProfile{GitHubUsername: "alice", TrustTier: "trusted"},
		role:         "scanner",
		clankerAgent: true,
		lastPong:     now,
	}
	// A contributor relay that holds a role through the ordinary delegatable
	// path is still an agent running on someone's laptop, so it is listed
	// too, unadmitted. Before this it was invisible in the left menu even
	// though it was live and working.
	legacy := &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: "bob", TrustTier: "contributor", ContributorID: "c-bob"},
		role:     "scanner",
		lastPong: now,
	}
	admitted.profile.ContributorID = "c-alice"
	hub.mu.Lock()
	hub.connections["c-alice"] = admitted
	hub.connections["c-bob"] = legacy
	hub.mu.Unlock()

	runs := hub.ClankerAgents(now)
	if len(runs) != 2 {
		t.Fatalf("ClankerAgents = %+v, want both live role holders", runs)
	}
	// Sorted by role then login: alice before bob, both scanner.
	byLogin := map[string]FrontendClankerAgent{}
	for _, r := range runs {
		byLogin[r.Login] = r
	}
	if r := byLogin["alice"]; r.Role != "scanner" || !r.Admitted || r.ContributorID != "c-alice" {
		t.Fatalf("admitted Clanker row = %+v, want scanner, admitted, c-alice", r)
	}
	if r := byLogin["bob"]; r.Role != "scanner" || r.Admitted || r.ContributorID != "c-bob" {
		t.Fatalf("ordinary relay row = %+v, want scanner, unadmitted, c-bob", r)
	}

	// A connection with no role is not running a hive agent, whatever else
	// it reports, so it stays out of the list.
	idle := &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: "carol"},
		role:     "",
		lastPong: now,
	}
	hub.mu.Lock()
	hub.connections["c-carol"] = idle
	hub.mu.Unlock()
	if got := hub.ClankerAgents(now); len(got) != 2 {
		t.Fatalf("a role-less relay must not be listed, got %+v", got)
	}

	// The hive's own in-process scanner is a different runner. Building the
	// agent list does not look at Clanker connections at all, so that agent
	// carries no runner marker and the connection is reported only in the
	// separate, connection-keyed list.
	payload := BuildAgentOnlyStatus(governor.State{Mode: "IDLE"}, map[string]*crux.Process{
		"scanner": {State: crux.StateRunning},
	}, s.deps.Config)
	if len(payload.ClankerAgents) != 0 {
		t.Fatalf("an agent-only payload must not invent Clanker runs; got %+v", payload.ClankerAgents)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	if strings.Contains(string(raw), `"runner"`) {
		t.Fatalf("an in-hive agent must never carry a runner label: %s", raw)
	}
}

func TestClankerRevocationDropsLiveConnection(t *testing.T) {
	hub, s := clankerTestHub(t)
	s.deps.Config.Hub.ClankerAgentRoles = []string{"scanner"}
	s.deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "scanner"}}
	now := time.Now()
	conn := &ContributorConnection{
		profile:      &ContributorProfile{GitHubUsername: "alice", TrustTier: "trusted"},
		role:         "scanner",
		clankerAgent: true,
		lastPong:     now,
	}
	hub.mu.Lock()
	hub.connections["c-alice"] = conn
	hub.mu.Unlock()
	if got := hub.ClankerAgents(now); len(got) != 1 {
		t.Fatalf("precondition: ClankerAgents = %+v, want alice", got)
	}

	s.deps.Config.Hub.ClankerAgentGrants = nil
	// Live resolution stops reporting immediately.
	if got := hub.ClankerAgents(now); len(got) != 0 {
		t.Fatalf("revoked grant still reported: %+v", got)
	}
	// The heartbeat helper refuses, and the save path drops the connection.
	if ok, _ := hub.clankerAgentStillAllowed(conn); ok {
		t.Fatal("revoked grant still admits on live re-check")
	}
	hub.RevalidateClankerAgents()
	conn.mu.Lock()
	still := conn.clankerAgent
	conn.mu.Unlock()
	if still {
		t.Fatal("RevalidateClankerAgents left the connection marked Clanker-run")
	}
}

// TestRevokedClankerIsNotRelistedAsOrdinaryRelay: RevalidateClankerAgents
// demotes a revoked Clanker (clankerAgent = false) before its socket is cleaned
// up. The All agents and Doctors lists must not show that connection again as
// an unadmitted relay role holder in that window.
func TestRevokedClankerIsNotRelistedAsOrdinaryRelay(t *testing.T) {
	hub, s := clankerTestHub(t)
	s.deps.Config.Hub.ClankerAgentRoles = []string{"scanner"}
	s.deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "scanner"}}
	now := time.Now()
	conn := &ContributorConnection{
		profile:              &ContributorProfile{GitHubUsername: "alice", TrustTier: "trusted", ContributorID: "c-alice"},
		role:                 "scanner",
		clankerAgent:         true,
		clankerAgentAdmitted: true,
		lastPong:             now,
	}
	hub.mu.Lock()
	hub.connections["c-alice"] = conn
	hub.mu.Unlock()
	if got := hub.ClankerAgents(now); len(got) != 1 || !got[0].Admitted {
		t.Fatalf("precondition: ClankerAgents = %+v, want admitted alice", got)
	}

	s.deps.Config.Hub.ClankerAgentGrants = nil
	hub.RevalidateClankerAgents()
	if got := hub.ClankerAgents(now); len(got) != 0 {
		t.Fatalf("a revoked Clanker was re-listed as an ordinary relay: %+v", got)
	}
}

func TestGrantedReviewerClankerReceivesReviewerWork(t *testing.T) {
	hub, s := clankerTestHub(t)
	cfg := s.deps.Config
	cfg.Agents["reviewer"] = config.AgentConfig{Role: "reviewer", Enabled: true, LaneKeywords: []string{"review"}}
	cfg.Hub.ClankerAgentRoles = []string{"reviewer"}
	cfg.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "reviewer"}}
	setStatusIssues(s,
		map[string]any{"number": float64(1), "title": "ordinary bug", "author": "bob"},
		map[string]any{"number": float64(2), "title": "review the API change", "author": "bob"},
	)
	conn := &ContributorConnection{
		profile:      &ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted"},
		role:         "reviewer",
		clankerAgent: true,
		lastPong:     time.Now(),
	}
	msg := hub.selectTask(conn)
	if msg == nil || msg.Type != "task_assign" {
		t.Fatalf("granted reviewer Clanker received no work: %+v", msg)
	}
	if msg.Number != 2 {
		t.Fatalf("reviewer Clanker should receive reviewer-shaped work (#2), got #%d", msg.Number)
	}
	if msg.Role != "reviewer" {
		t.Fatalf("task payload role = %q, want reviewer", msg.Role)
	}
}

func TestLiveClankerRoleChangeRerunsAdmission(t *testing.T) {
	hub, s := clankerTestHub(t)
	s.deps.Config.Hub.ClankerAgentRoles = []string{"scanner", "reviewer"}
	s.deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "scanner"}}
	conn := &ContributorConnection{
		profile:      &ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted"},
		role:         "scanner",
		clankerAgent: true,
		lastPong:     time.Now(),
	}
	hub.mu.Lock()
	hub.connections["c-alice"] = conn
	hub.mu.Unlock()

	// The grant names scanner only, so a live move to reviewer is refused and
	// the connection keeps the role it was admitted for.
	hub.SetAssignedAgentRole("c-alice", "reviewer", nil)
	conn.mu.Lock()
	role := conn.role
	conn.mu.Unlock()
	if role != "scanner" {
		t.Fatalf("live Clanker role changed to %q without a grant", role)
	}

	// Add the grant and the move applies.
	s.deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{
		{Login: "alice", Role: "scanner"},
		{Login: "alice", Role: "reviewer"},
	}
	hub.SetAssignedAgentRole("c-alice", "reviewer", nil)
	conn.mu.Lock()
	role = conn.role
	conn.mu.Unlock()
	if role != "reviewer" {
		t.Fatalf("live Clanker role change to granted reviewer left role %q", role)
	}
}

func TestClankerAgentSpoofIsInert(t *testing.T) {
	// A connection can only become an ADMITTED Clanker-run agent by passing
	// the grant gate; flipping the wire request on a refused claim never
	// produces a connection, and a connection that was not admitted has
	// clankerAgent false. It is still listed as an ordinary relay holding the
	// role (operator ask, 2026-12), but Admitted stays false, so nothing that
	// reads admission - work selection, revalidation, the sidebar badge - can
	// treat the wire flag as privilege.
	hub, s := clankerTestHub(t)
	s.deps.Config.Hub.ClankerAgentRoles = []string{"scanner"}
	s.deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "scanner"}}
	conn := &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: "alice", TrustTier: "trusted"},
		role:     "scanner",
		lastPong: time.Now(),
	}
	hub.mu.Lock()
	hub.connections["c-x"] = conn
	hub.mu.Unlock()
	got := hub.ClankerAgents(time.Now())
	if len(got) != 1 {
		t.Fatalf("a live relay holding a role must be listed: %+v", got)
	}
	if got[0].Admitted {
		t.Fatalf("a connection not admitted through the Clanker gate reported as admitted: %+v", got[0])
	}
	// The spoof still buys no admission flag on the connection itself, which
	// is what every privileged reader consults.
	conn.mu.Lock()
	admitted := conn.clankerAgent
	conn.mu.Unlock()
	if admitted {
		t.Fatal("a non-admitted connection must not carry the Clanker-run flag")
	}
}

func TestClankerDoctorsListPeopleNotAgentNames(t *testing.T) {
	hub, s := clankerTestHub(t)
	s.deps.Config.Agents["hive-doctor"] = config.AgentConfig{Role: "hive-doctor", Enabled: true}
	s.deps.Config.Hub.ClankerAgentRoles = []string{clankerDoctorRole}
	s.deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: clankerDoctorRole}}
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
