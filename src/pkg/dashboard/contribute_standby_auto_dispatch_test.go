package dashboard

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	standbypkg "github.com/hivecommons/hive/pkg/standby"
)

func standbyAutoDispatchConfig(auto bool, floor string, cap int) *config.Config {
	return &config.Config{
		Project: config.ProjectConfig{Org: "alice", Repos: []string{"repo"}},
		AgentRuntimeConfig: config.AgentRuntimeConfig{
			Agents: map[string]config.AgentConfig{"quality": {
				Mode: "ISSUES_AND_PRS",
				Standby: &config.StandbyConfig{
					Enabled:                true,
					AutoDispatch:           auto,
					MinModelCapability:     floor,
					DailyCapPerContributor: cap,
				},
			}},
		},
		Hub: config.HubConfig{
			StandbyContributors: []string{"alice"},
			StandbyModelTiers: []config.StandbyModelTier{{
				Backend: "copilot",
				Model:   "gpt-5.4-mini",
				Tier:    "T2",
			}},
			StandbyItemTiers: []config.StandbyItemTier{{
				Repo:   "alice/repo",
				Label:  "standby-e2e-t3",
				Tier:   "T2",
				Signal: "tiny diff plus green tests",
			}},
		},
	}
}

func connectStandbyRelay(t *testing.T, s *Server, tsURL string) *websocket.Conn {
	t.Helper()
	token, _ := registerWSUser(t, s, "alice")
	conn, _, err := websocket.DefaultDialer.Dial(tsURL, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	readMsg(t, conn) // challenge
	if err := conn.WriteJSON(WSMessage{
		Type:              "auth_response",
		RegistrationToken: token,
		CLIBackend:        "copilot",
		Model:             "gpt-5.4-mini",
		Capabilities:      &ContributorCapabilities{RelayProtocolVersion: contributorProtocolVersion},
	}); err != nil {
		t.Fatalf("auth write: %v", err)
	}
	if msg := readMsg(t, conn); msg.Type != "auth_ok" {
		t.Fatalf("auth = %s: %s", msg.Type, msg.Reason)
	}
	if err := conn.WriteJSON(WSMessage{Type: "standby_declare", Seq: 2, Standby: &WSStandby{Lanes: []string{"quality"}}}); err != nil {
		t.Fatalf("standby write: %v", err)
	}
	if msg := readMsg(t, conn); msg.Type != "standby_ack" {
		t.Fatalf("standby ack = %s: %s", msg.Type, msg.Reason)
	}
	return conn
}

func seedStandbyAutoQueue(s *Server) {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	s.status = standbyAutoStatus(1, false)
}

func standbyAutoStatus(number int, held bool) *StatusPayload {
	return &StatusPayload{Governor: FrontendGovernor{SuppressedLanes: []string{"quality"}}, Repos: []FrontendRepo{{
		Name: "repo",
		Full: "alice/repo",
		ActionableIssues: []any{map[string]any{
			"repo":   "alice/repo",
			"number": float64(number),
			"title":  "tiny standby item",
			"lane":   "quality",
			"labels": []any{"standby-e2e-t3"},
		}},
	}}}
}

func standbyAutoDispatchHarness(t *testing.T, cfg *config.Config) (*Server, *websocket.Conn) {
	t.Helper()
	s, ts := setupWSTest(t)
	t.Cleanup(ts.Close)
	if s.deps == nil {
		s.deps = &Dependencies{}
	}
	s.deps.Config = cfg
	s.deps.GHClient = standbyRepoVisibilityClient(t, false, false)
	s.contributeHub.persistTaskLedgers = false
	seedStandbyAutoQueue(s)
	return s, connectStandbyRelay(t, s, wsURL(ts))
}

func TestStandbyAutoDispatchOffByDefault(t *testing.T) {
	cfg := standbyAutoDispatchConfig(false, "T2", 1)
	s, conn := standbyAutoDispatchHarness(t, cfg)

	s.contributeHub.AutoDispatchStandby([]string{"quality"})
	conn.SetReadDeadline(testReadDeadline())
	if _, _, err := conn.ReadMessage(); err == nil {
		t.Fatal("auto_dispatch=false sent an assignment")
	}
}

func TestStandbyAutoDispatchAssignsThroughHoldMarkedPath(t *testing.T) {
	cfg := standbyAutoDispatchConfig(true, "T2", 1)
	s, conn := standbyAutoDispatchHarness(t, cfg)

	s.contributeHub.AutoDispatchStandby([]string{"quality"})
	msg := readMsg(t, conn)
	if msg.Type != "task_assign" {
		t.Fatalf("auto dispatch msg = %s: %s", msg.Type, msg.Reason)
	}
	h := s.contributeHub
	h.completedMu.Lock()
	outcomes := len(h.standbyOutcomes)
	h.completedMu.Unlock()
	if outcomes != 0 {
		t.Fatalf("dispatch created %d PR outcome rows for an issue", outcomes)
	}
	if msg.StandbyLane != "quality" || msg.StandbyTier != "T2" {
		t.Fatalf("standby markers = lane %q tier %q, want quality/T2", msg.StandbyLane, msg.StandbyTier)
	}
}

func TestStandbyAutoDispatchUsesAcceptedFreshStatusQueue(t *testing.T) {
	cfg := standbyAutoDispatchConfig(true, "T2", 1)
	s, conn := standbyAutoDispatchHarness(t, cfg)

	status := standbyAutoStatus(2, false)
	status.Governor.SuppressedLanes = []string{"quality"}
	if !s.UpdateStatusIfFresh(status, s.BeginStatusSnapshot()) {
		t.Fatal("fresh status was not published")
	}
	msg := readMsg(t, conn)
	if msg.Number != 2 {
		t.Fatalf("auto dispatch used issue #%d, want fresh status issue #2", msg.Number)
	}
}

func TestStandbyAutoDispatchSkipsHeldQueueItems(t *testing.T) {
	cfg := standbyAutoDispatchConfig(true, "T2", 1)
	cfg.Hub.ContributeQueueHold = []string{"alice/repo#1"}
	s, conn := standbyAutoDispatchHarness(t, cfg)

	s.contributeHub.AutoDispatchStandby([]string{"quality"})
	conn.SetReadDeadline(testReadDeadline())
	if _, _, err := conn.ReadMessage(); err == nil {
		t.Fatal("auto dispatch assigned an operator-held item")
	}
}

func TestStandbyAutoDispatchRespectsCapFloorAndSuspension(t *testing.T) {
	t.Run("cap exhausted", func(t *testing.T) {
		cfg := standbyAutoDispatchConfig(true, "T2", 1)
		s, conn := standbyAutoDispatchHarness(t, cfg)
		s.contributeHub.recordStandbyDispatch("alice", "quality", testNow())
		s.contributeHub.AutoDispatchStandby([]string{"quality"})
		conn.SetReadDeadline(testReadDeadline())
		if _, _, err := conn.ReadMessage(); err == nil {
			t.Fatal("cap-exhausted standby contributor was assigned")
		}
	})

	t.Run("below floor", func(t *testing.T) {
		cfg := standbyAutoDispatchConfig(true, "T1", 1)
		s, conn := standbyAutoDispatchHarness(t, cfg)
		s.contributeHub.AutoDispatchStandby([]string{"quality"})
		conn.SetReadDeadline(testReadDeadline())
		if _, _, err := conn.ReadMessage(); err == nil {
			t.Fatal("below-floor standby contributor was assigned")
		}
	})

	t.Run("suspended", func(t *testing.T) {
		cfg := standbyAutoDispatchConfig(true, "T2", 1)
		s, conn := standbyAutoDispatchHarness(t, cfg)
		key := standbyOutcomeKey("alice", standbypkg.Configuration{Backend: "copilot", Model: "gpt-5.4-mini"})
		s.contributeHub.appendStandbyOutcome(standbyOutcomeRecord{Key: key, Lane: "quality", Kind: standbypkg.OutcomeClosedUnmerged})
		s.contributeHub.appendStandbyOutcome(standbyOutcomeRecord{Key: key, Lane: "quality", Kind: standbypkg.OutcomeClosedUnmerged})
		s.contributeHub.AutoDispatchStandby([]string{"quality"})
		conn.SetReadDeadline(testReadDeadline())
		if _, _, err := conn.ReadMessage(); err == nil {
			t.Fatal("suspended standby contributor was assigned")
		}
	})
}

func TestStandbyAutoDispatchNoDispatchWhenZeroQualify(t *testing.T) {
	cfg := standbyAutoDispatchConfig(true, "T2", 1)
	cfg.Hub.StandbyModelTiers = nil
	s, conn := standbyAutoDispatchHarness(t, cfg)

	s.contributeHub.AutoDispatchStandby([]string{"quality"})
	conn.SetReadDeadline(testReadDeadline())
	if _, _, err := conn.ReadMessage(); err == nil {
		t.Fatal("unmapped configuration with 0 qualifying contributors was assigned")
	}
}

func TestStandbyDispatchRefusesDisabledLane(t *testing.T) {
	cfg := standbyAutoDispatchConfig(true, "T2", 1)
	cfg.Agents["quality"].Standby.Enabled = false
	s, _ := standbyAutoDispatchHarness(t, cfg)

	_, err := s.contributeHub.DispatchStandby("quality", "")
	if err == nil || !strings.Contains(err.Error(), string(standbypkg.ReasonStandbyDisabled)) {
		t.Fatalf("DispatchStandby disabled lane error = %v, want %s", err, standbypkg.ReasonStandbyDisabled)
	}
}

func TestStandbyDispatchPrivateRepoGate(t *testing.T) {
	t.Run("default off", func(t *testing.T) {
		cfg := standbyAutoDispatchConfig(true, "T2", 1)
		s, _ := standbyAutoDispatchHarness(t, cfg)
		s.deps.GHClient = standbyRepoVisibilityClient(t, true, false)

		_, err := s.contributeHub.DispatchStandby("quality", "")
		if err == nil || !strings.Contains(err.Error(), taskUnavailablePrivateRepo) {
			t.Fatalf("DispatchStandby private repo error = %v, want %s", err, taskUnavailablePrivateRepo)
		}
	})
	t.Run("allowed by config", func(t *testing.T) {
		cfg := standbyAutoDispatchConfig(true, "T2", 1)
		cfg.Hub.StandbyAllowPrivateRepos = true
		s, _ := standbyAutoDispatchHarness(t, cfg)

		msg, err := s.contributeHub.DispatchStandby("quality", "")
		if err != nil {
			t.Fatalf("DispatchStandby allowed private repo: %v", err)
		}
		if msg == nil || msg.Type != "task_assign" {
			t.Fatalf("DispatchStandby msg = %#v, want task_assign", msg)
		}
	})
	t.Run("visibility error", func(t *testing.T) {
		cfg := standbyAutoDispatchConfig(true, "T2", 1)
		s, _ := standbyAutoDispatchHarness(t, cfg)
		s.deps.GHClient = standbyRepoVisibilityClient(t, false, true)

		_, err := s.contributeHub.DispatchStandby("quality", "")
		if err == nil || !strings.Contains(err.Error(), taskUnavailablePrivateRepo) {
			t.Fatalf("DispatchStandby visibility error = %v, want %s", err, taskUnavailablePrivateRepo)
		}
	})
	t.Run("public repo", func(t *testing.T) {
		cfg := standbyAutoDispatchConfig(true, "T2", 1)
		s, _ := standbyAutoDispatchHarness(t, cfg)
		s.deps.GHClient = standbyRepoVisibilityClient(t, false, false)

		msg, err := s.contributeHub.DispatchStandby("quality", "")
		if err != nil {
			t.Fatalf("DispatchStandby public repo: %v", err)
		}
		if msg == nil || msg.Repo != "alice/repo" || msg.Number != 1 {
			t.Fatalf("DispatchStandby msg = %#v, want alice/repo#1", msg)
		}
	})
}

func standbyRepoVisibilityClient(t *testing.T, private bool, fail bool) *ghpkg.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Any managed repository may be asked for: the visibility gate runs
		// for the issue's repository and for a declared fix repository (#29478
		// review), so the stand-in must answer both.
		if !strings.HasPrefix(r.URL.Path, "/repos/") {
			http.NotFound(w, r)
			return
		}
		if fail {
			http.Error(w, "try later", http.StatusInternalServerError)
			return
		}
		_, _ = fmt.Fprintf(w, `{"full_name":%q,"private":%t}`, strings.TrimPrefix(r.URL.Path, "/repos/"), private)
	}))
	t.Cleanup(srv.Close)
	return ghpkg.NewClientForTest(srv.URL, "alice", []string{"repo"}, nil)
}

