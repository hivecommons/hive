package dashboard

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// Red-team regression pin, surface S08 (dashboard auth and decisions).
//
// Attacker modelled: a hive viewer or a stranger with no session wants the
// row menu's "waive SHA requirement" decision recorded on an issue — the
// override for the SHA-hold gate (api_repo_item_sha_waiver.go). Waiving adds
// the persistent `sha-waived` label, strips `needs-sha` and releases the
// hold at once, so it is a defense-lowering decision executed through the
// hive's own GitHub credentials. The attacker wins if the waiver lands
// without a verified owner identity or a GitHub write-permission holder
// behind the request.
//
// The gate is canToggleRepoHold — the same helper the hold toggle and the
// repo-item decisions use — and those routes are pinned
// (api_repo_item_decision_redteam_test.go and its readrole companion, plus
// TestRepoItemDecisionAuthorizationAndValidation). Nothing pinned the
// sha-waiver route's own wiring: a refactor that dropped its
// canToggleRepoHold call, or exempted its path from roleEnforcement's
// read-only write-gate, would let a reader release SHA holds with no test
// failing. These tests pin the composition for this route: a proofless
// owner claim refused by the handler gate, a downgraded read-only session
// refused through the real serving chain, and the control — a verified
// owner still waiving — so the refusals guard the gate, not a dead route.

// postSHAWaiverAs posts the waive-SHA decision on an item directly to the
// mux with the given identity headers (the handler-layer view the first
// redteam file uses: authenticate never ran, so the headers are exactly
// what a hostile caller reaching the mux could send).
func postSHAWaiverAs(t *testing.T, srv *Server, number int, user, role string, verifiedMarker bool) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/repos/testorg/testrepo/items/"+strconv.Itoa(number)+"/sha-waiver",
		strings.NewReader(`{"waived":true}`))
	req.Header.Set("Content-Type", "application/json")
	if user != "" {
		req.Header.Set("X-Hive-User", user)
	}
	if role != "" {
		req.Header.Set("X-Hive-Role", role)
	}
	if verifiedMarker {
		req.Header.Set(ownerRoleVerifiedHeader, "true")
	}
	w := httptest.NewRecorder()
	srv.mux.ServeHTTP(w, req)
	return w
}

// TestRedTeamSHAWaiverProoflessOwnerClaimRefused: an X-Hive-Role owner
// claim without the verified marker the authenticate middleware mints buys
// nothing on this route (the mock answers read permission for "reader", so
// the refusal is the gate's, not the mock's), and a caller with no identity
// at all is refused before any GitHub permission lookup. Neither refusal
// may leave a label write or a waiver comment behind.
func TestRedTeamSHAWaiverProoflessOwnerClaimRefused(t *testing.T) {
	mock := &repoItemDecisionMock{issueLabels: []string{"needs-sha"}}
	srv := newRepoItemDecisionServer(t, mock)

	w := postSHAWaiverAs(t, srv, 7, "reader", config.RoleOwner, false)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "write permission required") {
		t.Errorf("proofless owner claim: code=%d body=%s, want the write-permission refusal", w.Code, w.Body.String())
	}

	w = postSHAWaiverAs(t, srv, 7, "", "", false)
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "GitHub user session required") {
		t.Errorf("anonymous: code=%d body=%s, want the session refusal", w.Code, w.Body.String())
	}

	if len(mock.added)+len(mock.removed)+len(mock.comments) != 0 {
		t.Fatalf("a refused waiver must write nothing: added=%v removed=%v comments=%v",
			mock.added, mock.removed, mock.comments)
	}
}

// TestRedTeamSHAWaiverReadOnlyViewerRefused: a viewer whose LIVE allowlist
// role is read — the session below was minted at read-write, before the
// downgrade — cannot waive the SHA requirement through the real serving
// chain, and a forged owner role (verified marker included) beside their
// valid session cookie buys nothing: authenticate strips the forged
// headers, resolves the live role, and roleEnforcement's read-only
// write-gate refuses the POST before canToggleRepoHold or any GitHub
// write. The same property is pinned for repo-item decisions by
// TestRedTeamRepoItemDecisionReadOnlyViewerRefused; this pins it for the
// waiver route.
func TestRedTeamSHAWaiverReadOnlyViewerRefused(t *testing.T) {
	mock := &repoItemDecisionMock{issueLabels: []string{"needs-sha"}}
	srv := newRepoItemDecisionServer(t, mock)
	srv.authToken = "shared-secret"
	srv.deps.Config.Dashboard.AuthorizedUsers = []string{"reader:" + config.RoleRead}
	h := decisionChain(srv)
	sid := srv.createUserSession("reader", config.RoleReadWrite)

	req := httptest.NewRequest(http.MethodPost, "/api/repos/testorg/testrepo/items/7/sha-waiver",
		strings.NewReader(`{"waived":true}`))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sid})
	req.Header.Set("X-Hive-User", "reader")
	req.Header.Set("X-Hive-Role", config.RoleOwner)
	req.Header.Set(ownerRoleVerifiedHeader, "true")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "read-only") {
		t.Errorf("read-only viewer: code=%d body=%s, want the read-only write-gate refusal", w.Code, w.Body.String())
	}
	if len(mock.added)+len(mock.removed)+len(mock.comments) != 0 {
		t.Fatalf("a read-only viewer must not cause any GitHub write: added=%v removed=%v comments=%v",
			mock.added, mock.removed, mock.comments)
	}
}

// TestRedTeamSHAWaiverVerifiedOwnerWaives: the control. The same request
// carrying the server-minted verified marker goes through: `sha-waived` is
// added, `needs-sha` comes off, and the waiver note is posted — so the
// refusals above guard the gate, not a dead endpoint.
func TestRedTeamSHAWaiverVerifiedOwnerWaives(t *testing.T) {
	mock := &repoItemDecisionMock{issueLabels: []string{"needs-sha"}}
	srv := newRepoItemDecisionServer(t, mock)

	w := postSHAWaiverAs(t, srv, 7, "maintainer", config.RoleOwner, true)
	if w.Code != http.StatusOK {
		t.Fatalf("verified owner: code=%d body=%s, want the waiver to land", w.Code, w.Body.String())
	}
	if !slices.Contains(mock.added, github.SHAWaivedLabel) {
		t.Errorf("verified owner must add %s: added=%v", github.SHAWaivedLabel, mock.added)
	}
	if !slices.Contains(mock.removed, "needs-sha") {
		t.Errorf("verified owner must release the hold by removing needs-sha: removed=%v", mock.removed)
	}
	if len(mock.comments) == 0 {
		t.Error("verified owner waiver must post the waiver note")
	}
	if !strings.Contains(w.Body.String(), `"waived":true`) {
		t.Errorf("response must report the waiver: %s", w.Body.String())
	}
}
