package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fixqueue"
)

// The unclaimed set an operator expects a Clanker to take is three classes
// together — actionable issues, PRs that failed CI, PRs that failed review —
// ordered end-user issues first and then oldest first (hivecommons/hive#25060
// follow-up). These tests pin that order and the post-push release.

func enqueueFixForTest(t *testing.T, s *Server, it fixqueue.Item) {
	t.Helper()
	if !s.contributeHub.fixQueue().Enqueue("", it) {
		t.Fatalf("fix item %s#%d was not enqueued as new", it.Repo, it.Number)
	}
}

func readLane(t *testing.T, s *Server, user string) clankerRoleWorkResponse {
	t.Helper()
	rec := roleWorkGet(t, s, "/api/contribute/role-work?role=scanner", user)
	if rec.Code != http.StatusOK {
		t.Fatalf("role-work status %d: %s", rec.Code, rec.Body.String())
	}
	var resp clankerRoleWorkResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode lane: %v", err)
	}
	return resp
}

// TestUnclaimedSetHasThreeClassesInOperatorOrder pins the whole set and its
// order: end-user issue, oldest issue, then the fix classes by age (a PR that
// failed review is not lifted above an older PR that failed CI).
func TestUnclaimedSetHasThreeClassesInOperatorOrder(t *testing.T) {
	s := roleWorkTestServer(t,
		map[string]any{"number": float64(1), "title": "bug reported by a customer", "end_user": true, "age_minutes": float64(5),
			"labels": []any{"stage/010-actionable"}},
		map[string]any{"number": float64(2), "title": "bug from long ago", "age_minutes": float64(500),
			"labels": []any{"stage/010-actionable"}},
	)
	now := time.Now()
	enqueueFixForTest(t, s, fixqueue.Item{Repo: "myorg/repo1", Number: 20, Title: "red CI", OpenedAt: now.Add(-90 * time.Minute)})
	enqueueFixForTest(t, s, fixqueue.Item{Repo: "myorg/repo1", Number: 21, Title: "changes requested", OpenedAt: now.Add(-40 * time.Minute), HumanChangesRequested: true})

	resp := readLane(t, s, "alice")
	if resp.Total != 4 || len(resp.Items) != 4 {
		t.Fatalf("unclaimed set = %d items (total %d), want 4: %+v", len(resp.Items), resp.Total, resp.Items)
	}
	wantSources := []string{clankerLaneSourceIssue, clankerLaneSourceIssue, clankerLaneSourceFixCI, clankerLaneSourceFixReview}
	wantNumbers := []int{1, 2, 20, 21}
	for i := range wantSources {
		if resp.Items[i].Source != wantSources[i] || resp.Items[i].Number != wantNumbers[i] {
			t.Fatalf("item %d = %s #%d, want %s #%d (order: %+v)",
				i, resp.Items[i].Source, resp.Items[i].Number, wantSources[i], wantNumbers[i], resp.Items)
		}
	}
	if !resp.Items[0].EndUser {
		t.Fatalf("the end-user issue must carry end_user: %+v", resp.Items[0])
	}
}

// TestUnclaimedOrderIsEndUserThenAgeAcrossClasses pins the cross-class rule:
// an end-user issue outranks an OLDER red PR, while an ordinary issue does
// not.
func TestUnclaimedOrderIsEndUserThenAgeAcrossClasses(t *testing.T) {
	t.Run("end-user issue beats an older red PR", func(t *testing.T) {
		s := roleWorkTestServer(t,
			map[string]any{"number": float64(1), "title": "bug from a customer", "end_user": true, "age_minutes": float64(2),
				"labels": []any{"stage/010-actionable"}},
		)
		enqueueFixForTest(t, s, fixqueue.Item{Repo: "myorg/repo1", Number: 20, Title: "red CI", OpenedAt: time.Now().Add(-300 * time.Minute)})
		resp := readLane(t, s, "alice")
		if len(resp.Items) != 2 || resp.Items[0].Number != 1 {
			t.Fatalf("end-user issue must lead: %+v", resp.Items)
		}
	})
	t.Run("older red PR beats a younger ordinary issue", func(t *testing.T) {
		s := roleWorkTestServer(t,
			map[string]any{"number": float64(1), "title": "bug opened 30m ago", "age_minutes": float64(30),
				"labels": []any{"stage/010-actionable"}},
		)
		enqueueFixForTest(t, s, fixqueue.Item{Repo: "myorg/repo1", Number: 20, Title: "red CI", OpenedAt: time.Now().Add(-120 * time.Minute)})
		resp := readLane(t, s, "alice")
		if len(resp.Items) != 2 || resp.Items[0].Number != 20 {
			t.Fatalf("the older red PR must lead: %+v", resp.Items)
		}
	})
}

