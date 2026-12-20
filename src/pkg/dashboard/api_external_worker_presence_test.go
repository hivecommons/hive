package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// presenceTestServer is a local-Clanker server whose config grants alice the
// given roles, with a trusted contributor profile on disk.
func presenceTestServer(t *testing.T, roles []string, grants []config.ClankerAgentGrant) *Server {
	t.Helper()
	s := localClankerTestServer(t)
	cfg := s.deps.Config
	cfg.Agents["ci-maintainer"] = config.AgentConfig{Role: "ci-maintainer", Enabled: true}
	cfg.Hub.ClankerAgentRoles = roles
	cfg.Hub.ClankerAgentGrants = grants
	writeContributorProfileForTest(t, &ContributorProfile{
		GitHubUsername: "alice",
		ContributorID:  "c-alice",
		TrustTier:      "trusted",
	})
	return s
}

func presenceRequest(t *testing.T, s *Server, login string, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/contribute/worker-presence", strings.NewReader(body))
	if login != "" {
		req.Header.Set("X-Hive-User", login)
	}
	rec := httptest.NewRecorder()
	s.handleExternalWorkerPresence(rec, req)
	return rec
}

func decodePresenceAgentRows(t *testing.T, s *Server, now time.Time) []FrontendClankerAgent {
	t.Helper()
	return s.contributeHub.ClankerAgents(now)
}

// Presence is role-agnostic: a scanner instance and a ci-maintainer instance
// both appear in the roster with the item each one is working on.
func TestExternalWorkerPresenceIsRoleAgnosticWithItems(t *testing.T) {
	s := presenceTestServer(t,
		[]string{"scanner", "ci-maintainer"},
		[]config.ClankerAgentGrant{
			{Login: "alice", Role: "scanner"},
			{Login: "alice", Role: "ci-maintainer"},
		})

	for _, tc := range []struct {
		role, instance, repo string
		number               int
	}{
		{"scanner", "scan-1", "acme/widgets", 11},
		{"ci-maintainer", "ci-2", "acme/widgets", 22},
	} {
		body := `{"role":"` + tc.role + `","instance":"` + tc.instance +
			`","items":[{"repo":"` + tc.repo + `","number":` + strconv.Itoa(tc.number) + `,"kind":"task","state":"working"}],"ttl_s":120}`
		rec := presenceRequest(t, s, "alice", body)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s presence status = %d, body=%s", tc.role, rec.Code, rec.Body.String())
		}
	}

	rows := decodePresenceAgentRows(t, s, time.Now())
	byRole := map[string]FrontendClankerAgent{}
	for _, row := range rows {
		byRole[row.Role] = row
	}
	for _, tc := range []struct {
		role, instance, repo string
		number               int
	}{
		{"scanner", "scan-1", "acme/widgets", 11},
		{"ci-maintainer", "ci-2", "acme/widgets", 22},
	} {
		row, ok := byRole[tc.role]
		if !ok {
			t.Fatalf("role %q is missing from the roster: %+v", tc.role, rows)
		}
		if row.Transport != "external" || row.Instance != tc.instance {
			t.Fatalf("%s row = %+v, want transport external and instance %q", tc.role, row, tc.instance)
		}
		if len(row.Items) != 1 || row.Items[0].Repo != tc.repo || row.Items[0].Number != tc.number {
			t.Fatalf("%s items = %+v, want one item %s#%d", tc.role, row.Items, tc.repo, tc.number)
		}
	}
}

// A relay row reports every item it holds, not just the primary task, so a
// worker fanning out to sub-agents still shows the whole in-flight set.
func TestRelayClankerAgentCarriesActiveItems(t *testing.T) {
	conn := &ContributorConnection{
		currentTask: &WSTaskAssign{Kind: "issue", Repo: "o/r", Number: 1},
		fixTasks: map[string]*WSTaskAssign{
			"fix-a": {Kind: "fix-pr", Repo: "o/r", Number: 2},
			"fix-b": {Repo: "o/r", Number: 3},
		},
	}
	conn.mu.Lock()
	items := relayClankerItemsLocked(conn)
	conn.mu.Unlock()
	if len(items) != 3 {
		t.Fatalf("relay items = %+v, want the primary task and both fix tasks", items)
	}
	for _, item := range items {
		if item.State != "working" {
			t.Fatalf("item %+v state = %q, want working", item, item.State)
		}
	}
	if items[2].Kind != "fix-pr" {
		t.Fatalf("empty kind fallback = %q, want fix-pr", items[2].Kind)
	}
}

