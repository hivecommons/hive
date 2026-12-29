package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fixqueue"
)

// hivecommons/hive#25978: one PR, one fixer, whichever channel. Measured live
// (2026-12-22 05:22Z): two PRs were each held by a farm worker through the
// role-work lane AND by a relay from the websocket fix queue, because the
// lane claim store and the fix queue never read each other.

const (
	oneFixerRepo   = "hivecommons/hive"
	oneFixerPR     = 25724
	oneFixerOther  = 25813
	oneFixerRelay  = "relaybot"
	oneFixerFarm   = "alice"
	oneFixerWorker = "farm-w1"
)

// oneFixerTestServer is the measured shape: an owner-authored 072 PR the
// shared lane offers as rework_author_owned (authorOwnedLaneTestServer), a
// granted scanner farm login, and a real hub with relay connections. The
// tracker's fix-work lookup answers "nothing", which is the stale memoised
// payload of the incident: the row's own hold does not see a dispatch, so
// only the live cross-check can.
func oneFixerTestServer(t *testing.T) (*Server, *ContributeWSHub) {
	t.Helper()
	s := authorOwnedLaneTestServer(t)
	s.deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: oneFixerFarm, Role: "scanner"}}
	writeContributorProfileForTest(t, &ContributorProfile{
		GitHubUsername: oneFixerFarm, ContributorID: "c-alice", TrustTier: "trusted",
	})
	hub := NewContributeWSHub(s.logger, s)
	t.Cleanup(hub.Close)
	hub.fixPRStateHook = func(context.Context, string, int) (fixPRState, string, error) {
		return fixPRStateOpen, "", nil
	}
	s.contributeHub = hub
	s.fixWorkLookup = func(string, string, int) (StageTrackerFixWork, bool) { return StageTrackerFixWork{}, false }
	captureFixDispatch(hub)
	return s, hub
}

func oneFixerEnqueue(t *testing.T, hub *ContributeWSHub, number int) {
	t.Helper()
	if !hub.fixQueue().Enqueue("", fixqueue.Item{
		Repo: oneFixerRepo, Number: number, HeadSHA: fmt.Sprintf("head-%d", number),
		Title: "fix", URL: fmt.Sprintf("https://x/%s/%d", oneFixerRepo, number),
		OpenedAt: time.Now().Add(-time.Hour),
		Cause:    fixqueue.Cause{Check: "build", Signature: fmt.Sprintf("unit-%d", number)},
		Author:   "clubanderson",
	}) {
		t.Fatalf("fix item #%d was not enqueued", number)
	}
}

func oneFixerLaneClaim(t *testing.T, s *Server, instance string, number int) (int, map[string]any) {
	t.Helper()
	rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", oneFixerFarm,
		map[string]any{"role": "scanner", "repo": oneFixerRepo, "number": number, "instance": instance})
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode claim answer: %v (body %s)", err, rec.Body.String())
	}
	return rec.Code, body
}

// oneFixerDispatchesFor counts the in-flight dispatches that carry number.
func oneFixerDispatchesFor(hub *ContributeWSHub, number int) int {
	n := 0
	for _, d := range hub.fixQueue().InFlight("") {
		for _, it := range d.Items {
			if it.Number == number {
				n++
			}
		}
	}
	return n
}

func oneFixerQueued(hub *ContributeWSHub, number int) bool {
	for _, it := range hub.fixQueue().Queued("") {
		if it.Number == number {
			return true
		}
	}
	return false
}

