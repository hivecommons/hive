package dashboard

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/hivecommons/hive/pkg/config"
)

// A relay that asks for reviewer itself (HIVE_AGENT_ROLE=reviewer) on a login
// with no owner-assigned role (hivecommons/hive#26278; since #26319 every
// role request takes this same ClankeR grant gate).

// dialRelayAsReviewer seeds alice with no owner-assigned role, connects one
// relay that asks for the reviewer role, and returns the server's answer.
func dialRelayAsReviewer(t *testing.T, grants []config.ClankerAgentGrant) (*Server, WSMessage) {
	t.Helper()
	setupContributeEnv(t)
	token := "tok-" + randomHex(8)
	if err := saveContributorProfile(&ContributorProfile{
		GitHubUsername:    "alice",
		ContributorID:     "c-alice",
		RegistrationToken: sha256Hex(token),
		TrustTier:         "trusted",
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	s, deps := apiServer(t)
	deps.Config.Agents["reviewer"] = config.AgentConfig{Role: "reviewer", Enabled: true}
	deps.Config.Hub.ClankerAgentRoles = []string{"reviewer"}
	deps.Config.Hub.ClankerAgentGrants = grants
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
	if err := conn.WriteJSON(WSMessage{Type: "auth_response", RegistrationToken: token, CLIBackend: "claude", Model: "sonnet", Role: "reviewer"}); err != nil {
		t.Fatalf("auth write: %v", err)
	}
	return s, readMsg(t, conn)
}

func TestRelayRequestedReviewerWithGrantJoinsClankerPath(t *testing.T) {
	s, auth := dialRelayAsReviewer(t, []config.ClankerAgentGrant{{Login: "alice", Role: "reviewer"}})
	if auth.Type != "auth_ok" || auth.Role != "reviewer" {
		t.Fatalf("a relay asking for reviewer with a ClankeR grant should join as reviewer, got type=%q role=%q", auth.Type, auth.Role)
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
		if role != "reviewer" || !clanker || byOwner {
			t.Fatalf("connection role=%q clanker=%v byOwner=%v, want role=reviewer clanker=true byOwner=false", role, clanker, byOwner)
		}
	}
}

func TestRelayRequestedReviewerWithoutGrantIsRefusedWithGrantReason(t *testing.T) {
	s, auth := dialRelayAsReviewer(t, nil)
	if auth.Type != "auth_failed" || !strings.Contains(auth.Reason, "hub.clanker_agent_grants") {
		t.Fatalf("a relay asking for reviewer without a ClankeR grant must be refused with the grant reason, got type=%q reason=%q", auth.Type, auth.Reason)
	}
	s.contributeHub.mu.RLock()
	defer s.contributeHub.mu.RUnlock()
	if len(s.contributeHub.connections) != 0 {
		t.Fatalf("a refused role relay must not be registered, got %d connections", len(s.contributeHub.connections))
	}
}
