package dashboard

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/review"
)

// TestMergeDelegatedActorsFoldsPerContributor: the dialog shows ONE face per
// contributor, newest first, carrying that contributor's last action. Five
// perspectives from one person must not read as five different people, and a
// second person must not be ordered by when they were first seen.
func TestMergeDelegatedActorsFoldsPerContributor(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	events := []delegatedActorEvent{
		// Oldest first, the order every source produces.
		{Login: "alice", Role: "correctness", Action: delegatedActionReviewed, Head: "aaaaaaa", At: now.Add(-3 * time.Hour)},
		{Login: "bob", Role: "claim", Action: delegatedActionClaimed, At: now.Add(-2 * time.Hour)},
		{Login: "alice", Role: "security", Action: delegatedActionReviewed, Head: "bbbbbbb", At: now.Add(-1 * time.Hour)},
		{Login: "@alice", Role: "fix", Action: delegatedActionFixed, At: now},
	}
	got := mergeDelegatedActors(events)
	if len(got) != 2 {
		t.Fatalf("actors = %+v, want one per contributor", got)
	}
	// alice's last action is newest, so she leads.
	if got[0].Login != "alice" || got[0].Action != delegatedActionFixed || got[0].Count != 3 {
		t.Fatalf("first actor = %+v, want alice/fixed/3 (the @ form folds into her)", got[0])
	}
	if got[0].At != now.Format(time.RFC3339) {
		t.Errorf("first actor At = %q, want the newest event", got[0].At)
	}
	if got[0].Initials != "AL" {
		t.Errorf("initials = %q, want AL", got[0].Initials)
	}
	if got[1].Login != "bob" || got[1].Action != delegatedActionClaimed || got[1].Initials != "BO" {
		t.Fatalf("second actor = %+v, want bob/claimed/BO", got[1])
	}
}

// TestMergeDelegatedActorsKeepsUnknownTimesLastAndStable: a record with no time
// must not jump ahead of a dated one, and equal times must not reshuffle
// between builds (the list is re-read on every dialog open).
func TestMergeDelegatedActorsKeepsUnknownTimesLastAndStable(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	got := mergeDelegatedActors([]delegatedActorEvent{
		{Login: "undated", Role: "claim", Action: delegatedActionClaimed},
		{Login: "zed", Role: "claim", Action: delegatedActionClaimed, At: now},
		{Login: "amy", Role: "claim", Action: delegatedActionClaimed, At: now},
	})
	if len(got) != 3 {
		t.Fatalf("actors = %+v", got)
	}
	if got[0].Login != "amy" || got[1].Login != "zed" {
		t.Errorf("equal times must sort by login: %+v", got)
	}
	if got[2].Login != "undated" || got[2].At != "" {
		t.Errorf("an undated record must sort last and carry no time: %+v", got[2])
	}
	// The dated action wins for a contributor whose later record has no time.
	got = mergeDelegatedActors([]delegatedActorEvent{
		{Login: "alice", Role: "correctness", Action: delegatedActionReviewed, At: now},
		{Login: "alice", Role: "claim", Action: delegatedActionClaimed},
	})
	if got[0].Role != "correctness" || got[0].Action != delegatedActionReviewed || got[0].Count != 2 {
		t.Errorf("an undated record must not displace a dated one: %+v", got[0])
	}
}

// TestMergeDelegatedActorsDropsTheUnnamed: a record that names nobody is not a
// face. Rendering it would put an anonymous avatar in the dialog.
func TestMergeDelegatedActorsDropsTheUnnamed(t *testing.T) {
	got := mergeDelegatedActors([]delegatedActorEvent{
		{Login: "", Role: "claim", Action: delegatedActionClaimed, At: time.Now()},
		{Login: "@", Role: "claim", Action: delegatedActionClaimed, At: time.Now()},
		{Login: "alice", Role: "claim", Action: delegatedActionClaimed, At: time.Now()},
	})
	if len(got) != 1 || got[0].Login != "alice" {
		t.Fatalf("actors = %+v, want only alice", got)
	}
}