// Lane first: while a farm worker's lane claim is live, the fix queue does not
// dispatch that PR and hands the relay the NEXT candidate instead. Once the
// claim is released the PR is dispatchable again.
func TestOneFixerLaneClaimFirstThenQueueSkipsToNext(t *testing.T) {
	s, hub := oneFixerTestServer(t)
	now := time.Now()
	a := fixConn(hub, oneFixerRelay, fixCaps(capFixPRInterrupt), now)
	b := fixConn(hub, oneFixerRelay, fixCaps(capFixPRInterrupt), now.Add(time.Second))

	if code, body := oneFixerLaneClaim(t, s, oneFixerWorker, oneFixerPR); code != http.StatusOK || body["status"] != "claimed" {
		t.Fatalf("lane claim = %d %v, want claimed", code, body)
	}
	oneFixerEnqueue(t, hub, oneFixerPR)
	oneFixerEnqueue(t, hub, oneFixerOther)

	first := hub.dispatchFixes([]*ContributorConnection{a}, false)
	if first == nil || first.Number != oneFixerOther {
		t.Fatalf("relay a got %+v, want the next candidate #%d (not the lane-held #%d)", first, oneFixerOther, oneFixerPR)
	}
	if msg := hub.dispatchFixes([]*ContributorConnection{b}, false); msg != nil {
		t.Fatalf("relay b was dispatched #%d while a lane worker holds the only queued PR", msg.Number)
	}
	if got := oneFixerDispatchesFor(hub, oneFixerPR); got != 0 {
		t.Fatalf("lane-held PR has %d dispatches, want 0", got)
	}
	if !oneFixerQueued(hub, oneFixerPR) {
		t.Fatal("the lane-held PR must stay queued, not be dropped")
	}
	// A `ready` from a relay that holds nothing is not refused new work for a
	// fix it was never given: the held PR is simply not its to take.
	if msg := hub.selectFixTask(b); msg != nil {
		t.Fatalf("idle relay b got %+v for a lane-held PR, want nil (ordinary work)", msg)
	}

	// The claim is released: the PR is the queue's to hand out again.
	rec := roleWorkPost(t, s, "/api/contribute/role-work/release", oneFixerFarm,
		map[string]any{"role": "scanner", "repo": oneFixerRepo, "number": oneFixerPR, "instance": oneFixerWorker, "reason": clankerLaneReleaseNoHead})
	if rec.Code != http.StatusOK {
		t.Fatalf("release status %d: %s", rec.Code, rec.Body.String())
	}
	after := hub.dispatchFixes([]*ContributorConnection{b}, false)
	if after == nil || after.Number != oneFixerPR {
		t.Fatalf("after the lane release relay b got %+v, want #%d", after, oneFixerPR)
	}
}

// Dispatch first: a lane claim on a PR a relay is fixing from the queue is
// refused as held, in the existing answer shape, naming the relay.
func TestOneFixerDispatchFirstThenLaneClaimHeldByName(t *testing.T) {
	s, hub := oneFixerTestServer(t)
	c := fixConn(hub, oneFixerRelay, fixCaps(capFixPRInterrupt), time.Now())
	oneFixerEnqueue(t, hub, oneFixerPR)
	if msg := hub.dispatchFixes([]*ContributorConnection{c}, false); msg == nil || msg.Number != oneFixerPR {
		t.Fatalf("relay dispatch = %+v, want #%d", msg, oneFixerPR)
	}

	code, body := oneFixerLaneClaim(t, s, oneFixerWorker, oneFixerPR)
	if code != http.StatusConflict || body["status"] != "held" || body["ok"] != false {
		t.Fatalf("lane claim = %d %v, want 409 held", code, body)
	}
	wantHolder := oneFixerRelay + "#" + c.connID
	if body["held_by"] != wantHolder {
		t.Fatalf("held_by = %v, want the relay connection %q", body["held_by"], wantHolder)
	}
	reason, _ := body["reason"].(string)
	if !strings.Contains(reason, "fix queue") || !strings.Contains(reason, wantHolder) {
		t.Fatalf("reason = %q, want it to name the fix queue and %q", reason, wantHolder)
	}
	if _, ok := body["expires_at"]; !ok {
		t.Fatalf("held answer carries no expires_at: %v", body)
	}
	if _, held := s.clankerLaneClaims().liveClaim("scanner", oneFixerRepo, oneFixerPR); held {
		t.Fatal("a refused lane claim was written to the ledger")
	}

	// The lane row names that one holder through its existing fields, so the
	// listing does not offer what the claim refuses.
	items, _, _, _, _ := s.clankerUnclaimedItems(context.Background(), "scanner", 0)
	found := false
	for _, it := range items {
		if it.Number != oneFixerPR {
			continue
		}
		found = true
		if it.ClaimedBy != wantHolder || !it.ClaimExpiresAt.After(time.Now()) {
			t.Fatalf("lane row = claimed_by %q until %v, want the live relay %q", it.ClaimedBy, it.ClaimExpiresAt, wantHolder)
		}
	}
	if !found {
		t.Fatalf("#%d is not on the lane page: %+v", oneFixerPR, items)
	}
	// The other rework row has no fixer and names none.
	for _, it := range items {
		if it.Number == oneFixerOther && it.ClaimedBy != "" {
			t.Fatalf("#%d names holder %q with nobody on it", oneFixerOther, it.ClaimedBy)
		}
	}
}

