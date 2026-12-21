package dashboard

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// TestStatusForDashboardCarriesLiveClankerAgents pins the fix for live Clanker
// rows disappearing from the dashboard's "All agents" sidebar section. The
// rows used to ride ONLY the fast agent-status SSE frame, which
// BroadcastAgentStatus suppresses whenever a full status was broadcast within
// agentSkipAfterFullBroadcastS; on a busy hive (webhook-wake cached cycles
// publish full snapshots far more often than every 5s) that is effectively
// always, so no agent-status frame ever reached the page. Serving the rows on
// the status payload itself makes a page load or status poll enough.
func TestStatusForDashboardCarriesLiveClankerAgents(t *testing.T) {
	hub, s := clankerTestHub(t)
	s.deps.Config.Agents[clankerDoctorRole] = config.AgentConfig{Role: clankerDoctorRole, Enabled: true}
	s.deps.Config.Hub.ClankerAgentRoles = []string{clankerDoctorRole}
	s.deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: clankerDoctorRole}}
	s.contributeHub = hub

	now := time.Now()
	doctor := &ContributorConnection{
		profile:      &ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted"},
		role:         clankerDoctorRole,
		clankerAgent: true,
		lastPong:     now,
		connectedAt:  now,
	}
	// An ordinary relay holding a role through the delegatable path is still
	// an agent running on someone's laptop, so it must be listed too.
	runner := &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: "bob", ContributorID: "c-bob", TrustTier: "contributor"},
		role:     "scanner",
		lastPong: now,
	}
	// A silent socket is not running anything the operator should see.
	stale := &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: "carol", ContributorID: "c-carol"},
		role:     "scanner",
		lastPong: now.Add(-2 * wsHeartbeatTimeout),
	}
	hub.mu.Lock()
	hub.connections["c-alice"] = doctor
	hub.connections["c-bob"] = runner
	hub.connections["c-carol"] = stale
	hub.mu.Unlock()

	status := &StatusPayload{HiveID: "h"}
	served := s.statusForDashboard(status, now, s.clankerStatusRows(now))

	if len(served.ClankerAgents) != 2 {
		t.Fatalf("served clankerAgents = %+v, want alice and bob", served.ClankerAgents)
	}
	byLogin := map[string]FrontendClankerAgent{}
	for _, a := range served.ClankerAgents {
		byLogin[a.Login] = a
	}
	if a, ok := byLogin["alice"]; !ok || a.Role != clankerDoctorRole || !a.Admitted {
		t.Fatalf("doctor row = %+v, want an admitted %s", a, clankerDoctorRole)
	}
	if a, ok := byLogin["bob"]; !ok || a.Role != "scanner" || a.Admitted {
		t.Fatalf("relay row = %+v, want an unadmitted scanner", a)
	}
	if _, ok := byLogin["carol"]; ok {
		t.Fatal("a stale connection must not be served as a live Clanker row")
	}
	// A doctor is also a Clanker run; the sidebar is what keeps it out of the
	// All agents list, not the payload.
	if len(served.Doctors) != 1 || served.Doctors[0].Login != "alice" {
		t.Fatalf("served doctors = %+v, want exactly alice", served.Doctors)
	}

	// The JSON keys are what /api/status and the initial SSE frame carry; a
	// renamed field would silently reintroduce the empty sidebar.
	raw, err := json.Marshal(served)
	if err != nil {
		t.Fatalf("marshal served status: %v", err)
	}
	for _, key := range []string{`"clankerAgents"`, `"doctors"`} {
		if !strings.Contains(string(raw), key) {
			t.Fatalf("served status has no %s key: %s", key, raw)
		}
	}

	// The cached snapshot is shared and marshaled outside its lock, so the
	// stamp has to land on the response copy only.
	if status.ClankerAgents != nil || status.Doctors != nil {
		t.Fatalf("serve-time stamp mutated the cached snapshot: %+v / %+v", status.ClankerAgents, status.Doctors)
	}
}

// TestFullStatusRenderSetsClankerRows removes the dependency on the
// agent-status event: the full-status render path (page load, /api/status
// poll, initial SSE data frame, full status publish) must set the sidebar's
// Clanker and doctor lists itself and repaint the tree.
func TestFullStatusRenderSetsClankerRows(t *testing.T) {
	src, err := os.ReadFile("static-src/js/refresh.js")
	if err != nil {
		t.Fatalf("reading static-src/js/refresh.js: %v", err)
	}
	page := string(src)
	start := strings.Index(page, "function render(data) {")
	if start < 0 {
		t.Fatal("refresh.js has no render(data)")
	}
	// render is the last function in refresh.js, so the tail is its body.
	body := page[start:]

	for _, want := range []string{
		"window._lastClankerAgents = data.clankerAgents || [];",
		"window._lastDoctors = data.doctors || [];",
		"ocUpdateSidebarAgents();",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("render(data) does not carry %q", want)
		}
	}
	// The assignments must not be reachable only through the agent-status
	// listener: that frame is the one production was not receiving.
	if strings.Contains(body, "addEventListener('agent-status'") {
		t.Error("render(data) must not depend on the agent-status event")
	}

	// The generated bundle is what the browser loads; it is stale unless
	// `make dashboard-gen` ran after the source edit.
	bundle := indexHTML(t)
	for _, want := range []string{
		"window._lastClankerAgents = data.clankerAgents || []",
		"window._lastDoctors = data.doctors || []",
	} {
		if !strings.Contains(bundle, want) {
			t.Errorf("generated static/index.html is stale: missing %q (run make dashboard-gen)", want)
		}
	}
}
