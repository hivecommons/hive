package dashboard

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// clankerRosterBuildBudget is the bound a roster read of
// clankerRosterBudgetInstances instances must stay inside. The read is a map
// walk, one ledger stat and one gate check per row; the bound is far above
// what that costs so that it fails on a change of kind (a forge call, a
// tracker build, a per-row file parse), not on a slow CI machine.
const (
	clankerRosterBuildBudget     = 250 * time.Millisecond
	clankerRosterBudgetInstances = 60
	clankerRosterBudgetAttempts  = 5
)

func rosterTestServer(t *testing.T) *Server {
	t.Helper()
	return presenceTestServer(t,
		[]string{"reviewer", "scanner"},
		[]config.ClankerAgentGrant{
			{Login: "alice", Role: "reviewer"},
			{Login: "alice", Role: "scanner"},
		})
}

func rosterGet(t *testing.T, s *Server) ClankerRosterResponse {
	t.Helper()
	rec := httptest.NewRecorder()
	s.handleClankerRoster(rec, httptest.NewRequest(http.MethodGet, "/api/clankers/roster", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("roster status = %d, body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("roster Cache-Control = %q, want no-store: a cached roster is a stale roster", got)
	}
	var resp ClankerRosterResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode roster: %v (%s)", err, rec.Body.String())
	}
	return resp
}

func rosterBeat(t *testing.T, s *Server, body string) {
	t.Helper()
	if rec := presenceRequest(t, s, "alice", body); rec.Code != http.StatusOK {
		t.Fatalf("presence status = %d, body=%s", rec.Code, rec.Body.String())
	}
}

func rosterRelay(s *Server, connID, role string, now time.Time) *ContributorConnection {
	conn := &ContributorConnection{
		profile:     &ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted"},
		role:        role,
		lastPong:    now,
		connectedAt: now,
	}
	s.contributeHub.mu.Lock()
	s.contributeHub.connections[connID] = conn
	s.contributeHub.mu.Unlock()
	return conn
}

func rosterRow(t *testing.T, resp ClankerRosterResponse, instance string) FrontendClankerAgent {
	t.Helper()
	for _, a := range resp.Agents {
		if a.Instance == instance || a.InstanceID == instance {
			return a
		}
	}
	t.Fatalf("no roster row for %q in %+v", instance, resp.Agents)
	return FrontendClankerAgent{}
}

// rosterCountsAgree is the count invariant: the total and every group header
// are counted from the rows the same answer carries.
func rosterCountsAgree(t *testing.T, resp ClankerRosterResponse) {
	t.Helper()
	if resp.Count != len(resp.Agents) {
		t.Fatalf("count = %d, rows = %d: a header must never name more instances than are listed", resp.Count, len(resp.Agents))
	}
	want := map[string]int{}
	for _, a := range resp.Agents {
		want[a.Role+" "+a.Login]++
	}
	got := map[string]int{}
	for _, g := range resp.Groups {
		if _, dup := got[g.Role+" "+g.Login]; dup {
			t.Fatalf("group %s @%s is listed twice: %+v", g.Role, g.Login, resp.Groups)
		}
		got[g.Role+" "+g.Login] = g.Count
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("group counts = %v, rows per group = %v", got, want)
	}
}

// The roster is read from the presence table and the hub's connections at the
// moment of the request: a sign-off and a closed socket are gone from the very
// next read, with no status build in between, and the counts follow the rows.
func TestClankerRosterReflectsSignOffAndSocketCloseAtOnce(t *testing.T) {
	s := rosterTestServer(t)
	now := time.Now()
	rosterBeat(t, s, `{"role":"reviewer","instance":"worker-1","items":[],"ttl_s":90}`)
	rosterBeat(t, s, `{"role":"reviewer","instance":"worker-2","items":[],"ttl_s":90}`)
	rosterRelay(s, "conn-1", "scanner", now)

	first := rosterGet(t, s)
	rosterCountsAgree(t, first)
	if first.Count != 3 {
		t.Fatalf("roster = %+v, want two reviewer workers and one scanner relay", first.Agents)
	}
	// The status snapshot plays no part: there is none.
	if s.status != nil {
		t.Fatal("test precondition: no status snapshot was ever built")
	}

	rosterBeat(t, s, `{"role":"reviewer","instance":"worker-1","leaving":true}`)
	afterSignOff := rosterGet(t, s)
	rosterCountsAgree(t, afterSignOff)
	if afterSignOff.Count != 2 {
		t.Fatalf("after a sign-off the roster still has %d rows: %+v", afterSignOff.Count, afterSignOff.Agents)
	}
	for _, a := range afterSignOff.Agents {
		if a.Instance == "worker-1" {
			t.Fatalf("a signed-off worker is still listed: %+v", a)
		}
	}

	s.contributeHub.mu.Lock()
	delete(s.contributeHub.connections, "conn-1")
	s.contributeHub.mu.Unlock()
	afterClose := rosterGet(t, s)
	rosterCountsAgree(t, afterClose)
	if afterClose.Count != 1 || afterClose.Agents[0].Instance != "worker-2" {
		t.Fatalf("after the socket closed the roster = %+v, want only worker-2", afterClose.Agents)
	}
	if len(afterClose.Groups) != 1 || afterClose.Groups[0].Role != "reviewer" || afterClose.Groups[0].Count != 1 {
		t.Fatalf("groups = %+v, want one reviewer group of 1: an emptied group must not keep a header", afterClose.Groups)
	}

	// A worker that could not sign off lapses with its heartbeat lifetime and
	// not a second later: one second before the lifetime ends it is listed,
	// at the lifetime it is gone.
	const lifetime = 90 * time.Second
	if got := s.clankerRoster(time.Now().Add(lifetime - 5*time.Second)); got.Count != 1 {
		t.Fatalf("inside its lifetime the worker was dropped: %+v", got.Agents)
	}
	lapsed := s.clankerRoster(time.Now().Add(lifetime + time.Second))
	rosterCountsAgree(t, lapsed)
	if lapsed.Count != 0 || len(lapsed.Groups) != 0 || lapsed.Agents == nil {
		t.Fatalf("after the presence lifetime the roster = %+v (groups %+v), want an empty list", lapsed.Agents, lapsed.Groups)
	}
}

// What an external instance holds is what the claim ledger says it holds. The
// heartbeat is the worker's own account; where the two differ the ledger's
// item is the one shown and the row says so.
func TestClankerRosterItemIsTheLedgersHolder(t *testing.T) {
	s := rosterTestServer(t)
	claims := s.clankerLaneClaims()
	review := string(clankerLaneReviewQueue)

	// agrees: heartbeat and ledger name the same pull request.
	rosterBeat(t, s, `{"role":"reviewer","instance":"worker-agree","claim_instance":"pod-a-worker-agree","phase":"reviewing","ttl_s":90,
		"items":[{"repo":"Acme/Widgets","number":4,"kind":"review","state":"working","head_sha":"0A1B2C3D"}]}`)
	agreed, _, _ := claims.Claim("reviewer", "acme/widgets", 4, review, "alice#pod-a-worker-agree")

	// differs: the heartbeat still names a pull request the worker no longer
	// holds; the ledger says it holds another one.
	rosterBeat(t, s, `{"role":"reviewer","instance":"worker-differ","claim_instance":"pod-b-worker-differ","phase":"reviewing","ttl_s":90,
		"items":[{"repo":"acme/widgets","number":1,"kind":"review","state":"working"}]}`)
	claims.Claim("reviewer", "acme/widgets", 2, review, "alice#pod-b-worker-differ")

	// mid-claim: the worker reads idle, the ledger says it took an item.
	rosterBeat(t, s, `{"role":"reviewer","instance":"worker-quiet","claim_instance":"pod-c-worker-quiet","phase":"idle","ttl_s":90,"items":[]}`)
	claims.Claim("reviewer", "acme/widgets", 3, review, "alice#pod-c-worker-quiet")

	// lapsed: a lane worker reports an item it holds no claim on.
	rosterBeat(t, s, `{"role":"reviewer","instance":"worker-lapsed","claim_instance":"pod-d-worker-lapsed","phase":"reviewing","ttl_s":90,
		"items":[{"repo":"acme/widgets","number":7,"kind":"review","state":"working"}]}`)

	// taken: the item the worker reports is another holder's in the ledger.
	rosterBeat(t, s, `{"role":"reviewer","instance":"worker-taken","claim_instance":"pod-e-worker-taken","phase":"reviewing","ttl_s":90,
		"items":[{"repo":"acme/widgets","number":9,"kind":"review","state":"working"}]}`)
	claims.Claim("reviewer", "acme/widgets", 9, review, "bob#elsewhere")

	resp := rosterGet(t, s)
	rosterCountsAgree(t, resp)

	agree := rosterRow(t, resp, "worker-agree")
	if agree.Mismatch != "" {
		t.Fatalf("agreeing row is flagged: %q", agree.Mismatch)
	}
	if len(agree.Items) != 1 {
		t.Fatalf("agreeing row items = %+v, want the one pull request", agree.Items)
	}
	item := agree.Items[0]
	if item.Number != 4 || item.Source != clankerItemSourceLedger || item.ClaimState != clankerClaimStateLive ||
		item.ClaimHolder != "alice#pod-a-worker-agree" || item.HeadSHA != "0a1b2c3d" {
		t.Fatalf("agreeing item = %+v, want #4 from the ledger, live, with the reported head", item)
	}
	if item.Since != clankerRosterTime(agreed.ClaimedAt) || item.ClaimedAt != item.Since ||
		item.ClaimExpiresAt != clankerRosterTime(agreed.ExpiresAt) || item.ClaimExpiresAt == "" {
		t.Fatalf("agreeing item times = since %q claimed %q expires %q, want the ledger's %v / %v",
			item.Since, item.ClaimedAt, item.ClaimExpiresAt, agreed.ClaimedAt, agreed.ExpiresAt)
	}
	if agree.State != clankerStateReviewing || agree.LastSeen == "" || agree.ClaimInstance != "pod-a-worker-agree" {
		t.Fatalf("agreeing row = %+v, want reviewing with a last-seen time and its claim instance", agree)
	}

	differ := rosterRow(t, resp, "worker-differ")
	if len(differ.Items) != 1 || differ.Items[0].Number != 2 || differ.Items[0].Source != clankerItemSourceLedger {
		t.Fatalf("differing row items = %+v, want the ledger's #2 and not the heartbeat's #1", differ.Items)
	}
	if !strings.Contains(differ.Mismatch, "acme/widgets#1") || !strings.Contains(differ.Mismatch, "acme/widgets#2") {
		t.Fatalf("differing row mismatch = %q, want it to name what the heartbeat reports and what the ledger holds", differ.Mismatch)
	}

	quiet := rosterRow(t, resp, "worker-quiet")
	if len(quiet.Items) != 1 || quiet.Items[0].Number != 3 || quiet.State != clankerStateReviewing {
		t.Fatalf("mid-claim row = %+v, want the claimed #3 and reviewing, not idle", quiet)
	}
	if quiet.Mismatch == "" {
		t.Fatal("a worker reading idle while it holds a claim must be flagged")
	}

	lapsed := rosterRow(t, resp, "worker-lapsed")
	if len(lapsed.Items) != 1 || lapsed.Items[0].ClaimState != clankerClaimStateNone || lapsed.Items[0].ClaimExpiresAt != "" {
		t.Fatalf("lapsed row items = %+v, want #7 marked as having no live claim", lapsed.Items)
	}
	if !strings.Contains(lapsed.Mismatch, "no live claim") {
		t.Fatalf("lapsed row mismatch = %q, want it to say the claim is not live", lapsed.Mismatch)
	}

	taken := rosterRow(t, resp, "worker-taken")
	if len(taken.Items) != 1 || taken.Items[0].ClaimState != clankerClaimStateNone || taken.Items[0].ClaimHolder != "bob#elsewhere" {
		t.Fatalf("taken row items = %+v, want #9 with the ledger's holder named", taken.Items)
	}
	if !strings.Contains(taken.Mismatch, "bob#elsewhere") {
		t.Fatalf("taken row mismatch = %q, want it to name the ledger's holder", taken.Mismatch)
	}
	if resp.Mismatches != 4 {
		t.Fatalf("mismatches = %d, want the four disagreeing rows", resp.Mismatches)
	}

	// A released claim is gone from the next read, with no heartbeat needed.
	if outcome, _ := claims.Release("reviewer", "acme/widgets", 3, "alice#pod-c-worker-quiet"); outcome == "" {
		t.Fatal("release returned no outcome")
	}
	quiet = rosterRow(t, rosterGet(t, s), "worker-quiet")
	if len(quiet.Items) != 0 || quiet.State != clankerStateIdle || quiet.Mismatch != "" {
		t.Fatalf("after the release the row = %+v, want idle with no item and no flag", quiet)
	}

	// The status payload lists the same rows the roster does.
	now := time.Now()
	served := s.statusForDashboard(&StatusPayload{HiveID: "h"}, now, s.clankerStatusRows(now))
	if differ := rosterRow(t, ClankerRosterResponse{Agents: served.ClankerAgents}, "worker-differ"); len(differ.Items) != 1 || differ.Items[0].Number != 2 {
		t.Fatalf("the status payload's row = %+v, want the same ledger item the roster shows", differ)
	}
}

// The pairing rules, one case each, including the workers that send no claim
// instance and the ones that never use the lane.
func TestReconcileClankerRosterWithLedgerPairing(t *testing.T) {
	review := string(clankerLaneReviewQueue)
	at := time.Date(2026, 12, 22, 13, 0, 0, 0, time.UTC)
	claim := func(role, repo string, number int, source, holder string) clankerLaneClaim {
		return clankerLaneClaim{Role: role, Repo: repo, Number: number, Source: source, Holder: holder,
			ClaimKey: clankerLaneClaimKey(role, repo, number), ClaimedAt: at, ExpiresAt: at.Add(time.Minute)}
	}
	ext := func(instance, claimInstance, phase string, items ...FrontendClankerAgentItem) FrontendClankerAgent {
		return FrontendClankerAgent{Login: "alice", Role: "reviewer", Transport: "external",
			Instance: instance, ClaimInstance: claimInstance, Phase: phase, Items: items}
	}
	reported := func(number int) FrontendClankerAgentItem {
		return FrontendClankerAgentItem{Repo: "acme/widgets", Number: number, Kind: "review", State: "working", Source: clankerItemSourcePresence}
	}
	relayItem := FrontendClankerAgentItem{Repo: "acme/widgets", Number: 50, Kind: "issue", State: "working", Source: clankerItemSourceDispatch}

	rows := []FrontendClankerAgent{
		// 0: an older farm worker: no claim instance, but the claim holder's
		// instance ends in its presence instance.
		ext("worker-old", "", "", reported(10)),
		// 1: no claim instance and a holder name that does not contain the
		// presence instance: paired by the item it reports.
		ext("worker-cut", "", "", reported(11)),
		// 2: never used the lane: nothing to compare, nothing flagged.
		ext("tool-1", "", "", reported(12)),
		// 3: claiming, and the ledger already has its claim.
		ext("worker-claiming", "pod-worker-claiming", "claiming"),
		// 4: a finished item it still names, and a live claim on another.
		ext("worker-done", "pod-worker-done", "reviewing",
			FrontendClankerAgentItem{Repo: "acme/widgets", Number: 14, Kind: "review", State: "done"}),
		// 5: a relay holding an item another login has a claim on.
		{Login: "alice", Role: "reviewer", Transport: ClankerTransportRelay, InstanceID: "c-alice-1",
			Items: []FrontendClankerAgentItem{relayItem}, State: clankerStateWorking},
		// 6: same instance name under another role: a reviewer claim is not its.
		{Login: "alice", Role: "scanner", Transport: "external", Instance: "worker-old"},
		// 7: same instance name under another login.
		{Login: "bob", Role: "reviewer", Transport: "external", Instance: "worker-old"},
	}
	claims := []clankerLaneClaim{
		claim("reviewer", "acme/widgets", 10, review, "alice#pod-1-worker-old"),
		claim("reviewer", "acme/widgets", 11, review, "alice#pod-2-worker-cu"),
		claim("reviewer", "acme/widgets", 13, review, "alice#pod-worker-claiming"),
		claim("reviewer", "acme/widgets", 15, review, "alice#pod-worker-done"),
		claim("reviewer", "acme/widgets", 50, review, "alice#pod-9-worker-zzz"),
		claim("scanner", "acme/widgets", 60, clankerLaneSourceIssue, "alice#pod-1-scan-1"),
		claim("scanner", "acme/widgets", 61, clankerLaneSourceFixCI, "alice#pod-1-scan-2"),
	}
	before := append([]FrontendClankerAgent(nil), rows...)
	got := reconcileClankerRosterWithLedger(rows, claims)
	if !reflect.DeepEqual(rows, before) {
		t.Fatal("the reconcile pass modified the rows it was given")
	}
	if len(got) != len(rows) {
		t.Fatalf("rows out = %d, rows in = %d: the ledger pass must never add or drop an instance", len(got), len(rows))
	}

	if it := got[0].Items; len(it) != 1 || it[0].Number != 10 || it[0].ClaimState != clankerClaimStateLive || got[0].Mismatch != "" {
		t.Fatalf("older worker row = %+v, want #10 backed by its claim and no flag", got[0])
	}
	if it := got[1].Items; len(it) != 1 || it[0].Number != 11 || it[0].ClaimState != clankerClaimStateLive || got[1].Mismatch != "" {
		t.Fatalf("item-paired row = %+v, want #11 backed by the login's claim on it", got[1])
	}
	if it := got[2].Items; len(it) != 1 || it[0].Number != 12 || it[0].ClaimState != clankerClaimStateNone || got[2].Mismatch != "" {
		t.Fatalf("non-lane row = %+v, want #12 kept, marked unclaimed and not flagged", got[2])
	}
	if it := got[3].Items; len(it) != 1 || it[0].Number != 13 || it[0].Kind != clankerItemKindReview || got[3].Mismatch != "" || got[3].State != clankerStateReviewing {
		t.Fatalf("claiming row = %+v, want the claimed #13 as a review with no flag", got[3])
	}
	if it := got[4].Items; len(it) != 2 || it[0].Number != 15 || it[1].Number != 14 || it[1].ClaimState != "" {
		t.Fatalf("finished-item row = %+v, want the live #15 then the finished #14 untouched", got[4].Items)
	}
	if got[4].State != clankerStateReviewing {
		t.Fatalf("finished-item row state = %q, want reviewing from the live claim", got[4].State)
	}
	if !reflect.DeepEqual(got[5], rows[5]) {
		t.Fatalf("relay row changed: %+v, want the dispatch record untouched", got[5])
	}
	if len(got[6].Items) != 0 || len(got[7].Items) != 0 {
		t.Fatalf("a claim was paired across a role or a login: %+v / %+v", got[6], got[7])
	}

	// Kinds for claims with no reported item come from the lane they were
	// taken on.
	scan := []FrontendClankerAgent{
		{Login: "alice", Role: "scanner", Transport: "external", Instance: "scan-1", ClaimInstance: "pod-1-scan-1", Phase: "claiming"},
		{Login: "alice", Role: "scanner", Transport: "external", Instance: "scan-2", ClaimInstance: "pod-1-scan-2", Phase: "claiming"},
	}
	out := reconcileClankerRosterWithLedger(scan, claims)
	if out[0].Items[0].Kind != clankerItemKindIssue || out[0].State != clankerStateWorking {
		t.Fatalf("issue-lane claim row = %+v, want an issue being worked", out[0])
	}
	if out[1].Items[0].Kind != taskKindFixPR || out[1].State != codeStateRemediating {
		t.Fatalf("fix-lane claim row = %+v, want a fix-pr being remediated", out[1])
	}
	if got := reconcileClankerRosterWithLedger(nil, claims); len(got) != 0 {
		t.Fatalf("an empty roster grew rows from the ledger: %+v", got)
	}
}

func TestClankerRowStates(t *testing.T) {
	review := FrontendClankerAgentItem{Repo: "o/r", Number: 1, Kind: "review", State: "working"}
	task := FrontendClankerAgentItem{Repo: "o/r", Number: 2, Kind: "issue", State: "working"}
	fix := FrontendClankerAgentItem{Repo: "o/r", Number: 3, Kind: taskKindFixPR, State: codeStateRemediating}
	done := FrontendClankerAgentItem{Repo: "o/r", Number: 4, Kind: "review", State: "done"}
	for _, tc := range []struct {
		name, phase string
		items       []FrontendClankerAgentItem
		want        string
	}{
		{"no item, no phase", "", nil, clankerStateIdle},
		{"no item, idle", "idle", nil, clankerStateIdle},
		{"no item, claiming", "Claiming", nil, clankerStateClaiming},
		{"no item, starting", "starting", nil, clankerStateConnecting},
		{"no item, connecting", "connecting", nil, clankerStateConnecting},
		{"no item, unknown word", "pondering", nil, clankerStateIdle},
		{"no item, delivering", "delivering", nil, clankerStateIdle},
		{"review", "reviewing", []FrontendClankerAgentItem{review}, clankerStateReviewing},
		{"review, delivering", "delivering", []FrontendClankerAgentItem{review}, clankerStateDelivering},
		{"task", "", []FrontendClankerAgentItem{task}, clankerStateWorking},
		{"fix", "", []FrontendClankerAgentItem{fix}, codeStateRemediating},
		{"only a finished item", "claiming", []FrontendClankerAgentItem{done}, clankerStateClaiming},
		{"finished then live", "", []FrontendClankerAgentItem{done, task}, clankerStateWorking},
	} {
		if got := clankerExternalRowState(tc.phase, tc.items); got != tc.want {
			t.Errorf("external %s: state = %q, want %q", tc.name, got, tc.want)
		}
	}
	for _, tc := range []struct {
		name         string
		items        []FrontendClankerAgentItem
		modelPending bool
		want         string
	}{
		{"nothing held", nil, false, clankerStateIdle},
		{"no model yet", nil, true, clankerStateConnecting},
		{"task", []FrontendClankerAgentItem{task}, false, clankerStateWorking},
		{"task while model pending", []FrontendClankerAgentItem{task}, true, clankerStateWorking},
		{"fix first", []FrontendClankerAgentItem{fix, task}, false, codeStateRemediating},
		{"fix second", []FrontendClankerAgentItem{task, fix}, false, codeStateRemediating},
		{"review", []FrontendClankerAgentItem{review}, false, clankerStateReviewing},
	} {
		if got := clankerRelayRowState(tc.items, tc.modelPending); got != tc.want {
			t.Errorf("relay %s: state = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A relay row carries when it was last heard from, when each item was
// dispatched to it, and the state its dispatch record gives it.
func TestClankerRosterRelayRowCarriesDispatchTimes(t *testing.T) {
	s := rosterTestServer(t)
	now := time.Now()
	assigned := now.Add(-4 * time.Minute)
	fixed := now.Add(-90 * time.Second)

	busy := rosterRelay(s, "conn-busy", "scanner", now.Add(-10*time.Second))
	busy.connectedAt = now.Add(-time.Hour)
	busy.currentTask = &WSTaskAssign{TaskID: "t1", Kind: "issue", Repo: "acme/widgets", Number: 5}
	busy.taskAssignedAt = assigned
	busy.fixTasks = map[string]*WSTaskAssign{"fix-1": {TaskID: "fix-1", Kind: taskKindFixPR, Repo: "acme/widgets", Number: 6}}
	busy.fixTasksAt = map[string]time.Time{"fix-1": fixed}

	resumed := rosterRelay(s, "conn-resumed", "scanner", now)
	resumed.connectedAt = now.Add(-30 * time.Minute)
	resumed.currentTask = &WSTaskAssign{TaskID: "t2", Kind: "issue", Repo: "acme/widgets", Number: 7}
	resumed.resumedAssignedAt = assigned

	waiting := rosterRelay(s, "conn-waiting", "scanner", now)
	waiting.connectedAt = now.Add(-time.Minute)
	waiting.modelPendingSince = waiting.connectedAt

	resp := s.clankerRoster(now)
	rosterCountsAgree(t, resp)
	if resp.Count != 3 {
		t.Fatalf("roster = %+v, want the three relays", resp.Agents)
	}
	// Oldest connection first: c-alice-1 is the busy relay.
	row := rosterRow(t, resp, "c-alice-1")
	if row.State != codeStateRemediating || row.LastSeen != clankerRosterTime(now.Add(-10*time.Second)) {
		t.Fatalf("busy relay = %+v, want remediating and last seen at its newest heartbeat", row)
	}
	since := map[int]string{}
	for _, item := range row.Items {
		since[item.Number] = item.Since
		if item.Source != clankerItemSourceDispatch || item.ClaimState != "" {
			t.Fatalf("relay item %+v, want the dispatch record and no claim fields", item)
		}
	}
	if since[5] != clankerRosterTime(assigned) || since[6] != clankerRosterTime(fixed) {
		t.Fatalf("relay item start times = %v, want the task's %v and the fix's %v", since, assigned, fixed)
	}
	if row := rosterRow(t, resp, "c-alice-2"); len(row.Items) != 1 || row.Items[0].Since != clankerRosterTime(assigned) || row.State != clankerStateWorking {
		t.Fatalf("resumed relay = %+v, want its task's original start time", row)
	}
	if row := rosterRow(t, resp, "c-alice-3"); row.State != clankerStateConnecting || len(row.Items) != 0 {
		t.Fatalf("relay with no model yet = %+v, want connecting", row)
	}
}

// The heartbeat's optional detail: what is stored, what is kept across beats
// and what is refused.
func TestExternalWorkerPresenceCarriesPhaseHeadAndClaimInstance(t *testing.T) {
	s := rosterTestServer(t)
	clock := time.Date(2026, 12, 22, 13, 0, 0, 0, time.UTC)
	st := s.workerPresence()
	st.now = func() time.Time { return clock }

	rosterBeat(t, s, `{"role":"reviewer","instance":"worker-1","claim_instance":"pod-worker-1","phase":"Reviewing","ttl_s":90,
		"items":[{"repo":"acme/widgets","number":4,"kind":"review","state":"working","head_sha":"ABCDEF1"}]}`)
	first := st.List(clock)[0]
	if first.Phase != "reviewing" || first.ClaimInstance != "pod-worker-1" || !first.LastSeen.Equal(clock) ||
		first.Items[0].HeadSHA != "abcdef1" || !first.Items[0].Since.Equal(clock) {
		t.Fatalf("stored record = %+v, want the normalized phase, head and claim instance stamped now", first)
	}

	// 30s on: the same item again keeps its start; a lease-only refresh from
	// another tool changes neither the items nor the phase.
	clock = clock.Add(30 * time.Second)
	rosterBeat(t, s, `{"role":"reviewer","instance":"worker-1","ttl_s":90}`)
	refreshed := st.List(clock)[0]
	if refreshed.Phase != "reviewing" || refreshed.ClaimInstance != "pod-worker-1" || len(refreshed.Items) != 1 ||
		!refreshed.Items[0].Since.Equal(first.Items[0].Since) || !refreshed.LastSeen.Equal(clock) {
		t.Fatalf("after a lease-only refresh = %+v, want the item, its start and the phase kept and last seen moved", refreshed)
	}
	rosterBeat(t, s, `{"role":"reviewer","instance":"worker-1","phase":"delivering","ttl_s":90,
		"items":[{"repo":"acme/widgets","number":4,"kind":"review","state":"working","head_sha":"abcdef1"}]}`)
	same := st.List(clock)[0]
	if !same.Items[0].Since.Equal(first.Items[0].Since) || same.Phase != "delivering" || same.ClaimInstance != "pod-worker-1" {
		t.Fatalf("after a repeat of the item = %+v, want its first-reported time, the new phase and the kept claim instance", same)
	}

	// A different item starts its own clock; a beat that replaces the items
	// and names no phase clears the phase.
	clock = clock.Add(30 * time.Second)
	rosterBeat(t, s, `{"role":"reviewer","instance":"worker-1","ttl_s":90,
		"items":[{"repo":"acme/widgets","number":5,"kind":"review","state":"working"}]}`)
	next := st.List(clock)[0]
	if next.Items[0].Number != 5 || !next.Items[0].Since.Equal(clock) || next.Phase != "" {
		t.Fatalf("after a new item = %+v, want #5 started now and the stale phase cleared", next)
	}

	row := rosterRow(t, s.clankerRoster(clock), "worker-1")
	if row.LastSeen != clankerRosterTime(clock) || row.Items[0].Since != clankerRosterTime(clock) || row.Items[0].Source != clankerItemSourcePresence {
		t.Fatalf("roster row = %+v, want the heartbeat's last-seen and item start", row)
	}

	for name, body := range map[string]string{
		"a head that is not hex":       `{"role":"reviewer","instance":"worker-2","items":[{"repo":"acme/widgets","number":4,"head_sha":"unknown-head"}]}`,
		"a head that is too short":     `{"role":"reviewer","instance":"worker-2","items":[{"repo":"acme/widgets","number":4,"head_sha":"abc"}]}`,
		"a phase that is not a word":   `{"role":"reviewer","instance":"worker-2","phase":"<b>x</b>","items":[]}`,
		"a claim instance with a hash": `{"role":"reviewer","instance":"worker-2","claim_instance":"bob#worker","items":[]}`,
	} {
		if rec := presenceRequest(t, s, "alice", body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400 (%s)", name, rec.Code, rec.Body.String())
		}
	}
	for _, rec := range st.List(clock) {
		if rec.Instance == "worker-2" {
			t.Fatalf("a refused heartbeat stored a record: %+v", rec)
		}
	}
}

// The roster read touches no forge, builds no tracker and never waits on the
// status lock, so it answers while a status build holds that lock.
func TestClankerRosterNeedsNoForgeNoTrackerAndNoStatusLock(t *testing.T) {
	s := rosterTestServer(t)
	forge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("the roster read called the forge: %s %s", r.Method, r.URL.Path)
		http.Error(w, "the roster must not call the forge", http.StatusTeapot)
	}))
	t.Cleanup(forge.Close)
	s.deps.GHClient = github.NewClient("test-token", "acme", []string{"widgets"},
		slog.New(slog.NewTextHandler(io.Discard, nil)), forge.URL)

	now := time.Now()
	rosterBeat(t, s, `{"role":"reviewer","instance":"worker-1","claim_instance":"pod-worker-1","phase":"reviewing","ttl_s":90,
		"items":[{"repo":"acme/widgets","number":4,"kind":"review","state":"working"}]}`)
	s.clankerLaneClaims().Claim("reviewer", "acme/widgets", 4, string(clankerLaneReviewQueue), "alice#pod-worker-1")
	relay := rosterRelay(s, "conn-1", "scanner", now)
	relay.currentTask = &WSTaskAssign{TaskID: "t1", Kind: "issue", Repo: "acme/widgets", Number: 5}

	// A status build in progress: the write lock is held for the whole read.
	s.statusMu.Lock()
	done := make(chan ClankerRosterResponse, 1)
	go func() { done <- rosterGet(t, s) }()
	var resp ClankerRosterResponse
	select {
	case resp = <-done:
	case <-time.After(5 * time.Second):
		s.statusMu.Unlock()
		t.Fatal("the roster read waited on the status lock: it would be as slow as /api/status")
	}
	s.statusMu.Unlock()

	rosterCountsAgree(t, resp)
	if resp.Count != 2 {
		t.Fatalf("roster = %+v, want the worker and the relay", resp.Agents)
	}
	if row := rosterRow(t, resp, "worker-1"); len(row.Items) != 1 || row.Items[0].ClaimState != clankerClaimStateLive {
		t.Fatalf("worker row = %+v, want its ledger-backed item", row)
	}
	s.stageTrackerCacheMu.Lock()
	built, served := len(s.stageTrackerCache.body) > 0 || !s.stageTrackerCache.generatedAt.IsZero(), s.stageTrackerServed
	s.stageTrackerCacheMu.Unlock()
	if built || served {
		t.Fatalf("the roster read built or asked for the stage tracker (built=%v served=%v)", built, served)
	}
	if s.status != nil {
		t.Fatal("the roster read produced a status snapshot")
	}
}

// Sixty instances, half relays and half farm workers each holding a claim,
// are read inside the budget.
func TestClankerRosterSixtyInstancesInsideBudget(t *testing.T) {
	s := rosterTestServer(t)
	now := time.Now()
	review := string(clankerLaneReviewQueue)
	for i := 0; i < clankerRosterBudgetInstances/2; i++ {
		n := strconv.Itoa(i)
		relay := rosterRelay(s, "conn-"+n, "scanner", now)
		relay.currentTask = &WSTaskAssign{TaskID: "t" + n, Kind: "issue", Repo: "acme/widgets", Number: 1000 + i}
		relay.taskAssignedAt = now
		rosterBeat(t, s, `{"role":"reviewer","instance":"worker-`+n+`","claim_instance":"pod-`+n+`-worker-`+n+`","phase":"reviewing","ttl_s":90,
			"items":[{"repo":"acme/widgets","number":`+strconv.Itoa(2000+i)+`,"kind":"review","state":"working"}]}`)
		s.clankerLaneClaims().Claim("reviewer", "acme/widgets", 2000+i, review, "alice#pod-"+n+"-worker-"+n)
	}
	best := time.Duration(0)
	var resp ClankerRosterResponse
	for attempt := 0; attempt < clankerRosterBudgetAttempts; attempt++ {
		start := time.Now()
		resp = s.clankerRoster(time.Now())
		if took := time.Since(start); attempt == 0 || took < best {
			best = took
		}
	}
	rosterCountsAgree(t, resp)
	if resp.Count != clankerRosterBudgetInstances {
		t.Fatalf("roster rows = %d, want %d", resp.Count, clankerRosterBudgetInstances)
	}
	live := 0
	for _, a := range resp.Agents {
		if a.Mismatch != "" {
			t.Fatalf("row %+v is flagged in a fleet whose heartbeats and claims agree", a)
		}
		for _, item := range a.Items {
			if item.ClaimState == clankerClaimStateLive {
				live++
			}
		}
	}
	if live != clankerRosterBudgetInstances/2 {
		t.Fatalf("ledger-backed items = %d, want one per farm worker (%d)", live, clankerRosterBudgetInstances/2)
	}
	if best > clankerRosterBuildBudget {
		t.Fatalf("a roster of %d instances took %v, over the %v budget", clankerRosterBudgetInstances, best, clankerRosterBuildBudget)
	}
	t.Logf("roster of %d instances built in %v", clankerRosterBudgetInstances, best)
}

func TestClankerRosterRouteIsRegistered(t *testing.T) {
	s := rosterTestServer(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/clankers/roster", nil)
	_, pattern := s.mux.Handler(req)
	if pattern != "GET /api/clankers/roster" {
		t.Fatalf("GET /api/clankers/roster is routed to %q", pattern)
	}
	s.handleClankerRoster(rec, req)
	var resp ClankerRosterResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || !resp.OK || resp.Agents == nil || resp.Groups == nil {
		t.Fatalf("empty roster answer = %s (err %v), want ok with empty lists, not nulls", rec.Body.String(), err)
	}
	if _, err := time.Parse(time.RFC3339Nano, resp.GeneratedAt); err != nil {
		t.Fatalf("generated_at = %q: %v", resp.GeneratedAt, err)
	}
}
