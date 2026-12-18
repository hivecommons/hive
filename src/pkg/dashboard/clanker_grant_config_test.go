package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// clankerGrantServer is a full server (a writable SourcePath, so a PUT really
// saves) whose agents cover the three shapes the role list must handle: a role
// equal to the agent name, a role that differs from the name, and supervisor.
func clankerGrantServer(t *testing.T) *Server {
	t.Helper()
	s := newFullServer(t)
	s.deps.Config.Agents["reviewer"] = config.AgentConfig{Role: "reviewer", Enabled: true}
	s.deps.Config.Agents["scanner"] = config.AgentConfig{Role: "scanner", Enabled: true}
	// A named agent whose Role is the authority: this is the drift that made
	// the Clanker settings refuse a role the hive calls configured.
	s.deps.Config.Agents["quality-lab"] = config.AgentConfig{Role: "quality", Enabled: true}
	return s
}

func decodeGovernorHub(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	hub, ok := body["hub"].(map[string]any)
	if !ok {
		t.Fatalf("GET governor has no hub object: %s", rec.Body.String())
	}
	return hub
}

// The write path must keep both settings: a 200 followed by an empty
// read-back is the defect this pins.
func TestGovernorHubClankerSettingsPersistAndReadBack(t *testing.T) {
	s := clankerGrantServer(t)

	rec := doPut(s, "/api/config/governor/hub", map[string]any{
		"clanker_agent_roles":  []string{"reviewer", "scanner"},
		"clanker_agent_grants": []map[string]string{{"login": "Alice", "role": "scanner"}},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	hub := decodeGovernorHub(t, doGet(s, "/api/config/governor"))
	roles, _ := hub["clanker_agent_roles"].([]any)
	if len(roles) != 2 || roles[0] != "reviewer" || roles[1] != "scanner" {
		t.Fatalf("read-back clanker_agent_roles = %#v, want [reviewer scanner]", hub["clanker_agent_roles"])
	}
	grants, _ := hub["clanker_agent_grants"].([]any)
	if len(grants) != 1 {
		t.Fatalf("read-back clanker_agent_grants = %#v, want one grant", hub["clanker_agent_grants"])
	}
	grant, _ := grants[0].(map[string]any)
	if grant["login"] != "alice" || grant["role"] != "scanner" {
		t.Fatalf("read-back grant = %#v, want alice/scanner", grant)
	}

	// The settings survive a reload, not just the process: the save reached
	// the config source.
	data, err := os.ReadFile(s.deps.Config.SourcePath)
	if err != nil {
		t.Fatalf("read saved config: %v", err)
	}
	for _, want := range []string{"clanker_agent_roles", "clanker_agent_grants", "scanner"} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("saved config is missing %q:\n%s", want, data)
		}
	}
}

// A grant whose role the same save does not permit is refused with a 400 that
// names the role, not silently dropped.
func TestGovernorHubClankerGrantForUnpermittedRoleRefused(t *testing.T) {
	s := clankerGrantServer(t)
	before := len(s.deps.Config.Hub.ClankerAgentGrants)

	rec := doPut(s, "/api/config/governor/hub", map[string]any{
		"clanker_agent_roles":  []string{"reviewer"},
		"clanker_agent_grants": []map[string]string{{"login": "alice", "role": "scanner"}},
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("PUT = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "scanner") || !strings.Contains(rec.Body.String(), "hub.clanker_agent_roles") {
		t.Fatalf("400 must name the role and the setting to change, got %s", rec.Body.String())
	}
	if got := len(s.deps.Config.Hub.ClankerAgentGrants); got != before {
		t.Fatalf("refused save changed grants: %d, want %d", got, before)
	}
	if got := s.deps.Config.Hub.ClankerAgentRoles; len(got) != 0 {
		t.Fatalf("refused save changed roles: %v, want empty", got)
	}
}

func TestGovernorHubClankerSupervisorRefusedInBothLists(t *testing.T) {
	s := clankerGrantServer(t)

	rec := doPut(s, "/api/config/governor/hub", map[string]any{
		"clanker_agent_roles": []string{"supervisor"},
	})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "supervisor") {
		t.Fatalf("roles supervisor: got %d %s, want 400 naming supervisor", rec.Code, rec.Body.String())
	}

	rec = doPut(s, "/api/config/governor/hub", map[string]any{
		"clanker_agent_roles":  []string{"reviewer"},
		"clanker_agent_grants": []map[string]string{{"login": "alice", "role": "supervisor"}},
	})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "supervisor") {
		t.Fatalf("grant supervisor: got %d %s, want 400 naming supervisor", rec.Code, rec.Body.String())
	}
}