// TestUnclaimedOrderPRFailedReviewFollowsAge pins that the review-failed class
// obeys the same age order as the CI-red class.
func TestUnclaimedOrderPRFailedReviewFollowsAge(t *testing.T) {
	s := roleWorkTestServer(t)
	now := time.Now()
	enqueueFixForTest(t, s, fixqueue.Item{Repo: "myorg/repo1", Number: 30, Title: "newer red", OpenedAt: now.Add(-10 * time.Minute)})
	enqueueFixForTest(t, s, fixqueue.Item{Repo: "myorg/repo1", Number: 31, Title: "older review failure", OpenedAt: now.Add(-200 * time.Minute), HumanChangesRequested: true})
	resp := readLane(t, s, "alice")
	if len(resp.Items) != 2 || resp.Items[0].Number != 31 || resp.Items[0].Source != clankerLaneSourceFixReview {
		t.Fatalf("the older review-failed PR must lead: %+v", resp.Items)
	}
}

// TestLaneReleaseAfterPushSettlesAndRecordsReason pins the post-push half of
// the contract: a release that reports a pushed head records it, and the item
// is not offered back while CI/review own it.
func TestLaneReleaseAfterPushSettlesAndRecordsReason(t *testing.T) {
	s := roleWorkTestServer(t,
		map[string]any{"number": float64(1), "title": "ordinary bug", "age_minutes": float64(10),
			"labels": []any{"stage/010-actionable"}},
	)
	if rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 1}); rec.Code != http.StatusOK {
		t.Fatalf("claim status %d: %s", rec.Code, rec.Body.String())
	}
	rec := roleWorkPost(t, s, "/api/contribute/role-work/release", "alice", map[string]any{
		"role": "scanner", "repo": "myorg/repo1", "number": 1,
		"outcome": "completed", "reason": clankerLaneReleaseHeadPushed, "head_sha": "abc1234",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("release status %d: %s", rec.Code, rec.Body.String())
	}
	var released map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &released); err != nil {
		t.Fatalf("decode release: %v", err)
	}
	if released["status"] != "released" || released["settled"] != true {
		t.Fatalf("release answer = %v, want released + settled", released)
	}
	releases := s.clankerLaneClaims().Releases()
	if len(releases) != 1 || releases[0].Reason != clankerLaneReleaseHeadPushed || releases[0].HeadSHA != "abc1234" {
		t.Fatalf("recorded releases = %+v", releases)
	}
	if resp := readLane(t, s, "alice"); len(resp.Items) != 0 {
		t.Fatalf("a settled item was re-offered: %+v", resp.Items)
	}
	// And a direct re-claim is refused as settling, not silently accepted.
	if rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 1}); rec.Code != http.StatusConflict {
		t.Fatalf("re-claim after push status %d: %s", rec.Code, rec.Body.String())
	}
}