func testNow() time.Time { return time.Now() }

func testReadDeadline() time.Time { return time.Now().Add(100 * time.Millisecond) }

// TestStandbyAutoDispatchApprovesViaClankerRegistration joins the approval
// derivation (hivecommons/hive#29386) to the dispatch path: with
// hub.standby_contributors EMPTY and alice registered only through the
// contributor section (a hub.clanker_agent_grants entry), the connected
// relay still qualifies and receives the lane's donated task — registered
// IS approved. The pre-derivation behaviour would have refused the load
// outright (standby.enabled with an empty approved list).
func TestStandbyAutoDispatchApprovesViaClankerRegistration(t *testing.T) {
	cfg := standbyAutoDispatchConfig(true, "T2", 1)
	cfg.Hub.StandbyContributors = nil
	cfg.Hub.ClankerAgentRoles = []string{"quality"}
	cfg.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "quality"}}
	s, conn := standbyAutoDispatchHarness(t, cfg)

	s.contributeHub.AutoDispatchStandby([]string{"quality"})
	msg := readMsg(t, conn)
	if msg.Type != "task_assign" {
		t.Fatalf("auto dispatch msg = %s: %s", msg.Type, msg.Reason)
	}
	if msg.StandbyLane != "quality" {
		t.Fatalf("standby lane = %q, want quality", msg.StandbyLane)
	}
}

