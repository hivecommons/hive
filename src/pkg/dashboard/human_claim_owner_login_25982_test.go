package dashboard

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#25982: the hive's Clanker agents ran under the owner's
// login, and an issue the owner had claimed by hand was offered to, and
// claimed by, an agent session under that same login. These tests pin the
// offer side: a person's claim holds every agent lane whatever login the
// agent runs as, the withheld row names the reason, and releasing the claim
// makes the issue offerable again.

const humanClaimOwner = "clubanderson"

// ownerLoginConn is a relay session that runs under the owner's own login.
func ownerLoginConn(hub *ContributeWSHub) *ContributorConnection {
	c := &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: humanClaimOwner, ContributorID: "c-owner", TrustTier: "contributor"},
		session:  "litellm",
		lastPong: time.Now(),
	}
	hub.mu.Lock()
	hub.connections["conn-owner-login"] = c
	hub.mu.Unlock()
	return c
}

func ownerHumanClaim(t *testing.T, l *claims.Ledger, issue int) {
	t.Helper()
	if _, err := l.Claim(claims.Request{Repo: "myorg/repo1", Issue: issue, Holder: humanClaimOwner, Kind: claims.KindHuman}); err != nil {
		t.Fatal(err)
	}
}

func TestHumanClaim_OwnerLoginSessionIsNotOfferedThePersonsIssue(t *testing.T) {
	hub, s, l := claimsHub(t)
	ownerHumanClaim(t, l, 1)
	setStatusIssues(s,
		intgIssue(1, "the owner works this by hand", "someone", []string{humanClaimOwner}),
		intgIssue(2, "free", "someone", nil),
	)

	// The lane's withheld list names the reason and who holds the issue.
	snap := hub.admissionQueueSnapshot(readyQueueDefaultLimit, withheldAll)
	if len(snap.queue) != 1 || snap.queue[0].Number != 2 {
		t.Fatalf("queue = %+v, want only #2", snap.queue)
	}
	item, ok := findWithheld(snap.withheld, "myorg/repo1#1")
	if !ok || item.Reason != withheldReasonHumanClaim {
		t.Fatalf("withheld row for #1 = %+v (found %v), want reason %q", item, ok, withheldReasonHumanClaim)
	}
	if item.ClaimedBy != humanClaimOwner || !strings.Contains(item.Detail, humanClaimOwner) ||
		!strings.HasPrefix(item.Detail, withheldReasonLabel(withheldReasonHumanClaim)) {
		t.Fatalf("withheld row = %+v, want it to name %s and say a person holds it", item, humanClaimOwner)
	}
	if got := withheldShortPhrase(item); got != "claimed by @"+humanClaimOwner+" (a person)" {
		t.Fatalf("short phrase = %q", got)
	}
	// The relay keeps counting it under the key it already prints.
	if got := withheldFilteredKey(withheldReasonHumanClaim); got != filterInFlight {
		t.Fatalf("filtered key = %q, want %q", got, filterInFlight)
	}

	// The session under the owner's own login is handed other work, and the
	// person's claim is not replaced by the session's.
	c := ownerLoginConn(hub)
	msg := hub.selectTask(c)
	if msg == nil || msg.Type != "task_assign" || msg.Number != 2 {
		t.Fatalf("owner-login session was handed %+v, want #2", msg)
	}
	if got, held := l.Lookup("myorg/repo1", 1); !held || got.Kind != claims.KindHuman || got.Holder != humanClaimOwner {
		t.Fatalf("claim on #1 = %+v (held %v), want the person's claim untouched", got, held)
	}
	// Its own claim on #2 is recorded against its instance, not the bare login.
	if got, held := l.Lookup("myorg/repo1", 2); !held || got.Kind != claims.KindContributor || got.HolderID != identityOf(c) || got.Session != "litellm" {
		t.Fatalf("claim on #2 = %+v (held %v), want the session's contributor claim against its instance", got, held)
	}
	// And the session's own direct claim of #1 is refused by the ledger.
	res, err := hub.claimIssueForContributor(c, "myorg/repo1", 1)
	if err != nil || res.Outcome != claims.OutcomeRefused {
		t.Fatalf("session claim of the person's issue = %+v, %v; want refused", res, err)
	}
}

