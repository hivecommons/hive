package dashboard

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// Red-team regression pin, surface S08 (dashboard auth and decisions).
//
// Attacker modelled: a hive user whose LIVE allowlist role is read — for
// example an operator's account just downgraded from read-write, whose 30-day
// session cookie still resolves — records a contributor decision on the
// Management & Operations admin routes (/api/contributors/{id}/trust, .../
// revoke), optionally forging X-Hive-Role and the owner verified marker
// beside their valid session cookie. They win if a trust-tier or grant
// decision is recorded.
//
// The existing pins stop short of this boundary: TestContributorWrite_-
// ReadViewerForbidden drives the handlers with a hand-set X-Hive-Role (the
// middleware chain never runs), and TestContributorAdminRoutes_Anonymous-
// Denied_ContributeFlowReachable proves only the ANONYMOUS refusal through
// the chain. The C5 prefix bug lived twice in exactly this shape — a bare
// HasPrefix("/api/contribute") matching "/api/contributors/..." — and the
// read-only write-gate's isContributeFlow exemption is the second instance of
// that boundary: it must cover ONLY /api/contribute[/...] and never the
// /api/contributors/... admin mutations. Nothing drove a session-authenticated
// read viewer through the real chain (authenticate → roleEnforcement) on this
// boundary until now. These tests run the full Handler() chain: authenticate
// must strip the forged role headers, resolve the caller's LIVE allowlist
// role (a downgrade binds now, not at session expiry), and roleEnforcement
// must refuse the mutation before the handler — and so before any profile
// write. The refusal message ("read-only") is the middleware's, distinct from
// the handler's requireOwnerRole refusal ("owner access required"), so these
// tests pin the gate layer, not the handler backstop.
// api_repo_item_decision_readrole_redteam_test.go pins the same write-gate
// for repo-item decisions.

// TestRedTeamContributorAdminReadOnlySessionRefused: a downgraded viewer
// cannot promote, re-grant or revoke a contributor through the real chain,
// and a forged owner role (with the verified marker) beside their valid
// session cookie buys nothing: the session's live role wins and the
// read-only write-gate refuses the mutation before any profile write.
func TestRedTeamContributorAdminReadOnlySessionRefused(t *testing.T) {
	setupContributeEnv(t)
	if err := saveContributorProfile(&ContributorProfile{
		GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "newcomer",
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	s, deps := apiServer(t)
	s.authToken = "shared-secret" // the spoke has a real auth boundary
	h := s.Handler()
	// The session was minted at read-write, before the downgrade: the frozen
	// role must not outlive the allowlist change.
	sid := s.createUserSession("mallory", config.RoleReadWrite)
	deps.Config.Dashboard.AuthorizedUsers = []string{"mallory:" + config.RoleRead}

	for _, tc := range []struct {
		name, method, path, body string
		forgedRole               string
	}{
		{"trust", http.MethodPut, "/api/contributors/alice/trust", `{"tier":"trusted"}`, ""},
		{"revoke", http.MethodPost, "/api/contributors/alice/revoke", "", ""},
		{"agent-role grants", http.MethodPut, "/api/contributors/c-alice/agent-role-grants", `{"agent_role_grants":["ci-maintainer"]}`, ""},
		{"forged owner role and marker", http.MethodPut, "/api/contributors/alice/trust", `{"tier":"trusted"}`, config.RoleOwner},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sid})
		if tc.forgedRole != "" {
			req.Header.Set("X-Hive-User", "mallory")
			req.Header.Set("X-Hive-Role", tc.forgedRole)
			req.Header.Set(ownerRoleVerifiedHeader, "true")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "read-only") {
			t.Errorf("%s: code=%d body=%s, want the read-only write-gate refusal", tc.name, w.Code, w.Body.String())
		}
	}
	if p := findContributor("c-alice"); p == nil || p.TrustTier != "newcomer" || len(p.AgentRoleGrants) != 0 {
		t.Fatalf("a read-only viewer must not mutate the contributor profile: %+v", p)
	}
}

// TestRedTeamContributorAdminOwnerSessionAllowed: the control. The same
// session, with the live allowlist role raised to owner, passes the
// write-gate and requireOwnerRole and records the trust decision — so the pin
// above guards the gate, not a dead route, and a live role change binds in
// both directions.
func TestRedTeamContributorAdminOwnerSessionAllowed(t *testing.T) {
	setupContributeEnv(t)
	if err := saveContributorProfile(&ContributorProfile{
		GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "newcomer",
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	s, deps := apiServer(t)
	s.authToken = "shared-secret"
	h := s.Handler()
	// Minted at read, before the owner grant: the live allowlist entry must
	// raise the session's authority now, not at expiry.
	sid := s.createUserSession("mallory", config.RoleRead)
	deps.Config.Dashboard.AuthorizedUsers = []string{"mallory:" + config.RoleOwner}

	req := httptest.NewRequest(http.MethodPut, "/api/contributors/alice/trust", strings.NewReader(`{"tier":"trusted"}`))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sid})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("owner trust decision: code=%d body=%s", w.Code, w.Body.String())
	}
	if p := findContributor("c-alice"); p == nil || p.TrustTier != "trusted" {
		t.Fatalf("an owner's trust decision must be recorded: %+v", p)
	}
}
