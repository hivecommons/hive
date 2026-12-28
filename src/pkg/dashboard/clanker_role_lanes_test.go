package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fixqueue"
)

// shippedRoles are the agent roles the repository ships: the ACMM packs plus
// the known-agent metadata in config/defaults. The lane table must answer for
// every one of them.
var shippedRoles = []string{
	"reviewer", "scanner", "quality", "ci-maintainer", "architect", "outreach",
	"guide", "operations", "telemetry", "sec-check", "experimenter",
	"strategist", "dedupe", "redteam", "brainstorm", "hive-doctor",
}

// TestRoleLaneMappingIsExhaustiveOverConfiguredRoles pins that every
// configured role resolves to exactly one lane kind, that a supported lane
// names its source, and that a "none" lane always names its reason.
func TestRoleLaneMappingIsExhaustiveOverConfiguredRoles(t *testing.T) {
	cfg := &config.Config{}
	cfg.Agents = map[string]config.AgentConfig{}
	for _, role := range shippedRoles {
		cfg.Agents[role] = config.AgentConfig{Role: role, Enabled: true}
	}
	// Give the issue-lane roles real filters the way config defaults do, so
	// the table is exercised for both kinds.
	cfg.Agents["scanner"] = config.AgentConfig{Role: "scanner", Enabled: true, LaneKeywords: []string{"bug", "triage"}}
	cfg.Agents["quality"] = config.AgentConfig{Role: "quality", Enabled: true, LaneKeywords: []string{"test-coverage"}}

	for _, role := range shippedRoles {
		lane := resolveClankerLane(cfg, role)
		switch lane.Kind {
		case clankerLaneReviewQueue, clankerLaneCIQueue, clankerLaneIssues, clankerLaneCadence:
			if strings.TrimSpace(lane.Source) == "" {
				t.Errorf("%s: supported lane has no source: %+v", role, lane)
			}
			if lane.Reason != "" {
				t.Errorf("%s: supported lane carries a refusal reason: %+v", role, lane)
			}
		case clankerLaneNone:
			if strings.TrimSpace(lane.Reason) == "" {
				t.Errorf("%s: no-lane role must name why: %+v", role, lane)
			}
		default:
			t.Errorf("%s: unresolved lane kind %q", role, lane.Kind)
		}
	}

	// A configured role the table does not name is NOT refused: its lane
	// label still routes work to it, and the table must not become a second
	// gate over configured work.
	cfg.Agents["shadow"] = config.AgentConfig{Role: "shadow", Enabled: true}
	if lane := resolveClankerLane(cfg, "shadow"); lane.Kind != clankerLaneIssues || lane.Source == "" {
		t.Fatalf("configured label-routed role = %+v, want an issue lane", lane)
	}
	// A role with lane filters but no table entry is an issue lane.
	cfg.Agents["triage-helper"] = config.AgentConfig{Role: "triage-helper", Enabled: true, DetectKeywords: []string{"flaky"}}
	if lane := resolveClankerLane(cfg, "triage-helper"); lane.Kind != clankerLaneIssues {
		t.Fatalf("filtered role = %+v, want an issue lane", lane)
	}
	// A disabled role offers nothing even though it is configured.
	disabled := cfg.Agents["scanner"]
	disabled.Enabled = false
	cfg.Agents["scanner"] = disabled
	if lane := resolveClankerLane(cfg, "scanner"); lane.Kind != clankerLaneNone {
		t.Fatalf("disabled scanner = %+v, want none", lane)
	}
}

// scannerClankerHub builds a hub whose scanner lane is real (bug/triage
// keywords) with a granted scanner Clanker.
func scannerClankerHub(t *testing.T, laneKeywords []string) (*ContributeWSHub, *Server) {
	t.Helper()
	hub, s := clankerTestHub(t)
	cfg := s.deps.Config
	cfg.Agents["scanner"] = config.AgentConfig{Role: "scanner", Enabled: true, LaneKeywords: laneKeywords}
	cfg.Hub.ClankerAgentRoles = []string{"scanner"}
	cfg.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "scanner"}}
	return hub, s
}

func scannerClankerConn() *ContributorConnection {
	return &ContributorConnection{
		profile:      &ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted"},
		role:         "scanner",
		clankerAgent: true,
		lastPong:     time.Now(),
	}
}

// TestScannerClankerLaneFiltering pins the scanner lane's band: a scanner
// Clanker receives the board's actionable issues — including one whose title
// and labels carry none of the scanner role's keywords — and never an
// unstaged issue, whatever its title says.
func TestScannerClankerLaneFiltering(t *testing.T) {
	hub, s := scannerClankerHub(t, []string{"bug", "triage"})
	setStatusIssues(s,
		map[string]any{"number": float64(1), "title": "improve the documentation landing page", "author": "bob",
			"labels": []any{"stage/010-actionable"}},
		map[string]any{"number": float64(2), "title": "ordinary bug in parser", "author": "bob"},
	)
	if !hub.issueMatchesAgentRole("scanner", "myorg/repo1",
		map[string]any{"number": float64(1), "title": "improve the documentation landing page", "labels": []any{"stage/010-actionable"}}) {
		t.Fatal("a stage/010-actionable issue must match the scanner lane even without a keyword")
	}
	if hub.issueMatchesAgentRole("scanner", "myorg/repo1",
		map[string]any{"number": float64(2), "title": "ordinary bug in parser"}) {
		t.Fatal("an unstaged issue must not match the scanner lane, whatever its title says")
	}
	msg := hub.selectTask(scannerClankerConn())
	if msg == nil || msg.Type != "task_assign" || msg.Number != 1 {
		t.Fatalf("scanner Clanker should receive the actionable issue (#1), got %+v", msg)
	}
}

// TestOutOfLaneIssueIsNotOffered pins that an issue labelled for another
// role's lane is not stolen on a keyword overlap — for a KEYWORD lane. The
// scanner is deliberately exempt (see
// TestScannerTakesActionableIssueWhateverItsClassifierLane): its lane is the
// board's actionable band, which no classifier lane can fence it out of.
func TestOutOfLaneIssueIsNotOffered(t *testing.T) {
	hub, s := clankerTestHub(t)
	cfg := s.deps.Config
	cfg.Agents["quality"] = config.AgentConfig{Role: "quality", Enabled: true, LaneKeywords: []string{"test-coverage"}}
	cfg.Hub.ClankerAgentRoles = []string{"quality"}
	cfg.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "quality"}}
	setStatusIssues(s, map[string]any{
		"number": float64(3), "title": "bug: test coverage gap", "author": "bob", "lane": "scanner",
		"labels": []any{"stage/010-actionable"},
	})
	if hub.issueMatchesAgentRole("quality", "myorg/repo1", map[string]any{
		"number": float64(3), "title": "bug: test coverage gap", "lane": "scanner",
	}) {
		t.Fatal("quality must not take an issue the enumerator placed in the scanner lane")
	}
	conn := &ContributorConnection{
		profile:      &ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted"},
		role:         "quality",
		clankerAgent: true,
		lastPong:     time.Now(),
	}
	msg := hub.selectTask(conn)
	if msg == nil || msg.Type != "task_unavailable" || msg.Reason != taskUnavailableNoMatchingWork {
		t.Fatalf("out-of-lane issue was offered: %+v", msg)
	}
}

