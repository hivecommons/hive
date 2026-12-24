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
		// A fix task is remediation: the board's chip for the same pickup
		// says "Remediating", and the panel row must use the same word.
		want := "working"
		if item.Kind == taskKindFixPR {
			want = codeStateRemediating
		}
		if item.State != want {
			t.Fatalf("item %+v state = %q, want %q", item, item.State, want)
		}
	}
	if items[2].Kind != "fix-pr" {
		t.Fatalf("empty kind fallback = %q, want fix-pr", items[2].Kind)
	}
}

// When the primary task and a fix task share a target, the fix-pr row wins
// the per-target dedupe: the roster is the board chip's input, and a
// primary-task row (a review, say) would report the runner as anything but
// the fixer, so a PR this relay is actively fixing would read unclaimed.
func TestRelayClankerItemPrefersFixTaskOnSharedTarget(t *testing.T) {
	conn := &ContributorConnection{
		currentTask: &WSTaskAssign{Kind: "review", Repo: "o/r", Number: 7},
		fixTasks: map[string]*WSTaskAssign{
			"fix-a": {Kind: taskKindFixPR, Repo: "o/r", Number: 7},
		},
	}
	conn.mu.Lock()
	items := relayClankerItemsLocked(conn)
	conn.mu.Unlock()
	if len(items) != 1 {
		t.Fatalf("relay items = %+v, want the shared target deduped to one item", items)
	}
	if items[0].Kind != taskKindFixPR || items[0].State != codeStateRemediating {
		t.Fatalf("shared target item = %+v, want the fix-pr row reading remediating", items[0])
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

// A worker that is stopping signs off with leaving:true and its row is gone at
// once, item included, instead of lingering until the TTL lapses. Only that
// (login, role, instance) row goes: a sibling instance stays listed with its
// work, and a second sign-off for the removed row is still ok.
func TestExternalWorkerPresenceLeavingRemovesOnlyThatRow(t *testing.T) {
	s := presenceTestServer(t,
		[]string{"reviewer", "scanner"},
		[]config.ClankerAgentGrant{{Login: "alice", Role: "reviewer"}, {Login: "alice", Role: "scanner"}})
	for _, body := range []string{
		`{"role":"reviewer","instance":"w1","items":[{"repo":"o/r","number":3,"kind":"review"}],"ttl_s":120}`,
		`{"role":"reviewer","instance":"w2","items":[{"repo":"o/r","number":4,"kind":"review"}],"ttl_s":120}`,
		`{"role":"scanner","instance":"w1","items":[],"ttl_s":120}`,
	} {
		if rec := presenceRequest(t, s, "alice", body); rec.Code != http.StatusOK {
			t.Fatalf("presence status = %d, body=%s", rec.Code, rec.Body.String())
		}
	}

	rec := presenceRequest(t, s, "alice", `{"role":"reviewer","instance":"w1","leaving":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("sign-off status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode sign-off: %v", err)
	}
	if resp["ok"] != true || resp["left"] != true || resp["removed"] != true || resp["instance"] != "w1" {
		t.Fatalf("sign-off response = %v, want ok, left and removed for w1", resp)
	}

	got := map[string][]externalWorkerPresenceItem{}
	for _, row := range s.workerPresence().List(time.Now()) {
		got[row.Role+"/"+row.Instance] = row.Items
	}
	if _, still := got["reviewer/w1"]; still {
		t.Fatalf("rows after sign-off = %v, want reviewer/w1 removed", got)
	}
	if items, ok := got["reviewer/w2"]; !ok || len(items) != 1 || items[0].Number != 4 {
		t.Fatalf("rows after sign-off = %v, want reviewer/w2 untouched with its item", got)
	}
	if _, ok := got["scanner/w1"]; !ok {
		t.Fatalf("rows after sign-off = %v, want the same instance name under another role untouched", got)
	}

	rec = presenceRequest(t, s, "alice", `{"role":"reviewer","instance":"w1","leaving":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("repeat sign-off status = %d, body=%s", rec.Code, rec.Body.String())
	}
	resp = map[string]any{}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode repeat sign-off: %v", err)
	}
	if resp["ok"] != true || resp["removed"] != false {
		t.Fatalf("repeat sign-off response = %v, want ok with removed:false", resp)
	}
}

// A sign-off is authenticated and gated exactly like a heartbeat: an anonymous
// caller, a caller without the role grant and a malformed instance are all
// refused, and the row they named stays.
func TestExternalWorkerPresenceLeavingNeedsTheHeartbeatGate(t *testing.T) {
	s := presenceTestServer(t,
		[]string{"reviewer"},
		[]config.ClankerAgentGrant{{Login: "alice", Role: "reviewer"}})
	if rec := presenceRequest(t, s, "alice", `{"role":"reviewer","instance":"w1","items":[],"ttl_s":120}`); rec.Code != http.StatusOK {
		t.Fatalf("presence status = %d, body=%s", rec.Code, rec.Body.String())
	}
	for name, tc := range map[string]struct {
		login, body string
		want        int
	}{
		"anonymous":    {"", `{"role":"reviewer","instance":"w1","leaving":true}`, http.StatusUnauthorized},
		"ungranted":    {"mallory", `{"role":"reviewer","instance":"w1","leaving":true}`, http.StatusForbidden},
		"bad instance": {"alice", `{"role":"reviewer","instance":"w 1","leaving":true}`, http.StatusBadRequest},
	} {
		if rec := presenceRequest(t, s, tc.login, tc.body); rec.Code != tc.want {
			t.Fatalf("%s sign-off status = %d, want %d, body=%s", name, rec.Code, tc.want, rec.Body.String())
		}
	}
	if rows := s.workerPresence().List(time.Now()); len(rows) != 1 || rows[0].Login != "alice" || rows[0].Instance != "w1" {
		t.Fatalf("rows after refused sign-offs = %+v, want alice's w1 still listed", rows)
	}
}

// The store's Remove reaches one key only: the same role and instance under
// another login is a different worker.
func TestExternalWorkerPresenceRemoveIsScopedToTheLogin(t *testing.T) {
	now := time.Date(2026, 12, 22, 4, 0, 0, 0, time.UTC)
	st := newExternalWorkerPresenceStoreWithNow(func() time.Time { return now })
	st.Announce("alice", "reviewer", "w1", nil, true, time.Minute)
	st.Announce("bob", "reviewer", "w1", nil, true, time.Minute)
	if !st.Remove("alice", "reviewer", "w1") {
		t.Fatal("Remove(alice) = false, want true for a live row")
	}
	if st.Remove("alice", "reviewer", "w1") {
		t.Fatal("second Remove(alice) = true, want false once the row is gone")
	}
	rows := st.List(now)
	if len(rows) != 1 || rows[0].Login != "bob" {
		t.Fatalf("rows after Remove(alice) = %+v, want only bob's", rows)
	}
}

// The farm's lifetime is three missed 30 s heartbeats: a row announced with
// ttl_s 90 survives two missed beats and is gone after the third, not minutes
// later.
func TestExternalWorkerPresenceHonoursThreeBeatLifetime(t *testing.T) {
	const beatSec, missedBeats = 30, 3
	now := time.Date(2026, 12, 22, 4, 0, 0, 0, time.UTC)
	st := newExternalWorkerPresenceStoreWithNow(func() time.Time { return now })
	ttl := normalizeExternalWorkerTTL(beatSec * missedBeats)
	if ttl != beatSec*missedBeats*time.Second {
		t.Fatalf("normalized ttl = %s, want %ds honoured as asked", ttl, beatSec*missedBeats)
	}
	st.Announce("alice", "reviewer", "w1", nil, true, ttl)
	if got := st.List(now.Add((missedBeats*beatSec - 1) * time.Second)); len(got) != 1 {
		t.Fatalf("rows just inside the lifetime = %d, want 1 (a slow beat must not drop a live worker)", len(got))
	}
	if got := st.List(now.Add((missedBeats*beatSec + 1) * time.Second)); len(got) != 0 {
		t.Fatalf("rows after three missed beats = %d, want 0", len(got))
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

func externalRowsFor(rows []FrontendClankerAgent, role string) []FrontendClankerAgent {
	var out []FrontendClankerAgent
	for _, row := range rows {
		if row.Transport == ClankerTransportExternal && row.Role == role {
			out = append(out, row)
		}
	}
	return out
}

// A deployed worker for a role the hive does not permit yet is refused on
// every heartbeat. It must still be listed, marked with the gate that refuses
// it, or the owner cannot tell "refused" from "not running". The refused row
// carries no work, covers no role and keeps no claim alive, and once the owner
// permits and grants the role the same worker becomes an ordinary row.
func TestExternalWorkerPresenceListsARefusedWorker(t *testing.T) {
	s := presenceTestServer(t, []string{"reviewer"}, nil)
	cfg := s.deps.Config
	cfg.Agents["adjudicator"] = config.AgentConfig{Role: "reviewer", Enabled: true}
	const beat = `{"role":"adjudicator","instance":"worker-a1","items":[{"repo":"o/r","number":7,"kind":"review","state":"working"}],"ttl_s":120}`

	if rec := presenceRequest(t, s, "alice", beat); rec.Code != http.StatusForbidden {
		t.Fatalf("refused heartbeat status = %d, want 403; body=%s", rec.Code, rec.Body.String())
	}
	now := time.Now()
	rows := externalRowsFor(decodePresenceAgentRows(t, s, now), "adjudicator")
	if len(rows) != 1 {
		t.Fatalf("adjudicator rows = %+v, want the refused worker listed once", rows)
	}
	if !rows[0].NotAuthorized || !strings.Contains(rows[0].AuthorizationReason, "hub.clanker_agent_roles") {
		t.Fatalf("refused row = %+v, want NotAuthorized naming the missing setting", rows[0])
	}
	if rows[0].Instance != "worker-a1" || len(rows[0].Items) != 0 {
		t.Fatalf("refused row = %+v, want worker-a1 with no items", rows[0])
	}
	if s.laneHolderLive("adjudicator", laneClaimHolder("alice", "worker-a1"), "o/r", 7) {
		t.Fatal("a refused worker kept a lane claim alive")
	}
	if got := s.workerPresence().reviewClaims("o/r", 7); len(got) != 0 {
		t.Fatalf("a refused worker counted as a review in flight: %+v", got)
	}
	if roles := s.clankerRunnerCounts(now); len(roles) != 0 {
		t.Fatalf("a refused worker counted as a runner: %+v", roles)
	}

	// Permitted but not granted: still listed, now naming the missing grant.
	cfg.Hub.ClankerAgentRoles = []string{"reviewer", "adjudicator"}
	rows = externalRowsFor(decodePresenceAgentRows(t, s, now), "adjudicator")
	if len(rows) != 1 || !rows[0].NotAuthorized || !strings.Contains(rows[0].AuthorizationReason, "no grant") {
		t.Fatalf("ungranted row = %+v, want NotAuthorized naming the missing grant", rows)
	}

	// Permitted and granted: the next heartbeat replaces the refused row.
	cfg.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "adjudicator"}}
	if rec := presenceRequest(t, s, "alice", beat); rec.Code != http.StatusOK {
		t.Fatalf("granted heartbeat status = %d, body=%s", rec.Code, rec.Body.String())
	}
	rows = externalRowsFor(decodePresenceAgentRows(t, s, time.Now()), "adjudicator")
	if len(rows) != 1 || rows[0].NotAuthorized || len(rows[0].Items) != 1 || rows[0].Items[0].Number != 7 {
		t.Fatalf("granted row = %+v, want one authorized worker with its item", rows)
	}
	if refused := s.workerPresence().ListRefused(time.Now()); len(refused) != 0 {
		t.Fatalf("refused rows after admission = %+v, want none", refused)
	}
}

// A refused row ends like any other: on sign-off, or with its TTL. A login
// with no contributor profile and a malformed instance never get one.
func TestExternalWorkerPresenceRefusedRowEnds(t *testing.T) {
	s := presenceTestServer(t, []string{"scanner"}, nil)
	const beat = `{"role":"reviewer","instance":"w1","ttl_s":120}`
	for name, tc := range map[string]struct{ login, body string }{
		"no contributor profile": {"mallory", beat},
		"malformed instance":     {"alice", `{"role":"reviewer","instance":"w 1"}`},
	} {
		presenceRequest(t, s, tc.login, tc.body)
		if rows := s.workerPresence().ListRefused(time.Now()); len(rows) != 0 {
			t.Fatalf("%s: refused rows = %+v, want none", name, rows)
		}
	}

	presenceRequest(t, s, "alice", beat)
	if rows := s.workerPresence().ListRefused(time.Now()); len(rows) != 1 {
		t.Fatalf("refused rows = %+v, want w1", rows)
	}
	if rec := presenceRequest(t, s, "alice", `{"role":"reviewer","instance":"w1","leaving":true}`); rec.Code != http.StatusForbidden {
		t.Fatalf("refused sign-off status = %d, want 403", rec.Code)
	}
	if rows := s.workerPresence().ListRefused(time.Now()); len(rows) != 0 {
		t.Fatalf("refused rows after sign-off = %+v, want none", rows)
	}

	presenceRequest(t, s, "alice", beat)
	if rows := s.workerPresence().ListRefused(time.Now().Add(3 * time.Minute)); len(rows) != 0 {
		t.Fatalf("refused rows after the TTL = %+v, want none", rows)
	}
}

// Refused rows are bounded per login and in total, a refresh is always
// accepted, and an admitted record is the only row for its worker.
func TestExternalWorkerPresenceRefusedRowsAreBounded(t *testing.T) {
	now := time.Now()
	st := newExternalWorkerPresenceStoreWithNow(func() time.Time { return now })
	for i := 0; i <= externalWorkerPresenceMaxRefusedPerLogin; i++ {
		st.NoteRefused("alice", "reviewer", "w"+strconv.Itoa(i), time.Minute)
	}
	if got := len(st.ListRefused(now)); got != externalWorkerPresenceMaxRefusedPerLogin {
		t.Fatalf("refused rows for one login = %d, want %d", got, externalWorkerPresenceMaxRefusedPerLogin)
	}
	for i := 0; i <= externalWorkerPresenceMaxRefused; i++ {
		st.NoteRefused("user"+strconv.Itoa(i), "reviewer", "w0", time.Minute)
	}
	if got := len(st.ListRefused(now)); got != externalWorkerPresenceMaxRefused {
		t.Fatalf("refused rows in total = %d, want %d", got, externalWorkerPresenceMaxRefused)
	}
	st.NoteRefused("alice", "reviewer", "w0", time.Hour)
	for _, rec := range st.ListRefused(now) {
		if rec.Login == "alice" && rec.Instance == "w0" && !rec.ExpiresAt.Equal(now.Add(time.Hour)) {
			t.Fatalf("a refresh at the bound was dropped: %+v", rec)
		}
	}

	revoked := newExternalWorkerPresenceStoreWithNow(func() time.Time { return now })
	revoked.Announce("bob", "reviewer", "w1", nil, true, time.Minute)
	revoked.NoteRefused("bob", "reviewer", "w1", time.Hour)
	if rows := revoked.ListRefused(now); len(rows) != 0 {
		t.Fatalf("a worker with an admitted record was listed twice: %+v", rows)
	}
	if rows := revoked.ListRefused(now.Add(2 * time.Minute)); len(rows) != 1 {
		t.Fatalf("the refused row did not take over from the lapsed record: %+v", rows)
	}
}

// A presence record is a liveness lease, not a permission lease. Revoking the
// grant (or downgrading the trust tier) mid-TTL must change the row at once:
// the worker is still heartbeating, so its row STAYS but is marked
// NotAuthorized with the hub's own refusal as the reason (the operator must
// see "connected but will be refused", not a silent disappearance), and it
// stops covering the role in the unregistered list rather than waiting for
// the TTL to lapse.
func TestExternalWorkerPresenceMarkedNotAuthorizedWhenGrantRevokedMidTTL(t *testing.T) {
	s := presenceTestServer(t,
		[]string{"reviewer"},
		[]config.ClankerAgentGrant{
			{Login: "alice", Role: "reviewer"},
			// A second login keeps the role granted (with a runner cap, so
			// the role still expects a runner), so the role still appears in
			// the unregistered computation and only live authorized coverage
			// can hide the warning.
			{Login: "bob", Role: "reviewer", MaxRunners: 2},
		})
	if rec := presenceRequest(t, s, "alice", `{"role":"reviewer","instance":"w1","items":[{"repo":"o/r","number":7,"kind":"review"}],"ttl_s":900}`); rec.Code != http.StatusOK {
		t.Fatalf("presence status = %d, body=%s", rec.Code, rec.Body.String())
	}
	now := time.Now()
	if unreg := s.unregisteredClankerRoles(now); len(unreg) != 0 {
		t.Fatalf("a fresh authorized presence row must cover reviewer: %+v", unreg)
	}

	// Revoke alice's grant only. Her record is still well inside its 900 s
	// TTL; the row must stay, visibly refused, naming the missing grant.
	s.deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "bob", Role: "reviewer", MaxRunners: 2}}
	rows := decodePresenceAgentRows(t, s, now)
	var alice *FrontendClankerAgent
	for i := range rows {
		if rows[i].Transport == "external" && rows[i].Login == "alice" {
			alice = &rows[i]
		}
	}
	if alice == nil {
		t.Fatalf("a revoked worker vanished instead of being marked: %+v", rows)
	}
	if !alice.NotAuthorized || !strings.Contains(alice.AuthorizationReason, "no grant to run agent role") {
		t.Fatalf("revoked worker row = %+v, want NotAuthorized naming the missing grant", *alice)
	}
	unreg := s.unregisteredClankerRoles(now)
	if len(unreg) != 1 || unreg[0].Role != "reviewer" {
		t.Fatalf("an unauthorized presence row still covered reviewer: %+v", unreg)
	}

	// Restore the grant and downgrade the trust tier instead: the grant
	// survives, but the role floor does not, so the row must be re-marked
	// with the trust refusal and stay out of coverage.
	s.deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{
		{Login: "alice", Role: "reviewer"},
		{Login: "bob", Role: "reviewer", MaxRunners: 2},
	}
	writeContributorProfileForTest(t, &ContributorProfile{
		GitHubUsername: "alice",
		ContributorID:  "c-alice",
		TrustTier:      "newcomer",
	})
	rows = decodePresenceAgentRows(t, s, now)
	alice = nil
	for i := range rows {
		if rows[i].Transport == "external" && rows[i].Login == "alice" {
			alice = &rows[i]
		}
	}
	if alice == nil || !alice.NotAuthorized || !strings.Contains(alice.AuthorizationReason, "trust tier") {
		t.Fatalf("trust-downgraded worker row = %+v, want NotAuthorized naming the trust floor", alice)
	}
	if unreg := s.unregisteredClankerRoles(now); len(unreg) != 1 || unreg[0].Role != "reviewer" {
		t.Fatalf("an unauthorized presence row still covered reviewer: %+v", unreg)
	}
}

