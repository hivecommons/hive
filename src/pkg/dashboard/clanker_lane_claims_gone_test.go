package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A lane claim is a lease on OPEN work (hivecommons/hive#25952). Measured on
// a live hive: a reviewer instance kept a `review` claim on a pull request
// that was no longer open, counted against its login's fleet cap, while open
// PRs had no reviewer - renew extended the claim without looking at the item,
// and nothing but the TTL ever ended it. These tests pin the release: renew
// refuses by name, the lane sweep releases without any renew, the cap count
// drops, the release is in the durable ledger - and an empty, restored, stale
// or older-than-the-claim enumeration releases nothing.

const (
	goneTestRepo     = "myorg/repo1"
	goneTestRenewURL = "/api/contribute/role-work/renew"
	goneTestClaimURL = "/api/contribute/role-work/claim"
	goneTestLaneURL  = "/api/contribute/role-work?role=reviewer"
	// goneTestUnreviewedPR and goneTestPartialPR are the two claimable heads
	// reviewerLaneJudgedTestServer serves; goneTestSettledPR is a judged one.
	goneTestUnreviewedPR = 3
	goneTestPartialPR    = 2
	goneTestSettledPR    = 1
)

// goneTestPRs is the judged-lane fixture's open pull requests minus the
// numbers in closed: the enumeration after those PRs closed or merged.
func goneTestPRs(closed ...int) []ghpkg.PullRequest {
	gone := map[int]bool{}
	for _, n := range closed {
		gone[n] = true
	}
	opened := time.Now().Add(-3 * time.Hour)
	out := []ghpkg.PullRequest{}
	for n, head := range map[int]string{1: "h1", 2: "h2", 3: "h3", 4: "h4"} {
		if gone[n] {
			continue
		}
		out = append(out, ghpkg.PullRequest{Repo: "repo1", Number: n, Title: "head", Author: "alice", HeadSHA: head, CIStatus: "success", CreatedAt: opened})
	}
	return out
}

// goneTestEnumerate publishes a new enumeration, generated after every claim
// the test has taken so far, that lists only prs.
func goneTestEnumerate(s *Server, prs []ghpkg.PullRequest) {
	s.deps.Scheduler = metricsSchedulerStub{actionable: &ghpkg.ActionableResult{
		GeneratedAt: time.Now().Add(time.Minute),
		PRs:         ghpkg.PRResult{Items: prs},
	}}
}

func goneTestStatus(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return body
}

func goneTestClaim(t *testing.T, s *Server, number int, instance string) *httptest.ResponseRecorder {
	t.Helper()
	return roleWorkPost(t, s, goneTestClaimURL, "alice",
		map[string]any{"role": "reviewer", "repo": goneTestRepo, "number": number, "instance": instance})
}

func goneTestMustClaim(t *testing.T, s *Server, number int, instance string) {
	t.Helper()
	rec := goneTestClaim(t, s, number, instance)
	if rec.Code != http.StatusOK || goneTestStatus(t, rec)["status"] != "claimed" {
		t.Fatalf("claim #%d by %s = %d %s, want claimed", number, instance, rec.Code, rec.Body.String())
	}
}

func goneTestRenew(t *testing.T, s *Server, number int, instance string) *httptest.ResponseRecorder {
	t.Helper()
	return roleWorkPost(t, s, goneTestRenewURL, "alice",
		map[string]any{"role": "reviewer", "repo": goneTestRepo, "number": number, "instance": instance})
}

// goneTestReleasedAsGone reports whether the release audit of st records
// holder's claim on number as released because the item is gone.
func goneTestReleasedAsGone(st *clankerLaneClaimStore, number int, holder string) bool {
	for _, rec := range st.Releases() {
		if rec.Number == number && rec.Holder == holder && rec.Reason == clankerLaneReleaseItemGone && rec.Role == "reviewer" && rec.Repo == goneTestRepo {
			return true
		}
	}
	return false
}

// goneTestReloadedStore is the store a restarted hive builds: a fresh one on
// the same durable ledger file.
func goneTestReloadedStore(t *testing.T) *clankerLaneClaimStore {
	t.Helper()
	path := clankerLaneClaimsLedgerPath()
	if path == "" {
		t.Fatal("the test server has no durable claim ledger")
	}
	st := newClankerLaneClaimStore()
	st.setLedgerPath(path)
	return st
}

// TestRenewRefusedAndClaimReleasedWhenPRCloses pins the issue's chain end to
// end: claim, the PR closes, renew is refused with item_gone, the claim is
// gone, the login's fleet cap has room again, and the release (with its
// reason) survives a store reload from the ledger.
func TestRenewRefusedAndClaimReleasedWhenPRCloses(t *testing.T) {
	s := reviewerLaneJudgedTestServer(t)
	// One runner for the whole login, so the cap is observable.
	s.deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "reviewer", MaxRunners: 1}}
	claims := s.clankerLaneClaims()

	goneTestMustClaim(t, s, goneTestUnreviewedPR, "w1")
	if rec := goneTestClaim(t, s, goneTestPartialPR, "w2"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("second worker's claim with the fleet at its cap = %d %s, want 429 at_cap", rec.Code, rec.Body.String())
	}
	// While the PR is open the heartbeat renews.
	if rec := goneTestRenew(t, s, goneTestUnreviewedPR, "w1"); goneTestStatus(t, rec)["status"] != "renewed" {
		t.Fatalf("renew of an open PR = %d %s, want renewed", rec.Code, rec.Body.String())
	}
	if n := claims.CountByHolder("reviewer", "alice#w1"); n != 1 {
		t.Fatalf("holder count before the close = %d, want 1", n)
	}

	// The PR closes: the next enumeration no longer lists it.
	goneTestEnumerate(s, goneTestPRs(goneTestUnreviewedPR))

	rec := goneTestRenew(t, s, goneTestUnreviewedPR, "w1")
	body := goneTestStatus(t, rec)
	if rec.Code != http.StatusConflict || body["status"] != clankerLaneStatusItemGone || body["ok"] != false {
		t.Fatalf("renew of a closed PR = %d %s, want 409 %s ok=false", rec.Code, rec.Body.String(), clankerLaneStatusItemGone)
	}
	if reason, _ := body["reason"].(string); reason == "" {
		t.Errorf("the item_gone refusal carries no reason: %s", rec.Body.String())
	}
	if _, has := body["claim"]; has {
		t.Errorf("the item_gone refusal still carries a claim: %s", rec.Body.String())
	}
	if _, ok := claims.claimRecord("reviewer", goneTestRepo, goneTestUnreviewedPR); ok {
		t.Fatal("the claim on the closed PR is still in the store")
	}
	if n := claims.CountByHolder("reviewer", "alice#w1"); n != 0 {
		t.Fatalf("holder count after the release = %d, want 0", n)
	}
	if !goneTestReleasedAsGone(claims, goneTestUnreviewedPR, "alice#w1") {
		t.Fatalf("release audit has no %s record: %+v", clankerLaneReleaseItemGone, claims.Releases())
	}
	// The released claim no longer counts toward the login's cap: the worker
	// that was refused at_cap can take open work now.
	goneTestMustClaim(t, s, goneTestPartialPR, "w2")
	// The heartbeat after the refusal is the plain not_held a worker's
	// renewer already stops on.
	if rec := goneTestRenew(t, s, goneTestUnreviewedPR, "w1"); goneTestStatus(t, rec)["status"] != "not_held" {
		t.Fatalf("renew after the release = %d %s, want not_held", rec.Code, rec.Body.String())
	}

	// A hive restart reads the same answer back from the ledger.
	reloaded := goneTestReloadedStore(t)
	if _, ok := reloaded.claimRecord("reviewer", goneTestRepo, goneTestUnreviewedPR); ok {
		t.Fatal("the released claim came back after a ledger reload")
	}
	if !goneTestReleasedAsGone(reloaded, goneTestUnreviewedPR, "alice#w1") {
		t.Fatalf("the %s release did not survive a ledger reload: %+v", clankerLaneReleaseItemGone, reloaded.Releases())
	}
	if rec, ok := reloaded.claimRecord("reviewer", goneTestRepo, goneTestPartialPR); !ok || rec.Holder != "alice#w2" {
		t.Fatalf("the live claim on the open PR was lost in the ledger: %+v ok=%v", rec, ok)
	}
}