// TestScannerTakesActionableIssueWhateverItsClassifierLane pins the board
// agreement: the Activity Monitor's 010 band says "waiting for the scanner to
// pick it up" for every actionable issue, with no agent-lane carve-out, so the
// enumerator's lane field never fences the scanner out of actionable work.
func TestScannerTakesActionableIssueWhateverItsClassifierLane(t *testing.T) {
	hub, s := scannerClankerHub(t, []string{"bug"})
	setStatusIssues(s, map[string]any{
		"number": float64(3), "title": "test coverage gap in the relaunch path", "author": "bob", "lane": "quality",
		"labels": []any{"stage/010-actionable"},
	})
	if !hub.issueMatchesAgentRole("scanner", "myorg/repo1", map[string]any{
		"number": float64(3), "title": "test coverage gap in the relaunch path", "lane": "quality",
		"labels": []any{"stage/010-actionable"},
	}) {
		t.Fatal("scanner must take an actionable issue the classifier placed in the quality lane: the board's band has no agent lanes")
	}
	msg := hub.selectTask(scannerClankerConn())
	if msg == nil || msg.Type != "task_assign" || msg.Number != 3 {
		t.Fatalf("scanner Clanker should receive the actionable quality-lane issue (#3), got %+v", msg)
	}
}

// TestScannerClankerWithDisabledOrFilterlessLaneReceivesNothing proves both
// halves: a disabled lane is refused with a reason, and an enabled lane with no
// filters offers nothing outside its own lane label.
func TestScannerClankerWithDisabledOrFilterlessLaneReceivesNothing(t *testing.T) {
	// Disabled: refused before any candidate scan, with a reason that says so.
	hub, s := scannerClankerHub(t, []string{"bug"})
	agent := s.deps.Config.Agents["scanner"]
	agent.Enabled = false
	s.deps.Config.Agents["scanner"] = agent
	setStatusIssues(s, map[string]any{"number": float64(1), "title": "ordinary bug", "author": "bob"})
	msg := hub.selectTask(scannerClankerConn())
	if msg == nil || msg.Type != "task_unavailable" {
		t.Fatalf("disabled scanner lane was offered work: %+v", msg)
	}
	// The role gate (pre-existing) may refuse a disabled role first; either
	// refusal is a refusal, and the no-lane one names the lane.
	if msg.Reason != taskUnavailableRoleNoLane && msg.Reason != taskUnavailableRoleNotPermitted {
		t.Fatalf("disabled scanner refusal reason = %q", msg.Reason)
	}

	// Filterless: the lane exists but matches only issues the board shows in
	// its actionable band — an unstaged issue is not in it.
	hub, s = scannerClankerHub(t, nil)
	setStatusIssues(s, map[string]any{"number": float64(2), "title": "ordinary bug", "author": "bob"})
	if hub.issueMatchesAgentRole("scanner", "myorg/repo1",
		map[string]any{"number": float64(2), "title": "ordinary bug"}) {
		t.Fatal("a filterless scanner lane must not match an unstaged issue")
	}
	msg = hub.selectTask(scannerClankerConn())
	if msg == nil || msg.Type != "task_unavailable" || msg.Reason != taskUnavailableNoMatchingWork {
		t.Fatalf("filterless scanner lane was offered work: %+v", msg)
	}
}

// TestNoLaneRoleRefusedWithReason pins that a granted role with no work stream
// gets a refusal naming the reason rather than an idle connection.
// brainstorm keeps its none lane (it has no queue-effect class, so its turns
// are not governor-paced Clanker work); a cadence-lane producer such as
// strategist is covered by the cadence lane's own tests.
func TestNoLaneRoleRefusedWithReason(t *testing.T) {
	hub, s := clankerTestHub(t)
	cfg := s.deps.Config
	cfg.Agents["brainstorm"] = config.AgentConfig{Role: "brainstorm", Enabled: true}
	cfg.Hub.ClankerAgentRoles = []string{"brainstorm"}
	cfg.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "brainstorm"}}
	setStatusIssues(s, map[string]any{"number": float64(1), "title": "anything at all", "author": "bob"})
	conn := &ContributorConnection{
		profile:      &ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted"},
		role:         "brainstorm",
		clankerAgent: true,
		lastPong:     time.Now(),
	}
	msg := hub.selectTask(conn)
	if msg == nil || msg.Type != "task_unavailable" || msg.Reason != taskUnavailableRoleNoLane {
		t.Fatalf("no-lane role should be refused with %q, got %+v", taskUnavailableRoleNoLane, msg)
	}
	if !strings.Contains(strings.ToLower(msg.Message), "no work lane") {
		t.Fatalf("refusal message does not name the reason: %q", msg.Message)
	}
}

// TestCIQueueRoleIsNotHandedIssuesByTheSelector pins that a ci_queue role is
// never served issues by the websocket task selector, even when its
// lane_keywords / detect_keywords match a CI-labelled issue: its work is pull
// requests on GET /api/contribute/role-work, and the docs say this surface
// does not serve it issues (hivecommons/hive#25147 review).
func TestCIQueueRoleIsNotHandedIssuesByTheSelector(t *testing.T) {
	hub, s := clankerTestHub(t)
	cfg := s.deps.Config
	cfg.Agents["ci-maintainer"] = config.AgentConfig{
		Role: "ci-maintainer", Enabled: true,
		LaneKeywords:   []string{"ci-maintainer", "ci", "workflow-failure"},
		DetectKeywords: []string{"ci", "coverage"},
	}
	cfg.Hub.ClankerAgentRoles = []string{"ci-maintainer"}
	cfg.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "ci-maintainer"}}
	if lane := resolveClankerLane(cfg, "ci-maintainer"); lane.Kind != clankerLaneCIQueue {
		t.Fatalf("ci-maintainer lane = %+v, want ci_queue", lane)
	}
	if hub.issueMatchesAgentRole("ci-maintainer", "myorg/repo1", map[string]any{
		"title": "ci: coverage job red on main", "labels": []any{"workflow-failure"},
	}) {
		t.Fatal("a ci_queue role must not match an issue by keyword")
	}
	if hub.issueMatchesAgentRole("ci-maintainer", "myorg/repo1", map[string]any{
		"title": "nightly failed", "lane": "ci-maintainer",
	}) {
		t.Fatal("a ci_queue role must not match an issue even when labelled with its lane")
	}
	setStatusIssues(s, map[string]any{
		"number": float64(7), "title": "ci: coverage job red on main", "author": "bob",
		"labels": []any{"workflow-failure"}, "lane": "ci-maintainer",
	})
	conn := &ContributorConnection{
		profile:      &ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted"},
		role:         "ci-maintainer",
		clankerAgent: true,
		lastPong:     time.Now(),
	}
	msg := hub.selectTask(conn)
	if msg == nil || msg.Type != "task_unavailable" || msg.Reason != taskUnavailableRoleNoLane {
		t.Fatalf("ci_queue role should be refused issue work with %q, got %+v", taskUnavailableRoleNoLane, msg)
	}
	if !strings.Contains(msg.Message, "/api/contribute/role-work") {
		t.Fatalf("refusal message does not name the role-work route: %q", msg.Message)
	}
}