// TestLaneReleaseWithNoHeadIsRecordedAndReoffered pins the other half: a task
// that finished without a head is released (never held), the reason is
// recorded, and the item is back on the board.
func TestLaneReleaseWithNoHeadIsRecordedAndReoffered(t *testing.T) {
	s := roleWorkTestServer(t,
		map[string]any{"number": float64(1), "title": "ordinary bug", "age_minutes": float64(10),
			"labels": []any{"stage/010-actionable"}},
	)
	if rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 1}); rec.Code != http.StatusOK {
		t.Fatalf("claim status %d: %s", rec.Code, rec.Body.String())
	}
	rec := roleWorkPost(t, s, "/api/contribute/role-work/release", "alice", map[string]any{
		"role": "scanner", "repo": "myorg/repo1", "number": 1,
		"outcome": "completed", "reason": clankerLaneReleaseNoHead,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("release status %d: %s", rec.Code, rec.Body.String())
	}
	releases := s.clankerLaneClaims().Releases()
	if len(releases) != 1 || releases[0].Reason != clankerLaneReleaseNoHead {
		t.Fatalf("a no-head release must be recorded: %+v", releases)
	}
	resp := readLane(t, s, "alice")
	if len(resp.Items) != 1 || resp.Items[0].Number != 1 {
		t.Fatalf("a no-head release must go back on the board: %+v", resp.Items)
	}
}

