package dashboard

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/hivecommons/hive/internal/testutil"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fixqueue"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

func reviewerGrantConfig(cfg *config.Config) {
	cfg.Agents["reviewer"] = config.AgentConfig{Role: "reviewer", Enabled: true}
	cfg.Hub.ClankerAgentRoles = []string{"reviewer"}
	cfg.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "reviewer"}}
	cfg.Review.ExternalVerdicts = config.ExternalVerdictsConfig{Enabled: true, Grants: []config.ExternalVerdictGrant{{Login: "alice", Role: "reviewer", Repos: []string{"myorg/repo1"}}}}
}

func reviewRelay() *ContributorConnection {
	return &ContributorConnection{
		profile: &ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted"},
		role:    "reviewer", clankerAgent: true,
		capabilities: &ContributorCapabilities{RelayCapabilities: []string{"clanker_review_v1"}},
	}
}

func TestAssignableRolesIncludeReviewerOnlyWhenClankerRole(t *testing.T) {
	cfg := &config.Config{}
	if slices.Contains(contributorAgentRoleAssignableRoles(cfg), "reviewer") {
		t.Fatal("reviewer listed without ClankeR role")
	}
	cfg.Hub.ClankerAgentRoles = []string{"reviewer"}
	if !slices.Contains(contributorAgentRoleAssignableRoles(cfg), "reviewer") {
		t.Fatal("reviewer missing")
	}
}

func TestOwnerAssignReviewerRequiresClankerGrant(t *testing.T) {
	setupContributeEnv(t)
	if err := saveContributorProfile(reviewRelay().profile); err != nil {
		t.Fatal(err)
	}
	s, deps := apiServer(t)
	t.Cleanup(s.CloseContributeHub)
	reviewerGrantConfig(deps.Config)
	deps.Config.Hub.ClankerAgentGrants = nil
	if rec := putAssignedRole(t, s, "c-alice", "reviewer"); rec.Code != http.StatusBadRequest {
		t.Fatalf("ungranted: %d %s", rec.Code, rec.Body)
	}
	reviewerGrantConfig(deps.Config)
	if rec := putAssignedRole(t, s, "c-alice", "reviewer"); rec.Code != http.StatusOK {
		t.Fatalf("granted: %d %s", rec.Code, rec.Body)
	}
}

func TestOwnerAssignReviewerSetsClankerOnLiveConnection(t *testing.T) {
	h, s := clankerTestHub(t)
	reviewerGrantConfig(s.deps.Config)
	c := reviewRelay()
	c.role, c.clankerAgent = "", false
	h.connections["alice"] = c
	h.SetAssignedAgentRole("c-alice", "reviewer", nil)
	if !c.clankerAgent || !c.clankerAgentAdmitted || !c.clankerAgentByOwner {
		t.Fatal("owner assignment did not admit connection")
	}
	h.SetAssignedAgentRole("c-alice", "none", nil)
	if c.clankerAgent || c.clankerAgentByOwner || c.role != "" {
		t.Fatal("clearing owner assignment did not return to general work")
	}
}

// A ClankeR admitted on its own grant keeps that admission when the owner
// points it at reviewer and later clears the assignment.
func TestOwnerAssignReviewerKeepsSelfGrantedClankerAdmission(t *testing.T) {
	h, s := clankerTestHub(t)
	reviewerGrantConfig(s.deps.Config)
	c := reviewRelay()
	c.clankerAgent, c.clankerAgentAdmitted, c.clankerAgentByOwner = true, true, false
	h.connections["alice"] = c
	h.SetAssignedAgentRole("c-alice", "reviewer", nil)
	if !c.clankerAgent || !c.clankerAgentAdmitted || c.clankerAgentByOwner {
		t.Fatalf("self-granted ClankeR re-marked as owner-admitted: agent=%v admitted=%v byOwner=%v", c.clankerAgent, c.clankerAgentAdmitted, c.clankerAgentByOwner)
	}
	h.SetAssignedAgentRole("c-alice", "none", nil)
	if !c.clankerAgent || !c.clankerAgentAdmitted {
		t.Fatal("clearing the owner assignment demoted a self-granted ClankeR")
	}
}

