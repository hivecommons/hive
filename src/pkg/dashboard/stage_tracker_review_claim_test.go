package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A claimed review must mark the row as being worked (operator directive,
// 2026-12-21: 16 open PRs reported review_activity.state "unassigned" while
// a ClankeR reviewer held them). The two claim surfaces the hub knows — the
// role-work review-lane claim and a reviewer-farm presence heartbeat — move
// the review track off the no-reviewer states to "assigned" with the holder
// as the actor, before any perspective completes. Nobody claimed → the
// derived state stands; a settled verdict → the derived state stands.
func TestStageTrackerApplyReviewClaim(t *testing.T) {
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	since := now.Add(-10 * time.Minute)

	unclaimed := func() *StageTrackerActivity {
		return &StageTrackerActivity{Head: "abc1234", State: "unassigned", Caption: "Review queued · unassigned", Source: "review-dispatch-wait"}
	}
	notStarted := func() *StageTrackerActivity {
		return &StageTrackerActivity{Head: "abc1234", State: reviewStateNotStarted, Caption: "Review · not started · hive reviewer next"}
	}

	// Unclaimed: the no-reviewer states are kept exactly as derived.
	for _, out := range []*StageTrackerActivity{unclaimed(), notStarted(), {Head: "abc1234", State: "unknown"}} {
		want := out.State
		stageTrackerApplyReviewClaim(out, stageTrackerReviewClaim{}, now)
		if out.State != want {
			t.Fatalf("an empty claim rewrote the state: %+v", out)
		}
	}

	// Claimed by a runner: assigned to the holder, the claim's source and
	// since-time carried, the caption naming who holds it.
	out := unclaimed()
	stageTrackerApplyReviewClaim(out, stageTrackerReviewClaim{Holder: "betty", Source: reviewClaimSourceLaneClaim, Since: since}, now)
	if out.State != "assigned" || out.Caption != "Review claimed · betty" || out.Actor != "betty" || out.Source != reviewClaimSourceLaneClaim {
		t.Fatalf("claimed review = %+v", out)
	}
	if out.Since == nil || !out.Since.Equal(since) {
		t.Fatalf("claim since = %v, want %v", out.Since, since)
	}
	if out.Detail == "" {
		t.Fatal("the claimed review must explain itself in the tooltip")
	}

	// A prior since-time is not overwritten by the claim.
	out = unclaimed()
	earlier := since.Add(-time.Hour)
	out.Since = &earlier
	stageTrackerApplyReviewClaim(out, stageTrackerReviewClaim{Holder: "betty", Source: reviewClaimSourcePresence, Since: since}, now)
	if !out.Since.Equal(earlier) {
		t.Fatalf("since = %v, want the earlier one kept", out.Since)
	}

	// After a perspective completes (or any settled state): the derived
	// state stands; a claim never rewrites progress.
	for _, state := range []string{"approved", "changes_requested", "human_decision", "reviewing", "assigned", "adjudicating"} {
		out := &StageTrackerActivity{Head: "abc1234", State: state, Caption: "settled"}
		stageTrackerApplyReviewClaim(out, stageTrackerReviewClaim{Holder: "betty", Source: reviewClaimSourceLaneClaim, Since: since}, now)
		if out.State != state || out.Caption != "settled" {
			t.Fatalf("a claim overrode the settled state %q: %+v", state, out)
		}
	}
}

// The payload itself: a PR nobody has reviewed and no hive reviewer was
// dispatched to reads "unassigned"/"not started" today; the same PR with a
// live review-lane claim on the hub reads "assigned" to the holder in
// /api/stage-tracker, before any perspective completes.
func TestStageTrackerReviewClaimShowsInPayload(t *testing.T) {
	// The lane claim store this server builds is durable
	// (hivecommons/hive#25906): keep its ledger out of any real /data on a
	// live hive host and out of every other test's registry.
	t.Setenv("HIVE_CONTRIBUTORS_DIR", t.TempDir())
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	s := newTestServer()
	store := stagelabels.NewStore("", func() time.Time { return now })

	status := minimalPayload()
	status.HiveID = "hive"
	pr := FrontendPR{PullRequest: github.PullRequest{Number: 41, Title: "contributor change", Author: "contributor", HeadSHA: "feed", Labels: []string{"author/human", "role/contributor"}}}
	status.Repos = []FrontendRepo{{Name: "console", Full: "acme/console", OpenPrs: []any{pr}}}
	s.UpdateStatus(status)

	resp := s.buildStageTracker(s.status, store, now)
	before := trackerItem(t, resp, "pr", 41)
	if before.ReviewActivity == nil {
		t.Fatal("the PR carries no review activity")
	}
	if before.ReviewActivity.State == "assigned" || before.ReviewActivity.Actor != "" {
		t.Fatalf("unclaimed review = %+v", before.ReviewActivity)
	}

	claims := s.clankerLaneClaims()
	claims.now = func() time.Time { return now }
	if _, status, _ := claims.Claim("reviewer", "acme/console", 41, string(clankerLaneReviewQueue), "greg"); status != "claimed" {
		t.Fatalf("lane claim status = %q", status)
	}
	resp = s.buildStageTracker(s.status, store, now)
	after := trackerItem(t, resp, "pr", 41).ReviewActivity
	if after.State != "assigned" || after.Actor != "greg" || after.Source != reviewClaimSourceLaneClaim {
		t.Fatalf("claimed review = %+v", after)
	}
	if after.Caption != "Review claimed · greg" {
		t.Fatalf("claimed caption = %q", after.Caption)
	}
}

// reviewClaimOn reads the hub's two claim surfaces: the role-work review
// lane claim wins over a presence heartbeat, a CI-lane or issue-lane claim
// on the same number is not a review, an expired claim is gone, and a PR
// nobody claimed answers false.
func TestReviewClaimOnReadsBothSurfaces(t *testing.T) {
	// Durable lane-claim ledger: per-test directory, as above.
	t.Setenv("HIVE_CONTRIBUTORS_DIR", t.TempDir())
	s := newTestServer()
	now := time.Now()
	claims := s.clankerLaneClaims()
	claims.now = func() time.Time { return now }

	if _, ok := s.reviewClaimOn("hivecommons/hive", 25700); ok {
		t.Fatal("nobody claimed anything yet")
	}

	// A review-lane claim (any role whose lane is the review queue).
	if _, status, _ := claims.Claim("reviewer", "hivecommons/hive", 25700, string(clankerLaneReviewQueue), "greg"); status != "claimed" {
		t.Fatalf("lane claim status = %q", status)
	}
	claim, ok := s.reviewClaimOn("hivecommons/hive", 25700)
	if !ok || claim.Holder != "greg" || claim.Source != reviewClaimSourceLaneClaim {
		t.Fatalf("lane claim not read: %+v ok=%v", claim, ok)
	}
	// The short repo spelling reaches the same claim.
	if _, ok := s.reviewClaimOn("hive", 25700); !ok {
		t.Fatal("short repo spelling did not reach the claim")
	}

	// An issue-lane claim on the same number is not a review.
	if _, status, _ := claims.Claim("scanner", "hivecommons/hive", 25800, string(clankerLaneIssues), "alice"); status != "claimed" {
		t.Fatalf("issue claim status = %q", status)
	}
	if _, ok := s.reviewClaimOn("hivecommons/hive", 25800); ok {
		t.Fatal("an issue-lane claim read as a review claim")
	}

	// The lane claim expiring falls back to the reviewer-farm presence
	// heartbeat naming the PR.
	presence := s.workerPresence()
	presence.now = func() time.Time { return now }
	presence.Announce("kelly", "reviewer", "worker-3", []externalWorkerPresenceItem{
		{Repo: "hivecommons/hive", Number: 25700, Kind: "review", State: "working"},
	}, true, time.Minute)
	claims.now = func() time.Time { return now.Add(2 * clankerLaneClaimTTL) }
	claim, ok = s.reviewClaimOn("hivecommons/hive", 25700)
	if !ok || claim.Holder != "kelly" || claim.Source != reviewClaimSourcePresence {
		t.Fatalf("presence claim not read after the lane claim expired: %+v ok=%v", claim, ok)
	}
}

// A presence claim is live work only. A finished item state, or a worker the
// live role/grant gate refuses, must not mark the PR as claimed: the record is
// a liveness lease, not a permission lease, and a claim on a finished turn is
// not work in flight.
func TestReviewClaimOnIgnoresFinishedAndRefusedPresence(t *testing.T) {
	now := time.Now()
	s := presenceTestServer(t,
		[]string{"reviewer"},
		[]config.ClankerAgentGrant{{Login: "alice", Role: "reviewer"}})
	presence := s.workerPresence()
	presence.now = func() time.Time { return now }

	presence.Announce("alice", "reviewer", "w1", []externalWorkerPresenceItem{
		{Repo: "o/r", Number: 9, Kind: "review", State: "working"},
	}, true, time.Minute)
	if claim, ok := s.reviewClaimOn("o/r", 9); !ok || claim.Holder != "alice" || claim.Source != reviewClaimSourcePresence {
		t.Fatalf("a live authorized claim was not read: %+v ok=%v", claim, ok)
	}

	// The turn ends. The farm clears its item list, but a runner that names
	// the finished item explicitly is not claiming anything either.
	presence.Announce("alice", "reviewer", "w1", []externalWorkerPresenceItem{
		{Repo: "o/r", Number: 9, Kind: "review", State: "done"},
	}, true, time.Minute)
	if claim, ok := s.reviewClaimOn("o/r", 9); ok {
		t.Fatalf("a finished review item read as a claim: %+v", claim)
	}

	// Back to working, then the grant is revoked mid-TTL: the claim goes at
	// once (the roster still shows the worker, NotAuthorized).
	presence.Announce("alice", "reviewer", "w1", []externalWorkerPresenceItem{
		{Repo: "o/r", Number: 9, Kind: "review", State: "working"},
	}, true, time.Minute)
	s.deps.Config.Hub.ClankerAgentGrants = nil
	if claim, ok := s.reviewClaimOn("o/r", 9); ok {
		t.Fatalf("a revoked worker still claimed the review: %+v", claim)
	}
}

// Two live presence records on one PR: the earliest claim is the one the row
// narrates, as the lane branch already does, so the caption does not flip
// between workers on each build.
func TestReviewClaimOnPrefersTheEarliestPresenceClaim(t *testing.T) {
	now := time.Now()
	s := presenceTestServer(t,
		[]string{"reviewer"},
		[]config.ClankerAgentGrant{
			{Login: "alice", Role: "reviewer"},
			{Login: "bob", Role: "reviewer"},
		})
	writeContributorProfileForTest(t, &ContributorProfile{
		GitHubUsername: "bob",
		ContributorID:  "c-bob",
		TrustTier:      "trusted",
	})
	presence := s.workerPresence()
	presence.now = func() time.Time { return now }
	item := []externalWorkerPresenceItem{{Repo: "o/r", Number: 11, Kind: "review", State: "working"}}
	presence.Announce("bob", "reviewer", "w2", item, true, 10*time.Minute)
	presence.now = func() time.Time { return now.Add(time.Minute) }
	presence.Announce("alice", "reviewer", "w1", item, true, 10*time.Minute)
	presence.now = func() time.Time { return now.Add(2 * time.Minute) }

	claim, ok := s.reviewClaimOn("o/r", 11)
	if !ok || claim.Holder != "bob" {
		t.Fatalf("earliest presence claim = %+v ok=%v, want bob", claim, ok)
	}
}

// A claim that names no since-time does not invent one, and a nil server
// reads no claim at all (the tracker builders can be called on a bare
// Server; both guards are the row's only protection there).
func TestStageTrackerReviewClaimZeroSinceAndNilServer(t *testing.T) {
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	out := &StageTrackerActivity{Head: "abc1234", State: "unassigned"}
	stageTrackerApplyReviewClaim(out, stageTrackerReviewClaim{Holder: "betty", Source: reviewClaimSourceLaneClaim}, now)
	if out.State != "assigned" || out.Since != nil {
		t.Fatalf("a claim with no since-time invented one: %+v", out)
	}

	var s *Server
	if claim, ok := s.reviewClaimOn("o/r", 1); ok || claim.Holder != "" {
		t.Fatalf("a nil server read a claim: %+v ok=%v", claim, ok)
	}
}