// TestConfiguredRoleOutsideTheTableStillRoutesByLaneLabel pins that a role the
// table does not name, and which configures no keywords, still receives issues
// explicitly labelled with its lane: the table is authoritative about "none"
// roles, never a second gate that silently refuses configured work.
func TestConfiguredRoleOutsideTheTableStillRoutesByLaneLabel(t *testing.T) {
	hub, s := clankerTestHub(t)
	cfg := s.deps.Config
	cfg.Agents["shadow"] = config.AgentConfig{Role: "shadow", Enabled: true}
	cfg.Hub.ClankerAgentRoles = []string{"shadow"}
	cfg.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "shadow"}}
	setStatusIssues(s,
		map[string]any{"number": float64(1), "title": "unrelated work", "author": "bob"},
		map[string]any{"number": float64(2), "title": "anything", "author": "bob", "lane": "shadow"},
	)
	conn := &ContributorConnection{
		profile:      &ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted"},
		role:         "shadow",
		clankerAgent: true,
		lastPong:     time.Now(),
	}
	msg := hub.selectTask(conn)
	if msg == nil || msg.Type != "task_assign" || msg.Number != 2 {
		t.Fatalf("label-routed role should receive #2, got %+v", msg)
	}
}

// TestLaneClaimKeyIsCanonicalOverRepoSpelling pins that two spellings of one
// repository share one claim, so one item cannot be held twice.
func TestLaneClaimKeyIsCanonicalOverRepoSpelling(t *testing.T) {
	if a, b := clankerLaneClaimKey("scanner", "MyOrg/Repo1/", 7), clankerLaneClaimKey("scanner", "myorg/repo1", 7); a != b {
		t.Fatalf("claim keys differ for one repository: %q vs %q", a, b)
	}
	if a, b := clankerLaneClaimKey("scanner", " myorg//repo1 ", 7), clankerLaneClaimKey("scanner", "myorg/repo1", 7); a != b {
		t.Fatalf("claim keys differ for slash/space variants: %q vs %q", a, b)
	}
	store := newClankerLaneClaimStore()
	if _, status, _ := store.Claim("scanner", "MyOrg/Repo1/", 7, "issue_lane", "alice"); status != "claimed" {
		t.Fatalf("first claim = %q", status)
	}
	if _, status, blocked := store.Claim("scanner", "myorg/repo1", 7, "issue_lane", "bob"); status != "held" || blocked == nil || blocked.Holder != "alice" {
		t.Fatalf("same item under another spelling = %q, blocked=%+v", status, blocked)
	}
}

// TestLaneClaimOneWorkerPerItemWithRenewal pins the claim record properties:
// one holder per item, renewal extends only the holder's claim, and release by
// another identity is refused by name.
func TestLaneClaimOneWorkerPerItemWithRenewal(t *testing.T) {
	store := newClankerLaneClaimStore()
	base := time.Now()
	store.now = func() time.Time { return base }

	first, status, blocked := store.Claim("scanner", "myorg/repo1", 7, "issue_lane", "alice")
	if status != "claimed" || blocked != nil {
		t.Fatalf("first claim = %q, blocked=%+v", status, blocked)
	}
	if first.ExpiresAt.Sub(base) != clankerLaneClaimTTL {
		t.Fatalf("claim TTL = %v, want %v", first.ExpiresAt.Sub(base), clankerLaneClaimTTL)
	}

	// A second worker gets the refusal, and it names the holder.
	if _, status, blocked := store.Claim("scanner", "myorg/repo1", 7, "issue_lane", "bob"); status != "held" || blocked == nil || blocked.Holder != "alice" {
		t.Fatalf("second worker claim = %q, blocked=%+v, want held by alice", status, blocked)
	}

	// Renewal moves the holder's expiry, never another identity's claim.
	base = base.Add(10 * time.Minute)
	store.now = func() time.Time { return base }
	renewed, status, _ := store.Renew("scanner", "myorg/repo1", 7, "alice")
	if status != "renewed" || !renewed.ExpiresAt.After(first.ExpiresAt) {
		t.Fatalf("renew = %q, expires %v (was %v)", status, renewed.ExpiresAt, first.ExpiresAt)
	}
	if _, status, blocked := store.Renew("scanner", "myorg/repo1", 7, "bob"); status != "held" || blocked == nil || blocked.Holder != "alice" {
		t.Fatalf("foreign renew = %q, blocked=%+v", status, blocked)
	}
	if status, blocked := store.Release("scanner", "myorg/repo1", 7, "bob"); status != "held" || blocked == nil {
		t.Fatalf("foreign release = %q, blocked=%+v", status, blocked)
	}
	if status, _ := store.Release("scanner", "myorg/repo1", 7, "alice"); status != "released" {
		t.Fatalf("holder release = %q", status)
	}
	// Once released the item is free again.
	if _, status, _ := store.Claim("scanner", "myorg/repo1", 7, "issue_lane", "bob"); status != "claimed" {
		t.Fatalf("reclaim after release = %q", status)
	}
	// An expired claim is not held by anyone.
	base = base.Add(clankerLaneClaimTTL + time.Minute)
	store.now = func() time.Time { return base }
	if _, held := store.liveClaim("scanner", "myorg/repo1", 7); held {
		t.Fatal("expired claim still reported as held")
	}
}

// roleWorkTestServer builds a server with a granted scanner Clanker and the
// given issues in the status snapshot.
func roleWorkTestServer(t *testing.T, issues ...map[string]any) *Server {
	t.Helper()
	s := localClankerTestServer(t)
	cfg := s.deps.Config
	cfg.Agents["scanner"] = config.AgentConfig{Role: "scanner", Enabled: true, LaneKeywords: []string{"bug"}}
	cfg.Agents["strategist"] = config.AgentConfig{Role: "strategist", Enabled: true}
	cfg.Hub.ClankerAgentRoles = []string{"scanner", "strategist"}
	cfg.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{
		{Login: "alice", Role: "scanner"},
		{Login: "alice", Role: "strategist"},
	}
	writeContributorProfileForTest(t, &ContributorProfile{
		GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted",
	})
	setStatusIssues(s, issues...)
	return s
}

func roleWorkGet(t *testing.T, s *Server, path, user string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if user != "" {
		req.Header.Set("X-Hive-User", user)
	}
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	return rec
}