// Releasing the person's claim makes the issue offerable again, to the
// owner-login session too.
func TestHumanClaim_ReleasedClaimMakesTheIssueOfferableAgain(t *testing.T) {
	hub, s, l := claimsHub(t)
	ownerHumanClaim(t, l, 1)
	setStatusIssues(s, intgIssue(1, "the owner works this by hand", "someone", []string{humanClaimOwner}))

	c := ownerLoginConn(hub)
	if msg := hub.selectTask(c); msg != nil && msg.Type == "task_assign" {
		t.Fatalf("owner-login session was handed the person's issue: %+v", msg)
	}
	if _, released, err := l.Release("myorg/repo1", 1, humanClaimOwner, claims.KindHuman, claims.HumanClaimLabelRemovedReason(humanClaimOwner)); err != nil || !released {
		t.Fatalf("release = %v, %v; want released", released, err)
	}
	snap := hub.admissionQueueSnapshot(readyQueueDefaultLimit, withheldAll)
	if len(snap.queue) != 1 || snap.queue[0].Number != 1 {
		t.Fatalf("queue after the release = %+v (withheld %+v), want #1 offerable", snap.queue, snap.withheld)
	}
	if msg := hub.selectTask(c); msg == nil || msg.Type != "task_assign" || msg.Number != 1 {
		t.Fatalf("after the release the session was handed %+v, want #1", msg)
	}
}

// Without a person's claim nothing changes: an issue assigned to the owner is
// still offered to a session under the owner's login, and an agent's own
// in-flight task still reads in_flight.
func TestHumanClaim_WithoutMarkerOfferIsUnchanged(t *testing.T) {
	hub, s, l := claimsHub(t)
	setStatusIssues(s,
		intgIssue(1, "assigned to the owner, no marker", "someone", []string{humanClaimOwner}),
		intgIssue(2, "another agent is on this", "someone", nil),
	)
	if _, err := l.Claim(claims.Request{Repo: "myorg/repo1", Issue: 2, Holder: "worker", HolderID: "c-worker", Kind: claims.KindContributor}); err != nil {
		t.Fatal(err)
	}
	snap := hub.admissionQueueSnapshot(readyQueueDefaultLimit, withheldAll)
	if len(snap.queue) != 1 || snap.queue[0].Number != 1 {
		t.Fatalf("queue = %+v, want #1 offerable", snap.queue)
	}
	item, ok := findWithheld(snap.withheld, "myorg/repo1#2")
	if !ok || item.Reason != withheldReasonInFlight {
		t.Fatalf("withheld row for #2 = %+v (found %v), want in_flight for an agent's claim", item, ok)
	}
	if msg := hub.selectTask(ownerLoginConn(hub)); msg == nil || msg.Type != "task_assign" || msg.Number != 1 {
		t.Fatalf("owner-login session was handed %+v, want #1", msg)
	}
}

// The ledger-less label hold is a person's claim too, though it names nobody.
func TestHumanClaim_LedgerlessLabelHoldIsNamedHumanClaim(t *testing.T) {
	hub, s := covK2Hub(t)
	setStatusIssues(s, humanLabeledIssue(1, "a person holds this"))
	snap := hub.admissionQueueSnapshot(readyQueueDefaultLimit, withheldAll)
	item, ok := findWithheld(snap.withheld, "myorg/repo1#1")
	if !ok || item.Reason != withheldReasonHumanClaim || item.ClaimedBy != "" {
		t.Fatalf("withheld row = %+v (found %v), want human_claim naming nobody", item, ok)
	}
	if got := withheldShortPhrase(item); got != "claimed by a person" {
		t.Fatalf("short phrase = %q", got)
	}
}

func roleWorkClaimBody(t *testing.T, rec interface{ Result() *http.Response }) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.NewDecoder(rec.Result().Body).Decode(&out); err != nil {
		t.Fatalf("decode claim answer: %v", err)
	}
	return out
}

