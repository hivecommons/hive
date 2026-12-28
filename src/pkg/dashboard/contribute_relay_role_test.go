package dashboard

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// An owner can give one relay of a contributor a role of its own from its
// card, and still set the role of all of the contributor's relays at once.

func putAgentRoleBody(t *testing.T, s *Server, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, "/api/contributors/c-alice/agent-role", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	markOwnerRequest(req)
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	return rec
}

// relayRoleServer has alice with three connected relays: "one", "two" and one
// without a name. All of them have the role scanner from the owner.
func relayRoleServer(t *testing.T) (*Server, map[string]*ContributorConnection) {
	t.Helper()
	setupContributeEnv(t)
	seed := ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "contributor", AssignedAgentRole: "scanner"}
	stored := seed
	if err := saveContributorProfile(&stored); err != nil {
		t.Fatalf("seed: %v", err)
	}
	s, deps := apiServer(t)
	seedAssignableRoleConfig(deps)
	conns := map[string]*ContributorConnection{}
	s.contributeHub.mu.Lock()
	for _, name := range []string{"one", "two", ""} {
		profile := seed
		c := &ContributorConnection{connID: "conn-" + name, session: name, profile: &profile, role: "scanner", assignedRole: "scanner", lastPong: time.Now()}
		conns[name] = c
		s.contributeHub.connections[c.connID] = c
	}
	s.contributeHub.mu.Unlock()
	return s, conns
}

func liveRoles(conns map[string]*ContributorConnection) string {
	var out []string
	for _, name := range []string{"one", "two", ""} {
		c := conns[name]
		c.mu.Lock()
		out = append(out, fmt.Sprintf("%q=%q", name, c.role))
		c.mu.Unlock()
	}
	return strings.Join(out, " ")
}

func TestOwnerRoleForOneRelayLeavesTheOthers(t *testing.T) {
	s, conns := relayRoleServer(t)
	if rec := putAgentRoleBody(t, s, `{"agent_role":"quality","relay_key":"`+fleetRelayKey("conn-one")+`"}`); rec.Code != http.StatusOK {
		t.Fatalf("role for one relay got %d: %s", rec.Code, rec.Body.String())
	}
	if got, want := liveRoles(conns), `"one"="quality" "two"="scanner" ""="scanner"`; got != want {
		t.Errorf("live roles after choosing quality for relay one = %s, want %s", got, want)
	}
	// Every live relay holds a copy of the profile and may save it later, so
	// all of the copies need the new entry.
	for name, c := range conns {
		c.mu.Lock()
		raw, _ := json.Marshal(c.profile)
		c.mu.Unlock()
		if !strings.Contains(string(raw), `"relay_agent_roles":{"one":"quality"}`) {
			t.Errorf("the profile copy of relay %q does not have the role of relay one", name)
		}
	}
	raw, _ := json.Marshal(findContributor("c-alice"))
	if !strings.Contains(string(raw), `"assigned_agent_role":"scanner"`) {
		t.Errorf("the role for all relays changed with one relay's role")
	}

	if rec := putAgentRoleBody(t, s, `{"agent_role":"none"}`); rec.Code != http.StatusOK {
		t.Fatalf("role for all relays got %d: %s", rec.Code, rec.Body.String())
	}
	if got, want := liveRoles(conns), `"one"="" "two"="" ""=""`; got != want {
		t.Errorf("live roles after choosing general work for all relays = %s, want %s", got, want)
	}
	if raw, _ = json.Marshal(findContributor("c-alice")); strings.Contains(string(raw), "relay_agent_roles") {
		t.Errorf("a role for all relays did not clear the single-relay roles")
	}
}

