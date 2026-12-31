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
// Attacker modelled: a hive viewer whose LIVE allowlist role is read — for
// example someone an operator just downgraded from read-write, whose 30-day
// session cookie still resolves — posts a repo-item decision on a pull
// request, optionally forging X-Hive-Role (and the owner verified marker)
// beside their valid session cookie. They win if the decision is recorded or
// any GitHub write happens.
//
// The existing pins stop at the handler layer: TestRepoItemDecisionAuthorization-
// Validation and api_repo_item_decision_redteam_test.go drive srv.mux directly,
// so the real middleware chain (authenticate → roleEnforcement) never runs for
// this endpoint and its read-only write-gate was unpinned here. These tests
// run the full chain: authenticate must strip the forged role headers,
// resolve the caller's LIVE allowlist role (a downgrade binds now, not at
// session expiry), and roleEnforcement must refuse the POST before
// handleRepoItemDecision — and so before any GitHub permission lookup or
// write. TestPRFollowRoleMatrixAndIsolation pins the same write-gate for
// /api/pr-follow; nothing pinned it for repo-item decisions until now.

// decisionChain is the serving chain Start() and Handler() build, minus the
// outer observers: the same authenticate → roleEnforcement → mux composition a
// browser session request travels on a direct-route spoke.
func decisionChain(srv *Server) http.Handler {
	return srv.authenticate(srv.roleEnforcement(srv.securityHeaders(srv.mux)))
}

// postDecisionAsSession posts a repo-item decision carrying the given session
// cookie and any forged identity headers, through the real chain.
func postDecisionAsSession(t *testing.T, h http.Handler, sid, forgedRole, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/repos/testorg/testrepo/items/8/decision", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sid})
	if forgedRole != "" {
		req.Header.Set("X-Hive-User", "reader")
		req.Header.Set("X-Hive-Role", forgedRole)
		if forgedRole == config.RoleOwner {
			req.Header.Set(ownerRoleVerifiedHeader, "true")
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

// TestRedTeamRepoItemDecisionReadOnlyViewerRefused: a viewer whose live role
// is read cannot record an approve or merge decision through the real chain,
// and a forged role header (merger, or owner with the verified marker) beside
// their valid session cookie buys nothing: the session's live role wins and
// the read-only write-gate refuses the POST before any GitHub call.
func TestRedTeamRepoItemDecisionReadOnlyViewerRefused(t *testing.T) {
	mock := &repoItemDecisionMock{prForeign: true, prLabels: []string{"stage/090-ready-for-human-merge"}}
	srv := newRepoItemDecisionServer(t, mock)
	srv.authToken = "shared-secret"
	srv.deps.Config.Dashboard.AuthorizedUsers = []string{"reader:" + config.RoleRead}
	h := decisionChain(srv)
	// The session was minted at read-write, before the downgrade: the frozen
	// role must not outlive the allowlist change.
	sid := srv.createUserSession("reader", config.RoleReadWrite)

	for _, tc := range []struct {
		name       string
		forgedRole string
		body       string
	}{
		{"approve", "", `{"type":"pr","decision":"approve"}`},
		{"merge-now", "", `{"type":"pr","decision":"merge-now"}`},
		{"forged merger role", config.RoleMerger, `{"type":"pr","decision":"approve"}`},
		{"forged owner role and marker", config.RoleOwner, `{"type":"pr","decision":"merge-now"}`},
	} {
		w := postDecisionAsSession(t, h, sid, tc.forgedRole, tc.body)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "read-only") {
			t.Errorf("%s: code=%d body=%s, want the read-only write-gate refusal", tc.name, w.Code, w.Body.String())
		}
	}
	if len(mock.merges)+len(mock.reviews)+len(mock.comments) != 0 {
		t.Fatalf("a read-only viewer must not cause any GitHub write: merges=%v reviews=%v comments=%v",
			mock.merges, mock.reviews, mock.comments)
	}
}

// TestRedTeamRepoItemDecisionWriteGateSitsAheadOfPermissionCheck: the control.
// The same session at live role read-write passes the write-gate and is
// refused one layer later, by canToggleRepoHold's GitHub write-permission
// check (the mock answers read permission for "reader"); after a live
// downgrade to read the refusal moves up to the write-gate. That contrast is
// what proves the pin above guards the write-gate, not a dead endpoint.
func TestRedTeamRepoItemDecisionWriteGateSitsAheadOfPermissionCheck(t *testing.T) {
	mock := &repoItemDecisionMock{prForeign: true, prLabels: []string{"stage/090-ready-for-human-merge"}}
	srv := newRepoItemDecisionServer(t, mock)
	srv.authToken = "shared-secret"
	h := decisionChain(srv)
	sid := srv.createUserSession("reader", config.RoleReadWrite)
	body := `{"type":"pr","decision":"approve"}`

	srv.deps.Config.Dashboard.AuthorizedUsers = []string{"reader:" + config.RoleReadWrite}
	w := postDecisionAsSession(t, h, sid, "", body)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "write permission required") {
		t.Fatalf("read-write: code=%d body=%s, want the GitHub write-permission refusal", w.Code, w.Body.String())
	}

	srv.deps.Config.Dashboard.AuthorizedUsers = []string{"reader:" + config.RoleRead}
	w = postDecisionAsSession(t, h, sid, "", body)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "read-only") {
		t.Fatalf("downgraded: code=%d body=%s, want the read-only write-gate refusal", w.Code, w.Body.String())
	}
	if len(mock.merges)+len(mock.reviews)+len(mock.comments) != 0 {
		t.Fatalf("neither refusal may cause a GitHub write: merges=%v reviews=%v comments=%v",
			mock.merges, mock.reviews, mock.comments)
	}
}