// A lapsed lane claim is not a fixer: it must not keep the PR from the queue.
func TestOneFixerLapsedLaneClaimDoesNotBlockDispatch(t *testing.T) {
	s, hub := oneFixerTestServer(t)
	c := fixConn(hub, oneFixerRelay, fixCaps(capFixPRInterrupt), time.Now())
	claims := s.clankerLaneClaims()
	base := time.Now()
	claims.now = func() time.Time { return base }
	if _, status, _ := claims.Claim("scanner", oneFixerRepo, oneFixerPR, string(clankerLaneIssues), oneFixerFarm+"#"+oneFixerWorker); status != "claimed" {
		t.Fatalf("lane claim = %q", status)
	}
	oneFixerEnqueue(t, hub, oneFixerPR)
	if msg := hub.dispatchFixes([]*ContributorConnection{c}, false); msg != nil {
		t.Fatalf("a live lane claim did not hold the PR: dispatched #%d", msg.Number)
	}
	// The holder died without releasing: the claim's expiry is its only bound.
	claims.now = func() time.Time { return base.Add(claims.claimTTL() + time.Second) }
	if got := claims.liveFixClaims(); len(got) != 0 {
		t.Fatalf("a lapsed claim is still listed as a live fixer: %+v", got)
	}
	msg := hub.dispatchFixes([]*ContributorConnection{c}, false)
	if msg == nil || msg.Number != oneFixerPR {
		t.Fatalf("after the lane claim lapsed the relay got %+v, want #%d", msg, oneFixerPR)
	}
}

// A dispatch nobody is working is not a fixer: it must not refuse the lane.
func TestOneFixerDispatchWithNoLiveHolderDoesNotBlockLaneClaim(t *testing.T) {
	t.Run("holder's relay is gone", func(t *testing.T) {
		s, hub := oneFixerTestServer(t)
		c := fixConn(hub, oneFixerRelay, fixCaps(capFixPRInterrupt), time.Now())
		oneFixerEnqueue(t, hub, oneFixerPR)
		if msg := hub.dispatchFixes([]*ContributorConnection{c}, false); msg == nil {
			t.Fatal("relay dispatch refused")
		}
		if _, live := hub.liveFixDispatchFor(oneFixerRepo, oneFixerPR, time.Now()); !live {
			t.Fatal("a dispatch on a connected relay must read as live")
		}
		hub.mu.Lock()
		delete(hub.connections, c.connID)
		hub.mu.Unlock()
		if _, live := hub.liveFixDispatchFor(oneFixerRepo, oneFixerPR, time.Now()); live {
			t.Fatal("a dispatch whose holder has no relay left still reads as live")
		}
		if code, body := oneFixerLaneClaim(t, s, oneFixerWorker, oneFixerPR); code != http.StatusOK || body["status"] != "claimed" {
			t.Fatalf("lane claim behind a dead dispatch = %d %v, want claimed", code, body)
		}
	})
	t.Run("holder's heartbeat is outside the presence window", func(t *testing.T) {
		_, hub := oneFixerTestServer(t)
		c := fixConn(hub, oneFixerRelay, fixCaps(capFixPRInterrupt), time.Now())
		oneFixerEnqueue(t, hub, oneFixerPR)
		if msg := hub.dispatchFixes([]*ContributorConnection{c}, false); msg == nil {
			t.Fatal("relay dispatch refused")
		}
		c.mu.Lock()
		c.lastPong = time.Now().Add(-hub.presenceWindow() - time.Minute)
		c.mu.Unlock()
		if _, live := hub.liveFixDispatchFor(oneFixerRepo, oneFixerPR, time.Now()); live {
			t.Fatal("a dispatch whose holder stopped ponging still reads as live")
		}
	})
	t.Run("never leased inside the acceptance window", func(t *testing.T) {
		_, hub := oneFixerTestServer(t)
		c := fixConn(hub, oneFixerRelay, fixCaps(capFixPRInterrupt), time.Now())
		oneFixerEnqueue(t, hub, oneFixerPR)
		if msg := hub.dispatchFixes([]*ContributorConnection{c}, false); msg == nil {
			t.Fatal("relay dispatch refused")
		}
		for _, d := range hub.fixQueue().InFlight("") {
			// Whatever lease the send took is given back: the relay never
			// confirmed, and the acceptance window is the only cover left.
			hub.fixQueue().ReleaseLease("", d.ID, "test", "test")
		}
		later := time.Now().Add(hub.reworkAcceptWindow() + fixqueue.DefaultLeaseTTL + time.Minute)
		// Keep the relay's heartbeat fresh at `later`, so only the dispatch's
		// own liveness is under test.
		c.mu.Lock()
		c.lastPong = later
		c.mu.Unlock()
		if _, live := hub.liveFixDispatchFor(oneFixerRepo, oneFixerPR, later); live {
			t.Fatal("a released, unleased dispatch still reads as live")
		}
	})
	t.Run("booked for nobody", func(t *testing.T) {
		s, hub := oneFixerTestServer(t)
		fixConn(hub, oneFixerRelay, fixCaps(capFixPRInterrupt), time.Now())
		oneFixerEnqueue(t, hub, oneFixerPR)
		if d := hub.fixQueue().DispatchAtBoundary("", fixqueue.Capacity{Max: 1}); d == nil || d.Holder != "" {
			t.Fatalf("holder-less dispatch = %+v", d)
		}
		if _, live := hub.liveFixDispatchFor(oneFixerRepo, oneFixerPR, time.Now()); live {
			t.Fatal("a dispatch with no holder reads as somebody fixing the PR")
		}
		if code, body := oneFixerLaneClaim(t, s, oneFixerWorker, oneFixerPR); code != http.StatusOK || body["status"] != "claimed" {
			t.Fatalf("lane claim behind a holder-less dispatch = %d %v, want claimed", code, body)
		}
	})
	t.Run("no dispatch, bad input", func(t *testing.T) {
		_, hub := oneFixerTestServer(t)
		for _, tc := range []struct {
			repo   string
			number int
		}{{"", oneFixerPR}, {oneFixerRepo, 0}, {oneFixerRepo, oneFixerPR}} {
			if _, live := hub.liveFixDispatchFor(tc.repo, tc.number, time.Now()); live {
				t.Fatalf("liveFixDispatchFor(%q, %d) reported a dispatch on an empty queue", tc.repo, tc.number)
			}
		}
		var none *ContributeWSHub
		if _, live := none.liveFixDispatchFor(oneFixerRepo, oneFixerPR, time.Now()); live {
			t.Fatal("a nil hub reported a live dispatch")
		}
	})
}

