package dashboard

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// Red-team regression pin, surface S08 (dashboard auth and decisions).
//
// Attacker modelled: a hive user whose GitHub identity legitimately holds
// write permission on the repository — enough to pass canToggleRepoHold and
// reach the decision switch — claims the owner ROLE in the request headers
// and posts a merge-now or queue-merge decision. The authenticate middleware
// mints X-Hive-Owner-Role-Verified only for identities it proved itself (a
// live allowlist session, a proxy-proof-verified hub identity, or the shared
// internal token), so an owner claim arriving without that proof must not
// buy merge authority: repoItemMergeDecisionAllowed must refuse it before
// any GitHub write happens. agent_control_owner_gate_6557_test.go pins the
// same property for agent control; TestRepoItemDecisionMergeDecisionsGuard
// pins the plain-writer refusal; nothing pinned the proofless owner claim on
// this endpoint until now.
//
// The attacker wins if a stranger (no verified owner identity, no merger
// role) records a merge decision. These tests pin that they cannot.

// TestRedTeamRepoItemDecisionProoflessOwnerRefused: an X-Hive-Role owner
// claim without the verified header the middleware mints is refused with 403
// on both merge decisions, and the refusal stops before any GitHub write.
func TestRedTeamRepoItemDecisionProoflessOwnerRefused(t *testing.T) {
	mock := &repoItemDecisionMock{prForeign: true, prLabels: []string{"stage/090-ready-for-human-merge"}}
	srv := newRepoItemDecisionServer(t, mock)
	for _, decision := range []string{"merge-now", "queue-merge"} {
		w := postRepoItemDecisionAs(t, srv, 8, "writer", config.RoleOwner, `{"decision":"`+decision+`","type":"pr"}`)
		if w.Code != http.StatusForbidden {
			t.Errorf("%s with a proofless owner claim: code=%d body=%s", decision, w.Code, w.Body.String())
		}
		if !strings.Contains(w.Body.String(), "merger or owner access required") {
			t.Errorf("%s refusal must name the access required: %s", decision, w.Body.String())
		}
	}
	if len(mock.merges)+len(mock.reviews)+len(mock.comments) != 0 {
		t.Fatalf("a proofless owner claim must stop before any GitHub write: merges=%v reviews=%v comments=%v",
			mock.merges, mock.reviews, mock.comments)
	}
}

// TestRedTeamRepoItemDecisionVerifiedOwnerMerges: the control. The same
// request carrying the proof the middleware mints goes through and merges, so
// the pin above guards the owner proof, not the merge itself.
func TestRedTeamRepoItemDecisionVerifiedOwnerMerges(t *testing.T) {
	mock := &repoItemDecisionMock{prForeign: true, prLabels: []string{"stage/090-ready-for-human-merge"}}
	srv := newRepoItemDecisionServer(t, mock)

	req := httptest.NewRequest(http.MethodPost, "/api/repos/testorg/testrepo/items/"+strconv.Itoa(8)+"/decision",
		strings.NewReader(`{"decision":"merge-now","type":"pr","comment":"release notes look right"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hive-User", "writer")
	req.Header.Set("X-Hive-Role", config.RoleOwner)
	req.Header.Set(ownerRoleVerifiedHeader, "true")
	w := httptest.NewRecorder()
	srv.mux.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("merge-now with a verified owner: code=%d body=%s", w.Code, w.Body.String())
	}
	if len(mock.merges) != 1 {
		t.Fatalf("a verified owner's merge-now must merge exactly once: %v", mock.merges)
	}
}
