package hub

import (
	"encoding/json"
	"testing"

	"github.com/hivecommons/hive/pkg/hub/spoke"
)

// hivecommons/hive#20604: the hub leaderboard carries each clanker's MTTR
// and rework from the spokes, combining a clanker seen on several public
// hives and never mutating a spoke's registry row.
func TestMergeLeaderboardsClankerStats(t *testing.T) {
	payloads := []string{
		`{"leaderboard":[{"github_username":"alice","tasks_completed":5,"clanker_stats":{"all_time":{"n":3,"mttr_median_s":100,"rework_n":3,"rework_ci":3,"closed":1},"last_30d":{"n":1,"mttr_median_s":100}}},{"github_username":"bob","tasks_completed":1,"clanker_stats":{"all_time":{"n":2,"mttr_median_s":60}}}]}`,
		`{"leaderboard":[{"github_username":"alice","tasks_completed":2,"clanker_stats":{"all_time":{"n":1,"mttr_median_s":500,"rework_n":1,"rework_review":1}}}]}`,
		`{"leaderboard":[{"github_username":"alice","tasks_completed":1},{"github_username":"legacy","tasks_completed":2}]}`,
	}
	s := newTestHubServer("")
	for _, raw := range payloads {
		var p HeartbeatPayload
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			t.Fatal(err)
		}
		s.registry.Hives = append(s.registry.Hives, RegistryEntry{IsPublic: true, Leaderboard: p.Leaderboard})
	}
	s.registry.Hives = append(s.registry.Hives, RegistryEntry{IsPublic: false, Leaderboard: []LeaderboardEntry{
		{GitHubUsername: "alice", TasksCompleted: 1, ClankerStats: &spoke.ClankerStats{AllTime: spoke.ClankerStatsWindow{N: 100, MTTRMedianSeconds: 1}}},
	}})
	rows := map[string]LeaderboardEntry{}
	for _, row := range s.mergeLeaderboards() {
		rows[row.GitHubUsername] = row
	}
	alice := rows["alice"].ClankerStats
	if alice == nil || alice.AllTime.N != 4 || alice.AllTime.MTTRMedianSeconds != 200 || !alice.AllTime.Approximate ||
		alice.AllTime.ReworkCI != 3 || alice.AllTime.ReworkReview != 1 || alice.AllTime.Closed != 1 || alice.Last30d.N != 1 {
		t.Fatalf("alice = %+v", alice)
	}
	if bob := rows["bob"].ClankerStats; bob == nil || bob.AllTime.N != 2 || bob.AllTime.Approximate {
		t.Fatalf("bob = %+v", bob)
	}
	if rows["legacy"].ClankerStats != nil {
		t.Fatalf("legacy spoke grew stats: %+v", rows["legacy"].ClankerStats)
	}
	if first := s.registry.Hives[0].Leaderboard[0].ClankerStats; first.AllTime.N != 3 {
		t.Fatalf("registry row mutated by the merge: %+v", first)
	}
	if mergeClankerStats(nil, nil) != nil {
		t.Fatal("two absent sides must stay absent")
	}
}