// A review of the head is a different kind of work: a review-lane claim and a
// fix on the same PR coexist, in both directions.
func TestOneFixerReviewClaimAndFixCoexist(t *testing.T) {
	s, hub := oneFixerTestServer(t)
	c := fixConn(hub, oneFixerRelay, fixCaps(capFixPRInterrupt), time.Now())
	claims := s.clankerLaneClaims()
	if _, status, _ := claims.Claim("reviewer", oneFixerRepo, oneFixerPR, string(clankerLaneReviewQueue), "rita#rev-1"); status != "claimed" {
		t.Fatalf("review claim = %q", status)
	}
	if got := claims.liveFixClaims(); len(got) != 0 {
		t.Fatalf("a review-lane claim is listed as a fixer: %+v", got)
	}
	// The review claim does not keep the fix queue off the PR.
	oneFixerEnqueue(t, hub, oneFixerPR)
	if msg := hub.dispatchFixes([]*ContributorConnection{c}, false); msg == nil || msg.Number != oneFixerPR {
		t.Fatalf("a review claim blocked the fix dispatch: %+v", msg)
	}
	// And the live fix does not block a review-lane claim: the review lane is
	// not checked at all (blocked nil, no lock taken, unlock a no-op).
	blocked, viaQueue, unlock := s.lockLaneFixClaim(clankerLaneReviewQueue, "reviewer", oneFixerRepo, oneFixerPR, "rita#rev-2")
	unlock()
	if blocked != nil || viaQueue {
		t.Fatalf("a review-lane claim was refused because of a fix: %+v", blocked)
	}
	if !s.clankerLaneClaims().fixerExclusionMu.TryLock() {
		t.Fatal("the review-lane check left the fixer exclusion lock held")
	}
	s.clankerLaneClaims().fixerExclusionMu.Unlock()
	// A fixing lane on the same PR IS refused, by the fix queue's holder -
	// the review claim on the ledger is not what answers.
	blocked, viaQueue, unlock = s.lockLaneFixClaim(clankerLaneIssues, "scanner", oneFixerRepo, oneFixerPR, oneFixerFarm+"#"+oneFixerWorker)
	unlock()
	unlock() // safe to call twice: the handler defers it and calls it early.
	if blocked == nil || !viaQueue || blocked.Source != fixerHolderSourceFixQueue {
		t.Fatalf("a fixing claim beside a live dispatch = %+v via queue %v, want the fix-queue holder", blocked, viaQueue)
	}
	if !s.clankerLaneClaims().fixerExclusionMu.TryLock() {
		t.Fatal("unlock did not release the fixer exclusion lock")
	}
	s.clankerLaneClaims().fixerExclusionMu.Unlock()
}