// TestLaneSweepReleasesClosedItemWithoutRenew pins the sweep: a holder that
// never renews still loses its claim on a closed PR at the next lane read,
// with the same audit reason, while a claim on an open PR is untouched.
func TestLaneSweepReleasesClosedItemWithoutRenew(t *testing.T) {
	s := reviewerLaneJudgedTestServer(t)
	claims := s.clankerLaneClaims()
	goneTestMustClaim(t, s, goneTestUnreviewedPR, "w1")
	goneTestMustClaim(t, s, goneTestPartialPR, "w2")

	// A lane read while both PRs are open releases nothing.
	if rec := roleWorkGet(t, s, goneTestLaneURL, "alice"); rec.Code != http.StatusOK {
		t.Fatalf("lane read = %d %s", rec.Code, rec.Body.String())
	}
	if n := len(claims.heldClaims()); n != 2 {
		t.Fatalf("live claims after a lane read with both PRs open = %d, want 2", n)
	}

	goneTestEnumerate(s, goneTestPRs(goneTestUnreviewedPR))
	if rec := roleWorkGet(t, s, goneTestLaneURL, "alice"); rec.Code != http.StatusOK {
		t.Fatalf("lane read = %d %s", rec.Code, rec.Body.String())
	}
	if _, ok := claims.claimRecord("reviewer", goneTestRepo, goneTestUnreviewedPR); ok {
		t.Fatal("the sweep left the claim on the closed PR")
	}
	if !goneTestReleasedAsGone(claims, goneTestUnreviewedPR, "alice#w1") {
		t.Fatalf("sweep recorded no %s release: %+v", clankerLaneReleaseItemGone, claims.Releases())
	}
	if rec, ok := claims.claimRecord("reviewer", goneTestRepo, goneTestPartialPR); !ok || rec.Holder != "alice#w2" {
		t.Fatalf("the sweep touched the claim on the open PR: %+v ok=%v", rec, ok)
	}
	if n := claims.CountByHolder("reviewer", "alice#w1"); n != 0 {
		t.Fatalf("holder count after the sweep = %d, want 0", n)
	}
	// A second sweep has nothing left to release and records nothing twice.
	if n := s.sweepGoneLaneClaims(context.Background()); n != 0 {
		t.Fatalf("second sweep released %d claim(s), want 0", n)
	}
	reloaded := goneTestReloadedStore(t)
	if _, ok := reloaded.claimRecord("reviewer", goneTestRepo, goneTestUnreviewedPR); ok {
		t.Fatal("the swept claim came back after a ledger reload")
	}
	if !goneTestReleasedAsGone(reloaded, goneTestUnreviewedPR, "alice#w1") {
		t.Fatalf("the sweep's release did not survive a ledger reload: %+v", reloaded.Releases())
	}
}