// A role must be lower case like the roles a relay claims; a mixed-case value
// is refused with the offending spelling named.
func TestGovernorHubClankerRoleCaseRefused(t *testing.T) {
	s := clankerGrantServer(t)
	rec := doPut(s, "/api/config/governor/hub", map[string]any{
		"clanker_agent_roles": []string{"Reviewer"},
	})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Reviewer") {
		t.Fatalf("got %d %s, want 400 naming Reviewer", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "lower case") {
		t.Fatalf("400 must say what to fix, got %s", rec.Body.String())
	}
}

// AgentConfig.Role, not the map key, decides whether a role is configured, so
// a hive whose quality agent is named quality-lab can still grant quality.
func TestGovernorHubClankerRoleResolvedByAgentRole(t *testing.T) {
	s := clankerGrantServer(t)
	rec := doPut(s, "/api/config/governor/hub", map[string]any{
		"clanker_agent_roles": []string{"quality"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT quality = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	hub := decodeGovernorHub(t, doGet(s, "/api/config/governor"))
	roles, _ := hub["clanker_agent_roles"].([]any)
	if len(roles) != 1 || roles[0] != "quality" {
		t.Fatalf("read-back roles = %#v, want [quality]", hub["clanker_agent_roles"])
	}
}

// A save that cannot reach disk must not answer 200 and leave the new values
// in memory: that is the silent success the deployed build showed.
func TestGovernorHubClankerSettingsFailedSaveIsRefused(t *testing.T) {
	s := clankerGrantServer(t)
	s.deps.Config.Hub.ClankerAgentRoles = []string{"reviewer"}
	s.deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "bob", Role: "reviewer"}}
	unwritableConfig(t, s.deps.Config)

	rec := doPut(s, "/api/config/governor/hub", map[string]any{
		"clanker_agent_roles":  []string{"scanner"},
		"clanker_agent_grants": []map[string]string{{"login": "alice", "role": "scanner"}},
	})
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("PUT = %d, want 500 on a failed save: %s", rec.Code, rec.Body.String())
	}
	if got := s.deps.Config.Hub.ClankerAgentRoles; len(got) != 1 || got[0] != "reviewer" {
		t.Fatalf("failed save left roles = %v, want [reviewer]", got)
	}
	if got := s.deps.Config.Hub.ClankerAgentGrants; len(got) != 1 || got[0].Login != "bob" {
		t.Fatalf("failed save left grants = %v, want bob/reviewer", got)
	}
}

// The selectable list is every configured, enabled role except supervisor,
// resolved by Role with the agent name as the fallback.
func TestClankerAgentRoleChoicesConfiguredEnabledExcludesSupervisor(t *testing.T) {
	s := clankerGrantServer(t)
	hub := decodeGovernorHub(t, doGet(s, "/api/config/governor"))
	available, _ := hub["clanker_agent_roles_available"].([]any)
	got := make([]string, 0, len(available))
	for _, v := range available {
		got = append(got, v.(string))
	}
	if !clankerListContains(got, "scanner") || !clankerListContains(got, "reviewer") || !clankerListContains(got, "quality") {
		t.Fatalf("available = %v, want scanner, reviewer and quality", got)
	}
	if clankerListContains(got, "supervisor") {
		t.Fatalf("available = %v, supervisor must never be selectable", got)
	}
}

// A non-owner cannot write a grant through the settings path the card uses.
func TestGovernorHubClankerGrantWriteRefusedForNonOwner(t *testing.T) {
	s := clankerGrantServer(t)
	body := `{"clanker_agent_roles":["reviewer"],"clanker_agent_grants":[{"login":"alice","role":"reviewer"}]}`
	for _, role := range []string{"read", "read-write", ""} {
		req := httptest.NewRequest(http.MethodPut, "/api/config/governor/hub", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if role != "" {
			req.Header.Set("X-Hive-Role", role)
		}
		rec := httptest.NewRecorder()
		s.mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("role %q: PUT = %d, want 403", role, rec.Code)
		}
	}
	if len(s.deps.Config.Hub.ClankerAgentGrants) != 0 {
		t.Fatalf("a refused write changed grants: %v", s.deps.Config.Hub.ClankerAgentGrants)
	}
}

