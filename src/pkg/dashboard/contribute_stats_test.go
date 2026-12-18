package dashboard

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func getContributorStats(t *testing.T, s *Server, authorization string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/contributor/me/stats", nil)
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	return rec
}

func TestContributorStatsEndpoint(t *testing.T) {
	tests := []struct {
		name         string
		tier         string
		tasks        int
		withPR       int
		optOut       bool
		wantNext     string
		wantProgress map[string]int
		wantRank     int
		wantOf       int
		wantNullLB   bool
	}{
		{name: "newcomer progress", tier: contributorTierNewcomer, tasks: 3, withPR: 2, wantNext: contributorTierContributor,
			wantProgress: map[string]int{"tasks_with_pr": 2, "tasks_with_pr_needed": 5}, wantRank: 2, wantOf: 2},
		{name: "contributor to trusted", tier: contributorTierContributor, tasks: 9, withPR: 7, wantNext: contributorTierTrusted,
			wantProgress: map[string]int{"tasks_with_pr": 7, "tasks_with_pr_needed": 20}, wantRank: 1, wantOf: 2},
		{name: "advisor has no next tier", tier: contributorTierAdvisor, tasks: 1, wantRank: 2, wantOf: 2},
		{name: "opted out gets null leaderboard", tier: contributorTierNewcomer, tasks: 4, optOut: true, wantNext: contributorTierContributor,
			wantProgress: map[string]int{"tasks_with_pr": 0, "tasks_with_pr_needed": 5}, wantNullLB: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			setupContributeEnv(t)
			s := NewServer(0, slog.Default())
			s.registerContributeRoutes()
			me, token := createContributorProfile("me-" + tc.tier)
			me.TrustTier = tc.tier
			me.TasksCompleted = tc.tasks
			me.TasksWithPR = tc.withPR
			me.LeaderboardOptOut = tc.optOut
			if err := saveContributorProfile(me); err != nil {
				t.Fatal(err)
			}
			other, _ := createContributorProfile("other")
			other.TasksCompleted = 5
			if tc.tier == contributorTierContributor {
				other.TasksCompleted = 1
			}
			if err := saveContributorProfile(other); err != nil {
				t.Fatal(err)
			}

			rec := getContributorStats(t, s, "Bearer "+token)
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
			}
			var raw map[string]json.RawMessage
			if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
				t.Fatal(err)
			}
			if _, ok := raw["leaderboard"]; !ok {
				t.Fatal("leaderboard key must be present, null when opted out")
			}
			var got contributorStats
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if got.Schema != "hive.contributor.stats/v1" || got.Window != "all_time" || got.Contributor != me.GitHubUsername {
				t.Fatalf("envelope = %+v", got)
			}
			if got.TasksCompleted != tc.tasks || got.PRsOpened != tc.withPR || got.Tier.Name != tc.tier {
				t.Fatalf("counts/tier = %+v", got)
			}
			if len(got.Tier.Allows) == 0 {
				t.Fatal("tier.allows must not be empty")
			}
			if tc.wantNext == "" {
				if got.Tier.Next != nil {
					t.Fatalf("next = %+v, want null", got.Tier.Next)
				}
			} else {
				if got.Tier.Next == nil || got.Tier.Next.Name != tc.wantNext || len(got.Tier.Next.Requires) == 0 {
					t.Fatalf("next = %+v", got.Tier.Next)
				}
				for k, v := range tc.wantProgress {
					if got.Tier.Next.Progress[k] != v {
						t.Fatalf("progress[%s] = %d, want %d", k, got.Tier.Next.Progress[k], v)
					}
				}
			}
			if tc.wantNullLB {
				if got.Leaderboard != nil || string(raw["leaderboard"]) != "null" {
					t.Fatalf("leaderboard = %s, want null", raw["leaderboard"])
				}
				return
			}
			if got.Leaderboard == nil || got.Leaderboard.Rank != tc.wantRank || got.Leaderboard.Of != tc.wantOf || !got.Leaderboard.OptedIn {
				t.Fatalf("leaderboard = %+v, want rank %d of %d", got.Leaderboard, tc.wantRank, tc.wantOf)
			}
		})
	}
}

// The token picks the contributor: two callers get their own documents and
// there is no parameter that selects someone else.
func TestContributorStatsAuthScoping(t *testing.T) {
	setupContributeEnv(t)
	s := NewServer(0, slog.Default())
	s.registerContributeRoutes()
	alice, aliceToken := createContributorProfile("alice")
	alice.TasksCompleted = 7
	bob, bobToken := createContributorProfile("bob")
	bob.TasksCompleted = 2
	for _, p := range []*ContributorProfile{alice, bob} {
		if err := saveContributorProfile(p); err != nil {
			t.Fatal(err)
		}
	}
	revoked, revokedToken := createContributorProfile("mallory")
	revoked.TrustTier = contributorTierRevoked
	if err := saveContributorProfile(revoked); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, auth, target string
		wantCode, wantTask int
	}{
		{"alice token", "Bearer " + aliceToken, "alice", http.StatusOK, 7},
		{"bob token", "Bearer " + bobToken, "bob", http.StatusOK, 2},
		{"no header", "", "", http.StatusUnauthorized, 0},
		{"bad token", "Bearer nope", "", http.StatusUnauthorized, 0},
		{"revoked contributor", "Bearer " + revokedToken, "", http.StatusUnauthorized, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/contributor/me/stats?contributor=alice&login=alice", nil)
			if tc.auth != "" {
				req.Header.Set("Authorization", tc.auth)
			}
			rec := httptest.NewRecorder()
			s.mux.ServeHTTP(rec, req)
			if rec.Code != tc.wantCode {
				t.Fatalf("status %d, want %d: %s", rec.Code, tc.wantCode, rec.Body.String())
			}
			if tc.wantCode != http.StatusOK {
				return
			}
			var got contributorStats
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if got.Contributor != tc.target || got.TasksCompleted != tc.wantTask {
				t.Fatalf("got %s with %d tasks, want %s with %d", got.Contributor, got.TasksCompleted, tc.target, tc.wantTask)
			}
		})
	}
}

func TestContributorStatsCacheSixtySeconds(t *testing.T) {
	setupContributeEnv(t)
	s := NewServer(0, slog.Default())
	s.registerContributeRoutes()
	p, token := createContributorProfile("cacheme")
	p.TasksCompleted = 1
	if err := saveContributorProfile(p); err != nil {
		t.Fatal(err)
	}
	clock := time.Now()
	contributorStatsNow = func() time.Time { return clock }
	t.Cleanup(func() { contributorStatsNow = time.Now })

	tasks := func() int {
		var got contributorStats
		rec := getContributorStats(t, s, "Bearer "+token)
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		return got.TasksCompleted
	}
	if n := tasks(); n != 1 {
		t.Fatalf("first read = %d", n)
	}
	p.TasksCompleted = 2
	if err := saveContributorProfile(p); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(contributorStatsCacheTTL - time.Second)
	if n := tasks(); n != 1 {
		t.Fatalf("read inside the window = %d, want the cached 1", n)
	}
	clock = clock.Add(2 * time.Second)
	if n := tasks(); n != 2 {
		t.Fatalf("read after the window = %d, want 2", n)
	}
}
