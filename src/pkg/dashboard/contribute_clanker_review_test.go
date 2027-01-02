package dashboard

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// Owner-assigned ClankeR reviews (hivecommons/hive#25133).

const clankerReviewTestRepo = "myorg/repo1"

// clankerReviewTestHub is a hub whose config lets alice run reviewer in a
// Clanker and submit external verdicts for clankerReviewTestRepo.
func clankerReviewTestHub(t *testing.T) (*ContributeWSHub, *Server) {
	t.Helper()
	hub, s := clankerTestHub(t)
	cfg := s.deps.Config
	cfg.Hub.ClankerAgentRoles = []string{"reviewer"}
	cfg.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "reviewer"}}
	cfg.Review.ExternalVerdicts = config.ExternalVerdictsConfig{
		Enabled: true,
		Grants:  []config.ExternalVerdictGrant{{Login: "alice", Role: "reviewer", Repos: []string{clankerReviewTestRepo}}},
	}
	return hub, s
}

// clankerReviewerConn registers a live alice connection on hub. role and
// clanker set how it was admitted; caps are its relay_capabilities.
func clankerReviewerConn(hub *ContributeWSHub, id, role string, clanker bool, caps ...string) *ContributorConnection {
	conn := &ContributorConnection{
		connID:       id,
		profile:      &ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted"},
		role:         role,
		clankerAgent: clanker,
		capabilities: &ContributorCapabilities{RelayCapabilities: caps},
		lastPong:     time.Now(),
		connectedAt:  time.Now(),
	}
	hub.mu.Lock()
	hub.connections[id] = conn
	hub.mu.Unlock()
	return conn
}

func setClankerReviewQueue(hub *ContributeWSHub, entries ...ghpkg.ReviewQueueEntry) {
	hub.clankerReviewQueue = func(time.Time) ([]ghpkg.ReviewQueueEntry, error) {
		return append([]ghpkg.ReviewQueueEntry(nil), entries...), nil
	}
}

func reviewEntry(repo string, number int, head string) ghpkg.ReviewQueueEntry {
	return ghpkg.ReviewQueueEntry{Repo: repo, Number: number, HeadSHA: head, Title: "change " + head, Author: "bob"}
}

func TestAssignableRolesIncludeReviewerOnlyWhenClankerRole(t *testing.T) {
	cfg := &config.Config{}
	for _, role := range contributorAgentRoleAssignableRoles(cfg) {
		if role == "reviewer" {
			t.Fatal("reviewer is assignable with an empty hub.clanker_agent_roles")
		}
	}
	cfg.Hub.ClankerAgentRoles = []string{"reviewer"}
	found := false
	for _, role := range contributorAgentRoleAssignableRoles(cfg) {
		if role == "reviewer" {
			found = true
		}
	}
	if !found {
		t.Fatalf("reviewer missing from assignable roles: %v", contributorAgentRoleAssignableRoles(cfg))
	}
}