// The lane's fixing kinds exclude each other on a pull request across ROLES
// (the claim key is per role, so the store alone lets two roles both hold
// it), a holder's own re-claim is still a renewal, and two roles on one ISSUE
// are left exactly as they were.
func TestOneFixerLaneKindsExcludeEachOtherOnAPullRequest(t *testing.T) {
	s, _ := oneFixerTestServer(t)
	claims := s.clankerLaneClaims()
	ciHolder := "carol#ci-1"
	if _, status, _ := claims.Claim("ci-maintainer", oneFixerRepo, oneFixerPR, string(clankerLaneCIQueue), ciHolder); status != "claimed" {
		t.Fatalf("ci claim = %q", status)
	}
	// Another role's fixing lane on the same PR: held, naming the CI worker,
	// through the HTTP claim endpoint and in the ordinary held words.
	code, body := oneFixerLaneClaim(t, s, oneFixerWorker, oneFixerPR)
	if code != http.StatusConflict || body["status"] != "held" || body["held_by"] != ciHolder {
		t.Fatalf("cross-role fixing claim = %d %v, want 409 held by %q", code, body, ciHolder)
	}
	if reason, _ := body["reason"].(string); !strings.Contains(reason, "already claimed by "+ciHolder) {
		t.Fatalf("reason = %q, want the lane's own held sentence", reason)
	}
	// The short repository spelling names the same PR.
	blocked, viaQueue, unlock := s.lockLaneFixClaim(clankerLaneIssues, "scanner", "hive", oneFixerPR, oneFixerFarm+"#"+oneFixerWorker)
	unlock()
	if blocked == nil || viaQueue || blocked.Holder != ciHolder {
		t.Fatalf("short-name cross-role check = %+v via queue %v, want held by %q", blocked, viaQueue, ciHolder)
	}
	// The CI worker re-claiming its own item is its renewal, never refused.
	blocked, _, unlock = s.lockLaneFixClaim(clankerLaneCIQueue, "ci-maintainer", oneFixerRepo, oneFixerPR, ciHolder)
	unlock()
	if blocked != nil {
		t.Fatalf("the holder's own re-claim was refused: %+v", blocked)
	}
	// A different PR is nobody's.
	blocked, _, unlock = s.lockLaneFixClaim(clankerLaneIssues, "scanner", oneFixerRepo, oneFixerOther, oneFixerFarm+"#"+oneFixerWorker)
	unlock()
	if blocked != nil {
		t.Fatalf("an unheld PR was refused: %+v", blocked)
	}
	// The same number in another repository is not this PR.
	blocked, _, unlock = s.lockLaneFixClaim(clankerLaneIssues, "scanner", "otherorg/elsewhere", oneFixerPR, oneFixerFarm+"#"+oneFixerWorker)
	unlock()
	if blocked != nil {
		t.Fatalf("another repository's item was refused: %+v", blocked)
	}

	// Two roles on one actionable ISSUE: unchanged, the second role's claim
	// is not refused by this rule.
	const issueNumber = 4242
	s.statusMu.Lock()
	s.status.Repos[0].ActionableIssues = []any{map[string]any{"number": float64(issueNumber), "title": "ordinary bug"}}
	s.statusMu.Unlock()
	if !s.laneItemIsActionableIssue(oneFixerRepo, issueNumber) || !s.laneItemIsActionableIssue("hive", issueNumber) {
		t.Fatal("the actionable issue was not recognised as an issue")
	}
	if s.laneItemIsActionableIssue(oneFixerRepo, oneFixerPR) || s.laneItemIsActionableIssue("otherorg/elsewhere", issueNumber) {
		t.Fatal("a pull request, or another repository's number, was read as this repository's issue")
	}
	if _, status, _ := claims.Claim("strategist", oneFixerRepo, issueNumber, string(clankerLaneIssues), "sam#s-1"); status != "claimed" {
		t.Fatalf("issue claim = %q", status)
	}
	blocked, _, unlock = s.lockLaneFixClaim(clankerLaneIssues, "scanner", oneFixerRepo, issueNumber, oneFixerFarm+"#"+oneFixerWorker)
	unlock()
	if blocked != nil {
		t.Fatalf("two roles on one issue were made exclusive: %+v", blocked)
	}

	var none *Server
	blocked, viaQueue, unlock = none.lockLaneFixClaim(clankerLaneIssues, "scanner", oneFixerRepo, oneFixerPR, "x")
	unlock()
	if blocked != nil || viaQueue || none.laneItemIsActionableIssue(oneFixerRepo, issueNumber) {
		t.Fatal("a nil server refused a claim or found an issue")
	}
}

