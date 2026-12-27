package dashboard

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/hivecommons/hive/pkg/config"
)

// A relay that asks for any agent role with HIVE_AGENT_ROLE on a login with
// no owner-assigned role joins the ClankeR grant gate, whatever the role
// (hivecommons/hive#26319, generalising the reviewer-only rule of #26278).

// relayRoleAuth is one relay's role request and the hive config it meets.
type relayRoleAuth struct {
	role         string // the HIVE_AGENT_ROLE the relay asks for
	tier         string // alice's trust tier; empty means trusted
	clankerRoles []string
	grants       []config.ClankerAgentGrant
	seed         func(*Server) // optional: runs after config, before the relay dials
}

// dialRelayAskingRole seeds alice with no owner-assigned role, connects one
// relay that asks for cfg.role, and returns the server and its answer.
func dialRelayAskingRole(t *testing.T, cfg relayRoleAuth) (*Server, WSMessage) {
	t.Helper()
	setupContributeEnv(t)
	token := "tok-" + randomHex(8)
	tier := cfg.tier
	if tier == "" {
		tier = "trusted"
	}
	if err := saveContributorProfile(&ContributorProfile{
		GitHubUsername:    "alice",
		ContributorID:     "c-alice",
		RegistrationToken: sha256Hex(token),
		TrustTier:         tier,
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	s, deps := apiServer(t)
	deps.Config.Agents[cfg.role] = config.AgentConfig{Role: cfg.role, Enabled: true}
	deps.Config.Hub.ClankerAgentRoles = cfg.clankerRoles
	deps.Config.Hub.ClankerAgentGrants = cfg.grants
	if cfg.seed != nil {
		cfg.seed(s)
	}
	ts := httptest.NewServer(s.mux)
	t.Cleanup(ts.Close)
	conn, _, err := websocket.DefaultDialer.Dial(wsURL(ts), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if msg := readMsg(t, conn); msg.Type != "auth_challenge" {
		t.Fatalf("challenge = %+v", msg)
	}
	if err := conn.WriteJSON(WSMessage{Type: "auth_response", RegistrationToken: token, CLIBackend: "claude", Model: "sonnet", Role: cfg.role}); err != nil {
		t.Fatalf("auth write: %v", err)
	}
	return s, readMsg(t, conn)
}

func TestRelayRequestedRoleWithGrantJoinsClankerPath(t *testing.T) {
	s, auth := dialRelayAskingRole(t, relayRoleAuth{
		role:         "scanner",
		clankerRoles: []string{"scanner"},
		grants:       []config.ClankerAgentGrant{{Login: "alice", Role: "scanner"}},
	})
	if auth.Type != "auth_ok" || auth.Role != "scanner" {
		t.Fatalf("a relay asking for scanner with a ClankeR grant should join as scanner, got type=%q role=%q", auth.Type, auth.Role)
	}
	s.contributeHub.mu.RLock()
	defer s.contributeHub.mu.RUnlock()
	if len(s.contributeHub.connections) != 1 {
		t.Fatalf("connections = %d, want 1", len(s.contributeHub.connections))
	}
	for _, c := range s.contributeHub.connections {
		c.mu.Lock()
		role, clanker, byOwner := c.role, c.clankerAgent, c.clankerAgentByOwner
		c.mu.Unlock()
		if role != "scanner" || !clanker || byOwner {
			t.Fatalf("connection role=%q clanker=%v byOwner=%v, want role=scanner clanker=true byOwner=false", role, clanker, byOwner)
		}
	}
}

// scanner is in the default contribute_delegatable_roles, so before #26319
// this relay was admitted on the delegated path with no ClankeR grant. It
// must now be refused with the reason that names the missing grant.
func TestRelayRequestedDelegatableRoleWithoutGrantIsRefused(t *testing.T) {
	s, auth := dialRelayAskingRole(t, relayRoleAuth{
		role:         "scanner",
		clankerRoles: []string{"scanner"},
	})
	if auth.Type != "auth_failed" || !strings.Contains(auth.Reason, "hub.clanker_agent_grants") {
		t.Fatalf("a relay asking for a delegatable role without a ClankeR grant must be refused with the grant reason, got type=%q reason=%q", auth.Type, auth.Reason)
	}
	s.contributeHub.mu.RLock()
	defer s.contributeHub.mu.RUnlock()
	if len(s.contributeHub.connections) != 0 {
		t.Fatalf("a refused role relay must not be registered, got %d connections", len(s.contributeHub.connections))
	}
}

func TestRelayRequestedRoleNotPermittedNamesSetting(t *testing.T) {
	_, auth := dialRelayAskingRole(t, relayRoleAuth{
		role:         "quality",
		clankerRoles: []string{"scanner"},
		grants:       []config.ClankerAgentGrant{{Login: "alice", Role: "quality"}},
	})
	if auth.Type != "auth_failed" || !strings.Contains(auth.Reason, "hub.clanker_agent_roles") {
		t.Fatalf("a relay asking for a role missing from hub.clanker_agent_roles must be refused naming that setting, got type=%q reason=%q", auth.Type, auth.Reason)
	}
}

func TestRelayRequestedRoleBelowTierFloorIsRefused(t *testing.T) {
	_, auth := dialRelayAskingRole(t, relayRoleAuth{
		role:         "scanner",
		tier:         "newcomer",
		clankerRoles: []string{"scanner"},
		grants:       []config.ClankerAgentGrant{{Login: "alice", Role: "scanner"}},
	})
	if auth.Type != "auth_failed" || !strings.Contains(auth.Reason, "trust tier") {
		t.Fatalf("a role relay below the tier floor must be refused naming the tier, got type=%q reason=%q", auth.Type, auth.Reason)
	}
}

// A relay's own role request meets the grant's max_runners at connect time:
// a login already at its cap is refused with the cap reason, not admitted.
func TestRelayRequestedRoleRefusedAtMaxRunners(t *testing.T) {
	_, auth := dialRelayAskingRole(t, relayRoleAuth{
		role:         "scanner",
		clankerRoles: []string{"scanner"},
		grants:       []config.ClankerAgentGrant{{Login: "alice", Role: "scanner", MaxRunners: 1}},
		seed: func(s *Server) {
			registerClankerRunner(s.contributeHub, "alice-1", "alice", "scanner")
		},
	})
	if auth.Type != "auth_failed" || !strings.Contains(auth.Reason, "max_runners") {
		t.Fatalf("refusal should name max_runners, got %+v", auth)
	}
}

// An owner assignment of "none (general work)" moves a live relay admitted
// through its own role's grant off that role and off the ClankeR path at once,
// as it did for a delegated role relay before #26319; it must not wait for a
// reconnect.
func TestOwnerNoneAssignmentMovesGrantedRoleRelayToGeneralWork(t *testing.T) {
	s, auth := dialRelayAskingRole(t, relayRoleAuth{
		role:         "scanner",
		clankerRoles: []string{"scanner"},
		grants:       []config.ClankerAgentGrant{{Login: "alice", Role: "scanner"}},
	})
	if auth.Type != "auth_ok" {
		t.Fatalf("auth = %+v", auth)
	}
	s.contributeHub.SetAssignedAgentRole("c-alice", "none", nil)
	s.contributeHub.mu.RLock()
	defer s.contributeHub.mu.RUnlock()
	if len(s.contributeHub.connections) != 1 {
		t.Fatalf("connections = %d, want 1", len(s.contributeHub.connections))
	}
	for _, c := range s.contributeHub.connections {
		c.mu.Lock()
		role, clanker := c.role, c.clankerAgent
		c.mu.Unlock()
		if role != "" || clanker {
			t.Fatalf("after assigning none: role=%q clanker=%v, want general work off the ClankeR path", role, clanker)
		}
	}
}
