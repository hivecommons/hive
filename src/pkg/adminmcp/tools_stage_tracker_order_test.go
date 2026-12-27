package adminmcp

import (
	"encoding/json"
	"slices"
	"testing"
	"time"
)

// TestStageTrackerReadStageSortsAndGroups holds stage_tracker_read to the
// Activity monitor's stage-based sorts and its Group control.
func TestStageTrackerReadStageSortsAndGroups(t *testing.T) {
	now := time.Date(2026, 12, 26, 15, 0, 0, 0, time.UTC)
	raw := `{
	  "items": [
	    {"repo": "a/b", "number": 1, "kind": "pr", "stage": 80, "author": "bob", "finisher": "hive", "modifiers": [],
	     "simple": {"stage": "Merge queue"}, "merge_train": {"position": 2}, "created_at": "2026-12-20T15:00:00Z", "stage_since": "2026-12-26T14:00:00Z"},
	    {"repo": "a/b", "number": 2, "kind": "pr", "stage": 80, "author": "ann", "finisher": "person", "modifiers": [],
	     "simple": {"stage": "Merge queue"}, "merge_train": {"position": 1}, "created_at": "2026-12-25T15:00:00Z", "stage_since": "2026-12-26T14:30:00Z"},
	    {"repo": "a/c", "number": 3, "kind": "issue", "stage": 50, "author": "zoe", "finisher": "person", "modifiers": [],
	     "simple": {"stage": "CI"}, "linked_prs": [{"number": 9, "author": "Bob", "finisher": "elsewhere"}],
	     "created_at": "2026-12-24T15:00:00Z", "stage_since": "2026-12-26T12:00:00Z"},
	    {"repo": "a/b", "number": 4, "kind": "pr", "stage": 50, "author": "cat", "finisher": "hive", "modifiers": ["needs-rebase"],
	     "simple": {"stage": "CI"}, "first_commit_at": "2026-12-22T15:00:00Z", "created_at": "2026-12-26T13:00:00Z", "stage_since": "2026-12-26T13:00:00Z"},
	    {"repo": "a/c", "number": 5, "kind": "issue", "stage": 20, "author": "zoe", "claimant": {"login": "bob"}, "modifiers": [],
	     "simple": {"stage": "Claimed"}, "created_at": "2026-12-23T15:00:00Z", "stage_since": "2026-12-26T11:00:00Z"},
	    {"repo": "a/b", "number": 6, "kind": "issue", "stage": 10, "author": "", "finisher": "person", "modifiers": ["hold"],
	     "simple": {"stage": "CI", "marker": "hold"}, "created_at": "2026-12-01T15:00:00Z", "stage_since": "2026-12-02T15:00:00Z"}
	  ]
	}`
	var board map[string]any
	if err := json.Unmarshal([]byte(raw), &board); err != nil {
		t.Fatal(err)
	}
	read := func(name string, args map[string]any) (map[string]any, []int) {
		t.Helper()
		got, err := stageTrackerReadResultAt(board, args, now)
		if err != nil {
			t.Fatal(err)
		}
		if r, ok := got.(RefusalData); ok {
			t.Fatalf("%s: refused: %s", name, r.Reason)
		}
		out := got.(map[string]any)
		var nums []int
		for _, item := range out["items"].([]any) {
			nums = append(nums, intField(item.(map[string]any), "number"))
		}
		return out, nums
	}
	for _, tc := range []struct {
		name string
		args map[string]any
		want []int
	}{
		{"furthest", map[string]any{"sort": "furthest"}, []int{1, 2, 3, 4, 5, 6}},
		{"furthest asc", map[string]any{"sort": "furthest", "dir": "asc"}, []int{6, 5, 4, 3, 2, 1}},
		// The train decides in the merge queue; #4 counts from its first commit.
		{"progress", map[string]any{"sort": "progress"}, []int{2, 1, 4, 3, 5, 6}},
		{"progress asc", map[string]any{"sort": "progress", "dir": "asc"}, []int{5, 4, 3, 2, 1, 6}},
		// #3 ranks as the pull request that covers it, #5 has no finisher.
		{"finisher", map[string]any{"sort": "finisher"}, []int{1, 4, 5, 3, 2, 6}},
		{"finisher asc", map[string]any{"sort": "finisher", "dir": "asc"}, []int{2, 6, 3, 5, 1, 4}},
		// Lit in CI: attention (#4), plain (#3), held (#6); the rest keep the board order.
		{"column", map[string]any{"sort": "column", "column": "ci"}, []int{4, 3, 6, 1, 2, 5}},
		{"group repo", map[string]any{"group": "repo"}, []int{1, 2, 4, 6, 3, 5}},
		{"group repo by number", map[string]any{"group": "repo", "sort": "number"}, []int{6, 4, 2, 1, 5, 3}},
		{"group contributor", map[string]any{"group": "contributor"}, []int{1, 3, 5, 2, 4, 6}},
	} {
		if _, nums := read(tc.name, tc.args); !slices.Equal(nums, tc.want) {
			t.Fatalf("%s: items = %v, want %v", tc.name, nums, tc.want)
		}
	}

	out, _ := read("groups", map[string]any{"group": "contributor", "kind": "pr"})
	if got, _ := json.Marshal(out["groups"]); string(got) != `[{"count":1,"name":"ann","needs_attention":0},{"count":1,"name":"bob","needs_attention":0},{"count":1,"name":"cat","needs_attention":1}]` {
		t.Fatalf("groups = %s", got)
	}
	if out, _ := read("no group", map[string]any{}); out["groups"] != nil {
		t.Fatalf("groups without group = %v", out["groups"])
	}

	for _, bad := range []map[string]any{
		{"sort": "column"}, {"column": "CI"}, {"sort": "progress", "column": "CI"}, {"sort": "column", "column": "On hold"}, {"group": "stage"},
	} {
		got, err := stageTrackerReadResultAt(board, bad, now)
		if err != nil {
			t.Fatal(err)
		}
		if r, ok := got.(RefusalData); !ok || r.Kind != RefusalKindInvalidArgument {
			t.Fatalf("args %v: result = %#v, want an invalid_argument refusal", bad, got)
		}
	}
}