// TestActorInitialsReadsAgentNames: an agent name is hyphenated, and "CO" for
// code-reviewer-sol would be a worse fallback than "CR".
func TestActorInitialsReadsAgentNames(t *testing.T) {
	cases := map[string]string{
		"alice":              "AL",
		"@alice":             "AL",
		"code-reviewer-sol":  "CR",
		"a":                  "A",
		"":                   "",
		"  spaced  ":         "SP",
		"role.security_head": "RS",
	}
	for in, want := range cases {
		if got := actorInitials(in); got != want {
			t.Errorf("actorInitials(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestDelegatedActorEventsCarryTheCommitNotTheReviewHead: a receipt's Head is
// the review-head NAME ("code-reviewer-sol"), not a SHA; the hover's "head" is
// the item's commit, so it must come from the aggregate's HeadSHA.
func TestDelegatedActorEventsCarryTheCommitNotTheReviewHead(t *testing.T) {
	var s *Server
	art := review.Artifact{Items: []review.Aggregate{{
		Repo: "o/r", Number: 7, HeadSHA: "abc1234def5678",
		ReportReceipts: []review.ReportReceipt{{Agent: "alice", Perspective: "correctness", Head: "code-reviewer-sol", ReceivedAt: time.Now()}},
	}}}
	events := s.delegatedActorEvents("o/r", 7, art)
	if len(events) != 1 {
		t.Fatalf("events = %+v, want one receipt event", events)
	}
	if events[0].Head != "abc1234" {
		t.Fatalf("Head = %q, want the item's short commit, never the review-head name", events[0].Head)
	}
}

// TestFixPRRefSplitsLogReferences: the rework log stores "owner/repo#N"; a
// malformed reference must match nothing rather than everything.
func TestFixPRRefSplitsLogReferences(t *testing.T) {
	if r, n := fixPRRefRepo("hivecommons/hive#25145"), fixPRRefNumber("hivecommons/hive#25145"); r != "hivecommons/hive" || n != 25145 {
		t.Errorf("split = %q #%d", r, n)
	}
	for _, bad := range []string{"", "#7", "hivecommons/hive#", "hivecommons/hive#x", "no-hash"} {
		if n := fixPRRefNumber(bad); n != 0 {
			t.Errorf("fixPRRefNumber(%q) = %d, want 0", bad, n)
		}
	}
}

// TestDelegatedPlanListsClankersFromTheClaimLedger is the handler-level test:
// the preview response carries the contributors the hive can prove touched the
// item, so the dialog does not have to guess from GitHub's review authors.
func TestDelegatedPlanListsClankersFromTheClaimLedger(t *testing.T) {
	mock := &repoItemDecisionMock{prForeign: true, prLabels: []string{"stage/085-needs-decision", "needs-human"}}
	srv := newDelegatedServer(t, mock)
	srv.deps.Config.Governor.Labels.Stage.Adoption.Enabled = boolPtr(true)
	ledger, err := claims.New(filepath.Join(t.TempDir(), "claims.json"), claims.DefaultPolicy(), claims.Hooks{})
	if err != nil {
		t.Fatalf("claims ledger: %v", err)
	}
	srv.deps.IssueClaims = ledger
	// A claim trail entry is the durable "who held this" record; the live claim
	// adds the current holder.
	ledger.RecordTrail("testorg/testrepo", 8, claims.TrailEntry{
		Stage: "claimed", Role: "claim", Actor: "alice", At: time.Now().Add(-90 * time.Minute),
	})

	body := `{"type":"pr","reason":"adoption-stalled:contributor-offline","caption":"adoption stalled"}`
	w := postDelegatedPlan(t, srv, 8, "writer", body, map[string]string{"X-Hive-Role": "merger"})
	if w.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	var plan delegatedDecisionPlan
	if err := json.Unmarshal(w.Body.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	if len(plan.Clankers) != 1 {
		t.Fatalf("clankers = %+v, want the ledger's holder", plan.Clankers)
	}
	got := plan.Clankers[0]
	if got.Login != "alice" || got.Action != delegatedActionClaimed || got.Initials != "AL" || got.At == "" {
		t.Fatalf("clanker = %+v, want alice/claimed/AL with a time", got)
	}

	// The field is on the wire under the name the dialog reads.
	if !json.Valid(w.Body.Bytes()) || !containsJSONKey(t, w.Body.Bytes(), "clankers") {
		t.Errorf("plan JSON is missing the clankers key: %s", w.Body.String())
	}
}

// TestDelegatedPlanClankersNeverWriteToTheCachedPlan: the preview cache hands
// the same *delegatedDecisionPlan to every request that hits its key, so the
// actors must ride a copy of it. Attaching them to the shared pointer was a
// data race between concurrent previews of one item.
func TestDelegatedPlanClankersNeverWriteToTheCachedPlan(t *testing.T) {
	mock := &repoItemDecisionMock{prForeign: true, prLabels: []string{"stage/085-needs-decision", "needs-human"}}
	srv := newDelegatedServer(t, mock)
	srv.deps.Config.Governor.Labels.Stage.Adoption.Enabled = boolPtr(true)
	ledger, err := claims.New(filepath.Join(t.TempDir(), "claims.json"), claims.DefaultPolicy(), claims.Hooks{})
	if err != nil {
		t.Fatalf("claims ledger: %v", err)
	}
	srv.deps.IssueClaims = ledger
	ledger.RecordTrail("testorg/testrepo", 8, claims.TrailEntry{Stage: "claimed", Role: "claim", Actor: "alice", At: time.Now()})

	body := `{"type":"pr","reason":"adoption-stalled:contributor-offline","caption":"adoption stalled"}`
	for i := 0; i < 2; i++ {
		w := postDelegatedPlan(t, srv, 8, "writer", body, map[string]string{"X-Hive-Role": "merger"})
		if w.Code != http.StatusOK {
			t.Fatalf("request %d: code=%d body=%s", i, w.Code, w.Body.String())
		}
		var plan delegatedDecisionPlan
		if err := json.Unmarshal(w.Body.Bytes(), &plan); err != nil {
			t.Fatal(err)
		}
		if len(plan.Clankers) != 1 {
			t.Fatalf("request %d: clankers = %+v, want alice", i, plan.Clankers)
		}
	}
	srv.delegatedJobs.plans.mu.Lock()
	defer srv.delegatedJobs.plans.mu.Unlock()
	if len(srv.delegatedJobs.plans.entries) != 1 {
		t.Fatalf("plan cache entries = %d, want the one preview", len(srv.delegatedJobs.plans.entries))
	}
	for _, e := range srv.delegatedJobs.plans.entries {
		if e.plan.Clankers != nil {
			t.Fatalf("cached plan carries clankers %+v; the response must be a copy", e.plan.Clankers)
		}
	}
}

// TestDelegatedActorsCacheServesWithinTTLAndForgets: the projection parses the
// review artifact and the whole rework log, so the prefetch and the click that
// follows share one answer; recording a decision drops it, and the TTL expires it.
func TestDelegatedActorsCacheServesWithinTTLAndForgets(t *testing.T) {
	var c delegatedActorsCache
	now := time.Now()
	key := delegatedJobKey("TestOrg/TestRepo", 8)
	c.put(key, []delegatedActor{{Login: "alice"}}, now)
	if got, ok := c.get(key, now.Add(delegatedActorsCacheTTL/2)); !ok || len(got) != 1 || got[0].Login != "alice" {
		t.Fatalf("get within TTL = %+v, %v; want alice", got, ok)
	}
	if _, ok := c.get(key, now.Add(delegatedActorsCacheTTL)); ok {
		t.Fatal("get at TTL still served the stale projection")
	}
	c.put(key, []delegatedActor{{Login: "alice"}}, now)
	c.forget("testorg/testrepo", 8)
	if _, ok := c.get(key, now); ok {
		t.Fatal("forget left the projection cached")
	}
	// An empty projection is still an answer worth caching: a miss would
	// otherwise re-parse the artifact and log on every prefetch of a fresh item.
	c.put(key, nil, now)
	if _, ok := c.get(key, now); !ok {
		t.Fatal("an empty projection was not cached")
	}
}

func containsJSONKey(t *testing.T, raw []byte, key string) bool {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("decode plan JSON: %v", err)
	}
	_, ok := m[key]
	return ok
}