func TestOwnerAssignedReviewerWithoutGrantFallsBackOnConnect(t *testing.T) {
	setupContributeEnv(t)
	p := reviewRelay().profile
	p.AssignedAgentRole = "reviewer"
	token := "tok-" + randomHex(8)
	p.RegistrationToken = sha256Hex(token)
	if err := saveContributorProfile(p); err != nil {
		t.Fatal(err)
	}
	s, deps := apiServer(t)
	t.Cleanup(s.CloseContributeHub)
	reviewerGrantConfig(deps.Config)
	deps.Config.Hub.ClankerAgentGrants = nil
	ts := httptest.NewServer(s.mux)
	defer ts.Close()
	conn, _, err := websocket.DefaultDialer.Dial(wsURL(ts), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if msg := readMsg(t, conn); msg.Type != "auth_challenge" {
		t.Fatalf("challenge: %+v", msg)
	}
	if err := conn.WriteJSON(WSMessage{Type: "auth_response", RegistrationToken: token, CLIBackend: "claude", Model: "sonnet"}); err != nil {
		t.Fatal(err)
	}
	if msg := readMsg(t, conn); msg.Type != "auth_ok" || msg.Role != "" {
		t.Fatalf("auth: %+v", msg)
	}
	s.contributeHub.mu.RLock()
	defer s.contributeHub.mu.RUnlock()
	for _, c := range s.contributeHub.connections {
		c.mu.Lock()
		clanker := c.clankerAgent
		c.mu.Unlock()
		if clanker {
			t.Fatal("ungranted reviewer connected as ClankeR")
		}
	}
}

func reviewEntry(n int) ghpkg.ReviewQueueEntry {
	return ghpkg.ReviewQueueEntry{Repo: "myorg/repo1", Number: n, HeadSHA: strings.Repeat("a", 40), BaseRef: "release/v4", Author: "bob", Title: "fix"}
}

func TestClankerReviewerGetsReviewQueueOffer(t *testing.T) {
	h, s := clankerTestHub(t)
	reviewerGrantConfig(s.deps.Config)
	old, oldDispatch, oldLegacy := review.ReviewVerdictsPath, review.ReviewDispatchStatePath, review.LegacyReviewDispatchStatePath
	dir := t.TempDir()
	review.ReviewVerdictsPath = filepath.Join(dir, "verdicts.json")
	review.ReviewDispatchStatePath = filepath.Join(dir, "dispatch.json")
	review.LegacyReviewDispatchStatePath = filepath.Join(dir, "legacy-dispatch.json")
	t.Cleanup(func() {
		review.ReviewVerdictsPath, review.ReviewDispatchStatePath, review.LegacyReviewDispatchStatePath = old, oldDispatch, oldLegacy
	})
	now := time.Now()
	s.deps.Scheduler = metricsSchedulerStub{actionable: &ghpkg.ActionableResult{GeneratedAt: now, PRs: ghpkg.PRResult{Items: []ghpkg.PullRequest{
		{Repo: "myorg/repo1", Number: 1, HeadSHA: reviewEntry(1).HeadSHA, BaseRef: "release/v4", Author: "bob", Title: "fix", CreatedAt: now.Add(-time.Hour)},
		{Repo: "myorg/repo1", Number: 2, HeadSHA: reviewEntry(2).HeadSHA, BaseRef: "release/v4", Author: "bob", Title: "fix", CreatedAt: now},
	}}}}
	msg := h.selectTaskOrEval(reviewRelay())
	if msg.Type != clankerReviewAssignType || msg.Number != 1 || msg.HeadSHA != reviewEntry(1).HeadSHA || msg.BaseBranch != "release/v4" || !strings.Contains(msg.Prompt, "git diff refs/hive/review-base...HEAD") {
		t.Fatalf("offer: %+v", msg)
	}
	if msg.URL != "https://github.com/myorg/repo1/pull/1" || msg.Forge != "github" || msg.Host != "github.com" {
		t.Fatalf("offer identity: url=%q forge=%q host=%q", msg.URL, msg.Forge, msg.Host)
	}
	if claim, ok := s.clankerLaneClaims().liveClaim("reviewer", msg.Repo, msg.Number); !ok || claim.Holder != "alice" {
		t.Fatalf("claim: %+v", claim)
	}
}

func TestClankerReviewerSkipsClaimedAuthoredAndUngranted(t *testing.T) {
	h, s := clankerTestHub(t)
	reviewerGrantConfig(s.deps.Config)
	entries := []ghpkg.ReviewQueueEntry{reviewEntry(1), reviewEntry(2), reviewEntry(3), reviewEntry(4), reviewEntry(5), reviewEntry(6)}
	s.clankerLaneClaims().Claim("reviewer", entries[0].Repo, 1, string(clankerLaneReviewQueue), "bob")
	entries[1].Author = "ALICE"
	entries[2].Reviewed = true
	entries[3].PendingSince = time.Now()
	entries[4].Repo = "other/repo"
	entries[5].Held = true
	msg := h.claimClankerReview(reviewRelay(), entries, time.Now())
	if msg.Type != "task_unavailable" || msg.Reason != taskUnavailableNoMatchingWork {
		t.Fatalf("unexpected offer: %+v", msg)
	}
}

func TestClankerReviewerWithoutRelayCapabilityIsToldWhy(t *testing.T) {
	h, s := clankerTestHub(t)
	reviewerGrantConfig(s.deps.Config)
	c := reviewRelay()
	c.capabilities = nil
	msg := h.selectTaskOrEval(c)
	if msg.Type != "task_unavailable" || !strings.Contains(msg.Message, "predates review support") || !strings.Contains(msg.Message, "its configured backend") {
		t.Fatalf("offer: %+v", msg)
	}
	// A current relay withholds the capability for a backend that cannot
	// review, so the answer must name the backend, not only the version.
	c.cliBackend = "gemini"
	if msg := h.selectTaskOrEval(c); !strings.Contains(msg.Message, "backend gemini") {
		t.Fatalf("backend not named: %+v", msg)
	}
}

// holdReviewOffer records a live review offer for login, as claimClankerReview
// does, without needing the review queue.
func holdReviewOffer(h *ContributeWSHub, login string) {
	h.clankerReviewMu.Lock()
	defer h.clankerReviewMu.Unlock()
	if h.clankerReviewOffers == nil {
		h.clankerReviewOffers = make(map[string]clankerReviewOffer)
	}
	h.clankerReviewOffers["crv-held"] = clankerReviewOffer{TaskID: "crv-held", Repo: "myorg/repo1", Number: 9, HeadSHA: strings.Repeat("a", 40), Login: login, OfferedAt: time.Now()}
}

func TestClankerReviewInFlightGetsNoPushedFix(t *testing.T) {
	hub, _ := covK2Hub(t)
	fixPRStates(hub, nil)
	got := captureFixDispatch(hub)
	c := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	holdReviewOffer(hub, "alice")
	hub.fixQueue().Enqueue("alice", fixqueue.Item{Repo: "org/r", Number: 20, OpenedAt: time.Now().Add(-time.Hour), Cause: fixqueue.Cause{Check: "build"}})
	hub.dispatchFixes([]*ContributorConnection{c}, false)
	if len(*got) != 0 {
		t.Fatalf("a relay running a review must not be pushed a fix, got %d dispatches", len(*got))
	}
	hub.releaseClankerReviewOffer("crv-held", "alice", 0)
	hub.dispatchFixes([]*ContributorConnection{c}, false)
	if len(*got) != 1 {
		t.Fatalf("once the review ends the fix must be dispatched, got %d", len(*got))
	}
}

func TestClankerReviewInFlightIsNotAnIdleRun(t *testing.T) {
	hub, _, relay, sess, read := noWorkRelay(t)
	holdReviewOffer(hub, "alice")
	if frame := sendReady(t, sess, read); frame["reason"] != taskUnavailableNoMatchingWork {
		t.Fatalf("ready while reviewing: %+v", frame)
	}
	if !idleSince(relay).IsZero() {
		t.Fatal("a relay with a review in flight started an idle run")
	}
}

func TestOrdinaryRelayNeverGetsClankerReview(t *testing.T) {
	h, _ := clankerTestHub(t)
	c := reviewRelay()
	c.role, c.clankerAgent = "scanner", false
	h.evalSelectProduction = func(*ContributorConnection) *WSMessage { return h.taskUnavailable(taskUnavailableNoMatchingWork) }
	if msg := h.selectTaskOrEval(c); msg.Type == clankerReviewAssignType {
		t.Fatalf("ordinary relay got review: %+v", msg)
	}
}

func reviewResultFixture(t *testing.T) (*ContributeWSHub, *wsSession, WSMessage) {
	h, s := clankerTestHub(t)
	reviewerGrantConfig(s.deps.Config)
	c := reviewRelay()
	offer := h.claimClankerReview(c, []ghpkg.ReviewQueueEntry{reviewEntry(1)}, time.Now())
	return h, &wsSession{h: h, contributor: c}, WSMessage{TaskID: offer.TaskID, Repo: offer.Repo, Number: offer.Number, HeadSHA: offer.HeadSHA, Result: "completed", ReviewReport: fmt.Sprintf(`{"perspective":"correctness","repo":%q,"number":%d,"head_sha":%q}`, offer.Repo, offer.Number, offer.HeadSHA), ReviewBody: "review text"}
}

func TestClankerReviewResultSubmitsAsConnectionLogin(t *testing.T) {
	h, session, msg := reviewResultFixture(t)
	requests := make(chan ghpkg.ExternalVerdictRequest, 1)
	h.clankerReviewSubmit = func(_ context.Context, req ghpkg.ExternalVerdictRequest) (ghpkg.ExternalVerdictResult, error) {
		requests <- req
		return ghpkg.ExternalVerdictResult{OK: true}, nil
	}
	session.handleClankerReviewResult(msg)
	select {
	case req := <-requests:
		if req.Login != "alice" || req.Repo != msg.Repo || req.Number != msg.Number || req.HeadSHA != msg.HeadSHA || req.Report != msg.ReviewReport || req.Body != msg.ReviewBody {
			t.Fatalf("request: %+v", req)
		}
	case <-time.After(time.Second):
		t.Fatal("no submission")
	}
	testutil.Eventually(t, 5*time.Second, func() bool {
		_, held := h.server.clankerLaneClaims().liveClaim("reviewer", msg.Repo, msg.Number)
		return !held
	}, "claim not released")
}

func TestClankerReviewResultSubmitsAfterLaneClaimLapsed(t *testing.T) {
	h, session, msg := reviewResultFixture(t)
	// The configured claim lifetime is shorter than a review: the claim taken at
	// offer time is gone by the time the result arrives.
	h.server.clankerLaneClaims().Release(clankerReviewRole, msg.Repo, msg.Number, "alice")
	requests := make(chan ghpkg.ExternalVerdictRequest, 1)
	h.clankerReviewSubmit = func(_ context.Context, req ghpkg.ExternalVerdictRequest) (ghpkg.ExternalVerdictResult, error) {
		requests <- req
		return ghpkg.ExternalVerdictResult{OK: true}, nil
	}
	session.handleClankerReviewResult(msg)
	select {
	case <-requests:
	case <-time.After(time.Second):
		t.Fatal("verdict dropped after the lane claim lapsed")
	}
}

func TestClankerReviewResultDroppedWhenAnotherWorkerHoldsPR(t *testing.T) {
	h, session, msg := reviewResultFixture(t)
	claims := h.server.clankerLaneClaims()
	claims.Release(clankerReviewRole, msg.Repo, msg.Number, "alice")
	claims.Claim(clankerReviewRole, msg.Repo, msg.Number, string(clankerLaneReviewQueue), "bob")
	h.clankerReviewSubmit = func(context.Context, ghpkg.ExternalVerdictRequest) (ghpkg.ExternalVerdictResult, error) {
		t.Error("submitted while another worker holds the PR")
		return ghpkg.ExternalVerdictResult{}, nil
	}
	session.handleClankerReviewResult(msg)
	testutil.Eventually(t, 5*time.Second, func() bool {
		h.clankerReviewMu.Lock()
		defer h.clankerReviewMu.Unlock()
		_, ok := h.clankerReviewOffers[msg.TaskID]
		return !ok
	}, "offer not finished")
}

func TestClankerReviewResultFromWrongContributorIsRefused(t *testing.T) {
	h, session, msg := reviewResultFixture(t)
	session.contributor.profile.GitHubUsername = "mallory"
	session.handleClankerReviewResult(msg)
	if offer, ok := h.clankerReviewOffers[msg.TaskID]; !ok || offer.Submitting {
		t.Fatal("wrong contributor consumed offer")
	}
}

func TestClankerReviewFailedResultSkipsHead(t *testing.T) {
	h, session, msg := reviewResultFixture(t)
	msg.Result = "failed"
	session.handleClankerReviewResult(msg)
	if _, ok := h.server.clankerLaneClaims().liveClaim("reviewer", msg.Repo, msg.Number); ok {
		t.Fatal("claim retained")
	}
	entries := []ghpkg.ReviewQueueEntry{reviewEntry(1)}
	if next := h.claimClankerReview(session.contributor, entries, time.Now()); next.Type != "task_unavailable" || !strings.Contains(next.Message, "cooldown") {
		t.Fatalf("expected cooldown diagnostic after failure: %+v", next)
	}
	if next := h.claimClankerReview(session.contributor, entries, time.Now().Add(clankerReviewSkipFor+time.Second)); next.Type != clankerReviewAssignType {
		t.Fatalf("failed head not eligible after cooldown: %+v", next)
	}
}

func TestClankerReviewAbandonedOfferExpires(t *testing.T) {
	h, s := clankerTestHub(t)
	reviewerGrantConfig(s.deps.Config)
	c := reviewRelay()
	start := time.Now()
	if first := h.claimClankerReview(c, []ghpkg.ReviewQueueEntry{reviewEntry(1)}, start); first.Type != clankerReviewAssignType {
		t.Fatalf("first offer: %+v", first)
	}
	// The relay restarted during the review and never sent a result. Once the
	// offer has lapsed, the same login must get review work again.
	later := start.Add(clankerReviewOfferTTL + time.Minute)
	next := h.claimClankerReview(c, []ghpkg.ReviewQueueEntry{reviewEntry(2)}, later)
	if next.Type != clankerReviewAssignType || next.Number != 2 {
		t.Fatalf("login still fenced by an abandoned offer: %+v", next)
	}
}

func TestClankerReviewVisibleUntilReleased(t *testing.T) {
	h, session, msg := reviewResultFixture(t)
	c := session.contributor
	c.lastPong = time.Now()
	c.lastIdleReason = taskUnavailableNoMatchingWork
	h.connections["alice"] = c
	state := h.LiveStates()[c.profile.ContributorID]
	if state.CurrentTask == nil || state.CurrentTask.TaskID != msg.TaskID || len(state.Tasks) != 1 {
		t.Fatalf("review missing from live state: %+v", state)
	}
	fleet := h.FleetSnapshot()
	if len(fleet.Clankers) != 1 || fleet.Clankers[0].CurrentTask == nil || fleet.Clankers[0].CurrentTask.TaskID != msg.TaskID || fleet.Clankers[0].IdleReason != "" {
		t.Fatalf("review missing from fleet: %+v", fleet.Clankers)
	}
	if next := h.selectTaskOrEval(c); next.Type != "task_unavailable" {
		t.Fatalf("assigned work while reviewing: %+v", next)
	}
	h.releaseClankerReviewOffer(msg.TaskID, decisionUsername(c), 0)
	if state := h.LiveStates()[c.profile.ContributorID]; state.CurrentTask != nil {
		t.Fatalf("released review still visible: %+v", state)
	}
}

func TestClankerReviewMismatchedReportCanRetry(t *testing.T) {
	h, session, msg := reviewResultFixture(t)
	msg.ReviewReport = fmt.Sprintf(`{"perspective":"correctness","repo":%q,"number":%d,"head_sha":%q}`, msg.Repo, msg.Number+1, msg.HeadSHA)
	h.clankerReviewSubmit = func(context.Context, ghpkg.ExternalVerdictRequest) (ghpkg.ExternalVerdictResult, error) {
		t.Error("mismatched report reached submission")
		return ghpkg.ExternalVerdictResult{}, nil
	}
	session.handleClankerReviewResult(msg)
	if _, ok := h.server.clankerLaneClaims().liveClaim("reviewer", msg.Repo, msg.Number); ok {
		t.Fatal("mismatched report retained its claim")
	}
	entries := []ghpkg.ReviewQueueEntry{reviewEntry(1)}
	if next := h.claimClankerReview(session.contributor, entries, time.Now()); next.Type != "task_unavailable" {
		t.Fatalf("mismatched report immediately retried: %+v", next)
	}
	if next := h.claimClankerReview(session.contributor, entries, time.Now().Add(clankerReviewDeclineFor+time.Second)); next.Type != clankerReviewAssignType {
		t.Fatalf("mismatched report prevented retry after cooldown: %+v", next)
	}
}

func TestClankerReviewDeclineBrieflySkipsHead(t *testing.T) {
	h, session, msg := reviewResultFixture(t)
	session.handleTaskDeclined(WSMessage{TaskID: msg.TaskID, Reason: "review_while_task_active"})
	if _, ok := h.server.clankerLaneClaims().liveClaim("reviewer", msg.Repo, msg.Number); ok {
		t.Fatal("declined offer retained its claim")
	}
	entries := []ghpkg.ReviewQueueEntry{reviewEntry(1)}
	if next := h.claimClankerReview(session.contributor, entries, time.Now()); next.Type != "task_unavailable" {
		t.Fatalf("declined head immediately re-offered: %+v", next)
	}
	if next := h.claimClankerReview(session.contributor, entries, time.Now().Add(clankerReviewDeclineFor+time.Second)); next.Type != clankerReviewAssignType {
		t.Fatalf("declined head not eligible after cooldown: %+v", next)
	}
}

func TestClankerReviewUnknownOfferDoesNotConsumeLiveOffer(t *testing.T) {
	h, session, msg := reviewResultFixture(t)
	id := msg.TaskID
	msg.TaskID = "crv-unknown"
	session.handleClankerReviewResult(msg)
	if offer, ok := h.clankerReviewOffers[id]; !ok || offer.Submitting {
		t.Fatal("unknown result consumed a live offer")
	}
	if _, ok := h.server.clankerLaneClaims().liveClaim("reviewer", msg.Repo, msg.Number); !ok {
		t.Fatal("unknown result released a live claim")
	}
}

// Clearing Acting as → reviewer cancels the review already offered, so its
// result cannot post after the assignment is gone.
func TestClearingReviewerAssignmentReleasesLiveOffer(t *testing.T) {
	h, session, msg := reviewResultFixture(t)
	c := session.contributor
	c.clankerAgentByOwner = true
	h.connections["alice"] = c
	h.SetAssignedAgentRole("c-alice", "none", nil)
	if _, ok := h.clankerReviewOffers[msg.TaskID]; ok {
		t.Fatal("offer survived clearing the reviewer assignment")
	}
	if _, ok := h.server.clankerLaneClaims().liveClaim("reviewer", msg.Repo, msg.Number); ok {
		t.Fatal("claim survived clearing the reviewer assignment")
	}
	h.clankerReviewSubmit = func(context.Context, ghpkg.ExternalVerdictRequest) (ghpkg.ExternalVerdictResult, error) {
		t.Error("result posted after the reviewer assignment was cleared")
		return ghpkg.ExternalVerdictResult{}, nil
	}
	session.handleClankerReviewResult(msg)
}

// A relay running a review never asks for ordinary work, so a full ready
// from the session the offer was made to releases it (relay restart).
func TestClankerReviewReadyFromSameSessionReleasesOffer(t *testing.T) {
	h, session, msg := reviewResultFixture(t)
	identity := identityOf(session.contributor)
	if n := h.abandonClankerReviewsOnReady(identity, time.Now()); n != 0 {
		t.Fatal("a ready crossing a fresh offer released it")
	}
	if n := h.abandonClankerReviewsOnReady("c-alice#other", time.Now().Add(time.Hour)); n != 0 {
		t.Fatal("another relay session released this session's offer")
	}
	if n := h.abandonClankerReviewsOnReady(identity, time.Now().Add(clankerReviewReadyGrace+time.Second)); n != 1 {
		t.Fatal("ready from the restarted session did not release its offer")
	}
	if _, ok := h.server.clankerLaneClaims().liveClaim("reviewer", msg.Repo, msg.Number); ok {
		t.Fatal("claim retained")
	}
	// Released without a cooldown: the same head is offered again.
	if next := h.claimClankerReview(session.contributor, []ghpkg.ReviewQueueEntry{reviewEntry(1)}, time.Now()); next.Type != clankerReviewAssignType {
		t.Fatalf("released head not re-offered: %+v", next)
	}
}

// A relay that drops and does not come back releases its review after the
// disconnect grace, not after the 30-minute offer TTL.
func TestClankerReviewReleasedWhenRelayDoesNotReconnect(t *testing.T) {
	old := clankerReviewDisconnectGrace
	clankerReviewDisconnectGrace = 10 * time.Millisecond
	t.Cleanup(func() { clankerReviewDisconnectGrace = old })
	h, session, msg := reviewResultFixture(t)
	identity := identityOf(session.contributor)
	h.mu.Lock()
	h.connections["alice"] = session.contributor
	h.mu.Unlock()
	h.releaseClankerReviewsAfterDisconnect(identity)
	// Deliberate negative wait: nothing observable happens when the release
	// correctly does not fire, so wait out several grace periods.
	<-time.After(50 * time.Millisecond)
	if !h.clankerReviewInFlight(session.contributor, time.Now()) {
		t.Fatal("offer released while its relay session is still connected")
	}
	h.mu.Lock()
	delete(h.connections, "alice")
	h.mu.Unlock()
	h.releaseClankerReviewsAfterDisconnect(identity)
	testutil.Eventually(t, 5*time.Second, func() bool {
		_, held := h.server.clankerLaneClaims().liveClaim("reviewer", msg.Repo, msg.Number)
		return !held && !h.clankerReviewInFlight(session.contributor, time.Now())
	}, "offer not released after the relay stayed away")
}

// Fix dispatch skips reviewer relays, so reroute and nudge must not offer
// one as a target either.
func TestRerouteCandidatesSkipReviewerRelays(t *testing.T) {
	hub, _ := covK2Hub(t)
	c := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	c.role, c.clankerAgent = "reviewer", true
	for _, cand := range hub.RerouteCandidates(time.Now(), "") {
		if cand.Login == "alice" {
			t.Fatalf("reviewer relay listed as a reroute target: %+v", cand)
		}
	}
	c.role, c.clankerAgent = "", false
	holdReviewOffer(hub, "alice")
	for _, cand := range hub.RerouteCandidates(time.Now(), "") {
		if cand.Login == "alice" {
			t.Fatalf("relay running a review listed as a reroute target: %+v", cand)
		}
	}
	hub.releaseClankerReviewOffer("crv-held", "alice", 0)
	found := false
	for _, cand := range hub.RerouteCandidates(time.Now(), "") {
		found = found || cand.Login == "alice"
	}
	if !found {
		t.Fatal("ordinary fix-capable relay missing from reroute candidates")
	}
}
