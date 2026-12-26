package adminmcp

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestStageTrackerReadMonitorFilters holds stage_tracker_read to the Activity
// monitor toolbar: each control has an argument that picks the same items.
func TestStageTrackerReadMonitorFilters(t *testing.T) {
	now := time.Date(2026, 12, 26, 15, 0, 0, 0, time.UTC)
	raw := `{
	  "stages": [{"number": 10, "slug": "actionable", "label": "Actionable", "dwell_seconds": 86400},
	             {"number": 50, "slug": "review", "label": "Review", "dwell_seconds": 86400}],
	  "items": [
	    {"repo": "a/b", "number": 1, "kind": "issue", "title": "old bug", "stage": 10, "author": "alice", "author_kind": "human",
	     "labels": ["bug", "role/docs"], "modifiers": [], "simple": {"stage": "Actionable", "needs_decision": false},
	     "created_at": "2026-12-16T15:00:00Z", "stage_since": "2026-12-26T14:50:00Z"},
	    {"repo": "a/b", "number": 2, "kind": "issue", "title": "covered", "stage": 50, "author": "bob", "author_kind": "clanker",
	     "labels": ["bug", "role/ci"], "modifiers": [], "simple": {"stage": "CI", "needs_decision": false, "pr": 3},
	     "linked_prs": [{"number": 3, "last_operator_action": {"action": "approve", "state": "waiting", "at": "2026-12-26T13:00:00Z"}}],
	     "created_at": "2026-12-20T15:00:00Z", "stage_since": "2026-12-26T13:00:00Z"},
	    {"repo": "a/b", "number": 3, "kind": "pr", "title": "the fix", "stage": 50, "author": "bob", "author_kind": "clanker",
	     "labels": [], "modifiers": [], "simple": {"stage": "CI", "needs_decision": false}, "nested_under": 2,
	     "created_at": "2026-12-26T13:00:00Z", "first_commit_at": "2026-12-24T15:00:00Z", "stage_since": "2026-12-26T13:00:00Z"},
	    {"repo": "a/c", "number": 4, "kind": "pr", "title": "asks", "stage": 85, "author": "hive-bot", "author_kind": "hive",
	     "labels": ["needs-human"], "modifiers": ["needs-decision"], "simple": {"stage": "Merge queue", "needs_decision": true},
	     "waiting_on_you": true, "wait_kind": "needs-decision",
	     "created_at": "2026-12-26T14:30:00Z", "stage_since": "2026-12-26T14:40:00Z"},
	    {"repo": "a/c", "number": 5, "kind": "issue", "title": "held", "stage": 10, "author": "alice", "author_kind": "human",
	     "labels": ["hold"], "modifiers": ["hold"], "simple": {"stage": "Actionable", "needs_decision": false, "marker": "hold"},
	     "created_at": "2026-12-23T15:00:00Z", "stage_since": "2026-12-23T15:00:00Z"}
	  ]
	}`
	var board map[string]any
	if err := json.Unmarshal([]byte(raw), &board); err != nil {
		t.Fatal(err)
	}
	list := func(v ...any) []any { return v }
	for _, tc := range []struct {
		name string
		args map[string]any
		want []int
	}{
		{"opened_since 24h", map[string]any{"opened_since": "24h"}, []int{3, 4}},
		{"opened_since 7d", map[string]any{"opened_since": "7d"}, []int{2, 3, 4, 5}},
		{"opened_since time", map[string]any{"opened_since": "2026-12-26T09:15:00-05:00"}, []int{4}},
		{"sort newest", map[string]any{"sort": "newest"}, []int{4, 3, 5, 2, 1}},
		{"sort newest asc", map[string]any{"sort": "newest", "dir": "asc"}, []int{1, 2, 5, 3, 4}},
		{"sort waiting", map[string]any{"sort": "waiting"}, []int{4, 2, 3, 1, 5}},
		{"sort number", map[string]any{"sort": "number"}, []int{5, 4, 3, 2, 1}},
		{"stages", map[string]any{"stages": list("ci", "Needs decision")}, []int{2, 3, 4}},
		{"stages on hold", map[string]any{"stages": list("On hold")}, []int{5}},
		{"held is not its chevron", map[string]any{"stages": list("Actionable")}, []int{1}},
		{"labels of one family", map[string]any{"labels": list("role/docs", "ROLE/CI")}, []int{1, 2}},
		{"labels of two families", map[string]any{"labels": list("bug", "role/ci")}, []int{2}},
		{"author_kind", map[string]any{"author_kind": "clanker"}, []int{2, 3}},
		{"filed_by", map[string]any{"filed_by": "@Alice"}, []int{1, 5}},
		{"needs_attention", map[string]any{"needs_attention": true}, []int{4, 5}},
		{"needs_attention false", map[string]any{"needs_attention": false}, []int{1, 2, 3}},
		{"your_turn decisions", map[string]any{"your_turn": "decisions"}, []int{4}},
		{"your_turn triage", map[string]any{"your_turn": "triage"}, nil},
		{"decisions awaiting", map[string]any{"decisions": "awaiting"}, []int{4}},
		{"decisions acted", map[string]any{"decisions": "acted"}, []int{2}},
		{"decisions stuck", map[string]any{"decisions": "stuck"}, []int{2}},
		// An issue a pull request covers is as old as that pull request, and a
		// pull request counts from its first commit: #2 and #3 are 2 days old.
		{"age 1d", map[string]any{"age": "1d"}, []int{1, 2, 3, 5}},
		{"age 1w", map[string]any{"age": "1w"}, []int{1}},
		{"age stage-1h", map[string]any{"age": "stage-1h"}, []int{2, 3, 5}},
		{"age stale", map[string]any{"age": "stale"}, []int{5}},
		{"filters combine", map[string]any{"opened_since": "24h", "kind": "pr", "author_kind": "hive"}, []int{4}},
	} {
		got, err := stageTrackerReadResultAt(board, tc.args, now)
		if err != nil {
			t.Fatal(err)
		}
		out, ok := got.(map[string]any)
		if !ok {
			t.Fatalf("%s: result = %#v", tc.name, got)
		}
		var nums []int
		for _, item := range out["items"].([]any) {
			nums = append(nums, intField(item.(map[string]any), "number"))
		}
		if !slices.Equal(nums, tc.want) {
			t.Fatalf("%s: items = %v, want %v", tc.name, nums, tc.want)
		}
		if out["matched"] != len(tc.want) || out["total_items"] != 5 {
			t.Fatalf("%s: matched = %v, total_items = %v", tc.name, out["matched"], out["total_items"])
		}
	}

	got, err := stageTrackerReadResultAt(board, map[string]any{"number": float64(3)}, now)
	if err != nil {
		t.Fatal(err)
	}
	row := got.(map[string]any)["items"].([]any)[0].(map[string]any)
	if row["created_at"] != "2026-12-26T13:00:00Z" || row["first_commit_at"] != "2026-12-24T15:00:00Z" || row["stage_chip"] != "CI" {
		t.Fatalf("summary row: created_at=%v first_commit_at=%v stage_chip=%v", row["created_at"], row["first_commit_at"], row["stage_chip"])
	}
	for _, raw := range board["items"].([]any) {
		if _, ok := raw.(map[string]any)["stage_chip"]; ok {
			t.Fatal("the read wrote stage_chip into the board it was given")
		}
	}

	for _, bad := range []map[string]any{
		{"stages": list("Soaking")}, {"stages": "CI"}, {"labels": "bug"}, {"author_kind": "bot"}, {"needs_attention": "yes"},
		{"your_turn": "all"}, {"decisions": "any"}, {"age": "new-1d"}, {"opened_since": "yesterday"}, {"opened_since": "-1h"},
		{"sort": "oldest"}, {"sort": "newest", "dir": "up"}, {"dir": "asc"}, {"filed_by": float64(7)},
	} {
		got, err := stageTrackerReadResultAt(board, bad, now)
		if err != nil {
			t.Fatal(err)
		}
		if r, ok := got.(RefusalData); !ok || r.Kind != RefusalKindInvalidArgument {
			t.Fatalf("args %v: result = %#v, want an invalid_argument refusal", bad, got)
		}
	}

	schema := stageTrackerReadSchema()
	for _, arg := range []string{"stages", "labels", "author_kind", "filed_by", "needs_attention", "your_turn", "decisions", "age", "opened_since", "sort", "dir"} {
		prop, _ := schema[arg].(map[string]any)
		if desc, _ := prop["description"].(string); strings.TrimSpace(desc) == "" {
			t.Fatalf("stage_tracker_read does not describe %q", arg)
		}
	}
}
