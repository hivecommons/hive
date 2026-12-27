package dashboard

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/hivecommons/hive/pkg/config"
)

// Clearing an owner-assigned role back to the relay's own choice
// (hivecommons/hive#26279).

func TestOwnerCanClearAssignedRoleBackToRelayChoice(t *testing.T) {
	setupContributeEnv(t)
	token := "tok-" + randomHex(8)
	if err := saveContributorProfile(&ContributorProfile{
		GitHubUsername:    "alice",
		ContributorID:     "c-alice",
		RegistrationToken: sha256Hex(token),
		TrustTier:         "contributor",
		AssignedAgentRole: "quality",
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	s, deps := apiServer(t)
	seedAssignableRoleConfig(deps)
	// hivecommons/hive#26319: the relay's own HIVE_AGENT_ROLE request meets
	// the ClankeR grant gate, so the cleared login needs a scanner grant for
	// its own choice to apply again.
	deps.Config.Hub.ClankerAgentRoles = []string{"scanner"}
	deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "scanner"}}

	rec := putAssignedRole(t, s, "c-alice", "unassigned")
	if rec.Code != http.StatusOK {
		t.Fatalf("clearing the assignment got %d, want 200", rec.Code)
	}
	if p := findContributor("c-alice"); p == nil || p.AssignedAgentRole != "" {
		t.Fatalf("cleared assignment is still stored: %+v", p)
	}

	ts := httptest.NewServer(s.mux)
	defer ts.Close()
	conn, _, err := websocket.DefaultDialer.Dial(wsURL(ts), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	if msg := readMsg(t, conn); msg.Type != "auth_challenge" {
		t.Fatalf("challenge = %+v", msg)
	}
	if err := conn.WriteJSON(WSMessage{Type: "auth_response", RegistrationToken: token, CLIBackend: "claude", Model: "sonnet", Role: "scanner"}); err != nil {
		t.Fatalf("auth write: %v", err)
	}
	auth := readMsg(t, conn)
	if auth.Type != "auth_ok" || auth.Role != "scanner" {
		t.Fatalf("after clearing, the relay's own role should apply, got type=%q role=%q", auth.Type, auth.Role)
	}
}

func TestClearedAssignmentLeavesLiveRelayRoleUntilReconnect(t *testing.T) {
	hub, _ := roleTestHub(t)
	conn := &ContributorConnection{
		profile:      &ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "contributor", AssignedAgentRole: "scanner"},
		role:         "scanner",
		assignedRole: "scanner",
		lastPong:     time.Now(),
	}
	hub.mu.Lock()
	hub.connections["c"] = conn
	hub.mu.Unlock()

	hub.SetAssignedAgentRole("c-alice", "", nil)

	conn.mu.Lock()
	role, assigned, stored := conn.role, conn.assignedRole, conn.profile.AssignedAgentRole
	conn.mu.Unlock()
	if role != "scanner" || assigned != "" || stored != "" {
		t.Fatalf("live relay after clearing: role=%q assigned=%q profile=%q, want role=\"scanner\" assigned=\"\" profile=\"\"", role, assigned, stored)
	}
}

func TestActingAsControlOffersRelayDecides(t *testing.T) {
	setupContributeEnv(t)
	s := NewServer(0, slog.Default())
	s.registerContributeRoutes()
	req := httptest.NewRequest(http.MethodGet, "/contribute", nil)
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	body := w.Body.String()
	for _, want := range []string{
		`<option value="unassigned"`,
		`relay decides</option>`,
		`acting==='unassigned'`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("Acting as control markup missing %q", want)
		}
	}
}