func roleWorkPost(t *testing.T, s *Server, path, user string, body any) *httptest.ResponseRecorder {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(b)))
	req.Header.Set("Content-Type", "application/json")
	if user != "" {
		req.Header.Set("X-Hive-User", user)
	}
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	return rec
}

// TestRoleWorkSurfaceOffersOnlyLaneWork pins the read surface: in-lane issues
// are offered, an out-of-lane issue is not, and the claim record shape is the
// same for every lane.
func TestRoleWorkSurfaceOffersOnlyLaneWork(t *testing.T) {
	s := roleWorkTestServer(t,
		map[string]any{"number": float64(1), "title": "ordinary bug", "author": "bob", "url": "https://x/1",
			"labels": []any{"stage/010-actionable"}},
		map[string]any{"number": float64(2), "title": "docs only", "author": "bob"},
	)
	rec := roleWorkGet(t, s, "/api/contribute/role-work?role=scanner", "alice")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var resp clankerRoleWorkResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Lane != clankerLaneIssues || resp.Role != "scanner" {
		t.Fatalf("lane = %+v", resp)
	}
	if len(resp.Items) != 1 || resp.Items[0].Number != 1 || resp.Items[0].ClaimKey == "" {
		t.Fatalf("items = %+v, want only #1 with a claim key", resp.Items)
	}

	// A second caller sees the held item marked, not offered as free.
	writeContributorProfileForTest(t, &ContributorProfile{
		GitHubUsername: "bob", ContributorID: "c-bob", TrustTier: "trusted",
	})
	s.deps.Config.Hub.ClankerAgentGrants = append(s.deps.Config.Hub.ClankerAgentGrants,
		config.ClankerAgentGrant{Login: "bob", Role: "scanner"})
	claimRec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 1})
	if claimRec.Code != http.StatusOK {
		t.Fatalf("claim status %d: %s", claimRec.Code, claimRec.Body.String())
	}
	var claimBody map[string]any
	if err := json.Unmarshal(claimRec.Body.Bytes(), &claimBody); err != nil {
		t.Fatalf("decode claim: %v", err)
	}
	if claimBody["status"] != "claimed" {
		t.Fatalf("claim status = %v", claimBody["status"])
	}
	rec = roleWorkGet(t, s, "/api/contribute/role-work?role=scanner", "bob")
	if rec.Code != http.StatusOK {
		t.Fatalf("bob status %d: %s", rec.Code, rec.Body.String())
	}
	resp = clankerRoleWorkResponse{}
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if len(resp.Items) != 1 || resp.Items[0].ClaimedBy != "alice" || resp.Items[0].ClaimExpiresAt.IsZero() {
		t.Fatalf("held item should be shown as held by alice: %+v", resp.Items)
	}
	// And a claim by another worker is refused by name.
	rec = roleWorkPost(t, s, "/api/contribute/role-work/claim", "bob",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 1})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "alice") {
		t.Fatalf("foreign claim = %d %s, want 409 naming alice", rec.Code, rec.Body.String())
	}
	// The short repo name resolves to the same item, so it cannot be held as
	// a second claim.
	rec = roleWorkPost(t, s, "/api/contribute/role-work/claim", "bob",
		map[string]any{"role": "scanner", "repo": "repo1", "number": 1})
	if rec.Code != http.StatusConflict {
		t.Fatalf("short-name claim of a held item = %d %s, want 409", rec.Code, rec.Body.String())
	}
}

// TestRoleWorkClaimAdmitsListedFixQueueRow pins the fix-queue half of the
// issue lane's claim answer (hivecommons/hive#27099 review): the lane lists
// the fix queue's own rows (fix_ci/fix_review with no stage — the half the
// websocket's selectFixTask serves to relays), so a claim of one from a lane
// worker must land instead of answering not_in_lane on every poll. The
// one-PR-one-fixer rule still governs the claimed row: a second worker is
// refused as held, by name.
func TestRoleWorkClaimAdmitsListedFixQueueRow(t *testing.T) {
	s := roleWorkTestServer(t)
	s.contributeHub.fixQueue().Enqueue("", fixqueue.Item{
		Repo: "myorg/repo1", Number: 9, HeadSHA: "dead00beef", Title: "checks failing",
		Cause: fixqueue.Cause{Signature: "check-failing:9"},
	})
	// The row is listed on the scanner lane as the fix queue's own (no
	// stage: a board 070 row would carry one).
	items, _, _, _, _ := s.clankerUnclaimedItems(context.Background(), "scanner", 0)
	var listed *clankerRoleWorkItem
	for i := range items {
		if items[i].Number == 9 {
			listed = &items[i]
		}
	}
	if listed == nil {
		t.Fatalf("#9 not offered on the scanner lane; items = %+v", items)
	}
	if listed.Source != clankerLaneSourceFixCI {
		t.Fatalf("#9 source = %q, want the fix queue's %q", listed.Source, clankerLaneSourceFixCI)
	}
	// The claim lands: the lane must not refuse a row it listed.
	claimRec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 9, "instance": "worker-1"})
	if claimRec.Code != http.StatusOK {
		t.Fatalf("claim of a listed fix-queue row = %d %s, want 200", claimRec.Code, claimRec.Body.String())
	}
	var claimBody map[string]any
	if err := json.Unmarshal(claimRec.Body.Bytes(), &claimBody); err != nil {
		t.Fatalf("decode claim: %v", err)
	}
	if claimBody["status"] != "claimed" {
		t.Fatalf("claim status = %v (%s)", claimBody["status"], claimRec.Body.String())
	}
	// A second worker is refused as held by name, exactly as on every lane.
	writeContributorProfileForTest(t, &ContributorProfile{
		GitHubUsername: "bob", ContributorID: "c-bob", TrustTier: "trusted",
	})
	s.deps.Config.Hub.ClankerAgentGrants = append(s.deps.Config.Hub.ClankerAgentGrants,
		config.ClankerAgentGrant{Login: "bob", Role: "scanner"})
	rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "bob",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 9, "instance": "worker-2"})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "alice") {
		t.Fatalf("second claim of the fix-queue row = %d %s, want 409 naming alice", rec.Code, rec.Body.String())
	}
}