// laneFixClaimOn names the most recently active holder when a PR carries more
// than one fixing claim (records taken before this rule), and matches the
// repository in either spelling.
func TestOneFixerLaneFixClaimOnPicksMostRecentHolder(t *testing.T) {
	base := time.Date(2026, 12, 22, 5, 0, 0, 0, time.UTC)
	claims := []clankerLaneClaim{
		{Role: "scanner", Repo: "hivecommons/hive", Number: 7, Holder: "old", ClaimedAt: base},
		{Role: "ci-maintainer", Repo: "hivecommons/hive", Number: 7, Holder: "fresh", ClaimedAt: base, RenewedAt: base.Add(time.Minute)},
		{Role: "scanner", Repo: "hivecommons/hive", Number: 8, Holder: "other", ClaimedAt: base.Add(time.Hour)},
	}
	for _, repo := range []string{"hivecommons/hive", "hive", "HiveCommons/Hive/"} {
		got, ok := laneFixClaimOn(claims, repo, 7)
		if !ok || got.Holder != "fresh" {
			t.Fatalf("laneFixClaimOn(%q, 7) = %+v %v, want the most recently active holder", repo, got, ok)
		}
	}
	if _, ok := laneFixClaimOn(claims, "hivecommons/hive", 9); ok {
		t.Fatal("an unclaimed number matched")
	}
	if _, ok := laneFixClaimOn(claims, "", 7); ok {
		t.Fatal("an empty repository matched")
	}
	if sameLaneRepo("hivecommons/hive", "otherorg/hive") {
		t.Fatal("two different owners of one repository name were read as the same repository")
	}
	var none *clankerLaneClaimStore
	if got := none.liveFixClaims(); got != nil {
		t.Fatalf("a nil store listed fixers: %+v", got)
	}
}

// A bare hub (no server) has no lane to collide with: nothing is filtered and
// booking is never refused. A hub with a server leaves a takeable set alone
// when the lane holds nothing.
func TestOneFixerHubWithoutLaneFiltersNothing(t *testing.T) {
	bare := &ContributeWSHub{}
	queued := []fixqueue.Item{{Repo: oneFixerRepo, Number: oneFixerPR}}
	takeable := map[string]fixTake{queued[0].Key(): fixTakeOwn}
	if got := bare.withoutHeldFixes(fixerAsker{}, takeable, queued); len(got) != 1 {
		t.Fatalf("a hub with no lane filtered the takeable set: %+v", got)
	}
	unlock, free := bare.lockFixersForDispatch(queued, fixerAsker{})
	unlock()
	if !free {
		t.Fatal("a hub with no lane refused a booking")
	}
	if got := bare.liveLaneFixClaims(); got != nil {
		t.Fatalf("a hub with no server read lane claims: %+v", got)
	}

	s, hub := oneFixerTestServer(t)
	if got := hub.withoutHeldFixes(fixerAsker{}, nil, queued); got != nil {
		t.Fatalf("an empty takeable set grew: %+v", got)
	}
	if got := hub.withoutHeldFixes(fixerAsker{}, takeable, queued); len(got) != 1 {
		t.Fatalf("an unclaimed PR was filtered: %+v", got)
	}
	// With a live lane claim the same call drops exactly that PR, and leaves a
	// PR that was never takeable out of the picture.
	if _, status, _ := s.clankerLaneClaims().Claim("scanner", oneFixerRepo, oneFixerPR, string(clankerLaneIssues), "farm#w1"); status != "claimed" {
		t.Fatalf("lane claim = %q", status)
	}
	both := []fixqueue.Item{queued[0], {Repo: oneFixerRepo, Number: oneFixerOther}, {Repo: oneFixerRepo, Number: 1}}
	takeable[both[1].Key()] = fixTakeOwn
	got := hub.withoutHeldFixes(fixerAsker{}, takeable, both)
	if _, still := got[both[0].Key()]; still || got[both[1].Key()] != fixTakeOwn || len(got) != 1 {
		t.Fatalf("filtered takeable = %+v, want only #%d", got, oneFixerOther)
	}
	// The booking itself re-reads the lane under the exclusion lock and
	// refuses a claimed PR even when the preview let it through.
	unlock, free = hub.lockFixersForDispatch(queued, fixerAsker{})
	if free {
		t.Fatal("a booking of a lane-held PR was allowed")
	}
	if s.clankerLaneClaims().fixerExclusionMu.TryLock() {
		t.Fatal("the booking check did not hold the fixer exclusion lock")
	}
	unlock()
	c := fixConn(hub, oneFixerRelay, fixCaps(capFixPRInterrupt), time.Now())
	oneFixerEnqueue(t, hub, oneFixerPR)
	if d := hub.bookFixDispatch(hub.fixQueue(), hub.fixCapacity(c), true, hub.fixQueue().Queued(""), nil, fixerAsker{}); d != nil {
		t.Fatalf("bookFixDispatch booked a lane-held PR: %+v", d)
	}
	if got := oneFixerDispatchesFor(hub, oneFixerPR); got != 0 {
		t.Fatalf("lane-held PR has %d dispatches after a refused booking", got)
	}
}

