package dashboard

import (
	"net/http"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// clankerRunnerGate asks the admission gate every ClankeR path shares whether
// a trusted contributor may run role in a ClankeR.
func clankerRunnerGate(s *Server, login, role string) (bool, string) {
	h := &ContributeWSHub{server: s, logger: s.logger}
	conn := &ContributorConnection{profile: &ContributorProfile{GitHubUsername: login, ContributorID: "c-" + login, TrustTier: "trusted"}}
	return h.roleClaimAllowedForRunner(conn, role, true)
}

// The adjudicator agent runs the reviewer role under its own name. A farm that
// claims role "adjudicator" must find it in the settings list with its lane,
// be refused until the role is permitted AND granted, and pass once both are
// written through the same PUT the settings view uses.
func TestClankerAdjudicatorIsOfferedPermittedAndGrantedByName(t *testing.T) {
	s := clankerGrantServer(t)
	s.deps.Config.Agents["adjudicator"] = config.AgentConfig{Role: "reviewer", Enabled: true}
	const login = "alice"

	hub := decodeGovernorHub(t, doGet(s, "/api/config/governor"))
	available, _ := hub["clanker_agent_roles_available"].([]any)
	listed := false
	for _, v := range available {
		if v == "adjudicator" {
			listed = true
		}
	}
	if !listed {
		t.Fatalf("available = %v, want adjudicator offered under its own name", available)
	}
	lanes, _ := hub["clanker_agent_role_lanes"].(map[string]any)
	lane, _ := lanes["adjudicator"].(map[string]any)
	if lane["lane"] != string(clankerLaneAdjudication) {
		t.Fatalf("adjudicator lane = %v, want %s (the agent named adjudicator adjudicates, whatever its Role)", lanes["adjudicator"], clankerLaneAdjudication)
	}
	if never, _ := hub["clanker_agent_roles_never_runnable"].(map[string]any); never[config.ClankerRoleSupervisor] == nil {
		t.Fatalf("never-runnable rule = %v, want supervisor named", hub["clanker_agent_roles_never_runnable"])
	}

	if ok, reason := clankerRunnerGate(s, login, "adjudicator"); ok || !strings.Contains(reason, "hub.clanker_agent_roles") {
		t.Fatalf("available must not mean permitted: ok=%v reason=%q", ok, reason)
	}

	rec := doPut(s, "/api/config/governor/hub", map[string]any{"clanker_agent_roles": []string{"adjudicator"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("permit adjudicator: PUT = %d: %s", rec.Code, rec.Body.String())
	}
	if ok, reason := clankerRunnerGate(s, login, "adjudicator"); ok || !strings.Contains(reason, "hub.clanker_agent_grants") {
		t.Fatalf("permitted must still need a grant: ok=%v reason=%q", ok, reason)
	}

	rec = doPut(s, "/api/config/governor/hub", map[string]any{
		"clanker_agent_roles":  []string{"adjudicator"},
		"clanker_agent_grants": []map[string]string{{"login": login, "role": "adjudicator"}},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("grant adjudicator: PUT = %d: %s", rec.Code, rec.Body.String())
	}
	if ok, reason := clankerRunnerGate(s, login, "adjudicator"); !ok {
		t.Fatalf("permitted and granted adjudicator must pass the gate: %q", reason)
	}
	// The grant is for adjudicator only: it never admits the reviewer role.
	if ok, _ := clankerRunnerGate(s, login, "reviewer"); ok {
		t.Fatal("an adjudicator grant must not admit reviewer")
	}
	if ok, _ := clankerRunnerGate(s, "bob", "adjudicator"); ok {
		t.Fatal("alice's grant must not admit bob")
	}
}

// Removing an agent takes its role out of the choice list, reports the
// permission and grant it left behind as orphans, and refuses the gate with a
// reason that says the agent is gone rather than calling the role unknown.
func TestClankerRemovedAgentIsOrphanedAndRefused(t *testing.T) {
	s := clankerGrantServer(t)
	const role = "release-notes"
	const login = "alice"
	s.deps.Config.Agents[role] = config.AgentConfig{Enabled: true}
	rec := doPut(s, "/api/config/governor/hub", map[string]any{
		"clanker_agent_roles":  []string{role, "scanner"},
		"clanker_agent_grants": []map[string]string{{"login": login, "role": role}},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT = %d: %s", rec.Code, rec.Body.String())
	}
	if ok, reason := clankerRunnerGate(s, login, role); !ok {
		t.Fatalf("a user-added agent, permitted and granted, must pass: %q", reason)
	}
	hub := decodeGovernorHub(t, doGet(s, "/api/config/governor"))
	lanes, _ := hub["clanker_agent_role_lanes"].(map[string]any)
	lane, _ := lanes[role].(map[string]any)
	if lane["lane"] != string(clankerLaneIssues) {
		t.Fatalf("user-added agent lane = %v, want the default %s", lanes[role], clankerLaneIssues)
	}
	if orphans, _ := hub["clanker_agent_orphans"].(map[string]any); len(orphans["roles"].([]any)) != 0 || len(orphans["grants"].([]any)) != 0 {
		t.Fatalf("orphans = %v, want none while the agent exists", orphans)
	}

	delete(s.deps.Config.Agents, role)

	hub = decodeGovernorHub(t, doGet(s, "/api/config/governor"))
	available, _ := hub["clanker_agent_roles_available"].([]any)
	for _, v := range available {
		if v == role {
			t.Fatalf("available = %v, a removed agent must not be offered", available)
		}
	}
	orphans, _ := hub["clanker_agent_orphans"].(map[string]any)
	orphanRoles, _ := orphans["roles"].([]any)
	orphanGrants, _ := orphans["grants"].([]any)
	if len(orphanRoles) != 1 || orphanRoles[0] != role {
		t.Fatalf("orphan roles = %v, want [%s]", orphans["roles"], role)
	}
	if len(orphanGrants) != 1 {
		t.Fatalf("orphan grants = %v, want the one grant for %s", orphans["grants"], role)
	}
	ok, reason := clankerRunnerGate(s, login, role)
	if ok || !strings.Contains(reason, "not configured on this hive") || !strings.Contains(reason, role) {
		t.Fatalf("removed agent: ok=%v reason=%q, want a refusal naming the role and that it is not configured", ok, reason)
	}
	// A role nobody ever permitted keeps the plain unknown-role answer.
	if ok, reason := clankerRunnerGate(s, login, "never-existed"); ok || !strings.Contains(reason, "unknown agent role") {
		t.Fatalf("never-permitted role: ok=%v reason=%q, want unknown agent role", ok, reason)
	}
	// An unrelated save still works with the orphan in place, and clearing it
	// empties the report.
	rec = doPut(s, "/api/config/governor/hub", map[string]any{"clanker_agent_roles": []string{role, "scanner", "reviewer"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("a save carrying the stored orphan must pass: PUT = %d: %s", rec.Code, rec.Body.String())
	}
	rec = doPut(s, "/api/config/governor/hub", map[string]any{
		"clanker_agent_roles":  []string{"scanner", "reviewer"},
		"clanker_agent_grants": []map[string]string{},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("clearing the orphan: PUT = %d: %s", rec.Code, rec.Body.String())
	}
	hub = decodeGovernorHub(t, doGet(s, "/api/config/governor"))
	orphans, _ = hub["clanker_agent_orphans"].(map[string]any)
	if r, _ := orphans["roles"].([]any); len(r) != 0 {
		t.Fatalf("orphan roles after clearing = %v, want none", r)
	}
}