// standbyFixRepoStatus seeds one queued quality-lane item in alice/repo whose
// body is body, so a test can drive the fix-repository declaration through
// the standby dispatch path.
func standbyFixRepoStatus(body string) *StatusPayload {
	return &StatusPayload{Governor: FrontendGovernor{SuppressedLanes: []string{"quality"}}, Repos: []FrontendRepo{{
		Name: "repo",
		Full: "alice/repo",
		ActionableIssues: []any{map[string]any{
			"repo":   "alice/repo",
			"number": float64(1),
			"title":  "tiny standby item",
			"lane":   "quality",
			"labels": []any{"standby-e2e-t3"},
			"body":   body,
		}},
	}}}
}

// TestStandbyDispatchScopesCredentialToDeclaredFixRepo: the standby dispatch
// resolves the item's fix-repository declaration exactly as the selection
// path does (#29478, the standby gap in #28829): the credential is minted for
// the declared repository, the task_assign frame and the assignment carry the
// target, the prompt sends the work there, and the lease records both the
// target and the scope mode so a resume re-mints the same credential.
func TestStandbyDispatchScopesCredentialToDeclaredFixRepo(t *testing.T) {
	cfg := standbyAutoDispatchConfig(true, "T2", 1)
	cfg.Project.Repos = []string{"repo", "vexa"}
	s, conn := standbyAutoDispatchHarness(t, cfg)
	auth, asked := recordingAppAuth(t)
	s.deps.GHAppAuth = auth
	s.statusMu.Lock()
	s.status = standbyFixRepoStatus("Fix repository: alice/vexa")
	s.statusMu.Unlock()

	s.contributeHub.AutoDispatchStandby([]string{"quality"})
	msg := readMsg(t, conn)
	if msg.Type != "task_assign" {
		t.Fatalf("auto dispatch msg = %s: %s", msg.Type, msg.Reason)
	}
	if msg.FixRepo != "alice/vexa" || msg.FixForge != "github" {
		t.Fatalf("task_assign fix target = %q (%q), want alice/vexa (github)", msg.FixRepo, msg.FixForge)
	}
	// The credential was minted for the fix repository alone (default task mode).
	if len(*asked) != 1 || len((*asked)[0]) != 1 || (*asked)[0][0] != "vexa" {
		t.Fatalf("expected exactly one mint scoped to [vexa], got %v", *asked)
	}
	// The prompt sends the work to the fix repository.
	if !strings.Contains(msg.Prompt, "alice/vexa") {
		t.Fatalf("the standby prompt must send the work to the fix repository: %q", msg.Prompt)
	}
	// The assignment pins the target and the scope mode, so the heartbeat
	// refresh and a resume re-mint the same credential.
	hub := s.contributeHub
	hub.mu.RLock()
	var held *ContributorConnection
	for _, c := range hub.connections {
		if c.currentTask != nil && c.currentTask.TaskID == msg.TaskID {
			held = c
		}
	}
	hub.mu.RUnlock()
	if held == nil {
		t.Fatalf("no connection holds task %s", msg.TaskID)
	}
	held.mu.Lock()
	repo, forge := held.currentTask.taskCredentialTarget()
	scope := held.currentTask.TokenRepoScope
	held.mu.Unlock()
	if repo != "alice/vexa" || forge != "github" {
		t.Fatalf("assignment credential target = %s (%s), want alice/vexa (github)", repo, forge)
	}
	if scope != config.DefaultTokenRepoScope {
		t.Fatalf("assignment pinned scope %q, want the default %q", scope, config.DefaultTokenRepoScope)
	}
	lease := hub.lookupLease(identityOf(held), msg.TaskID, "alice/repo", 1, msg.TaskGen, time.Now())
	if lease == nil {
		t.Fatalf("no lease for task %s", msg.TaskID)
	}
	if lrepo, _ := lease.leaseCredentialTarget(); lrepo != "alice/vexa" {
		t.Fatalf("lease credential target = %s, want alice/vexa", lrepo)
	}
	if lease.scopeMode != config.DefaultTokenRepoScope {
		t.Fatalf("lease scope mode = %q, want %q", lease.scopeMode, config.DefaultTokenRepoScope)
	}
}