// markFixers leaves a row the ledger names a live holder for, and
// replaces a lapsed record with the relay that is actually on the PR.
func TestOneFixerListingNamesFixQueueHolder(t *testing.T) {
	s, hub := oneFixerTestServer(t)
	c := fixConn(hub, oneFixerRelay, fixCaps(capFixPRInterrupt), time.Now())
	oneFixerEnqueue(t, hub, oneFixerPR)
	if msg := hub.dispatchFixes([]*ContributorConnection{c}, false); msg == nil {
		t.Fatal("relay dispatch refused")
	}
	relay := oneFixerRelay + "#" + c.connID
	future := time.Now().Add(time.Hour)
	rows := []clankerRoleWorkItem{
		{Repo: oneFixerRepo, Number: oneFixerPR},
		{Repo: oneFixerRepo, Number: oneFixerPR, ClaimedBy: "ledger#live", ClaimExpiresAt: future},
		{Repo: oneFixerRepo, Number: oneFixerPR, ClaimedBy: "ledger#lapsed", ClaimExpiresAt: time.Now().Add(-time.Hour)},
		{Repo: oneFixerRepo, Number: oneFixerOther},
	}
	s.markFixers(rows)
	if rows[0].ClaimedBy != relay || !rows[0].ClaimExpiresAt.After(time.Now()) {
		t.Fatalf("unheld row = %q until %v, want the relay %q", rows[0].ClaimedBy, rows[0].ClaimExpiresAt, relay)
	}
	if rows[1].ClaimedBy != "ledger#live" || !rows[1].ClaimExpiresAt.Equal(future) {
		t.Fatalf("a live ledger holder was overwritten: %+v", rows[1])
	}
	if rows[2].ClaimedBy != relay {
		t.Fatalf("a lapsed ledger record still names %q, want the relay %q", rows[2].ClaimedBy, relay)
	}
	if rows[3].ClaimedBy != "" {
		t.Fatalf("a PR nobody fixes names %q", rows[3].ClaimedBy)
	}
	// No hub, or no rows: nothing to do and nothing to crash on.
	s.contributeHub = nil
	lone := []clankerRoleWorkItem{{Repo: oneFixerRepo, Number: oneFixerPR}}
	s.markFixers(lone)
	if lone[0].ClaimedBy != "" {
		t.Fatalf("a server with no hub named a fix-queue holder: %q", lone[0].ClaimedBy)
	}
	var none *Server
	none.markFixers(lone)
}