// TestRoleWorkClaimAppliesFixQueueDispatchRestrictions pins the claim-side
// restrictions of the fix-queue rung (hivecommons/hive#27099 review): the
// relay dispatch path refuses a directed row to every login but its author
// and skips rows the asking login cannot push (takeableFixes), so the lane
// must not admit them either. A row carrying the author's recorded direction
// is withheld from the lane's offer and refused to another worker's claim
// while the author's own claim lands, and a row the claiming login cannot
// push with its own credential is not admitted, because the claim lends no
// key.
func TestRoleWorkClaimAppliesFixQueueDispatchRestrictions(t *testing.T) {
	s := roleWorkTestServer(t)
	// A directed row: the fix queue bound it to its author (bob) by a
	// recorded direction (contribute_author_direction.go).
	s.contributeHub.fixQueue().Enqueue("", fixqueue.Item{
		Repo: "myorg/repo1", Number: 21, HeadSHA: "dead21beef", Title: "direction recorded",
		Cause: fixqueue.Cause{Signature: authorDirectionReason}, Owner: "bob",
	})
	// An ordinary fix-queue row, claimable by whoever can push it.
	s.contributeHub.fixQueue().Enqueue("", fixqueue.Item{
		Repo: "myorg/repo1", Number: 22, HeadSHA: "dead22beef", Title: "checks failing",
		Cause: fixqueue.Cause{Signature: "check-failing:22"},
	})
	// The directed row is withheld, not offered; the ordinary row is offered.
	items, withheldRows, _, _, _ := s.clankerUnclaimedItems(context.Background(), "scanner", 0)
	offered := map[int]bool{}
	for _, it := range items {
		offered[it.Number] = true
	}
	if offered[21] {
		t.Fatalf("#21 offered on the scanner lane; items = %+v", items)
	}
	if !offered[22] {
		t.Fatalf("#22 not offered on the scanner lane; items = %+v", items)
	}
	var directed *clankerRoleWorkWithheld
	for i := range withheldRows {
		if withheldRows[i].Number == 21 {
			directed = &withheldRows[i]
		}
	}
	if directed == nil {
		t.Fatalf("#21 not withheld on the scanner lane; withheld = %+v", withheldRows)
	}
	if directed.Reason != withheldReasonAuthorDirection || !strings.EqualFold(directed.ClaimedBy, "bob") {
		t.Fatalf("#21 withheld row = %+v, want %q for bob", directed, withheldReasonAuthorDirection)
	}
	// Another worker's claim of the directed row is refused: the row is not
	// in the lane for alice.
	rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 21, "instance": "worker-1"})
	if rec.Code != http.StatusConflict {
		t.Fatalf("foreign claim of a directed row = %d %s, want 409", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode refusal: %v", err)
	}
	if body["status"] != "not_in_lane" {
		t.Fatalf("foreign claim of a directed row status = %v (%s)", body["status"], rec.Body.String())
	}
	// The author's own claim of the directed row lands.
	writeContributorProfileForTest(t, &ContributorProfile{
		GitHubUsername: "bob", ContributorID: "c-bob", TrustTier: "trusted",
	})
	s.deps.Config.Hub.ClankerAgentGrants = append(s.deps.Config.Hub.ClankerAgentGrants,
		config.ClankerAgentGrant{Login: "bob", Role: "scanner"})
	rec = roleWorkPost(t, s, "/api/contribute/role-work/claim", "bob",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 21, "instance": "worker-2"})
	if rec.Code != http.StatusOK {
		t.Fatalf("author's claim of a directed row = %d %s, want 200", rec.Code, rec.Body.String())
	}
	body = map[string]any{}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode claim: %v", err)
	}
	if body["status"] != "claimed" {
		t.Fatalf("author's claim of a directed row status = %v (%s)", body["status"], rec.Body.String())
	}
	// A row the claiming login cannot push with its own credential is not
	// admitted: the claim lends no key, so a denied access answer refuses
	// the row rather than handing out work the turn can only fail at.
	s.contributeHub.fixPushAccessHook = fixAccessByLogin(map[string]fixAccess{"alice": fixAccessDenied}, fixAccessAllowed)
	rec = roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 22, "instance": "worker-3"})
	if rec.Code != http.StatusConflict {
		t.Fatalf("claim of an unpushable row = %d %s, want 409", rec.Code, rec.Body.String())
	}
	body = map[string]any{}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode refusal: %v", err)
	}
	if body["status"] != "not_in_lane" {
		t.Fatalf("claim of an unpushable row status = %v (%s)", body["status"], rec.Body.String())
	}
}

// TestRoleWorkClaimRefusesDirectedRowWithStandingNoWork pins the low leftover
// of the fix-queue rung's dispatch restrictions (hivecommons/hive#27099
// review): the listing withholds a directed row as the author's direction
// before its nothing-to-push check runs (clankerFixLaneItems), so the author's
// branch of the claim must re-read that record itself — the relay path
// (takeableFixes) skips a head a fixer reported nothing to push on for the
// author's own relay too (hivecommons/hive#25979), so the author's claim must
// not take back a head the lane has already answered.
func TestRoleWorkClaimRefusesDirectedRowWithStandingNoWork(t *testing.T) {
	s := roleWorkTestServer(t)
	// A directed row: the fix queue bound it to its author (bob) by a
	// recorded direction, and a fixer already judged its head nothing to
	// push.
	s.contributeHub.fixQueue().Enqueue("", fixqueue.Item{
		Repo: "myorg/repo1", Number: 31, HeadSHA: "dead31beef", Title: "direction recorded",
		Cause: fixqueue.Cause{Signature: authorDirectionReason}, Owner: "bob",
	})
	if !s.clankerLaneClaims().recordNoWork("myorg/repo1", 31, clankerLaneNoWork{HeadSHA: "dead31beef", Outcome: clankerLaneOutcomeNoWorkNeeded}) {
		t.Fatal("recording the outcome must succeed")
	}
	// The row is withheld from the lane's offer as the author's direction
	// (the listing names the direction first, so the no-work record does not
	// get its own row here) and never offered to workers generally.
	items, withheldRows, _, _, _ := s.clankerUnclaimedItems(context.Background(), "scanner", 0)
	for _, it := range items {
		if it.Number == 31 {
			t.Fatalf("#31 offered on the scanner lane; items = %+v", items)
		}
	}
	var directed *clankerRoleWorkWithheld
	for i := range withheldRows {
		if withheldRows[i].Number == 31 {
			directed = &withheldRows[i]
		}
	}
	if directed == nil || directed.Reason != withheldReasonAuthorDirection {
		t.Fatalf("#31 withheld row = %+v, want %q", directed, withheldReasonAuthorDirection)
	}
	// The author's own claim is refused all the same: the head carries a
	// standing nothing-to-push record, exactly the row the relay path skips.
	writeContributorProfileForTest(t, &ContributorProfile{
		GitHubUsername: "bob", ContributorID: "c-bob", TrustTier: "trusted",
	})
	s.deps.Config.Hub.ClankerAgentGrants = append(s.deps.Config.Hub.ClankerAgentGrants,
		config.ClankerAgentGrant{Login: "bob", Role: "scanner"})
	rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "bob",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 31, "instance": "worker-1"})
	if rec.Code != http.StatusConflict {
		t.Fatalf("author's claim of a directed no-work row = %d %s, want 409", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode refusal: %v", err)
	}
	if body["status"] != "not_in_lane" {
		t.Fatalf("author's claim of a directed no-work row status = %v (%s)", body["status"], rec.Body.String())
	}
	// Once the head moves the record lifts with it and the author's claim
	// lands again: the refusal follows the record, not the row.
	s.contributeHub.fixQueue().Enqueue("", fixqueue.Item{
		Repo: "myorg/repo1", Number: 31, HeadSHA: "dead31feed", Title: "direction recorded",
		Cause: fixqueue.Cause{Signature: authorDirectionReason}, Owner: "bob",
	})
	rec = roleWorkPost(t, s, "/api/contribute/role-work/claim", "bob",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 31, "instance": "worker-1"})
	if rec.Code != http.StatusOK {
		t.Fatalf("author's claim after the head moved = %d %s, want 200", rec.Code, rec.Body.String())
	}
	body = map[string]any{}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode claim: %v", err)
	}
	if body["status"] != "claimed" {
		t.Fatalf("author's claim after the head moved status = %v (%s)", body["status"], rec.Body.String())
	}
}