// An owner sees the card data; any other viewer is not sent it at all, so the
// card has nothing to offer.
func TestContributorsListClankerCardDataOwnerOnly(t *testing.T) {
	s := clankerGrantServer(t)
	t.Setenv("HIVE_CONTRIBUTORS_DIR", t.TempDir())
	s.deps.Config.Hub.ClankerAgentRoles = []string{"reviewer", "scanner"}
	s.deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "reviewer"}}
	writeContributorProfileForTest(t, &ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted"})

	ownerReq := httptest.NewRequest(http.MethodGet, "/api/contributors", nil)
	ownerReq.Header.Set("X-Hive-Role", "owner")
	ownerReq.Header.Set(ownerRoleVerifiedHeader, "true")
	ownerRec := httptest.NewRecorder()
	s.mux.ServeHTTP(ownerRec, ownerReq)
	if ownerRec.Code != http.StatusOK {
		t.Fatalf("owner GET = %d: %s", ownerRec.Code, ownerRec.Body.String())
	}
	var ownerBody map[string]any
	if err := json.Unmarshal(ownerRec.Body.Bytes(), &ownerBody); err != nil {
		t.Fatalf("decode owner body: %v", err)
	}
	block, ok := ownerBody["clanker_agent"].(map[string]any)
	if !ok {
		t.Fatalf("owner response has no clanker_agent block: %s", ownerRec.Body.String())
	}
	grants, _ := block["grants"].(map[string]any)
	roles, _ := grants["alice"].([]any)
	if len(roles) != 1 || roles[0] != "reviewer" {
		t.Fatalf("card grants = %#v, want alice:[reviewer]", block["grants"])
	}
	floors, _ := block["role_floors"].(map[string]any)
	if floors["reviewer"] != "trusted" || floors["scanner"] != "contributor" {
		t.Fatalf("role_floors = %#v, want reviewer trusted and scanner contributor", block["role_floors"])
	}

	for _, role := range []string{"read", "read-write"} {
		req := httptest.NewRequest(http.MethodGet, "/api/contributors", nil)
		req.Header.Set("X-Hive-Role", role)
		rec := httptest.NewRecorder()
		s.mux.ServeHTTP(rec, req)
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode %s body: %v", role, err)
		}
		if _, ok := body["clanker_agent"]; ok {
			t.Fatalf("role %q was sent the owner-only clanker_agent block", role)
		}
	}
}

// A below-floor identity is refused at admission even with a grant, and is
// admitted once the tier reaches the role's floor.
func TestClankerBelowFloorAdmittedOnlyAfterTierRises(t *testing.T) {
	hub, _ := covK2Hub(t)
	cfg := hub.server.deps.Config
	cfg.Agents["reviewer"] = config.AgentConfig{Role: "reviewer", Enabled: true}
	cfg.Agents["scanner"] = config.AgentConfig{Role: "scanner", Enabled: true}
	cfg.Hub.ClankerAgentRoles = []string{"reviewer", "scanner"}
	cfg.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{
		{Login: "newbie", Role: "reviewer"},
		{Login: "newbie", Role: "scanner"},
	}

	profile := &ContributorProfile{GitHubUsername: "newbie", ContributorID: "c-newbie", TrustTier: "newcomer"}
	conn := &ContributorConnection{profile: profile}
	if ok, _ := hub.roleClaimAllowedForRunner(conn, "reviewer", true); ok {
		t.Fatal("newcomer admitted to reviewer; reviewer's floor is trusted")
	}
	if ok, _ := hub.roleClaimAllowedForRunner(conn, "scanner", true); ok {
		t.Fatal("newcomer admitted to scanner; scanner's floor is contributor")
	}

	profile.TrustTier = "contributor"
	if ok, reason := hub.roleClaimAllowedForRunner(conn, "scanner", true); !ok {
		t.Fatalf("contributor refused scanner: %s", reason)
	}
	if ok, _ := hub.roleClaimAllowedForRunner(conn, "reviewer", true); ok {
		t.Fatal("contributor admitted to reviewer; reviewer's floor is trusted")
	}

	profile.TrustTier = "trusted"
	if ok, reason := hub.roleClaimAllowedForRunner(conn, "reviewer", true); !ok {
		t.Fatalf("trusted contributor refused reviewer: %s", reason)
	}
}

func clankerListContains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}