// TestGoneReleaseNeedsAuthoritativeEnumeration pins the negative half: every
// snapshot that cannot prove the PR closed - none, empty, restored after a
// restart, a last-good copy for the repo, a stale share with no named repo,
// or one older than the claim - keeps the claim on renew AND on the sweep.
func TestGoneReleaseNeedsAuthoritativeEnumeration(t *testing.T) {
	others := goneTestPRs(goneTestUnreviewedPR)
	later := func() time.Time { return time.Now().Add(time.Minute) }
	cases := []struct {
		name     string
		snapshot func() *ghpkg.ActionableResult
	}{
		{"no snapshot", func() *ghpkg.ActionableResult { return nil }},
		{"zero snapshot", func() *ghpkg.ActionableResult { return &ghpkg.ActionableResult{} }},
		{"empty enumeration", func() *ghpkg.ActionableResult {
			return &ghpkg.ActionableResult{GeneratedAt: later()}
		}},
		{"no generation time", func() *ghpkg.ActionableResult {
			return &ghpkg.ActionableResult{PRs: ghpkg.PRResult{Items: others}}
		}},
		{"restored after a restart", func() *ghpkg.ActionableResult {
			return &ghpkg.ActionableResult{GeneratedAt: later(), RestoredAt: time.Now(), PRs: ghpkg.PRResult{Items: others}}
		}},
		{"repo served from last-good", func() *ghpkg.ActionableResult {
			return &ghpkg.ActionableResult{GeneratedAt: later(), StaleRepos: []string{"repo1"}, StaleSince: time.Now(), PRs: ghpkg.PRResult{Items: others}}
		}},
		{"stale share with no named repo", func() *ghpkg.ActionableResult {
			return &ghpkg.ActionableResult{GeneratedAt: later(), StaleSince: time.Now(), PRs: ghpkg.PRResult{Items: others}}
		}},
		{"enumeration older than the claim", func() *ghpkg.ActionableResult {
			return &ghpkg.ActionableResult{GeneratedAt: time.Now().Add(-time.Minute), PRs: ghpkg.PRResult{Items: others}}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := reviewerLaneJudgedTestServer(t)
			claims := s.clankerLaneClaims()
			goneTestMustClaim(t, s, goneTestUnreviewedPR, "w1")
			s.deps.Scheduler = metricsSchedulerStub{actionable: tc.snapshot()}

			if n := s.sweepGoneLaneClaims(context.Background()); n != 0 {
				t.Fatalf("sweep released %d claim(s) on a snapshot that proves nothing", n)
			}
			if rec := goneTestRenew(t, s, goneTestUnreviewedPR, "w1"); goneTestStatus(t, rec)["status"] != "renewed" {
				t.Fatalf("renew = %d %s, want renewed", rec.Code, rec.Body.String())
			}
			if rec, ok := claims.claimRecord("reviewer", goneTestRepo, goneTestUnreviewedPR); !ok || rec.Holder != "alice#w1" {
				t.Fatalf("claim lost: %+v ok=%v", rec, ok)
			}
			if got := claims.Releases(); len(got) != 0 {
				t.Fatalf("a release was recorded: %+v", got)
			}
		})
	}
}