// TestRoleWorkClaimSerializesOneLoginsWorkerInstances pins the farm race this
// surface must close for a fleet: a reviewer farm runs many workers behind ONE
// shared GitHub login, and the claim store keys ownership on the holder. When
// every pod's claim arrives as the same login holder, a second worker's claim
// of the same item lands on the live record and answers "renewed", so N
// workers all run the same review turn (measured live: 14 workers on one PR
// while others sat unreviewed). The instance makes each worker its own holder:
// the second worker gets a 409 naming the first, only the owning instance
// renews or releases, and a caller that sends no instance keeps the old
// one-holder-per-login behaviour.
func TestRoleWorkClaimSerializesOneLoginsWorkerInstances(t *testing.T) {
	s := roleWorkTestServer(t,
		map[string]any{"number": float64(7), "title": "ordinary bug", "author": "bob", "url": "https://x/7",
			"labels": []any{"stage/010-actionable"}},
	)
	claimWith := func(instance string) *httptest.ResponseRecorder {
		return roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
			map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 7, "instance": instance})
	}
	decode := func(rec *httptest.ResponseRecorder) map[string]any {
		t.Helper()
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode claim answer: %v (body %s)", err, rec.Body.String())
		}
		return body
	}

	// The first worker of the login takes the item and the holder names it.
	first := decode(claimWith("worker-1"))
	if first["status"] != "claimed" {
		t.Fatalf("first claim = %v", first)
	}
	claim, ok := first["claim"].(map[string]any)
	if !ok || claim["holder"] != "alice#worker-1" {
		t.Fatalf("first claim holder = %v, want alice#worker-1", first)
	}
	if ttl, ok := first["claim_ttl_s"].(float64); !ok || ttl <= 0 {
		t.Fatalf("claim_ttl_s = %v, want the live claim lifetime", first["claim_ttl_s"])
	}

	// The second worker of the SAME login is refused by name: this is the
	// race the incident measured, and it must be a conflict, not a renewal.
	second := claimWith("worker-2")
	if second.Code != http.StatusConflict {
		t.Fatalf("second worker claim = %d %s, want 409", second.Code, second.Body.String())
	}
	if body := decode(second); body["held_by"] != "alice#worker-1" {
		t.Fatalf("second worker refusal names %v, want alice#worker-1", body["held_by"])
	}

	// The owning worker re-claiming (a restart taking its own claim back)
	// renews rather than conflicting with itself.
	if body := decode(claimWith("worker-1")); body["status"] != "renewed" {
		t.Fatalf("own re-claim = %v, want renewed", body["status"])
	}

	// Renew and release are holder-scoped the same way: another instance of
	// the login can neither renew nor release the owner's claim.
	for _, path := range []string{"/api/contribute/role-work/renew", "/api/contribute/role-work/release"} {
		rec := roleWorkPost(t, s, path, "alice",
			map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 7, "instance": "worker-2"})
		if rec.Code != http.StatusConflict {
			t.Fatalf("other instance %s = %d %s, want 409 held", path, rec.Code, rec.Body.String())
		}
	}
	rec := roleWorkPost(t, s, "/api/contribute/role-work/release", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 7, "instance": "worker-1"})
	if rec.Code != http.StatusOK {
		t.Fatalf("own release = %d %s", rec.Code, rec.Body.String())
	}
	// Released by its owner, the item is free for the other worker.
	if body := decode(claimWith("worker-2")); body["status"] != "claimed" {
		t.Fatalf("claim after release = %v, want claimed", body["status"])
	}

	// A caller that sends no instance keeps the one-holder-per-login
	// behaviour: the holder is the plain login.
	rec = roleWorkPost(t, s, "/api/contribute/role-work/release", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 7, "instance": "worker-2"})
	if rec.Code != http.StatusOK {
		t.Fatalf("own release by worker-2 = %d %s", rec.Code, rec.Body.String())
	}
	if body := decode(roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 7})); body["status"] != "claimed" {
		t.Fatalf("instance-less claim = %v", body)
	} else if c, ok := body["claim"].(map[string]any); !ok || c["holder"] != "alice" {
		t.Fatalf("instance-less holder = %v, want the plain login", body)
	}
	noInstance := roleWorkPost(t, s, "/api/contribute/role-work/release", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 7})
	if noInstance.Code != http.StatusOK {
		t.Fatalf("instance-less release = %d %s", noInstance.Code, noInstance.Body.String())
	}

	// An instance the store cannot key on safely is refused rather than
	// silently dropped: dropping it would collapse the login's workers onto
	// one holder and re-open the race.
	bad := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 7, "instance": "worker 1; drop table"})
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("invalid instance = %d %s, want 400", bad.Code, bad.Body.String())
	}
}