// TestLaneFanoutCapacityOffersSeveralItems pins fan-out detection: a relay
// that advertised parallel_sessions may hold several lane items, a relay that
// advertised nothing may hold one.
func TestLaneFanoutCapacityOffersSeveralItems(t *testing.T) {
	issues := []map[string]any{
		{"number": float64(1), "title": "bug one", "age_minutes": float64(20), "labels": []any{"stage/010-actionable"}},
		{"number": float64(2), "title": "bug two", "age_minutes": float64(10), "labels": []any{"stage/010-actionable"}},
	}
	claim := func(s *Server, number int) *httptest.ResponseRecorder {
		return roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
			map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": number})
	}

	t.Run("single capacity relay holds one", func(t *testing.T) {
		s := roleWorkTestServer(t, issues...)
		if resp := readLane(t, s, "alice"); resp.Capacity != 1 {
			t.Fatalf("capacity = %d, want 1 for a relay that advertised no fan-out", resp.Capacity)
		}
		if rec := claim(s, 1); rec.Code != http.StatusOK {
			t.Fatalf("first claim status %d: %s", rec.Code, rec.Body.String())
		}
		if rec := claim(s, 2); rec.Code != http.StatusTooManyRequests {
			t.Fatalf("a single-capacity relay must be at_cap on a second item, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("fan-out relay holds several", func(t *testing.T) {
		s := roleWorkTestServer(t, issues...)
		hub := s.contributeHub
		hub.mu.Lock()
		hub.connections["test-alice-fanout"] = &ContributorConnection{
			profile:      &ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted"},
			capabilities: &ContributorCapabilities{ParallelSessions: 3, RelayCapabilities: []string{capParallelSessions}},
		}
		hub.mu.Unlock()
		if resp := readLane(t, s, "alice"); resp.Capacity != 3 {
			t.Fatalf("capacity = %d, want the advertised 3", resp.Capacity)
		}
		if rec := claim(s, 1); rec.Code != http.StatusOK {
			t.Fatalf("first claim status %d: %s", rec.Code, rec.Body.String())
		}
		if rec := claim(s, 2); rec.Code != http.StatusOK {
			t.Fatalf("a fan-out relay must be able to claim a second item, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("grant max_runners bounds the fan-out", func(t *testing.T) {
		s := roleWorkTestServer(t, issues...)
		s.deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{
			{Login: "alice", Role: "scanner", MaxRunners: 1},
		}
		hub := s.contributeHub
		hub.mu.Lock()
		hub.connections["test-alice-bounded"] = &ContributorConnection{
			profile:      &ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted"},
			capabilities: &ContributorCapabilities{ParallelSessions: 4},
		}
		hub.mu.Unlock()
		if resp := readLane(t, s, "alice"); resp.Capacity != 1 {
			t.Fatalf("capacity = %d, want the grant's max_runners 1", resp.Capacity)
		}
	})
}

// TestUnclaimedLaneOperatorPinLeadsListing pins the REST lane's half of
// #queue-reorder (hivecommons/hive#26235): the operator's queue pin is the
// TOP key of the role-work listing, as it already is for the websocket
// selector (TestSelectTaskHonorsOperatorOrder). A pinned issue the shared
// order would rank last leads the listing, the operator's order holds among
// pinned items, and the pin is order only — a pinned item the lane withholds
// stays withheld.
func TestUnclaimedLaneOperatorPinLeadsListing(t *testing.T) {
	// The shared order alone is #1 (end-user) then #2 (older) then #3
	// (youngest ordinary). The operator drags #3 then #2 to the front.
	s := roleWorkTestServer(t,
		map[string]any{"number": float64(1), "title": "end-user bug", "end_user": true, "age_minutes": float64(5),
			"labels": []any{"stage/010-actionable"}},
		map[string]any{"number": float64(2), "title": "old ordinary bug", "age_minutes": float64(500),
			"labels": []any{"stage/010-actionable"}},
		map[string]any{"number": float64(3), "title": "young ordinary bug", "age_minutes": float64(3),
			"labels": []any{"stage/010-actionable"}},
	)
	s.deps.Config.Hub.ContributeQueueOrder = []string{"myorg/repo1#3", "myorg/repo1#2"}
	resp := readLane(t, s, "alice")
	if len(resp.Items) != 3 {
		t.Fatalf("the pin must not change the set: %+v", resp.Items)
	}
	want := []int{3, 2, 1}
	for i, n := range want {
		if resp.Items[i].Number != n {
			t.Fatalf("pinned items must lead the listing in the operator's order: item %d = #%d, want #%d (order: %+v)",
				i, resp.Items[i].Number, n, resp.Items)
		}
	}

	// The pin is order only: an issue the operator both pins and holds is
	// withheld exactly as an unpinned one is, never promoted to offered.
	held := roleWorkTestServer(t,
		map[string]any{"number": float64(1), "title": "end-user bug", "end_user": true, "age_minutes": float64(5),
			"labels": []any{"stage/010-actionable"}},
		map[string]any{"number": float64(2), "title": "old ordinary bug", "age_minutes": float64(500),
			"labels": []any{"stage/010-actionable"}},
	)
	held.deps.Config.Hub.ContributeQueueOrder = []string{"myorg/repo1#2"}
	held.deps.Config.Hub.ContributeQueueHold = []string{"myorg/repo1#2"}
	resp = readLane(t, held, "alice")
	if len(resp.Items) != 1 || resp.Items[0].Number != 1 {
		t.Fatalf("a pinned-but-held issue must stay withheld: items = %+v", resp.Items)
	}
	withheldNumbers := map[int]bool{}
	for _, w := range resp.Withheld {
		withheldNumbers[w.Number] = true
	}
	if !withheldNumbers[2] {
		t.Fatalf("the pinned-but-held issue must appear as withheld, not offered: %+v", resp.Withheld)
	}
}

// Rule A: issues are claimed priority-first, then oldest-first. The priority
// key is the repository's own rank (github.ActionableIssueRank), reused rather
// than re-derived, so a labelled priority issue outranks an older ordinary one.
func TestUnclaimedOrderIssuesArePriorityThenAge(t *testing.T) {
	s := roleWorkTestServer(t,
		map[string]any{
			"number": float64(1), "title": "bug, urgent", "author_is_human": true,
			"labels": []any{"priority/critical-urgent", "stage/010-actionable"}, "age_minutes": float64(5),
		},
		map[string]any{
			"number": float64(2), "title": "bug, old and ordinary", "author_is_human": true,
			"age_minutes": float64(500), "labels": []any{"stage/010-actionable"},
		},
	)
	resp := readLane(t, s, "alice")
	if len(resp.Items) != 2 || resp.Items[0].Number != 1 {
		t.Fatalf("the highest-priority issue must lead, even though it is younger: %+v", resp.Items)
	}
	if resp.Items[0].PriorityTier != 0 || resp.Items[0].PriorityRank != 0 {
		t.Fatalf("priority keys were not carried: %+v", resp.Items[0])
	}
}