// TestGoneReleaseKeepsItemStillEnumerated pins that "not offered right now" is
// not "gone". A judged head is no longer claimable on the reviewer lane, but
// the PR is open and its holder may be mid-turn: the claim keeps renewing.
// Likewise a PR that only moved to the held, draft-first or stale-draft list,
// or a held item, is still open.
func TestGoneReleaseKeepsItemStillEnumerated(t *testing.T) {
	s := reviewerLaneJudgedTestServer(t)
	claims := s.clankerLaneClaims()
	// The settled head cannot be claimed through the endpoint; take the
	// record directly, as a claim taken before the verdict settled.
	if _, status, _ := claims.Claim("reviewer", goneTestRepo, goneTestSettledPR, string(clankerLaneReviewQueue), "alice#w1"); status != "claimed" {
		t.Fatalf("store claim = %q", status)
	}
	if _, _, inLane, known, _ := s.claimInLane(context.Background(), "alice", "reviewer", goneTestRepo, goneTestSettledPR); inLane || !known {
		t.Fatal("fixture: the settled head should not be claimable")
	}
	goneTestEnumerate(s, goneTestPRs())
	if n := s.sweepGoneLaneClaims(context.Background()); n != 0 {
		t.Fatalf("sweep released %d claim(s) on an open, judged PR", n)
	}
	if rec := goneTestRenew(t, s, goneTestSettledPR, "w1"); goneTestStatus(t, rec)["status"] != "renewed" {
		t.Fatalf("renew of an open, judged PR = %d %s, want renewed", rec.Code, rec.Body.String())
	}

	claim := clankerLaneClaim{Role: "reviewer", Repo: goneTestRepo, Number: goneTestUnreviewedPR, Holder: "alice#w1", ClaimedAt: time.Now().Add(-time.Hour)}
	moved := []ghpkg.PullRequest{{Repo: "repo1", Number: goneTestUnreviewedPR}}
	other := []ghpkg.PullRequest{{Repo: "repo1", Number: goneTestPartialPR}}
	lists := map[string]*ghpkg.ActionableResult{
		"held":        {PRs: ghpkg.PRResult{Items: other, Held: moved}},
		"stale draft": {PRs: ghpkg.PRResult{Items: other, StaleDrafts: moved}},
		"draft first": {PRs: ghpkg.PRResult{Items: other, DraftFirst: moved}},
		"hold item":   {PRs: ghpkg.PRResult{Items: other}, Hold: ghpkg.HoldResult{Items: []ghpkg.HoldItem{{Repo: "repo1", Number: goneTestUnreviewedPR}}}},
		"issue":       {PRs: ghpkg.PRResult{Items: other}, Issues: ghpkg.IssueResult{Items: []ghpkg.Issue{{Repo: "myorg/repo1", Number: goneTestUnreviewedPR}}}},
	}
	for name, actionable := range lists {
		actionable.GeneratedAt = time.Now()
		if clankerLaneOpenItemsFrom(actionable).positivelyLacks(claim) {
			t.Errorf("an item on the %s list read as gone", name)
		}
	}
	// The same number in ANOTHER repository is not this item.
	elsewhere := &ghpkg.ActionableResult{GeneratedAt: time.Now(), PRs: ghpkg.PRResult{Items: []ghpkg.PullRequest{{Repo: "repo2", Number: goneTestUnreviewedPR}}}}
	if !clankerLaneOpenItemsFrom(elsewhere).positivelyLacks(claim) {
		t.Error("an item open only in another repository did not read as gone")
	}
	// A last-good copy for another repository does not shield this one.
	elsewhere.StaleRepos, elsewhere.StaleSince = []string{"repo2"}, time.Now()
	if !clankerLaneOpenItemsFrom(elsewhere).positivelyLacks(claim) {
		t.Error("another repository's stale share kept this repository's closed item")
	}
}

