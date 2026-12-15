package dashboard

import (
	"slices"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// repository.clanker_requested round-trips through the Repos save the
// dashboard's repository rows use: the owner sets an action and a tier set
// on one repository, then clears them, and the config follows. A read-write
// member's confirm is refused by the endpoint.
func TestAdminMCPClankerRepoOpRoundTripsThroughTheReposSave(t *testing.T) {
	t.Setenv("HIVE_ADMIN_MCP_ENABLE_WRITES", "1")
	t.Setenv("HIVE_ADMIN_MCP_PENDING_FILE", t.TempDir()+"/pending.json")
	srv := newFullServer(t)
	srv.authToken = "secret"
	h := srv.authenticate(srv.roleEnforcement(srv.securityHeaders(srv.mux)))
	member := adminMCPAs(t, h, map[string]string{"X-Hive-User": "alice", "X-Hive-Role": config.RoleReadWrite, proxyAuthHeader: "secret"})
	owner := adminMCPAs(t, h, map[string]string{"Authorization": "Bearer secret"})
	preview := func(args string) string {
		return `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"write_preview","arguments":{"operation":"repository.clanker_requested","args":` + args + `}}}`
	}
	confirm := func(id string) string {
		return `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"write_confirm","arguments":{"confirmation_id":"` + id + `"}}}`
	}
	setClose := `{"repo":"testrepo","action":"close","approved_tiers":["merger"]}`

	if got := member(confirm(confirmationID(t, member(preview(setClose))))); !strings.Contains(got, "owner access required") {
		t.Fatalf("a read-write member's confirm = %s, want the endpoint's owner refusal", got)
	}
	if p := srv.deps.Config.ClankerRequestedPolicyForRepo("testrepo"); p.Action == config.ClankerActionClose {
		t.Fatal("a refused write set testrepo to close")
	}

	if got := owner(confirm(confirmationID(t, owner(preview(setClose))))); !strings.Contains(got, `"write_result"`) {
		t.Fatalf("the owner's confirm = %s", got)
	}
	p := srv.deps.Config.ClankerRequestedPolicyForRepo("testrepo")
	if p.Action != config.ClankerActionClose || !slices.Equal(p.ApprovedTiers, []string{"merger"}) {
		t.Fatalf("testrepo policy = %+v, want close with [merger]", p)
	}

	clearPreview := owner(preview(`{"repo":"testrepo","clear":true}`))
	if !strings.Contains(clearPreview, "Widening: authors are treated more leniently") {
		t.Fatalf("clearing a close override is not flagged as widening: %s", clearPreview)
	}
	if got := owner(confirm(confirmationID(t, clearPreview))); !strings.Contains(got, `"write_result"`) {
		t.Fatalf("the owner's clear = %s", got)
	}
	if rp, ok := srv.deps.Config.RepoPolicyFor("testrepo"); ok && (rp.ClankerRequestedAction != nil || rp.ClankerRequestedApprovedTiers != nil) {
		t.Fatalf("clear left testrepo overrides: action %v tiers %v", rp.ClankerRequestedAction, rp.ClankerRequestedApprovedTiers)
	}
}