// A person with a single relay can use either choice; both change that relay.
func TestOwnerRoleWithASingleRelay(t *testing.T) {
	for _, name := range []string{"one", ""} {
		s, conns := relayRoleServer(t)
		s.contributeHub.mu.Lock()
		for other, c := range conns {
			if other != name {
				delete(s.contributeHub.connections, c.connID)
			}
		}
		s.contributeHub.mu.Unlock()
		role := func() string {
			conns[name].mu.Lock()
			defer conns[name].mu.Unlock()
			return conns[name].role
		}
		if name != "" {
			if rec := putAgentRoleBody(t, s, `{"agent_role":"quality","relay_key":"`+fleetRelayKey("conn-"+name)+`"}`); rec.Code != http.StatusOK || role() != "quality" {
				t.Errorf("this relay only: status %d, role %q, want quality", rec.Code, role())
			}
		}
		if rec := putAgentRoleBody(t, s, `{"agent_role":"none"}`); rec.Code != http.StatusOK || role() != "" {
			t.Errorf("all relays, relay named %q: status %d, role %q, want general work", name, rec.Code, role())
		}
	}
}

func TestOwnerRoleForOneRelayRefusals(t *testing.T) {
	s, conns := relayRoleServer(t)
	for _, tc := range []struct {
		name, body string
		want       int
	}{
		{"a relay that reconnected", `{"agent_role":"quality","relay_key":"gone"}`, http.StatusConflict},
		{"a relay without a name", `{"agent_role":"quality","relay_key":"` + fleetRelayKey("conn-") + `"}`, http.StatusBadRequest},
		{"a bad session name", `{"agent_role":"quality","session":"a b"}`, http.StatusBadRequest},
		{"a role that is not assignable", `{"agent_role":"supervisor","session":"one"}`, http.StatusBadRequest},
	} {
		if rec := putAgentRoleBody(t, s, tc.body); rec.Code != tc.want {
			t.Errorf("%s got %d, want %d", tc.name, rec.Code, tc.want)
		}
	}
	if got, want := liveRoles(conns), `"one"="scanner" "two"="scanner" ""="scanner"`; got != want {
		t.Errorf("live roles after refused requests = %s, want %s", got, want)
	}
}