// TestRoleWorkClaimFleetCapCountsEveryInstanceOfTheLogin pins the capacity
// contract's two bounds. The relay fan-out bounds ONE worker instance (a farm
// worker holds one item), the grant's max_runners bounds the login's whole
// fleet of instances TOGETHER — so many workers sharing one login can each
// hold a different item, yet the login cannot multiply the grant's cap, and a
// caller minting a fresh instance string per claim cannot reset the count.
func TestRoleWorkClaimFleetCapCountsEveryInstanceOfTheLogin(t *testing.T) {
	s := roleWorkTestServer(t,
		map[string]any{"number": float64(1), "title": "first bug", "author": "bob", "url": "https://x/1",
			"labels": []any{"stage/010-actionable"}},
		map[string]any{"number": float64(2), "title": "second bug", "author": "bob", "url": "https://x/2",
			"labels": []any{"stage/010-actionable"}},
		map[string]any{"number": float64(3), "title": "third bug", "author": "bob", "url": "https://x/3",
			"labels": []any{"stage/010-actionable"}},
	)
	claimItem := func(instance string, number int) *httptest.ResponseRecorder {
		return roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
			map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": number, "instance": instance})
	}
	decodeStatus := func(rec *httptest.ResponseRecorder) map[string]any {
		t.Helper()
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode claim answer: %v (body %s)", err, rec.Body.String())
		}
		return body
	}

	// With no max_runners on the grant, the fan-out of 1 bounds each worker
	// instance: the first worker's second item is refused at_cap.
	if body := decodeStatus(claimItem("worker-1", 1)); body["status"] != "claimed" {
		t.Fatalf("first worker's first item = %v, want claimed", body)
	}
	second := claimItem("worker-1", 3)
	if second.Code != http.StatusTooManyRequests {
		t.Fatalf("first worker's second item = %d %s, want 429 at_cap", second.Code, second.Body.String())
	}
	if body := decodeStatus(second); body["status"] != "at_cap" || body["max_runners"] != float64(1) {
		t.Fatalf("per-instance refusal = %v, want at_cap with the instance's fan-out of 1", body)
	}
	// A second worker of the SAME login takes a DIFFERENT item: the farm
	// parallelism the instance-keyed holder exists for.
	if body := decodeStatus(claimItem("worker-2", 2)); body["status"] != "claimed" {
		t.Fatalf("second worker's own item = %v, want claimed", body)
	}

	// The grant now caps the login's fleet at two. A third claim from a
	// FRESH instance string — the evasion a per-instance count would allow —
	// is refused: the login's workers already hold two together.
	cfg := s.deps.Config
	cfg.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "scanner", MaxRunners: 2}}
	third := claimItem("worker-3", 3)
	if third.Code != http.StatusTooManyRequests {
		t.Fatalf("fresh instance over the fleet cap = %d %s, want 429 at_cap", third.Code, third.Body.String())
	}
	body := decodeStatus(third)
	if body["status"] != "at_cap" || body["max_runners"] != float64(2) || body["running"] != float64(2) {
		t.Fatalf("fleet refusal = %v, want at_cap max_runners 2 running 2", body)
	}
	if reason, _ := body["reason"].(string); !strings.Contains(reason, "whole fleet") {
		t.Fatalf("fleet refusal reason %q does not name the fleet-wide bound", reason)
	}
	// Renewing a held item is never refused at the cap: it is not a new runner.
	if body := decodeStatus(claimItem("worker-1", 1)); body["status"] != "renewed" {
		t.Fatalf("renewal at the fleet cap = %v, want renewed", body)
	}
	// Releasing one of the login's items returns room to the whole fleet.
	rec := roleWorkPost(t, s, "/api/contribute/role-work/release", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 1, "instance": "worker-1"})
	if rec.Code != http.StatusOK {
		t.Fatalf("release = %d %s", rec.Code, rec.Body.String())
	}
	if body := decodeStatus(claimItem("worker-3", 3)); body["status"] != "claimed" {
		t.Fatalf("claim after a fleet-wide release = %v, want claimed", body)
	}
}

// TestRoleWorkRefusesUngrantedAndNoLaneRoles pins that the pre-existing gate
// still decides admission, and that a role with no lane is refused with its
// reason rather than an empty page.
func TestRoleWorkRefusesUngrantedAndNoLaneRoles(t *testing.T) {
	s := roleWorkTestServer(t)
	// Anonymous.
	if rec := roleWorkGet(t, s, "/api/contribute/role-work?role=scanner", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous = %d, want 401", rec.Code)
	}
	// Identity without a profile: ungranted.
	if rec := roleWorkGet(t, s, "/api/contribute/role-work?role=scanner", "mallory"); rec.Code != http.StatusForbidden {
		t.Fatalf("ungranted = %d, want 403", rec.Code)
	}
	// Listed role, no grant for this identity.
	writeContributorProfileForTest(t, &ContributorProfile{
		GitHubUsername: "carol", ContributorID: "c-carol", TrustTier: "trusted",
	})
	if rec := roleWorkGet(t, s, "/api/contribute/role-work?role=scanner", "carol"); rec.Code != http.StatusForbidden {
		t.Fatalf("unlisted grant = %d, want 403", rec.Code)
	}
	// A junk role name never reaches the audit as caller-supplied text: it is
	// sanitized to "invalid" before it is logged or audited.
	resetClankerRefusalGate(t)
	if rec := roleWorkGet(t, s, "/api/contribute/role-work?role="+url.QueryEscape("Bad Role <x>"), "alice"); rec.Code != http.StatusForbidden {
		t.Fatalf("junk role = %d, want 403", rec.Code)
	}
	sawInvalid := false
	for _, row := range clankerRefusalAuditRows(s) {
		if strings.HasPrefix(row.Detail, "role=invalid, reason=") {
			sawInvalid = true
		}
		if strings.Contains(row.Detail, "Bad Role") {
			t.Fatalf("audit detail carries caller role text: %q", row.Detail)
		}
	}
	if !sawInvalid {
		t.Fatal("junk role refusal did not audit role=invalid")
	}

	// Granted role with no lane: refused with the reason. brainstorm keeps
	// its none lane (no queue-effect class); strategist answers a cadence
	// lane now (clanker_cadence_lane_test.go).
	s.deps.Config.Agents["brainstorm"] = config.AgentConfig{Role: "brainstorm", Enabled: true}
	s.deps.Config.Hub.ClankerAgentRoles = append(s.deps.Config.Hub.ClankerAgentRoles, "brainstorm")
	s.deps.Config.Hub.ClankerAgentGrants = append(s.deps.Config.Hub.ClankerAgentGrants,
		config.ClankerAgentGrant{Login: "alice", Role: "brainstorm"})
	rec := roleWorkGet(t, s, "/api/contribute/role-work?role=brainstorm", "alice")
	if rec.Code != http.StatusConflict {
		t.Fatalf("no-lane role = %d, want 409: %s", rec.Code, rec.Body.String())
	}
	var resp clankerRoleWorkResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Lane != clankerLaneNone || strings.TrimSpace(resp.Reason) == "" {
		t.Fatalf("no-lane response = %+v", resp)
	}
	if !strings.Contains(strings.ToLower(resp.Reason), "separable work stream") {
		t.Fatalf("no-lane reason does not say the role has no work stream: %q", resp.Reason)
	}
}

