package dashboard

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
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

func putLeaderboardOptOut(t *testing.T, s *Server, authorization, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, "/api/v1/contributor/me/leaderboard-opt-out", strings.NewReader(body))
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	return rec
}

// The setter is the missing half of #25051 (#25179): a contributor with a
// registration token can flip their own opt-out, the profile keeps it, and
// the very next stats read answers leaderboard: null without waiting out the
// 60 s cache.
func TestContributorLeaderboardOptOutSetter(t *testing.T) {
	setupContributeEnv(t)
	s := NewServer(0, slog.Default())
	s.registerContributeRoutes()
	me, token := createContributorProfile("optme")
	me.TasksCompleted = 3
	if err := saveContributorProfile(me); err != nil {
		t.Fatal(err)
	}
	other, _ := createContributorProfile("optother")
	other.TasksCompleted = 1
	if err := saveContributorProfile(other); err != nil {
		t.Fatal(err)
	}
	revoked, revokedToken := createContributorProfile("optrevoked")
	revoked.TrustTier = contributorTierRevoked
	if err := saveContributorProfile(revoked); err != nil {
		t.Fatal(err)
	}

	// Warm the stats cache while listed, so the later null proves the setter
	// invalidated it rather than that it was never populated.
	rec := getContributorStats(t, s, "Bearer "+token)
	if rec.Code != http.StatusOK {
		t.Fatalf("stats status %d: %s", rec.Code, rec.Body.String())
	}
	var warm contributorStats
	if err := json.Unmarshal(rec.Body.Bytes(), &warm); err != nil {
		t.Fatal(err)
	}
	if warm.Leaderboard == nil {
		t.Fatal("precondition: a listed contributor must have a leaderboard position")
	}

	for _, tc := range []struct {
		name, auth, body string
		wantCode         int
	}{
		{"no header", "", `{"opt_out":true}`, http.StatusUnauthorized},
		{"bad token", "Bearer nope", `{"opt_out":true}`, http.StatusUnauthorized},
		{"revoked contributor", "Bearer " + revokedToken, `{"opt_out":true}`, http.StatusUnauthorized},
		{"missing opt_out", "Bearer " + token, `{}`, http.StatusBadRequest},
		{"non-boolean opt_out", "Bearer " + token, `{"opt_out":"yes"}`, http.StatusBadRequest},
		{"invalid JSON", "Bearer " + token, `not json`, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := putLeaderboardOptOut(t, s, tc.auth, tc.body)
			if rec.Code != tc.wantCode {
				t.Fatalf("status %d, want %d: %s", rec.Code, tc.wantCode, rec.Body.String())
			}
		})
	}
	// None of the rejected calls above may have flipped the field.
	if stored := findContributor(me.GitHubUsername); stored == nil || stored.LeaderboardOptOut {
		t.Fatal("a rejected request must not change the stored opt-out")
	}

	t.Run("opt out", func(t *testing.T) {
		rec := putLeaderboardOptOut(t, s, "Bearer "+token, `{"opt_out":true}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
		}
		var echo struct {
			LeaderboardOptOut bool `json:"leaderboard_opt_out"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &echo); err != nil || !echo.LeaderboardOptOut {
			t.Fatalf("echo = %s", rec.Body.String())
		}
		if stored := findContributor(me.GitHubUsername); stored == nil || !stored.LeaderboardOptOut {
			t.Fatal("the profile must keep the opt-out")
		}
		stats := getContributorStats(t, s, "Bearer "+token)
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(stats.Body.Bytes(), &raw); err != nil {
			t.Fatal(err)
		}
		if string(raw["leaderboard"]) != "null" {
			t.Fatalf("leaderboard = %s, want null immediately after opting out (cache invalidated)", raw["leaderboard"])
		}
	})

	t.Run("opt back in", func(t *testing.T) {
		rec := putLeaderboardOptOut(t, s, "Bearer "+token, `{"opt_out":false}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
		}
		if stored := findContributor(me.GitHubUsername); stored == nil || stored.LeaderboardOptOut {
			t.Fatal("the profile must clear the opt-out")
		}
		stats := getContributorStats(t, s, "Bearer "+token)
		var got contributorStats
		if err := json.Unmarshal(stats.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.Leaderboard == nil || !got.Leaderboard.OptedIn {
			t.Fatalf("leaderboard = %+v, want the listed position back", got.Leaderboard)
		}
	})

	// The setter is a read-modify-write through updateContributorProfile
	// (#24150), never a whole-profile save of the auth-time copy: a profile
	// write that lands while the caller is around (here a stats-style
	// TasksCompleted bump) must survive the opt-out, and the PUT must answer
	// 200 rather than a version-conflict 500.
	t.Run("concurrent profile write is preserved", func(t *testing.T) {
		fresh, err := loadContributorProfile(me.GitHubUsername)
		if err != nil || fresh == nil {
			t.Fatal(err)
		}
		fresh.TasksCompleted = 7
		if err := saveContributorProfile(fresh); err != nil {
			t.Fatal(err)
		}
		rec := putLeaderboardOptOut(t, s, "Bearer "+token, `{"opt_out":true}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d, want 200 after a concurrent version bump: %s", rec.Code, rec.Body.String())
		}
		stored := findContributor(me.GitHubUsername)
		if stored == nil || !stored.LeaderboardOptOut || stored.TasksCompleted != 7 {
			t.Fatalf("stored = %+v, want the opt-out plus the concurrent TasksCompleted=7", stored)
		}
	})
}