// The relay half of the not-authorized state: an ordinary relay role claim is
// admitted once at auth time and never re-checked, so a role the config has
// since stopped permitting keeps its socket and its row — and the row must
// say the hub would refuse it today, with the gate that fails. The row still
// lists (the runner is live), but it never covers its role.
func TestOrdinaryRelayNotAuthorizedNamesTheFailingGate(t *testing.T) {
	s := presenceTestServer(t,
		[]string{"scanner"},
		[]config.ClankerAgentGrant{{Login: "alice", Role: "scanner", MaxRunners: 2}})
	now := time.Now()
	// alice's tier is below the scanner floor (contributor), so the ordinary
	// path refuses the claim she already holds.
	writeContributorProfileForTest(t, &ContributorProfile{
		GitHubUsername: "alice",
		ContributorID:  "c-alice",
		TrustTier:      "newcomer",
	})
	relay := &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "newcomer"},
		role:     "scanner",
		lastPong: now,
	}
	s.contributeHub.mu.Lock()
	s.contributeHub.connections["c-alice"] = relay
	s.contributeHub.mu.Unlock()

	rows := s.contributeHub.ClankerAgents(now)
	if len(rows) != 1 {
		t.Fatalf("the live relay row must stay listed: %+v", rows)
	}
	if !rows[0].NotAuthorized || !strings.Contains(rows[0].AuthorizationReason, "trust tier") {
		t.Fatalf("relay row = %+v, want NotAuthorized naming the trust floor", rows[0])
	}
	if unreg := s.unregisteredClankerRoles(now); len(unreg) != 1 || unreg[0].Role != "scanner" {
		t.Fatalf("an unauthorized relay must not cover its role: %+v", unreg)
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
// as unregistered when a runner is expected (here: the grant caps
// max_runners, so at least one runner is expected); one fresh presence row
// takes it off the list.
func TestUnregisteredClankerRolesListsRolesWithNoRunner(t *testing.T) {
	s := presenceTestServer(t,
		[]string{"reviewer", "scanner"},
		[]config.ClankerAgentGrant{
			{Login: "alice", Role: "reviewer", MaxRunners: 3},
			{Login: "alice", Role: "scanner", MaxRunners: 3},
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

// The false positive behind the operator's report: sec-check and telemetry
// hold grants, their lanes are empty and the autoscaler deliberately keeps
// them at zero runners, so "no runner registered" was noise. A granted role
// with no runner, no runnable work, no replica floor and no max_runners cap
// is quiet; the moment its lane holds work the warning comes back, naming the
// demand.
func TestUnregisteredClankerRoleQuietWhenIdle(t *testing.T) {
	s := presenceTestServer(t,
		[]string{"scanner"},
		[]config.ClankerAgentGrant{{Login: "alice", Role: "scanner"}})
	now := time.Now()

	if unreg := s.unregisteredClankerRoles(now); len(unreg) != 0 {
		t.Fatalf("an idle granted role with an empty lane warned: %+v", unreg)
	}

	// Two issues in the scanner lane are runnable work: the warning must
	// come back and count them, not page the lane at one. The scanner lane
	// reads the board's actionable band (#25683), so the issues carry
	// stage/010-actionable the way real scanner work does — a title keyword
	// alone no longer routes work to the scanner.
	setStatusIssues(s,
		map[string]any{"number": float64(1), "title": "scanner keeps crashing", "author": "bob", "labels": []any{"stage/010-actionable"}},
		map[string]any{"number": float64(2), "title": "fix the widget queue", "author": "bob", "labels": []any{"stage/010-actionable"}})
	unreg := s.unregisteredClankerRoles(now)
	if len(unreg) != 1 || unreg[0].Role != "scanner" {
		t.Fatalf("unregistered roles = %+v, want scanner once its lane has work", unreg)
	}
	if !strings.Contains(unreg[0].Reason, "2 item(s) are waiting in its lane") {
		t.Fatalf("reason %q must count the lane's demand", unreg[0].Reason)
	}
}

// A configured replica floor is a runner expectation all by itself: the role
// is configured to run, so an unoccupied grant warns even with an empty lane.
func TestUnregisteredClankerRoleWarnsOnConfiguredFloor(t *testing.T) {
	s := presenceTestServer(t,
		[]string{"reviewer"},
		[]config.ClankerAgentGrant{{Login: "alice", Role: "reviewer"}})
	reviewer := s.deps.Config.Agents["reviewer"]
	reviewer.Replicas = 2
	s.deps.Config.Agents["reviewer"] = reviewer
	now := time.Now()

	unreg := s.unregisteredClankerRoles(now)
	if len(unreg) != 1 || unreg[0].Role != "reviewer" {
		t.Fatalf("unregistered roles = %+v, want reviewer on its configured floor", unreg)
	}
	if !strings.Contains(unreg[0].Reason, "configured to run") {
		t.Fatalf("reason %q must name the configured floor", unreg[0].Reason)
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
			{Login: "alice", Role: "reviewer", MaxRunners: 2},
			{Login: "alice", Role: "scanner", MaxRunners: 2},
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

// The All agents inspector's owner actions: POST /api/contribute/clanker-grant
// writes (authorize) and removes (block) a hub.clanker_agent_grants entry
// through the same validate-and-save path the governor hub settings use, is
// owner-only, and a block refuses the live runner of that login and role.
func TestContributeClankerGrantAuthorizeAndBlock(t *testing.T) {
	s := presenceTestServer(t,
		[]string{"reviewer"},
		[]config.ClankerAgentGrant{{Login: "bob", Role: "reviewer", MaxRunners: 2}})

	grantRequest := func(role, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/contribute/clanker-grant", strings.NewReader(body))
		if role != "" {
			req.Header.Set("X-Hive-Role", role)
			if role == "owner" {
				req.Header.Set(ownerRoleVerifiedHeader, "true")
			}
		}
		rec := httptest.NewRecorder()
		s.handleContributeClankerGrant(rec, req)
		return rec
	}

	// Not the owner: refused, nothing written.
	if rec := grantRequest("merger", `{"login":"alice","role":"reviewer","action":"authorize"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("non-owner status = %d, want 403; body=%s", rec.Code, rec.Body.String())
	}
	if s.deps.Config.Hub.HasClankerAgentGrant("alice", "reviewer") {
		t.Fatal("a non-owner write added a grant")
	}
	if rec := grantRequest("", `{"login":"alice","role":"reviewer","action":"authorize"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("anonymous status = %d, want 403", rec.Code)
	}
	// Unknown action and unknown role are refused with a plain 400.
	if rec := grantRequest("owner", `{"login":"alice","role":"reviewer","action":"maybe"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown action status = %d, want 400", rec.Code)
	}
	if rec := grantRequest("owner", `{"login":"alice","role":"not-a-role","action":"authorize"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown role status = %d, want 400", rec.Code)
	}

	// Before: alice (trusted, granted nothing) is refused the reviewer role.
	if allowed, reason, _ := s.localClankerGate("alice", "reviewer"); allowed {
		t.Fatal("precondition: alice must start ungranted for reviewer")
	} else if !strings.Contains(reason, "no grant to run agent role") {
		t.Fatalf("precondition reason = %q, want the missing-grant refusal", reason)
	}

	// Authorize writes the missing grant; the gate admits at once.
	if rec := grantRequest("owner", `{"login":"alice","role":"reviewer","action":"authorize"}`); rec.Code != http.StatusOK {
		t.Fatalf("authorize status = %d, body=%s", rec.Code, rec.Body.String())
	}
	if !s.deps.Config.Hub.HasClankerAgentGrant("alice", "reviewer") {
		t.Fatal("authorize did not add the grant")
	}
	if allowed, _, _ := s.localClankerGate("alice", "reviewer"); !allowed {
		t.Fatal("authorize left the gate closed for alice")
	}

	// A live runner of the pair, admitted on the Clanker path.
	now := time.Now()
	conn := &ContributorConnection{
		profile:      &ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted"},
		role:         "reviewer",
		clankerAgent: true,
		lastPong:     now,
	}
	s.contributeHub.mu.Lock()
	s.contributeHub.connections["c-alice"] = conn
	s.contributeHub.mu.Unlock()

	// Block removes the grant and refuses the runner: the connection is
	// demoted (closed for a real socket) and the gate is shut again.
	if rec := grantRequest("owner", `{"login":"alice","role":"reviewer","action":"block"}`); rec.Code != http.StatusOK {
		t.Fatalf("block status = %d, body=%s", rec.Code, rec.Body.String())
	}
	if s.deps.Config.Hub.HasClankerAgentGrant("alice", "reviewer") {
		t.Fatal("block did not remove the grant")
	}
	conn.mu.Lock()
	stillClanker := conn.clankerAgent
	conn.mu.Unlock()
	if stillClanker {
		t.Fatal("block left the live runner admitted")
	}
	if allowed, _, _ := s.localClankerGate("alice", "reviewer"); allowed {
		t.Fatal("block left the gate open for alice")
	}
	// bob's untouched grant survives the block.
	if !s.deps.Config.Hub.HasClankerAgentGrant("bob", "reviewer") {
		t.Fatal("block removed another login's grant")
	}
}

// Authorize accepts a role an agent carries under its Role field with a
// different key — the same AgentForRole resolution relay admission and the
// config validation apply — so the owner's action never 400s on a role a
// runner was actually refused for, and hive-doctor (which needs no agents
// entry) authorizes too.
func TestContributeClankerGrantAuthorizesRoleResolvedByAgentRole(t *testing.T) {
	s := presenceTestServer(t, []string{"reviewer"}, nil)
	s.deps.Config.Agents["relief"] = config.AgentConfig{Role: "fixer", Enabled: true}

	ownerGrant := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/contribute/clanker-grant", strings.NewReader(body))
		req.Header.Set("X-Hive-Role", "owner")
		req.Header.Set(ownerRoleVerifiedHeader, "true")
		rec := httptest.NewRecorder()
		s.handleContributeClankerGrant(rec, req)
		return rec
	}

	if rec := ownerGrant(`{"login":"alice","role":"fixer","action":"authorize"}`); rec.Code != http.StatusOK {
		t.Fatalf("authorize resolved role status = %d, body=%s", rec.Code, rec.Body.String())
	}
	if !s.deps.Config.Hub.HasClankerAgentGrant("alice", "fixer") {
		t.Fatal("the resolved role's grant was not written")
	}
	if !s.deps.Config.Hub.ClankerAgentRoleSet()["fixer"] {
		t.Fatal("the resolved role was not added to hub.clanker_agent_roles")
	}
	if allowed, reason, _ := s.localClankerGate("alice", "fixer"); !allowed {
		t.Fatalf("the gate still refuses the resolved role: %s", reason)
	}

	// An unresolvable role is still refused: the resolution widens the
	// endpoint to what the hub itself resolves, no further.
	if rec := ownerGrant(`{"login":"alice","role":"not-a-role","action":"authorize"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown role status = %d, want 400", rec.Code)
	}
}