func TestRelayRoleAppliesWhenThatRelayConnects(t *testing.T) {
	setupContributeEnv(t)
	token := "tok-" + randomHex(8)
	if err := saveContributorProfile(&ContributorProfile{
		GitHubUsername: "alice", ContributorID: "c-alice", RegistrationToken: sha256Hex(token),
		TrustTier: "contributor", AssignedAgentRole: "scanner",
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	s, deps := apiServer(t)
	seedAssignableRoleConfig(deps)
	for _, body := range []string{`{"agent_role":"quality","session":"one"}`, `{"agent_role":"unassigned","session":"own"}`} {
		if rec := putAgentRoleBody(t, s, body); rec.Code != http.StatusOK {
			t.Fatalf("%s got %d: %s", body, rec.Code, rec.Body.String())
		}
	}
	ts := httptest.NewServer(s.mux)
	defer ts.Close()
	for _, tc := range []struct{ session, want string }{{"one", "quality"}, {"two", "scanner"}, {"", "scanner"}, {"own", ""}} {
		conn, _, err := websocket.DefaultDialer.Dial(wsURL(ts), nil)
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		if msg := readMsg(t, conn); msg.Type != "auth_challenge" {
			t.Fatalf("challenge = %+v", msg)
		}
		if err := conn.WriteJSON(WSMessage{Type: "auth_response", RegistrationToken: token, CLIBackend: "claude", Model: "sonnet", Session: tc.session}); err != nil {
			t.Fatalf("auth write: %v", err)
		}
		if auth := readMsg(t, conn); auth.Type != "auth_ok" || auth.Role != tc.want {
			t.Errorf("relay %q connected with type=%q role=%q, want role %q", tc.session, auth.Type, auth.Role, tc.want)
		}
		conn.Close()
	}
}

func TestGrantInUseByOneRelayIsKept(t *testing.T) {
	setupContributeEnv(t)
	if err := saveContributorProfile(&ContributorProfile{
		GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted", AgentRoleGrants: []string{"ci-maintainer"},
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	s, deps := apiServer(t)
	seedAssignableRoleConfig(deps)
	if rec := putAgentRoleBody(t, s, `{"agent_role":"ci-maintainer","session":"one"}`); rec.Code != http.StatusOK {
		t.Fatalf("role for one relay got %d: %s", rec.Code, rec.Body.String())
	}
	// A second relay moves on; relay one still needs the grant.
	if rec := putAgentRoleBody(t, s, `{"agent_role":"none","session":"two"}`); rec.Code != http.StatusOK {
		t.Fatalf("role for a second relay got %d: %s", rec.Code, rec.Body.String())
	}
	req := httptest.NewRequest(http.MethodPut, "/api/contributors/c-alice/agent-role-grants", strings.NewReader(`{"agent_role_grants":[]}`))
	req.Header.Set("Content-Type", "application/json")
	markOwnerRequest(req)
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !hasAgentRoleGrant(findContributor("c-alice"), "ci-maintainer") {
		t.Errorf("the grant that relay one's role needs was removed (status %d)", rec.Code)
	}
}

func TestActingAsMenuSeparatesThisRelayFromAllRelays(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	s, _ := relayRoleServer(t)
	if rec := putAgentRoleBody(t, s, `{"agent_role":"quality","session":"one"}`); rec.Code != http.StatusOK {
		t.Fatalf("role for one relay got %d: %s", rec.Code, rec.Body.String())
	}
	fleet, err := json.Marshal(s.contributeHub.FleetSnapshot().Clankers)
	if err != nil {
		t.Fatal(err)
	}
	page := opsPageBody(t)
	choice := "function clankerRoleChoice(v){return {agent_role:v};}\n"
	if strings.Contains(page, "function clankerRoleChoice(") {
		choice = jsFunc(t, page, "clankerRoleChoice") + "\n"
	}
	script := `
function esc(s){return String(s==null?'':s).replace(/[&<>"]/g,function(c){return {'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;'}[c];});}
var adminAssignableAgentRoles=['quality','scanner'];
` + choice + jsFunc(t, page, "clankerActingAsControl") + `
var keys=` + fmt.Sprintf(`{one:%q,two:%q,none:%q}`, fleetRelayKey("conn-one"), fleetRelayKey("conn-two"), fleetRelayKey("conn-")) + `;
var fleet=` + string(fleet) + `;
function check(ok,text){if(!ok){console.log(text);process.exitCode=1;}}
function menu(k){return clankerActingAsControl(fleet.filter(function(c){return c.relay_key===keys[k];})[0],'c-alice');}
function selected(h){return (h.match(/value="[^"]*" selected/g)||[]).join();}
var one=menu('one'),two=menu('two'),none=menu('none');
check(one.indexOf('<optgroup label="This relay only">')>=0,'the menu has no group for this relay only');
check(one.indexOf('<optgroup label="All relays of alice">')>=0,'the menu has no group for all relays');
check(selected(one)==='value="relay:quality" selected','relay one shows '+selected(one));
check(selected(two)==='value="scanner" selected','relay two shows '+selected(two));
check(none.indexOf('This relay only')<0,'a relay without a name is offered a role of its own');
check(one.indexOf('data-relay-key="'+keys.one+'"')>=0,'the menu does not carry the key of its relay');
var c=JSON.stringify(clankerRoleChoice('relay:scanner','k'));
check(c==='{"agent_role":"scanner","relay_key":"k"}','a choice for this relay sends '+c);
c=JSON.stringify(clankerRoleChoice('scanner','k'));
check(c==='{"agent_role":"scanner"}','a choice for all relays sends '+c);
`
	out, err := exec.Command(node, "-e", script).CombinedOutput()
	if err != nil {
		t.Errorf("Acting as menu: %v\n%s", err, out)
	}
	if !strings.Contains(page, "clankerRoleChoice(sel.value,sel.getAttribute('data-relay-key'))") {
		t.Errorf("the change handler does not use clankerRoleChoice")
	}
}