// TestGoneReleaseKeepsItemTheLaneStillServes pins the second half of the
// decision: an item the enumeration lists do not carry but the role's lane
// still serves (the issue lane reads the status snapshot) is in the lane, so
// its claim is kept. Once the lane drops it too, the claim is released.
func TestGoneReleaseKeepsItemTheLaneStillServes(t *testing.T) {
	issue := map[string]any{"number": float64(1), "title": "ordinary bug", "author": "bob", "url": "https://x/1",
		"labels": []any{"stage/010-actionable"}}
	s := roleWorkTestServer(t, issue)
	claims := s.clankerLaneClaims()
	rec := roleWorkPost(t, s, goneTestClaimURL, "alice", map[string]any{"role": "scanner", "repo": goneTestRepo, "number": 1})
	if rec.Code != http.StatusOK {
		t.Fatalf("claim = %d %s", rec.Code, rec.Body.String())
	}
	// A fresh enumeration that does not list issue #1 at all.
	goneTestEnumerate(s, []ghpkg.PullRequest{{Repo: "repo1", Number: 99, HeadSHA: "h99"}})

	if n := s.sweepGoneLaneClaims(context.Background()); n != 0 {
		t.Fatalf("sweep released %d claim(s) on an issue its lane still serves", n)
	}
	renew := func() string {
		rec := roleWorkPost(t, s, goneTestRenewURL, "alice", map[string]any{"role": "scanner", "repo": goneTestRepo, "number": 1})
		status, _ := goneTestStatus(t, rec)["status"].(string)
		return status
	}
	if status := renew(); status != "renewed" {
		t.Fatalf("renew of an issue the lane still serves = %q, want renewed", status)
	}

	// The issue closes: the status snapshot drops it as well.
	setStatusIssues(s)
	if status := renew(); status != clankerLaneStatusItemGone {
		t.Fatalf("renew of a closed issue = %q, want %s", status, clankerLaneStatusItemGone)
	}
	if _, ok := claims.claimRecord("scanner", goneTestRepo, 1); ok {
		t.Fatal("the claim on the closed issue is still in the store")
	}
}