func roleWorkLedger(t *testing.T, s *Server) *claims.Ledger {
	t.Helper()
	l, err := claims.New(filepath.Join(t.TempDir(), "claims.json"), claims.DefaultPolicy(), claims.Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	s.deps.IssueClaims = l
	return l
}

// A farm worker on the role-work lane is told the issue is withheld for a
// person's claim, and its claim of that issue is refused with the same named
// reason: listing and claiming agree. The worker runs under the person's own
// login. Releasing the claim makes the issue claimable.
func TestHumanClaim_RoleWorkLaneWithholdsAndRefusesTheClaim(t *testing.T) {
	s := roleWorkTestServer(t,
		map[string]any{"number": float64(1), "title": "ordinary bug", "author": "bob", "url": "https://x/1", "labels": []any{"stage/010-actionable"}},
	)
	l := roleWorkLedger(t, s)
	if _, err := l.Claim(claims.Request{Repo: "myorg/repo1", Issue: 1, Holder: "alice", Kind: claims.KindHuman}); err != nil {
		t.Fatal(err)
	}

	rec := roleWorkGet(t, s, "/api/contribute/role-work?role=scanner", "alice")
	if rec.Code != http.StatusOK {
		t.Fatalf("listing status %d: %s", rec.Code, rec.Body.String())
	}
	var resp clankerRoleWorkResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.Items) != 0 || len(resp.Withheld) != 1 {
		t.Fatalf("listing = items %+v withheld %+v, want #1 withheld only", resp.Items, resp.Withheld)
	}
	if w := resp.Withheld[0]; w.Number != 1 || w.Reason != withheldReasonHumanClaim || w.ClaimedBy != "alice" || w.Filtered != filterInFlight {
		t.Fatalf("withheld row = %+v, want human_claim naming alice", w)
	}

	claim := func() (int, map[string]any) {
		rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
			map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 1, "instance": "worker-1"})
		return rec.Code, roleWorkClaimBody(t, rec)
	}
	code, out := claim()
	if code != http.StatusConflict || out["status"] != "not_in_lane" || out["withheld_reason"] != withheldReasonHumanClaim {
		t.Fatalf("claim of a person's issue = %d %+v, want 409 not_in_lane withheld_reason %q", code, out, withheldReasonHumanClaim)
	}
	if reason, _ := out["reason"].(string); !strings.Contains(reason, "alice") {
		t.Fatalf("refusal reason = %q, want it to name who holds the issue", reason)
	}
	if _, held := s.clankerLaneClaims().liveClaim("scanner", "myorg/repo1", 1); held {
		t.Fatal("a refused claim landed in the lane claim store")
	}

	if _, released, err := l.Release("myorg/repo1", 1, "alice", claims.KindHuman, "released"); err != nil || !released {
		t.Fatalf("release = %v, %v", released, err)
	}
	if code, out := claim(); code != http.StatusOK || out["status"] != "claimed" {
		t.Fatalf("claim after the release = %d %+v, want claimed", code, out)
	}
}

// The duplicate-PR guard on the role-work lane acts before work starts and
// does not look at whose login opened the pull request: an open PR covering
// the issue refuses a new worker even when the PR is from the worker's own
// login. The worker that already holds the item is renewing, and is not
// refused for the PR it opened itself.
func TestHumanClaim_RoleWorkLaneRefusesClaimOfIssueCoveredByOpenPRFromSameLogin(t *testing.T) {
	s := roleWorkTestServer(t,
		map[string]any{"number": float64(1), "title": "ordinary bug", "author": "bob", "url": "https://x/1", "labels": []any{"stage/010-actionable"}},
		map[string]any{"number": float64(2), "title": "another bug", "author": "bob", "url": "https://x/2", "labels": []any{"stage/010-actionable"}},
	)
	covered := false
	s.deps.IssueClaimed = func(repo string, number int) (ghpkg.IssueClaim, bool) {
		if !covered || number != 1 {
			return ghpkg.IssueClaim{}, false
		}
		return ghpkg.IssueClaim{Repo: repo, Issue: 1, PRRepo: repo, PRNumber: 77, PRAuthor: "alice",
			PRURL: "https://github.com/myorg/repo1/pull/77", PRState: ghpkg.PRStateOpen}, true
	}
	claim := func(number int, instance string) (int, map[string]any) {
		rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
			map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": number, "instance": instance})
		return rec.Code, roleWorkClaimBody(t, rec)
	}

	// worker-1 takes #1 while nothing covers it, then opens its PR.
	if code, out := claim(1, "worker-1"); code != http.StatusOK || out["status"] != "claimed" {
		t.Fatalf("first claim = %d %+v, want claimed", code, out)
	}
	covered = true
	if code, out := claim(1, "worker-1"); code != http.StatusOK || out["status"] != "renewed" {
		t.Fatalf("the holder's renewal after its own PR = %d %+v, want renewed", code, out)
	}
	// Its claim lapses or is released; another worker of the SAME login is
	// refused before it starts, by the open PR.
	if reason, _ := s.clankerLaneClaims().Release("scanner", "myorg/repo1", 1, "alice#worker-1"); reason != "released" {
		t.Fatalf("release = %q", reason)
	}
	code, out := claim(1, "worker-2")
	if code != http.StatusConflict || out["status"] != "not_in_lane" || out["withheld_reason"] != contributorAdmissionReasonOpenPRClaim {
		t.Fatalf("claim of an issue an open PR covers = %d %+v, want 409 not_in_lane withheld_reason %q", code, out, contributorAdmissionReasonOpenPRClaim)
	}
	// An issue nothing covers is still claimable.
	if code, out := claim(2, "worker-2"); code != http.StatusOK || out["status"] != "claimed" {
		t.Fatalf("claim of the uncovered issue = %d %+v, want claimed", code, out)
	}
}