// TestReviewerLaneStaysOnItsExistingQueue pins that the reviewer is served by
// the SAME review queue the gated route and /api/review/queue serve, mapped
// into the generic record shape: the generic surface expresses reviewer, so it
// is not a parallel implementation.
func TestReviewerLaneStaysOnItsExistingQueue(t *testing.T) {
	t.Setenv("HIVE_CONTRIBUTORS_DIR", t.TempDir())
	s := reviewQueueTestServer(t, filepath.Join(t.TempDir(), "review-verdicts.json"))
	cfg := s.deps.Config
	cfg.Agents["reviewer"] = config.AgentConfig{Role: "reviewer", Enabled: true}
	cfg.Hub.ClankerAgentRoles = []string{"reviewer"}
	cfg.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "reviewer"}}
	writeContributorProfileForTest(t, &ContributorProfile{
		GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted",
	})

	generic := roleWorkGet(t, s, "/api/contribute/role-work?role=reviewer", "alice")
	if generic.Code != http.StatusOK {
		t.Fatalf("generic reviewer lane = %d: %s", generic.Code, generic.Body.String())
	}
	var genericResp clankerRoleWorkResponse
	if err := json.Unmarshal(generic.Body.Bytes(), &genericResp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	review := decodeReviewQueue(t, doOwnerGet(s, "/api/review/queue"))
	if genericResp.Lane != clankerLaneReviewQueue {
		t.Fatalf("reviewer lane = %q", genericResp.Lane)
	}
	if genericResp.Total != review.Total || len(genericResp.Items) != len(review.Items) {
		t.Fatalf("generic reviewer lane = %d/%d items, review queue = %d/%d",
			genericResp.Total, len(genericResp.Items), review.Total, len(review.Items))
	}
	for i, item := range genericResp.Items {
		if item.Source != string(clankerLaneReviewQueue) {
			t.Fatalf("item %d source = %q", i, item.Source)
		}
		if item.Repo != review.Items[i].Repo || item.Number != review.Items[i].Number || item.HeadSHA != review.Items[i].HeadSHA {
			t.Fatalf("item %d = %+v, review queue item = %+v", i, item, review.Items[i])
		}
	}
	// A PR outside the review queue cannot be claimed through the lane.
	rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "reviewer", "repo": "repo1", "number": 999})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "not in the reviewer lane") {
		t.Fatalf("out-of-queue claim = %d %s", rec.Code, rec.Body.String())
	}
}

// TestClankerLaneClaimTTLIsShortAndConfigurable pins the recovery bound: the
// lane claim is the only thing hiding an item from every other worker, so a
// dead holder must not be able to keep it for the old hardcoded half hour. The
// store applies the configured lifetime, the resolver defaults it to a minute
// and refuses anything under the floor, and the lane answer advertises the same
// number so a worker renews on the live value rather than on a compiled-in one.
func TestClankerLaneClaimTTLIsShortAndConfigurable(t *testing.T) {
	cfg := &config.Config{}
	cfg.Hub.ClankerLaneClaimTTLS = 0
	if got, want := clankerLaneClaimTTLFromConfig(cfg), time.Duration(config.DefaultClankerLaneClaimTTLS)*time.Second; got != want {
		t.Fatalf("default claim TTL = %v, want %v", got, want)
	}
	if got, want := clankerLaneClaimTTLFromConfig(nil), time.Duration(config.DefaultClankerLaneClaimTTLS)*time.Second; got != want {
		t.Fatalf("nil-config claim TTL = %v, want %v", got, want)
	}
	cfg.Hub.ClankerLaneClaimTTLS = 1
	if got, want := clankerLaneClaimTTLFromConfig(cfg), time.Duration(config.MinClankerLaneClaimTTLS)*time.Second; got != want {
		t.Fatalf("below-floor claim TTL = %v, want the floor %v", got, want)
	}
	cfg.Hub.ClankerLaneClaimTTLS = 90
	if got, want := clankerLaneClaimTTLFromConfig(cfg), 90*time.Second; got != want {
		t.Fatalf("configured claim TTL = %v, want %v", got, want)
	}

	// The store applies the TTL it was built with, and expires on it.
	store := newClankerLaneClaimStoreWithTTL(90 * time.Second)
	base := time.Now()
	store.now = func() time.Time { return base }
	claim, status, _ := store.Claim("scanner", "myorg/repo1", 7, "issue_lane", "alice")
	if status != "claimed" {
		t.Fatalf("claim = %q", status)
	}
	if got, want := claim.ExpiresAt.Sub(base), 90*time.Second; got != want {
		t.Fatalf("claim lifetime = %v, want %v", got, want)
	}
	base = base.Add(91 * time.Second)
	store.now = func() time.Time { return base }
	if _, held := store.liveClaim("scanner", "myorg/repo1", 7); held {
		t.Fatal("claim outlived its configured TTL: a dead holder would strand the item")
	}

	// A store built with no TTL keeps the documented fallback.
	if got := newClankerLaneClaimStore().claimTTL(); got != clankerLaneClaimTTL {
		t.Fatalf("fallback claim TTL = %v, want %v", got, clankerLaneClaimTTL)
	}

	// The lane answer carries the live value so workers renew against it.
	s := roleWorkTestServer(t,
		map[string]any{"number": float64(1), "title": "ordinary bug", "author": "bob", "url": "https://x/1"},
	)
	s.deps.Config.Hub.ClankerLaneClaimTTLS = 45
	rec := roleWorkGet(t, s, "/api/contribute/role-work?role=scanner", "alice")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var resp clankerRoleWorkResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.ClaimTTLS != 45 {
		t.Fatalf("claim_ttl_s = %d, want the configured 45", resp.ClaimTTLS)
	}
}

// TestClankerLaneServerStoreFollowsLiveConfigTTL pins the wiring the server
// relies on: the store the SERVER builds applies hub.clanker_lane_claim_ttl_s,
// and because hive.yaml is hot-reloaded in place, an edited value reaches the
// next claim and the lane answer together. A TTL frozen at first use would let
// the advertised number drift from the applied one, and a worker renewing on
// the advertised cadence would lose its claim to a second worker.
func TestClankerLaneServerStoreFollowsLiveConfigTTL(t *testing.T) {
	s := roleWorkTestServer(t,
		map[string]any{"number": float64(1), "title": "ordinary bug", "author": "bob", "url": "https://x/1"},
		map[string]any{"number": float64(2), "title": "another bug", "author": "bob", "url": "https://x/2"},
	)
	s.deps.Config.Hub.ClankerLaneClaimTTLS = 45
	store := s.clankerLaneClaims()
	base := time.Now()
	store.now = func() time.Time { return base }
	claim, status, _ := store.Claim("scanner", "myorg/repo1", 1, "issue_lane", "alice")
	if status != "claimed" {
		t.Fatalf("claim = %q", status)
	}
	if got := claim.ExpiresAt.Sub(base); got != 45*time.Second {
		t.Fatalf("server store claim lifetime = %v, want the configured 45s", got)
	}

	// Simulate a hot reload: the same config pointer, a new value.
	s.deps.Config.Hub.ClankerLaneClaimTTLS = 120
	claim, status, _ = store.Claim("scanner", "myorg/repo1", 2, "issue_lane", "alice")
	if status != "claimed" {
		t.Fatalf("second claim = %q", status)
	}
	if got := claim.ExpiresAt.Sub(base); got != 120*time.Second {
		t.Fatalf("after reload claim lifetime = %v, want 120s", got)
	}
	rec := roleWorkGet(t, s, "/api/contribute/role-work?role=scanner", "alice")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var resp clankerRoleWorkResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.ClaimTTLS != 120 {
		t.Fatalf("claim_ttl_s = %d, want the reloaded 120 the store applies", resp.ClaimTTLS)
	}
}