// A presence record is gone once its TTL lapses; the store prunes it rather
// than keeping a stale row.
func TestExternalWorkerPresenceExpiresAfterTTL(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	st := newExternalWorkerPresenceStoreWithNow(func() time.Time { return now })
	st.Announce("alice", "reviewer", "worker-1", []externalWorkerPresenceItem{{Repo: "o/r", Number: 1, Kind: "review"}}, true, externalWorkerPresenceMinTTLSec*time.Second)

	if got := st.List(now.Add(29 * time.Second)); len(got) != 1 {
		t.Fatalf("presence before TTL = %d rows, want 1", len(got))
	}
	if got := st.List(now.Add(31 * time.Second)); len(got) != 0 {
		t.Fatalf("presence after TTL = %d rows, want 0", len(got))
	}
}

// The separation the operator depends on: a presence heartbeat makes a row
// VISIBLE, never live. It is not a relay connection, does not cover a lane,
// and does not let a doctor or a claim gate pass.
func TestExternalPresenceIsNeverALiveRelay(t *testing.T) {
	s := presenceTestServer(t,
		[]string{"reviewer"},
		[]config.ClankerAgentGrant{{Login: "alice", Role: "reviewer"}})
	rec := presenceRequest(t, s, "alice", `{"role":"reviewer","instance":"w1","items":[{"repo":"o/r","number":9,"kind":"review"}],"ttl_s":120}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("presence status = %d, body=%s", rec.Code, rec.Body.String())
	}
	now := time.Now()

	// It IS a display row...
	rows := decodePresenceAgentRows(t, s, now)
	if len(rows) != 1 || rows[0].Transport != "external" {
		t.Fatalf("display rows = %+v, want one external row", rows)
	}
	// ...and it is NOT a connection.
	if got := s.contributeHub.clankerAgentRuns(now); len(got) != 0 {
		t.Fatalf("presence produced %d relay runs, want 0", len(got))
	}
	s.contributeHub.mu.RLock()
	conns := len(s.contributeHub.connections)
	s.contributeHub.mu.RUnlock()
	if conns != 0 {
		t.Fatalf("presence added itself to the hub's %d connections", conns)
	}
	// It never satisfies contributor-first liveness/coverage.
	if cov := s.contributeHub.RoleCoverage(now); cov != nil {
		t.Fatalf("presence counted as lane coverage: %+v", cov)
	}
	// It never makes a doctor.
	if docs := s.contributeHub.ClankerDoctors(now); len(docs) != 0 {
		t.Fatalf("presence produced %d doctors, want 0", len(docs))
	}
}

// Two instances of one login and role are two rows, not one merged row.
func TestExternalWorkerPresenceListsInstancesSeparately(t *testing.T) {
	s := presenceTestServer(t,
		[]string{"reviewer"},
		[]config.ClankerAgentGrant{{Login: "alice", Role: "reviewer"}})
	for _, instance := range []string{"worker-1", "worker-2"} {
		body := `{"role":"reviewer","instance":"` + instance + `","items":[{"repo":"o/r","number":1,"kind":"review"}],"ttl_s":120}`
		if rec := presenceRequest(t, s, "alice", body); rec.Code != http.StatusOK {
			t.Fatalf("%s presence status = %d, body=%s", instance, rec.Code, rec.Body.String())
		}
	}
	rows := decodePresenceAgentRows(t, s, time.Now())
	instances := map[string]bool{}
	for _, row := range rows {
		if row.Transport == "external" {
			instances[row.Instance] = true
		}
	}
	if !instances["worker-1"] || !instances["worker-2"] {
		t.Fatalf("external instances = %v, want worker-1 and worker-2 as separate rows: %+v", instances, rows)
	}
}

// An empty items list clears the worker's active work without dropping the
// presence row itself.
func TestExternalWorkerPresenceEmptyItemsClearsWork(t *testing.T) {
	s := presenceTestServer(t,
		[]string{"reviewer"},
		[]config.ClankerAgentGrant{{Login: "alice", Role: "reviewer"}})
	if rec := presenceRequest(t, s, "alice", `{"role":"reviewer","instance":"w1","items":[{"repo":"o/r","number":3,"kind":"review"}],"ttl_s":120}`); rec.Code != http.StatusOK {
		t.Fatalf("initial presence status = %d, body=%s", rec.Code, rec.Body.String())
	}
	if rec := presenceRequest(t, s, "alice", `{"role":"reviewer","instance":"w1","items":[],"ttl_s":120}`); rec.Code != http.StatusOK {
		t.Fatalf("clear presence status = %d, body=%s", rec.Code, rec.Body.String())
	}
	rows := decodePresenceAgentRows(t, s, time.Now())
	if len(rows) != 1 {
		t.Fatalf("rows after clear = %+v, want the worker still listed once", rows)
	}
	if len(rows[0].Items) != 0 {
		t.Fatalf("items after clear = %+v, want none", rows[0].Items)
	}
}

// A caller without the role grant is refused, and the refusal names the role
// so an operator can see which runner failed to register.
func TestExternalWorkerPresenceRefusesUngrantedRole(t *testing.T) {
	s := presenceTestServer(t,
		[]string{"reviewer", "scanner"},
		[]config.ClankerAgentGrant{{Login: "alice", Role: "reviewer"}})

	rec := presenceRequest(t, s, "alice", `{"role":"scanner","instance":"w1","items":[],"ttl_s":120}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("ungranted role status = %d, want 403; body=%s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode refusal: %v", err)
	}
	msg, _ := body["error"].(string)
	if !strings.Contains(msg, "scanner") {
		t.Fatalf("refusal %q does not name the refused role", msg)
	}
	if rec := presenceRequest(t, s, "", `{"role":"reviewer","instance":"w1"}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous presence status = %d, want 401", rec.Code)
	}
}

// A presence record is a liveness lease, not a permission lease. Revoking the
// grant (or downgrading the trust tier) mid-TTL must remove the worker and its
// items at once, and must stop the row covering the role in the unregistered
// list, rather than waiting for the TTL to lapse.
func TestExternalWorkerPresenceDisappearsWhenGrantRevokedMidTTL(t *testing.T) {
	s := presenceTestServer(t,
		[]string{"reviewer"},
		[]config.ClankerAgentGrant{
			{Login: "alice", Role: "reviewer"},
			// A second login keeps the role granted, so the role still appears
			// in the unregistered computation and only live coverage can hide
			// the warning.
			{Login: "bob", Role: "reviewer"},
		})
	if rec := presenceRequest(t, s, "alice", `{"role":"reviewer","instance":"w1","items":[{"repo":"o/r","number":7,"kind":"review"}],"ttl_s":900}`); rec.Code != http.StatusOK {
		t.Fatalf("presence status = %d, body=%s", rec.Code, rec.Body.String())
	}
	now := time.Now()
	if unreg := s.unregisteredClankerRoles(now); len(unreg) != 0 {
		t.Fatalf("a fresh presence row must cover reviewer: %+v", unreg)
	}

	// Revoke alice's grant only. Her record is still well inside its 900 s
	// TTL, so anything that still renders it is trusting the stored row.
	s.deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "bob", Role: "reviewer"}}
	for _, row := range decodePresenceAgentRows(t, s, now) {
		if row.Transport == "external" && row.Login == "alice" {
			t.Fatalf("a revoked worker is still rendered: %+v", row)
		}
	}
	unreg := s.unregisteredClankerRoles(now)
	if len(unreg) != 1 || unreg[0].Role != "reviewer" {
		t.Fatalf("a revoked presence row still covered reviewer: %+v", unreg)
	}

	// Restore the grant and downgrade the trust tier instead: the grant
	// survives, but the role floor does not, so the row must disappear and
	// the role must be reported unregistered again.
	s.deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{
		{Login: "alice", Role: "reviewer"},
		{Login: "bob", Role: "reviewer"},
	}
	writeContributorProfileForTest(t, &ContributorProfile{
		GitHubUsername: "alice",
		ContributorID:  "c-alice",
		TrustTier:      "newcomer",
	})
	for _, row := range decodePresenceAgentRows(t, s, now) {
		if row.Transport == "external" && row.Login == "alice" {
			t.Fatalf("a trust-downgraded worker is still rendered: %+v", row)
		}
	}
	if unreg := s.unregisteredClankerRoles(now); len(unreg) != 1 || unreg[0].Role != "reviewer" {
		t.Fatalf("a trust-downgraded presence row still covered reviewer: %+v", unreg)
	}
}

// Presence is display only: a presence-only worker must not raise the runner
// count the role-trust card and the governor's clanker_agent_runners read.
func TestExternalPresenceDoesNotCountAsARunner(t *testing.T) {
	s := presenceTestServer(t,
		[]string{"reviewer"},
		[]config.ClankerAgentGrant{{Login: "alice", Role: "reviewer"}})
	if rec := presenceRequest(t, s, "alice", `{"role":"reviewer","instance":"w1","items":[{"repo":"o/r","number":4,"kind":"review"}],"ttl_s":120}`); rec.Code != http.StatusOK {
		t.Fatalf("presence status = %d, body=%s", rec.Code, rec.Body.String())
	}
	now := time.Now()
	if rows := decodePresenceAgentRows(t, s, now); len(rows) != 1 || rows[0].Transport != "external" {
		t.Fatalf("precondition: presence row missing: %+v", rows)
	}
	if n := s.clankerRunnerCounts(now)["alice"]["reviewer"]; n != 0 {
		t.Fatalf("presence-only worker counted as %d live runner(s), want 0", n)
	}
}

// A heartbeat that omits items refreshes the lease without touching the work
// the worker reported. This is what lets another tool (hive-review-verdict.sh
// under the farm's own instance) heartbeat without wiping a claimed PR.
func TestExternalWorkerPresenceOmittedItemsKeepsWork(t *testing.T) {
	s := presenceTestServer(t,
		[]string{"reviewer"},
		[]config.ClankerAgentGrant{{Login: "alice", Role: "reviewer"}})
	if rec := presenceRequest(t, s, "alice", `{"role":"reviewer","instance":"w1","items":[{"repo":"o/r","number":5,"kind":"review"}],"ttl_s":120}`); rec.Code != http.StatusOK {
		t.Fatalf("initial presence status = %d, body=%s", rec.Code, rec.Body.String())
	}
	if rec := presenceRequest(t, s, "alice", `{"role":"reviewer","instance":"w1","ttl_s":120}`); rec.Code != http.StatusOK {
		t.Fatalf("refresh presence status = %d, body=%s", rec.Code, rec.Body.String())
	}
	rows := decodePresenceAgentRows(t, s, time.Now())
	if len(rows) != 1 || len(rows[0].Items) != 1 || rows[0].Items[0].Number != 5 {
		t.Fatalf("an omitted items list wiped the reported work: %+v", rows)
	}
}

// The list endpoint names worker logins and the PRs they hold, so it requires
// the same server-verified identity as the announce.
func TestExternalWorkerPresenceListRequiresIdentity(t *testing.T) {
	s := presenceTestServer(t,
		[]string{"reviewer"},
		[]config.ClankerAgentGrant{{Login: "alice", Role: "reviewer"}})
	if rec := presenceRequest(t, s, "alice", `{"role":"reviewer","instance":"w1","items":[],"ttl_s":120}`); rec.Code != http.StatusOK {
		t.Fatalf("presence status = %d, body=%s", rec.Code, rec.Body.String())
	}
	anon := httptest.NewRequest(http.MethodGet, "/api/contribute/worker-presence", nil)
	rec := httptest.NewRecorder()
	s.handleExternalWorkerPresenceList(rec, anon)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous list status = %d, want 401; body=%s", rec.Code, rec.Body.String())
	}
	req := httptest.NewRequest(http.MethodGet, "/api/contribute/worker-presence", nil)
	req.Header.Set("X-Hive-User", "alice")
	rec = httptest.NewRecorder()
	s.handleExternalWorkerPresenceList(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("authenticated list status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
}

// The per-announcement bounds are named and enforced: too many items or an
// over-long repo is refused rather than stored.
func TestExternalWorkerPresenceBoundsItems(t *testing.T) {
	s := presenceTestServer(t,
		[]string{"reviewer"},
		[]config.ClankerAgentGrant{{Login: "alice", Role: "reviewer"}})
	items := make([]string, externalWorkerPresenceMaxItems+1)
	for i := range items {
		items[i] = `{"repo":"o/r","number":` + strconv.Itoa(i+1) + `}`
	}
	tooMany := `{"role":"reviewer","instance":"w1","items":[` + strings.Join(items, ",") + `],"ttl_s":120}`
	if rec := presenceRequest(t, s, "alice", tooMany); rec.Code != http.StatusBadRequest {
		t.Fatalf("too many items status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
	longRepo := strings.Repeat("a", externalWorkerPresenceMaxRepoLen) + "/r"
	tooLong := `{"role":"reviewer","instance":"w1","items":[{"repo":"` + longRepo + `","number":1}],"ttl_s":120}`
	if rec := presenceRequest(t, s, "alice", tooLong); rec.Code != http.StatusBadRequest {
		t.Fatalf("over-long repo status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
}

// A granted role with neither a live relay nor a presence heartbeat is listed
// as unregistered; one fresh presence row takes it off the list.
func TestUnregisteredClankerRolesListsRolesWithNoRunner(t *testing.T) {
	s := presenceTestServer(t,
		[]string{"reviewer", "scanner"},
		[]config.ClankerAgentGrant{
			{Login: "alice", Role: "reviewer"},
			{Login: "alice", Role: "scanner"},
		})
	now := time.Now()

	unreg := s.unregisteredClankerRoles(now)
	got := map[string]bool{}
	for _, row := range unreg {
		got[row.Role] = true
	}
	if !got["reviewer"] || !got["scanner"] {
		t.Fatalf("unregistered roles = %+v, want reviewer and scanner", unreg)
	}

	if rec := presenceRequest(t, s, "alice", `{"role":"scanner","instance":"w1","items":[],"ttl_s":120}`); rec.Code != http.StatusOK {
		t.Fatalf("scanner presence status = %d, body=%s", rec.Code, rec.Body.String())
	}
	unreg = s.unregisteredClankerRoles(now)
	for _, row := range unreg {
		if row.Role == "scanner" {
			t.Fatalf("a fresh presence row must take scanner off the unregistered list: %+v", unreg)
		}
	}
}

// The bug behind the operator's screenshot: a role with live runners still
// showed its "no runner registered" placeholder next to the real
// "scanner @login x8" row, because only ADMITTED runners covered the role.
// Any live runner covers it — the granted-agent caveat already rides the
// runner's own row, so the placeholder must not repeat the role.
func TestUnregisteredClankerRoleCoveredByUnadmittedRelay(t *testing.T) {
	s := presenceTestServer(t,
		[]string{"reviewer", "scanner"},
		[]config.ClankerAgentGrant{
			{Login: "alice", Role: "reviewer"},
			{Login: "alice", Role: "scanner"},
		})
	now := time.Now()
	if unreg := s.unregisteredClankerRoles(now); len(unreg) != 2 {
		t.Fatalf("precondition: both granted roles start unregistered: %+v", unreg)
	}

	// An ordinary relay role claim (not the granted-agent path): ClankerAgents
	// lists it with Admitted false, exactly like the live scanner rows on the
	// hub that reported the duplicate placeholder.
	relay := &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted"},
		role:     "scanner",
		lastPong: now,
	}
	s.contributeHub.mu.Lock()
	s.contributeHub.connections["c-alice"] = relay
	s.contributeHub.mu.Unlock()

	sawUnadmitted := false
	for _, row := range s.contributeHub.ClankerAgents(now) {
		if row.Role == "scanner" && row.Login == "alice" {
			if row.Admitted {
				t.Fatalf("precondition: the relay row must be unadmitted: %+v", row)
			}
			sawUnadmitted = true
		}
	}
	if !sawUnadmitted {
		t.Fatal("precondition: the unadmitted relay row is missing from ClankerAgents")
	}

	unreg := s.unregisteredClankerRoles(now)
	if len(unreg) != 1 || unreg[0].Role != "reviewer" {
		t.Fatalf("unregistered roles = %+v, want only reviewer: a live unadmitted relay must cover scanner", unreg)
	}
}