// TestGoneReleaseKeepsClaimWhenLaneUnreadable pins the second half's failure
// mode: a lane that cannot be READ is not a lane that dropped the item. The
// issue lane reads the status snapshot and the rework tracker; neither a
// missing snapshot nor a tracker build that never answered may release a live
// holder's claim, or a closed item's claim would be re-offered while its
// holder still works it - the duplicate work this file exists to end.
func TestGoneReleaseKeepsClaimWhenLaneUnreadable(t *testing.T) {
	issue := map[string]any{"number": float64(1), "title": "ordinary bug", "author": "bob", "url": "https://x/1",
		"labels": []any{"stage/010-actionable"}}
	s := roleWorkTestServer(t, issue)
	claims := s.clankerLaneClaims()
	rec := roleWorkPost(t, s, goneTestClaimURL, "alice", map[string]any{"role": "scanner", "repo": goneTestRepo, "number": 1})
	if rec.Code != http.StatusOK {
		t.Fatalf("claim = %d %s", rec.Code, rec.Body.String())
	}
	// A fresh enumeration that does not list issue #1, so only the lane read
	// stands between the claim and a gone release.
	goneTestEnumerate(s, []ghpkg.PullRequest{{Repo: "repo1", Number: 99, HeadSHA: "h99"}})

	// No status snapshot: the issue lane cannot be read at all.
	s.statusMu.Lock()
	s.status = nil
	s.statusMu.Unlock()
	if n := s.sweepGoneLaneClaims(context.Background()); n != 0 {
		t.Fatalf("sweep released %d claim(s) with no status snapshot to read the lane from", n)
	}
	renew := func() string {
		rec := roleWorkPost(t, s, goneTestRenewURL, "alice", map[string]any{"role": "scanner", "repo": goneTestRepo, "number": 1})
		status, _ := goneTestStatus(t, rec)["status"].(string)
		return status
	}
	if status := renew(); status != "renewed" {
		t.Fatalf("renew with no status snapshot = %q, want renewed", status)
	}
	if _, ok := claims.claimRecord("scanner", goneTestRepo, 1); !ok {
		t.Fatal("the claim was released on a lane that could not be read")
	}
	if got := claims.Releases(); len(got) != 0 {
		t.Fatalf("a release was recorded on an unreadable lane: %+v", got)
	}

	// The rework tracker half: a build that never answered (here: a caller
	// whose context ended while an in-flight build was still running) reads
	// as unknown, not as an empty lane. The item is not in the status
	// snapshot, so the claim would have to be answered by the tracker.
	s2 := roleWorkTestServer(t)
	s2.stageTrackerCacheMu.Lock()
	s2.stageTrackerBuild = &stageTrackerBuild{done: make(chan struct{})}
	s2.stageTrackerCacheMu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, inLane, known, _ := s2.claimInLane(ctx, "alice", "scanner", goneTestRepo, 4242); known || inLane {
		t.Fatalf("a cancelled tracker read = in lane %v known %v, want false/false", inLane, known)
	}
	// The same read with a live context is a positive answer: the tracker was
	// built and read (it simply does not carry the item), so the lane is
	// known and does not offer it.
	s2.stageTrackerCacheMu.Lock()
	s2.stageTrackerBuild = nil
	s2.stageTrackerCacheMu.Unlock()
	s2.stageTrackerBuildFn = func(_ *StatusPayload, _ *stagelabels.Store, at time.Time) StageTrackerResponse {
		return StageTrackerResponse{GeneratedAt: at}
	}
	if _, _, inLane, known, _ := s2.claimInLane(context.Background(), "alice", "scanner", goneTestRepo, 4242); !known || inLane {
		t.Fatalf("a readable tracker = in lane %v known %v, want false/true", inLane, known)
	}

	// A status snapshot that readably drops the issue does release: the fail
	// closed above is about reads that fail, not about answers that differ.
	setStatusIssues(s)
	if status := renew(); status != clankerLaneStatusItemGone {
		t.Fatalf("renew after the lane readably dropped the issue = %q, want %s", status, clankerLaneStatusItemGone)
	}
}