// issueLaneClaimHold answers only for the claim-hold reasons, and nothing for
// an item that is not an actionable issue.
func TestIssueLaneClaimHold_OnlyClaimHoldReasons(t *testing.T) {
	s := roleWorkTestServer(t,
		map[string]any{"number": float64(1), "title": "ordinary bug", "author": "bob", "url": "https://x/1", "labels": []any{"stage/010-actionable"}},
	)
	if reason, detail := s.issueLaneClaimHold("myorg/repo1", 1); reason != "" || detail != "" {
		t.Fatalf("offerable issue held: %q %q", reason, detail)
	}
	if reason, _ := s.issueLaneClaimHold("myorg/repo1", 404); reason != "" {
		t.Fatalf("unknown item held: %q", reason)
	}
	var nilServer *Server
	if reason, _ := nilServer.issueLaneClaimHold("myorg/repo1", 1); reason != "" {
		t.Fatalf("nil server held: %q", reason)
	}
	for reason, want := range map[string]bool{
		withheldReasonHumanClaim:                    true,
		contributorAdmissionReasonOpenPRClaim:       true,
		contributorAdmissionReasonOpenPRLinked:      true,
		contributorAdmissionReasonCoveringPRStalled: true,
		withheldReasonInFlight:                      false,
		withheldReasonCooldown:                      false,
		contributorAdmissionReasonIssueClaim:        false,
	} {
		if laneClaimHoldReasons[reason] != want {
			t.Errorf("laneClaimHoldReasons[%q] = %v, want %v", reason, laneClaimHoldReasons[reason], want)
		}
	}
}

// The owner's hand-opened PR releases a session that runs under the owner's
// own login: the PR is the person's, not the session's. The plain call keeps
// the author exemption, so an agent's own PR never revokes the task it
// completes.
func TestPreemptIssueCoveredByHandPR_ReleasesSessionUnderTheAuthorsLogin(t *testing.T) {
	hub, s, _ := claimsHub(t)
	setStatusIssues(s,
		intgIssue(25951, "verdict rate limit", "someone", nil),
		intgIssue(2, "other work", "someone", nil),
	)
	session := &ContributorConnection{
		profile: &ContributorProfile{GitHubUsername: humanClaimOwner, ContributorID: "c-owner", TrustTier: "contributor"}, session: "litellm",
		currentTask:    &WSTaskAssign{TaskID: "ct-25951", Repo: "myorg/repo1", Number: 25951},
		currentTaskGen: 7, lastLeaseRenew: time.Now(), lastPong: time.Now(),
	}
	hub.mu.Lock()
	hub.connections["conn-owner-login"] = session
	hub.mu.Unlock()

	// An agent's own (marked) PR goes through the plain call: left alone.
	if n := hub.PreemptIssueCoveredByPR("myorg/repo1", 25951, 25964, humanClaimOwner); n != 0 {
		t.Fatalf("the session's own PR released %d sessions, want 0", n)
	}
	// The owner's hand-opened PR under the same login releases it.
	if n := hub.PreemptIssueCoveredByHandPR("myorg/repo1", 25951, 25957, humanClaimOwner); n != 1 {
		t.Fatalf("the owner's hand-opened PR released %d sessions, want 1", n)
	}
	session.mu.Lock()
	cur, gen := session.currentTask, session.currentTaskGen
	session.mu.Unlock()
	if cur != nil && cur.Number == 25951 {
		t.Fatalf("session still on #25951: %+v", cur)
	}
	if gen == 7 {
		t.Fatal("assignment generation not bumped: a stale completion would not be fenced")
	}
	if (*ContributeWSHub)(nil).PreemptIssueCoveredByHandPR("myorg/repo1", 1, 2, "x") != 0 || hub.PreemptIssueCoveredByHandPR("myorg/repo1", 0, 2, "x") != 0 {
		t.Fatal("degenerate inputs must release nothing")
	}
}
