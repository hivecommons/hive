package dashboard

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

// hivecommons/hive#22331: the relay's per-role token usage is client input.
// Only executor, prewalk and advisor survive, each count only as a
// non-negative integer, and a malformed usage never fails the frame.
func TestTaskTokenUsage_Normalization(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want *TaskTokenUsage
	}{
		{
			name: "all roles",
			in:   `{"executor":{"input":1,"output":2,"cache_read":3,"cache_write":4},"prewalk":{"input":5,"output":6,"cache_read":7,"cache_write":8},"advisor":{"input":9,"output":10,"cache_read":11,"cache_write":12}}`,
			want: &TaskTokenUsage{
				Executor: &TaskTokenCounts{Input: 1, Output: 2, CacheRead: 3, CacheWrite: 4},
				Prewalk:  &TaskTokenCounts{Input: 5, Output: 6, CacheRead: 7, CacheWrite: 8},
				Advisor:  &TaskTokenCounts{Input: 9, Output: 10, CacheRead: 11, CacheWrite: 12},
			},
		},
		{
			name: "unknown role keys are dropped",
			in:   `{"executor":{"input":1},"planner":{"input":99},"subagent":{"output":5}}`,
			want: &TaskTokenUsage{Executor: &TaskTokenCounts{Input: 1}},
		},
		{
			name: "negative, fractional, string and null counts are dropped",
			in:   `{"executor":{"input":-1,"output":2.5,"cache_read":"3","cache_write":null},"advisor":{"input":7,"output":-2,"cost":1.5,"model":"x"}}`,
			want: &TaskTokenUsage{Advisor: &TaskTokenCounts{Input: 7}},
		},
		{name: "a role that is not an object is dropped", in: `{"executor":"lots","prewalk":[1,2]}`, want: nil},
		{name: "usage that is not an object is dropped", in: `"junk"`, want: nil},
		{name: "empty object is unknown", in: `{}`, want: nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var msg WSMessage
			if err := json.Unmarshal([]byte(`{"type":"task_complete","task_id":"t1","usage":`+tc.in+`}`), &msg); err != nil {
				t.Fatalf("a malformed usage must not fail the frame: %v", err)
			}
			if msg.TaskID != "t1" {
				t.Fatalf("the rest of the frame must still decode, got task_id %q", msg.TaskID)
			}
			if got := msg.Usage.normalized(); !reflect.DeepEqual(got, tc.want) {
				gj, _ := json.Marshal(got)
				wj, _ := json.Marshal(tc.want)
				t.Errorf("usage = %s, want %s", gj, wj)
			}
		})
	}
}

func TestTaskTokenUsage_AbsentIsUnknown(t *testing.T) {
	var msg WSMessage
	if err := json.Unmarshal([]byte(`{"type":"task_failed","task_id":"t2"}`), &msg); err != nil {
		t.Fatal(err)
	}
	if msg.Usage != nil || msg.Usage.normalized() != nil {
		t.Fatalf("a relay that sends no usage must leave it unknown, got %+v", msg.Usage)
	}
}

// The usage a relay sent reaches the run log intact, and a run without usage
// has no usage key at all (unknown, never zeros).
func TestTaskRunLog_UsageRoundTrip(t *testing.T) {
	path := scratchRunLog(t)
	var hub *ContributeWSHub

	var withUsage WSMessage
	if err := json.Unmarshal([]byte(`{"type":"task_complete","task_id":"u-1","usage":{"executor":{"input":100,"output":20,"cache_read":3000,"cache_write":40},"advisor":{"input":5,"output":1,"cache_read":0,"cache_write":0},"bogus":{"input":1}}}`), &withUsage); err != nil {
		t.Fatal(err)
	}
	var without WSMessage
	if err := json.Unmarshal([]byte(`{"type":"task_failed","task_id":"u-2"}`), &without); err != nil {
		t.Fatal(err)
	}
	hub.appendTaskRun(TaskRunRecord{TaskID: withUsage.TaskID, Username: "alice", Backend: "omp", Outcome: "completed", Usage: withUsage.Usage.normalized()})
	hub.appendTaskRun(TaskRunRecord{TaskID: without.TaskID, Username: "alice", Backend: "codex", Outcome: "failed", Usage: without.Usage.normalized()})

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 {
		t.Fatalf("want 2 records, got %d: %s", len(lines), data)
	}
	if strings.Contains(lines[1], `"usage"`) {
		t.Errorf("a run without usage must not store one: %s", lines[1])
	}
	if strings.Contains(lines[0], "bogus") || strings.Contains(lines[0], `"prewalk"`) {
		t.Errorf("only reported, known roles may be stored: %s", lines[0])
	}

	recs, err := readTaskRunsForUser(path, "alice", 0, 0)
	if err != nil {
		t.Fatalf("read runs: %v", err)
	}
	byID := map[string]TaskRunRecord{}
	for _, r := range recs {
		byID[r.TaskID] = r
	}
	want := &TaskTokenUsage{
		Executor: &TaskTokenCounts{Input: 100, Output: 20, CacheRead: 3000, CacheWrite: 40},
		Advisor:  &TaskTokenCounts{Input: 5, Output: 1},
	}
	if got := byID["u-1"].Usage; !reflect.DeepEqual(got, want) {
		gj, _ := json.Marshal(got)
		t.Errorf("round-tripped usage = %s", gj)
	}
	if got := byID["u-2"].Usage; got != nil {
		t.Errorf("a run without usage must read back as unknown, got %+v", got)
	}
}