// TestStandbyDispatchRefusesUnhonourableFixRepoDeclaration: a declaration
// naming a repository the hive does not manage refuses the dispatch before
// any candidate is claimed or credential minted — the standby worker could
// prepare the work but never push it, exactly the dead end the selection
// path withholds the item for.
func TestStandbyDispatchRefusesUnhonourableFixRepoDeclaration(t *testing.T) {
	cfg := standbyAutoDispatchConfig(true, "T2", 1)
	s, conn := standbyAutoDispatchHarness(t, cfg)
	auth, asked := recordingAppAuth(t)
	s.deps.GHAppAuth = auth
	s.statusMu.Lock()
	s.status = standbyFixRepoStatus("Fix repository: alice/notmanaged")
	s.statusMu.Unlock()

	s.contributeHub.AutoDispatchStandby([]string{"quality"})
	_ = conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	if _, _, err := conn.ReadMessage(); err == nil {
		t.Fatal("no task may be dispatched for a declaration the hive cannot honour")
	}
	if len(*asked) != 0 {
		t.Fatalf("no credential may be minted for an unhonourable declaration, got %v", *asked)
	}
}

// TestStandbyDispatchFixRepoHonorsAcknowledgedScope is the standby half of the
// selection path's per-connection scope gate (#29478 review): a relay that
// narrowed its acknowledged repository scope via repo_scope_v1 (#12805) must
// not be leased or minted for a declared fix repository it opted out of — the
// documented contract says the hub filters by the acknowledged scope before it
// leases or mints — while a relay whose scope covers the fix repository is
// dispatched normally.
func TestStandbyDispatchFixRepoHonorsAcknowledgedScope(t *testing.T) {
	narrowTheRelay := func(t *testing.T, s *Server, ids ...string) {
		t.Helper()
		hub := s.contributeHub
		hub.mu.RLock()
		var relay *ContributorConnection
		for _, c := range hub.connections {
			relay = c
		}
		hub.mu.RUnlock()
		if relay == nil {
			t.Fatal("no standby relay connected")
		}
		ackScope(relay, 1, repoScopeModeSelected, ids...)
	}

	t.Run("scope excludes the fix repository", func(t *testing.T) {
		cfg := standbyAutoDispatchConfig(true, "T2", 1)
		cfg.Project.Repos = []string{"repo", "vexa"}
		s, conn := standbyAutoDispatchHarness(t, cfg)
		auth, asked := recordingAppAuth(t)
		s.deps.GHAppAuth = auth
		narrowTheRelay(t, s, "github/github.com/alice/repo")
		s.statusMu.Lock()
		s.status = standbyFixRepoStatus("Fix repository: alice/vexa")
		s.statusMu.Unlock()

		s.contributeHub.AutoDispatchStandby([]string{"quality"})
		_ = conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		if _, _, err := conn.ReadMessage(); err == nil {
			t.Fatal("a relay whose acknowledged scope excludes the fix repository must not be leased for it")
		}
		if len(*asked) != 0 {
			t.Fatalf("no credential may be minted outside the acknowledged scope, got %v", *asked)
		}
	})

	t.Run("scope covers the fix repository", func(t *testing.T) {
		cfg := standbyAutoDispatchConfig(true, "T2", 1)
		cfg.Project.Repos = []string{"repo", "vexa"}
		s, conn := standbyAutoDispatchHarness(t, cfg)
		auth, asked := recordingAppAuth(t)
		s.deps.GHAppAuth = auth
		narrowTheRelay(t, s, "github/github.com/alice/repo", "github/github.com/alice/vexa")
		s.statusMu.Lock()
		s.status = standbyFixRepoStatus("Fix repository: alice/vexa")
		s.statusMu.Unlock()

		s.contributeHub.AutoDispatchStandby([]string{"quality"})
		msg := readMsg(t, conn)
		if msg.Type != "task_assign" {
			t.Fatalf("auto dispatch msg = %s: %s", msg.Type, msg.Reason)
		}
		if msg.FixRepo != "alice/vexa" {
			t.Fatalf("task_assign fix target = %q, want alice/vexa", msg.FixRepo)
		}
		if len(*asked) != 1 || len((*asked)[0]) != 1 || (*asked)[0][0] != "vexa" {
			t.Fatalf("expected exactly one mint scoped to [vexa], got %v", *asked)
		}
	})
}