func TestOwnerAssignReviewerRequiresClankerGrant(t *testing.T) {
	setupContributeEnv(t)
	if err := saveContributorProfile(&ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted"}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	s, deps := apiServer(t)
	deps.Config.Hub.ClankerAgentRoles = []string{"reviewer"}
	deps.Config.Hub.ClankerAgentGrants = nil
	if rec := putAssignedRole(t, s, "c-alice", "reviewer"); rec.Code != http.StatusBadRequest {
		t.Fatalf("reviewer without a clanker grant got %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if p := findContributor("c-alice"); p.AssignedAgentRole == "reviewer" {
		t.Fatalf("a refused assignment was persisted: %+v", p)
	}
	deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "reviewer"}}
	if rec := putAssignedRole(t, s, "c-alice", "reviewer"); rec.Code != http.StatusOK {
		t.Fatalf("reviewer with a clanker grant got %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if p := findContributor("c-alice"); p.AssignedAgentRole != "reviewer" {
		t.Fatalf("assignment not persisted: %+v", p)
	}
}

func TestOwnerAssignReviewerSetsClankerOnLiveConnection(t *testing.T) {
	hub, _ := clankerReviewTestHub(t)
	conn := clankerReviewerConn(hub, "c1", "", false, capClankerReviewV1)
	hub.SetAssignedAgentRole("c-alice", "reviewer", nil)
	conn.mu.Lock()
	gotClanker, gotAdmitted, gotByOwner, gotRole := conn.clankerAgent, conn.clankerAgentAdmitted, conn.clankerAgentByOwner, conn.role
	conn.mu.Unlock()
	if !gotClanker || !gotAdmitted || !gotByOwner || gotRole != "reviewer" {
		t.Fatalf("after assigning reviewer: clanker=%v admitted=%v byOwner=%v role=%q", gotClanker, gotAdmitted, gotByOwner, gotRole)
	}
	hub.SetAssignedAgentRole("c-alice", "none", nil)
	conn.mu.Lock()
	gotClanker, gotByOwner, gotRole = conn.clankerAgent, conn.clankerAgentByOwner, conn.role
	conn.mu.Unlock()
	if gotClanker || gotByOwner || gotRole != "" {
		t.Fatalf("after clearing: clanker=%v byOwner=%v role=%q", gotClanker, gotByOwner, gotRole)
	}
}

// An owner re-point of a live relay from an owner-assigned ClanKeR role to a
// delegated role (quality) also leaves the ClanKeR path at once. This is the
// wasByOwner arm of the leave-ClankeR case alone: "none" exercises it only
// together with the wasClanker arm, so without this test a negated
// wasByOwner is indistinguishable (mutation verdict on #26392, and
// hivecommons/hive#26319 for the gate the relay was admitted through).
func TestOwnerRepointFromClankerRoleToDelegatedRoleLeavesClankerPath(t *testing.T) {
	hub, _ := clankerReviewTestHub(t)
	conn := clankerReviewerConn(hub, "c1", "", false, capClankerReviewV1)
	hub.SetAssignedAgentRole("c-alice", "reviewer", nil)
	conn.mu.Lock()
	gotClanker, gotByOwner, gotRole := conn.clankerAgent, conn.clankerAgentByOwner, conn.role
	conn.mu.Unlock()
	if !gotClanker || !gotByOwner || gotRole != "reviewer" {
		t.Fatalf("after assigning reviewer: clanker=%v byOwner=%v role=%q", gotClanker, gotByOwner, gotRole)
	}
	// quality is a delegated role, not an owner-assignable ClanKeR role, and
	// alice holds no quality grant: the live-Clanker arm would refuse the move
	// and keep the relay on reviewer, so only the owner-assignment arm can
	// take it off the ClanKeR path here.
	hub.SetAssignedAgentRole("c-alice", "quality", nil)
	conn.mu.Lock()
	gotClanker, gotByOwner, gotRole = conn.clankerAgent, conn.clankerAgentByOwner, conn.role
	conn.mu.Unlock()
	if gotClanker || gotByOwner || gotRole != "quality" {
		t.Fatalf("after repointing to quality: clanker=%v byOwner=%v role=%q, want delegated quality off the ClanKeR path", gotClanker, gotByOwner, gotRole)
	}
}

func TestOwnerAssignedReviewerWithoutGrantFallsBackOnConnect(t *testing.T) {
	setupContributeEnv(t)
	token := "tok-" + randomHex(8)
	if err := saveContributorProfile(&ContributorProfile{
		GitHubUsername:    "alice",
		ContributorID:     "c-alice",
		RegistrationToken: sha256Hex(token),
		TrustTier:         "trusted",
		AssignedAgentRole: "reviewer",
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	s, deps := apiServer(t)
	deps.Config.Hub.ClankerAgentRoles = []string{"reviewer"}
	deps.Config.Hub.ClankerAgentGrants = nil
	ts := httptest.NewServer(s.mux)
	defer ts.Close()
	conn, _, err := websocket.DefaultDialer.Dial(wsURL(ts), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	if msg := readMsg(t, conn); msg.Type != "auth_challenge" {
		t.Fatalf("challenge = %+v", msg)
	}
	if err := conn.WriteJSON(WSMessage{Type: "auth_response", RegistrationToken: token, CLIBackend: "claude", Model: "sonnet"}); err != nil {
		t.Fatalf("auth write: %v", err)
	}
	auth := readMsg(t, conn)
	if auth.Type != "auth_ok" || auth.Role != "" {
		t.Fatalf("an owner-assigned reviewer without a grant should connect for general work, got %+v", auth)
	}
	s.contributeHub.mu.RLock()
	defer s.contributeHub.mu.RUnlock()
	for _, c := range s.contributeHub.connections {
		c.mu.Lock()
		role, clanker := c.role, c.clankerAgent
		c.mu.Unlock()
		if role != "" || clanker {
			t.Fatalf("fallback connection role=%q clanker=%v, want general work", role, clanker)
		}
	}
}

func TestClankerReviewerGetsReviewQueueOffer(t *testing.T) {
	hub, s := clankerReviewTestHub(t)
	setClankerReviewQueue(hub, reviewEntry(clankerReviewTestRepo, 11, "aaa111"), reviewEntry(clankerReviewTestRepo, 12, "bbb222"))
	conn := clankerReviewerConn(hub, "c1", "reviewer", true, capClankerReviewV1)
	conn.capabilities.RelayVersion = "v6.469.0"
	if got := hub.selectTaskOrEval(conn); got == nil || got.Reason != "relay_update_required" {
		t.Fatalf("outdated relay received a review lane response without update guidance: %+v", got)
	}
	if claim, ok := s.clankerLaneClaims().liveClaim(clankerReviewRole, clankerReviewTestRepo, 11); ok {
		t.Fatalf("outdated relay claimed review work: %+v", claim)
	}
	conn.capabilities.RelayVersion = relayAICreditRepairFloor
	msg := hub.selectTaskOrEval(conn)
	if msg == nil || msg.Type != clankerReviewAssignType {
		t.Fatalf("want %s, got %+v", clankerReviewAssignType, msg)
	}
	if msg.Repo != clankerReviewTestRepo || msg.Number != 11 || msg.HeadSHA != "aaa111" {
		t.Fatalf("offered the wrong PR: %+v", msg)
	}
	if strings.TrimSpace(msg.Prompt) == "" || !strings.HasPrefix(msg.TaskID, clankerReviewTaskIDPrefix) {
		t.Fatalf("frame missing prompt or task id: %+v", msg)
	}
	if msg.Forge != config.ForgeGitHub || msg.Host != "github.com" || msg.URL == "" {
		t.Fatalf("frame missing repository identity for the relay scope check: %+v", msg)
	}
	claim, ok := s.clankerLaneClaims().liveClaim(clankerReviewRole, clankerReviewTestRepo, 11)
	if !ok || !strings.EqualFold(claim.Holder, "alice") {
		t.Fatalf("claim not held by alice: %+v ok=%v", claim, ok)
	}
}

func TestClankerReviewerSkipsClaimedAuthoredAndUngranted(t *testing.T) {
	hub, s := clankerReviewTestHub(t)
	claimed := reviewEntry(clankerReviewTestRepo, 1, "h1")
	authored := reviewEntry(clankerReviewTestRepo, 2, "h2")
	authored.Author = "Alice"
	reviewed := reviewEntry(clankerReviewTestRepo, 3, "h3")
	reviewed.Reviewed = true
	pending := reviewEntry(clankerReviewTestRepo, 4, "h4")
	pending.PendingSince = time.Now().Add(-time.Minute)
	ungranted := reviewEntry("otherorg/elsewhere", 5, "h5")
	setClankerReviewQueue(hub, claimed, authored, reviewed, pending, ungranted)
	if _, status, _ := s.clankerLaneClaims().Claim(clankerReviewRole, clankerReviewTestRepo, 1, string(clankerLaneReviewQueue), "carol"); status != "claimed" {
		t.Fatalf("seed claim: %s", status)
	}
	conn := clankerReviewerConn(hub, "c1", "reviewer", true, capClankerReviewV1)
	msg := hub.selectTaskOrEval(conn)
	if msg == nil || msg.Type != "task_unavailable" || msg.Reason != taskUnavailableNoMatchingWork {
		t.Fatalf("want task_unavailable %s, got %+v", taskUnavailableNoMatchingWork, msg)
	}
}

func TestClankerReviewerCanTakeExpiredNativeDispatch(t *testing.T) {
	hub, _ := clankerReviewTestHub(t)
	expired := reviewEntry(clankerReviewTestRepo, 11, "aaa111")
	expired.PendingSince = time.Now().Add(-time.Hour)
	expired.PendingExpired = true
	setClankerReviewQueue(hub, expired)

	conn := clankerReviewerConn(hub, "c1", "reviewer", true, capClankerReviewV1)
	msg := hub.selectTaskOrEval(conn)
	if msg == nil || msg.Type != clankerReviewAssignType {
		t.Fatalf("expired native dispatch was still hidden from relay: %+v", msg)
	}
}

func TestClankerReviewerWithoutRelayCapabilityIsToldWhy(t *testing.T) {
	hub, _ := clankerReviewTestHub(t)
	setClankerReviewQueue(hub, reviewEntry(clankerReviewTestRepo, 11, "aaa111"))
	conn := clankerReviewerConn(hub, "c1", "reviewer", true)
	msg := hub.selectTaskOrEval(conn)
	if msg == nil || msg.Type != "task_unavailable" || !strings.Contains(msg.Message, "too old to review") {
		t.Fatalf("want a too-old task_unavailable, got %+v", msg)
	}
}

func TestOrdinaryRelayNeverGetsClankerReview(t *testing.T) {
	hub, _ := clankerReviewTestHub(t)
	setClankerReviewQueue(hub, reviewEntry(clankerReviewTestRepo, 11, "aaa111"))
	hub.evalSelectProduction = func(*ContributorConnection) *WSMessage {
		return hub.taskUnavailable(taskUnavailableNoMatchingWork)
	}
	conn := clankerReviewerConn(hub, "c1", "scanner", false, capClankerReviewV1)
	if msg := hub.selectTaskOrEval(conn); msg != nil && msg.Type == clankerReviewAssignType {
		t.Fatalf("an ordinary scanner relay was offered a review: %+v", msg)
	}
}

func TestClankerReviewResultSubmitsAsConnectionLogin(t *testing.T) {
	hub, s := clankerReviewTestHub(t)
	setClankerReviewQueue(hub, reviewEntry(clankerReviewTestRepo, 11, "aaa111"))
	var calls []ghpkg.ExternalVerdictRequest
	hub.clankerReviewSubmit = func(_ context.Context, req ghpkg.ExternalVerdictRequest) (ghpkg.ExternalVerdictResult, error) {
		calls = append(calls, req)
		return ghpkg.ExternalVerdictResult{OK: true}, nil
	}
	hub.clankerReviewRun = func(f func()) { f() }
	conn := clankerReviewerConn(hub, "c1", "reviewer", true, capClankerReviewV1)
	offer := hub.selectTaskOrEval(conn)
	if offer == nil || offer.Type != clankerReviewAssignType {
		t.Fatalf("no offer: %+v", offer)
	}
	conn.model = "claude-sonnet-5-5"
	sess := &wsSession{h: hub, contributor: conn}
	sess.handleClankerReviewResult(WSMessage{
		Type: clankerReviewResultType, TaskID: offer.TaskID, Repo: offer.Repo, Number: offer.Number,
		HeadSHA: offer.HeadSHA, Result: "completed", ReviewReport: `{"verdict":"approve"}`, ReviewBody: "looks right",
	})
	if len(calls) != 1 {
		t.Fatalf("SubmitExternalVerdict calls = %d, want 1", len(calls))
	}
	got := calls[0]
	if got.Login != "alice" || got.Repo != clankerReviewTestRepo || got.Number != 11 || got.HeadSHA != "aaa111" ||
		got.Report != `{"verdict":"approve"}` || got.Body != "looks right" || got.ReviewModel != "claude-sonnet-5-5" {
		t.Fatalf("submitted %+v", got)
	}
	if _, ok := s.clankerLaneClaims().liveClaim(clankerReviewRole, clankerReviewTestRepo, 11); ok {
		t.Fatal("the claim was not released after submission")
	}
}

func TestClankerReviewResultFromWrongContributorIsRefused(t *testing.T) {
	hub, _ := clankerReviewTestHub(t)
	setClankerReviewQueue(hub, reviewEntry(clankerReviewTestRepo, 11, "aaa111"))
	calls := 0
	hub.clankerReviewSubmit = func(context.Context, ghpkg.ExternalVerdictRequest) (ghpkg.ExternalVerdictResult, error) {
		calls++
		return ghpkg.ExternalVerdictResult{OK: true}, nil
	}
	hub.clankerReviewRun = func(f func()) { f() }
	conn := clankerReviewerConn(hub, "c1", "reviewer", true, capClankerReviewV1)
	offer := hub.selectTaskOrEval(conn)
	if offer == nil || offer.Type != clankerReviewAssignType {
		t.Fatalf("no offer: %+v", offer)
	}
	mallory := &ContributorConnection{connID: "c2", profile: &ContributorProfile{GitHubUsername: "mallory", ContributorID: "c-mallory"}}
	sess := &wsSession{h: hub, contributor: mallory}
	sess.handleClankerReviewResult(WSMessage{
		Type: clankerReviewResultType, TaskID: offer.TaskID, Repo: offer.Repo, Number: offer.Number,
		Result: "completed", ReviewReport: `{"verdict":"reject"}`,
	})
	if calls != 0 {
		t.Fatalf("another login's result was submitted %d time(s)", calls)
	}
	hub.clankerReviewMu.Lock()
	_, still := hub.clankerReviewOffers[offer.TaskID]
	hub.clankerReviewMu.Unlock()
	if !still {
		t.Fatal("a refused result removed alice's offer")
	}
}

func TestClankerReviewFailedResultSkipsHead(t *testing.T) {
	hub, s := clankerReviewTestHub(t)
	setClankerReviewQueue(hub, reviewEntry(clankerReviewTestRepo, 11, "aaa111"))
	hub.clankerReviewSubmit = func(context.Context, ghpkg.ExternalVerdictRequest) (ghpkg.ExternalVerdictResult, error) {
		t.Fatal("a failed result must not be submitted")
		return ghpkg.ExternalVerdictResult{}, nil
	}
	conn := clankerReviewerConn(hub, "c1", "reviewer", true, capClankerReviewV1)
	offer := hub.selectTaskOrEval(conn)
	if offer == nil || offer.Type != clankerReviewAssignType {
		t.Fatalf("no offer: %+v", offer)
	}
	sess := &wsSession{h: hub, contributor: conn}
	sess.handleClankerReviewResult(WSMessage{
		Type: clankerReviewResultType, TaskID: offer.TaskID, Repo: offer.Repo, Number: offer.Number,
		Result: "failed", Reason: "clone failed",
	})
	if _, ok := s.clankerLaneClaims().liveClaim(clankerReviewRole, clankerReviewTestRepo, 11); ok {
		t.Fatal("a failed review kept its claim")
	}
	again := hub.selectTaskOrEval(conn)
	if again == nil || again.Type == clankerReviewAssignType {
		t.Fatalf("the failed head was offered again within the skip window: %+v", again)
	}
}

// Two relays of one login never review the same PR.
func TestClankerReviewSameLoginRelaysGetDifferentPRs(t *testing.T) {
	hub, _ := clankerReviewTestHub(t)
	setClankerReviewQueue(hub, reviewEntry(clankerReviewTestRepo, 11, "aaa111"), reviewEntry(clankerReviewTestRepo, 12, "bbb222"))
	first := hub.selectTaskOrEval(clankerReviewerConn(hub, "c1", "reviewer", true, capClankerReviewV1))
	second := hub.selectTaskOrEval(clankerReviewerConn(hub, "c2", "reviewer", true, capClankerReviewV1))
	if first == nil || first.Type != clankerReviewAssignType || first.Number != 11 {
		t.Fatalf("first relay: want #11, got %+v", first)
	}
	if second == nil || second.Type != clankerReviewAssignType || second.Number != 12 {
		t.Fatalf("second relay: want #12, got %+v", second)
	}
}

// The heartbeat keeps the claim alive past its lifetime while the relay works.
func TestClankerReviewClaimRenewedByHeartbeat(t *testing.T) {
	hub, s := clankerReviewTestHub(t)
	setClankerReviewQueue(hub, reviewEntry(clankerReviewTestRepo, 11, "aaa111"))
	claims := s.clankerLaneClaims()
	now := time.Now()
	claims.now = func() time.Time { return now }
	step := claims.claimTTL() * 3 / 4
	conn := clankerReviewerConn(hub, "c1", "reviewer", true, capClankerReviewV1)
	conn.ws = newDrainTestPeer(t).serverWS
	if msg := hub.selectTaskOrEval(conn); msg == nil || msg.Type != clankerReviewAssignType {
		t.Fatalf("no offer: %+v", msg)
	}
	now = now.Add(step)
	ticks := make(chan time.Time, 1)
	ticks <- time.Now()
	close(ticks)
	hub.heartbeatLoopWithTicks(conn, ticks, time.Hour)
	now = now.Add(step)
	if _, ok := claims.liveClaim(clankerReviewRole, clankerReviewTestRepo, 11); !ok {
		t.Fatal("the claim expired while its relay was connected and working")
	}
}

func TestClankerReviewerGetsNothingWhileContributionsSuspended(t *testing.T) {
	hub, s := clankerReviewTestHub(t)
	s.deps.Config.Hub.ContributeSuspended = true
	setClankerReviewQueue(hub, reviewEntry(clankerReviewTestRepo, 11, "aaa111"))
	msg := hub.selectTaskOrEval(clankerReviewerConn(hub, "c1", "reviewer", true, capClankerReviewV1))
	if msg == nil || msg.Type != "task_unavailable" || msg.Reason != taskUnavailableContributionSuspended {
		t.Fatalf("want task_unavailable %s, got %+v", taskUnavailableContributionSuspended, msg)
	}
}

// The contributor's own repository scope filters the review queue.
func TestClankerReviewerHonoursContributorRepoScope(t *testing.T) {
	hub, s := clankerReviewTestHub(t)
	const inScope = "myorg/repo2"
	s.deps.Config.Review.ExternalVerdicts.Grants[0].Repos = []string{clankerReviewTestRepo, inScope}
	setClankerReviewQueue(hub, reviewEntry(clankerReviewTestRepo, 11, "aaa111"), reviewEntry(inScope, 12, "bbb222"))
	conn := clankerReviewerConn(hub, "c1", "reviewer", true, capClankerReviewV1)
	conn.repoScope = &contributorRepoScope{
		version: 1,
		mode:    repoScopeModeSelected,
		repos:   map[string]struct{}{repoScopeID(repoScopeDefaultForge, repoScopeDefaultHost, inScope): {}},
	}
	msg := hub.selectTaskOrEval(conn)
	if msg == nil || msg.Type != clankerReviewAssignType || msg.Repo != inScope || msg.Number != 12 {
		t.Fatalf("want the in-scope PR %s#12, got %+v", inScope, msg)
	}
}

func TestClankerReviewerWithPendingModelGetsNoReview(t *testing.T) {
	hub, _ := clankerReviewTestHub(t)
	setClankerReviewQueue(hub, reviewEntry(clankerReviewTestRepo, 11, "aaa111"))
	conn := clankerReviewerConn(hub, "c1", "reviewer", true, capClankerReviewV1)
	conn.modelPendingSince = time.Now()
	msg := hub.selectTaskOrEval(conn)
	if msg == nil || msg.Type != "task_unavailable" || msg.Reason != taskUnavailableModelPending {
		t.Fatalf("want task_unavailable %s, got %+v", taskUnavailableModelPending, msg)
	}
}

// hivecommons/hive#28572: a relay whose review backend cannot sign in is
// refused further reviews with a reason that says how to fix the sign-in,
// instead of claiming pull request after pull request it cannot review.
func TestClankerReviewSignInFailureRefusesFurtherOffers(t *testing.T) {
	hub, s := clankerReviewTestHub(t)
	setClankerReviewQueue(hub, reviewEntry(clankerReviewTestRepo, 11, "aaa111"), reviewEntry(clankerReviewTestRepo, 12, "bbb222"))
	hub.clankerReviewSubmit = func(context.Context, ghpkg.ExternalVerdictRequest) (ghpkg.ExternalVerdictResult, error) {
		t.Fatal("a failed result must not be submitted")
		return ghpkg.ExternalVerdictResult{}, nil
	}
	conn := clankerReviewerConn(hub, "c1", "reviewer", true, capClankerReviewV1)
	offer := hub.selectTaskOrEval(conn)
	if offer == nil || offer.Type != clankerReviewAssignType {
		t.Fatalf("no offer: %+v", offer)
	}
	sess := &wsSession{h: hub, contributor: conn}
	sess.handleClankerReviewResult(WSMessage{
		Type: clankerReviewResultType, TaskID: offer.TaskID, Repo: offer.Repo, Number: offer.Number,
		Result: "failed", Reason: "review backend cannot sign in: no saved sign-in and no COPILOT_GITHUB_TOKEN in the review sandbox",
	})
	if _, ok := s.clankerLaneClaims().liveClaim(clankerReviewRole, clankerReviewTestRepo, 11); ok {
		t.Fatal("a sign-in failure kept its claim")
	}
	conn.mu.Lock()
	failure := conn.lastFailure
	conn.mu.Unlock()
	if failure == nil || !strings.Contains(failure.Reason, "cannot sign in") {
		t.Fatalf("the sign-in failure was not surfaced on the connection: %+v", failure)
	}
	again := hub.selectTaskOrEval(conn)
	if again == nil || again.Type != "task_unavailable" || !strings.Contains(again.Message, "cannot sign in") {
		t.Fatalf("a sign-in-failed relay was offered another review: %+v", again)
	}
	// The refusal expires: once it has, the login is offered reviews again.
	hub.clankerReviewMu.Lock()
	refusal := hub.clankerReviewRefusals["alice"]
	refusal.Until = time.Now().Add(-time.Minute)
	hub.clankerReviewRefusals["alice"] = refusal
	hub.clankerReviewMu.Unlock()
	if msg := hub.selectTaskOrEval(conn); msg == nil || msg.Type != clankerReviewAssignType {
		t.Fatalf("the refusal never expired: %+v", msg)
	}
}

// The relay declines every review after a sign-in failure with the
// review_backend_sign_in reason; the hub records that decline too, so the
// ask loop stops booking claims for it.
func TestClankerReviewSignInDeclineRecordsRefusal(t *testing.T) {
	hub, _ := clankerReviewTestHub(t)
	setClankerReviewQueue(hub, reviewEntry(clankerReviewTestRepo, 11, "aaa111"))
	conn := clankerReviewerConn(hub, "c1", "reviewer", true, capClankerReviewV1)
	offer := hub.selectTaskOrEval(conn)
	if offer == nil || offer.Type != clankerReviewAssignType {
		t.Fatalf("no offer: %+v", offer)
	}
	sess := &wsSession{h: hub, contributor: conn}
	sess.handleTaskDeclined(WSMessage{TaskID: offer.TaskID, Reason: clankerReviewSignInDecline})
	hub.clankerReviewMu.Lock()
	_, booked := hub.clankerReviewOffers[offer.TaskID]
	hub.clankerReviewMu.Unlock()
	if booked {
		t.Fatal("the declined offer was not released")
	}
	if msg := hub.selectTaskOrEval(conn); msg == nil || msg.Type != "task_unavailable" || !strings.Contains(msg.Message, "cannot sign in") {
		t.Fatalf("a declining relay was offered another review: %+v", msg)
	}
}

// hivecommons/hive#28572: a relay holding a hive-assigned review is shown as
// reviewing, with its pull request, counted as busy per person, and listed as
// work in flight - not idle.
func TestFleetSnapshotShowsHiveReview(t *testing.T) {
	hub, _ := clankerReviewTestHub(t)
	setClankerReviewQueue(hub, reviewEntry(clankerReviewTestRepo, 11, "aaa111"))
	conn := clankerReviewerConn(hub, "c1", "reviewer", true, capClankerReviewV1)
	conn.mu.Lock()
	conn.lastIdleReason = taskUnavailableNoMatchingWork
	conn.mu.Unlock()
	before := hub.FleetSnapshot()
	if len(before.Clankers) != 1 || before.Clankers[0].HiveReview != nil {
		t.Fatalf("an idle relay shows a hive review: %+v", before.Clankers)
	}
	offer := hub.selectTaskOrEval(conn)
	if offer == nil || offer.Type != clankerReviewAssignType {
		t.Fatalf("no offer: %+v", offer)
	}
	during := hub.FleetSnapshot()
	if len(during.Clankers) != 1 || during.Clankers[0].HiveReview == nil {
		t.Fatalf("a reviewing relay shows no hive review: %+v", during.Clankers)
	}
	hr := during.Clankers[0].HiveReview
	if hr.Repo != clankerReviewTestRepo || hr.Number != 11 || hr.URL == "" || hr.StartedAt == "" {
		t.Fatalf("hive review view wrong: %+v", hr)
	}
	if during.Clankers[0].IdleReason != "" {
		t.Fatal("a reviewing relay is shown as idle")
	}
	var row *FleetWorkItem
	for i := range during.Work {
		if during.Work[i].TaskID == offer.TaskID {
			row = &during.Work[i]
		}
	}
	if row == nil || row.Kind != "clanker-review" || row.Repo != clankerReviewTestRepo || row.Number != 11 ||
		row.Status != "in-progress" || row.Who != FleetWhoContributor {
		t.Fatalf("no work row for the hive review: %+v", during.Work)
	}
	if n := hub.WorkingByContributor()["alice"]; n != 1 {
		t.Fatalf("WorkingByContributor[alice] = %d, want 1", n)
	}
}