// TestGoneReleaseOnlyTheCallersOwnSameClaim pins the two identity guards: a
// renew by someone who is not the holder never releases the holder's claim
// (it is answered by the ordinary renew), and a release decided for one take
// of a claim does not remove a LATER take of the same item.
func TestGoneReleaseOnlyTheCallersOwnSameClaim(t *testing.T) {
	s := reviewerLaneJudgedTestServer(t)
	claims := s.clankerLaneClaims()
	goneTestMustClaim(t, s, goneTestUnreviewedPR, "w1")
	goneTestEnumerate(s, goneTestPRs(goneTestUnreviewedPR))

	// Another worker of the same login renews the item it does not hold.
	rec := goneTestRenew(t, s, goneTestUnreviewedPR, "w2")
	if body := goneTestStatus(t, rec); rec.Code != http.StatusConflict || body["status"] != "held" || body["held_by"] != "alice#w1" {
		t.Fatalf("foreign renew = %d %s, want 409 held by alice#w1", rec.Code, rec.Body.String())
	}
	held, ok := claims.claimRecord("reviewer", goneTestRepo, goneTestUnreviewedPR)
	if !ok || held.Holder != "alice#w1" {
		t.Fatalf("a foreign renew released the holder's claim: %+v ok=%v", held, ok)
	}
	// A renew of an item nobody holds is the plain not_held.
	if rec := goneTestRenew(t, s, goneTestPartialPR, "w1"); goneTestStatus(t, rec)["status"] != "not_held" {
		t.Fatalf("renew with no claim = %d %s, want not_held", rec.Code, rec.Body.String())
	}

	// A decision taken for an earlier take, or for another holder, is stale.
	earlier := held
	earlier.ClaimedAt = held.ClaimedAt.Add(-time.Hour)
	if claims.releaseGone(earlier) {
		t.Fatal("releaseGone removed a later take of the claim")
	}
	foreign := held
	foreign.Holder = "bob"
	if claims.releaseGone(foreign) {
		t.Fatal("releaseGone removed another holder's claim")
	}
	if _, ok := claims.claimRecord("reviewer", goneTestRepo, goneTestUnreviewedPR); !ok {
		t.Fatal("the claim was removed by a stale decision")
	}
	if got := claims.Releases(); len(got) != 0 {
		t.Fatalf("a stale decision recorded a release: %+v", got)
	}
	if !claims.releaseGone(held) {
		t.Fatal("releaseGone refused the live claim it was decided for")
	}
	if claims.releaseGone(held) {
		t.Fatal("releaseGone released the same claim twice")
	}
	if got := claims.Releases(); len(got) != 1 || got[0].Reason != clankerLaneReleaseItemGone {
		t.Fatalf("release audit = %+v, want exactly one %s record", got, clankerLaneReleaseItemGone)
	}
}

// TestGoneReleaseNilReceivers pins that the helpers are safe on a server or
// store that does not exist yet.
func TestGoneReleaseNilReceivers(t *testing.T) {
	var st *clankerLaneClaimStore
	if st.heldClaims() != nil || st.releaseGone(clankerLaneClaim{}) {
		t.Fatal("a nil store reported claims or a release")
	}
	var s *Server
	if n := s.sweepGoneLaneClaims(context.Background()); n != 0 {
		t.Fatalf("a nil server swept %d claim(s)", n)
	}
	view := clankerLaneOpenItems{authoritative: true, generatedAt: time.Now()}
	if s.laneClaimItemGone(context.Background(), view, clankerLaneClaim{Repo: goneTestRepo, Number: 1}) {
		t.Fatal("a nil server decided an item is gone")
	}
}

// TestLaneClaimHolderLogin pins the login the lane is asked as.
func TestLaneClaimHolderLogin(t *testing.T) {
	for holder, want := range map[string]string{"alice": "alice", "alice#w1": "alice", "": ""} {
		if got := laneClaimHolderLogin(holder); got != want {
			t.Errorf("laneClaimHolderLogin(%q) = %q, want %q", holder, got, want)
		}
	}
}

// TestLaneRepoSpellingsMatch pins the tolerant comparison the gone decision
// uses: short and qualified spellings of one repository match either way
// round, and different repositories do not.
func TestLaneRepoSpellingsMatch(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"repo1", "myorg/repo1", true},
		{"myorg/repo1", "repo1", true},
		{"MyOrg/Repo1/", "myorg/repo1", true},
		{"repo1", "repo2", false},
		{"myorg/repo1", "myorg/repo2", false},
	} {
		if got := laneRepoSpellingsMatch(tc.a, tc.b); got != tc.want {
			t.Errorf("laneRepoSpellingsMatch(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}