// TestStandbyFixRepoScopeFallsThroughToNextCandidate: the acknowledged-scope
// refusal skips the narrowed relay and the scan falls through to the next
// candidate, the way the selection path rolls back and rescans — one narrowed
// relay must not abort a dispatch another relay could serve.
func TestStandbyFixRepoScopeFallsThroughToNextCandidate(t *testing.T) {
	hub, _ := covK2Hub(t)
	cfg := standbyTestConfig()
	cfg.Hub.StandbyContributors = []string{"walled", "other"}
	addStandbyConnection(hub, "walled", true)
	addStandbyConnection(hub, "other", true)
	// walled acknowledged only the issue's repository; the item declares a
	// fix repository walled opted out of.
	ackScope(hub.connections["walled"], 1, repoScopeModeSelected, "github/github.com/myorg/repo")

	cand, err := hub.pickStandbyCandidate(cfg, "quality", "myorg/repo", "myorg/vexa", standbypkg.ItemMatch{})
	if err != nil {
		t.Fatalf("pickStandbyCandidate: %v", err)
	}
	if got := cand.conn.profile.GitHubUsername; got != "other" {
		t.Fatalf("standby candidate = %q, want other: the narrowed relay must be skipped before the lease", got)
	}
}

// TestStandbyDispatchPrivateFixRepoGate is the fix-repository half of
// TestStandbyDispatchPrivateRepoGate (#29478 review): the standby_private_repos
// gate must hold for the repository the credential is scoped to — the declared
// fix repository — not only the issue's own, or a private fix repository rides
// past the gate.
func TestStandbyDispatchPrivateFixRepoGate(t *testing.T) {
	cfg := standbyAutoDispatchConfig(true, "T2", 1)
	cfg.Project.Repos = []string{"repo", "vexa"}
	s, _ := standbyAutoDispatchHarness(t, cfg)
	auth, asked := recordingAppAuth(t)
	s.deps.GHAppAuth = auth
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		private := r.URL.Path == "/repos/alice/vexa"
		_, _ = fmt.Fprintf(w, `{"full_name":%q,"private":%t}`, strings.TrimPrefix(r.URL.Path, "/repos/"), private)
	}))
	t.Cleanup(srv.Close)
	s.deps.GHClient = ghpkg.NewClientForTest(srv.URL, "alice", []string{"repo"}, nil)
	s.statusMu.Lock()
	s.status = standbyFixRepoStatus("Fix repository: alice/vexa")
	s.statusMu.Unlock()

	_, err := s.contributeHub.DispatchStandby("quality", "")
	if err == nil || !strings.Contains(err.Error(), taskUnavailablePrivateRepo) {
		t.Fatalf("DispatchStandby private fix repository error = %v, want %s", err, taskUnavailablePrivateRepo)
	}
	if len(*asked) != 0 {
		t.Fatalf("no credential may be minted for a private fix repository, got %v", *asked)
	}
}