// fixDispatchHolderClaim: the lease names the relay and the expiry when there
// is one; an unleased dispatch falls back to the connection that records the
// task and the end of the acceptance window.
func TestOneFixerDispatchHolderClaimShape(t *testing.T) {
	_, hub := oneFixerTestServer(t)
	at := time.Date(2026, 12, 22, 5, 22, 0, 0, time.UTC)
	leaseEnd := at.Add(10 * time.Minute)
	leased := hub.fixDispatchHolderClaim(fixqueue.Dispatch{
		ID: "fix-x-1", Holder: " relaybot ", At: at,
		Lease: &fixqueue.Lease{Owner: "relaybot", RelayID: "conn-14", ExpiresAt: leaseEnd},
	}, "HiveCommons/Hive", oneFixerPR)
	if leased.Holder != "relaybot#conn-14" || !leased.ExpiresAt.Equal(leaseEnd) || leased.Repo != oneFixerRepo ||
		leased.Number != oneFixerPR || leased.Source != fixerHolderSourceFixQueue || !leased.ClaimedAt.Equal(at) {
		t.Fatalf("leased holder record = %+v", leased)
	}
	unleased := hub.fixDispatchHolderClaim(fixqueue.Dispatch{ID: "fix-x-2", Holder: "relaybot", At: at}, oneFixerRepo, oneFixerPR)
	if unleased.Holder != "relaybot" || !unleased.ExpiresAt.Equal(at.Add(hub.reworkAcceptWindow())) {
		t.Fatalf("unleased holder record = %+v, want the bare login until the acceptance window ends", unleased)
	}
	// A lease with no relay binding and no expiry keeps the fallbacks.
	bare := hub.fixDispatchHolderClaim(fixqueue.Dispatch{ID: "fix-x-3", Holder: "relaybot", At: at, Lease: &fixqueue.Lease{Owner: "relaybot"}}, oneFixerRepo, oneFixerPR)
	if bare.Holder != "relaybot" || !bare.ExpiresAt.Equal(at.Add(hub.reworkAcceptWindow())) {
		t.Fatalf("unbound lease holder record = %+v", bare)
	}
}

// Two relay connections and one farm worker race for ONE pull request: however
// the three interleave, exactly one of them ends up holding it.
func TestOneFixerRaceTwoRelaysAndOneFarmWorkerEndWithOneHolder(t *testing.T) {
	const rounds = 8
	for round := 0; round < rounds; round++ {
		t.Run(fmt.Sprintf("round-%d", round), func(t *testing.T) {
			s, hub := oneFixerTestServer(t)
			now := time.Now()
			relays := []*ContributorConnection{
				fixConn(hub, oneFixerRelay, fixCaps(capFixPRInterrupt), now),
				fixConn(hub, oneFixerRelay, fixCaps(capFixPRInterrupt), now.Add(time.Second)),
			}
			oneFixerEnqueue(t, hub, oneFixerPR)

			start := make(chan struct{})
			var wg sync.WaitGroup
			dispatched := make([]*WSMessage, len(relays))
			for i, c := range relays {
				wg.Add(1)
				go func(i int, c *ContributorConnection) {
					defer wg.Done()
					<-start
					dispatched[i] = hub.dispatchFixes([]*ContributorConnection{c}, false)
				}(i, c)
			}
			var claimRec *httptest.ResponseRecorder
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				claimRec = roleWorkPost(t, s, "/api/contribute/role-work/claim", oneFixerFarm,
					map[string]any{"role": "scanner", "repo": oneFixerRepo, "number": oneFixerPR, "instance": oneFixerWorker})
			}()
			close(start)
			wg.Wait()

			var claim map[string]any
			if err := json.Unmarshal(claimRec.Body.Bytes(), &claim); err != nil {
				t.Fatalf("decode claim answer: %v (body %s)", err, claimRec.Body.String())
			}
			holders := oneFixerDispatchesFor(hub, oneFixerPR)
			relayWins := 0
			for _, msg := range dispatched {
				if msg != nil && msg.Number == oneFixerPR {
					relayWins++
				}
			}
			if relayWins != holders {
				t.Fatalf("relays were sent the PR %d times but the queue books %d dispatches", relayWins, holders)
			}
			_, laneHeld := s.clankerLaneClaims().liveClaim("scanner", oneFixerRepo, oneFixerPR)
			if laneHeld {
				holders++
			}
			if holders != 1 {
				t.Fatalf("holders = %d (relay dispatches %d, lane claim %v, claim answer %v), want exactly 1", holders, relayWins, laneHeld, claim)
			}
			// The farm worker's answer agrees with the books.
			switch claim["status"] {
			case "claimed":
				if !laneHeld || relayWins != 0 {
					t.Fatalf("farm worker was told claimed with %d relay dispatches", relayWins)
				}
			case "held":
				if laneHeld || relayWins != 1 {
					t.Fatalf("farm worker was told held with %d relay dispatches and lane claim %v", relayWins, laneHeld)
				}
				if held, _ := claim["held_by"].(string); !strings.HasPrefix(held, oneFixerRelay) {
					t.Fatalf("held_by = %q, want the relay", held)
				}
			default:
				t.Fatalf("unexpected claim answer %v", claim)
			}
		})
	}
}
