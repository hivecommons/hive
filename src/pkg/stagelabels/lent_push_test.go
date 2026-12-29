package stagelabels

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// hivecommons/hive#25022: the refused-lent-push head is stored per PR,
// marks the store dirty only on a change, persists, and clears with "".
func TestSetLentPushRefusedHead(t *testing.T) {
	now := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "s.json")
	st := NewStore(path, func() time.Time { return now })
	key := Key("o/r", 1)

	if st.SetLentPushRefusedHead(key, "abc") {
		t.Fatal("SetLentPushRefusedHead on an unknown key reported a record")
	}

	st.Observe(key, ReturnedToContributor, "check-failing:unit")
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	if !st.SetLentPushRefusedHead(key, "abc") {
		t.Fatal("SetLentPushRefusedHead on a known key reported no record")
	}
	if !st.Dirty() {
		t.Fatal("setting a new refused head did not mark the store dirty")
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}

	if !st.SetLentPushRefusedHead(key, "abc") || st.Dirty() {
		t.Fatal("re-setting the same refused head must report the record and leave the store clean")
	}

	re := NewStore(path, nil)
	if err := re.Load(); err != nil {
		t.Fatal(err)
	}
	if r, _ := re.Get(key); r.LentPushRefusedHead != "abc" {
		t.Fatalf("persisted LentPushRefusedHead = %q, want abc", r.LentPushRefusedHead)
	}

	if !st.SetLentPushRefusedHead(key, "") {
		t.Fatal("clearing the refused head reported no record")
	}
	if r, _ := st.Get(key); r.LentPushRefusedHead != "" {
		t.Fatalf("cleared LentPushRefusedHead = %q, want empty", r.LentPushRefusedHead)
	}
}

// hivecommons/hive#28151: the needs-workflow-files report for one head is
// stored per PR, marks the store dirty, persists, and a zero report (a
// person's decision on the PR) clears it.
func TestSetLentPushWorkflows(t *testing.T) {
	now := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "s.json")
	st := NewStore(path, func() time.Time { return now })
	key := Key("o/r", 1)

	if st.SetLentPushWorkflows(key, LentPushWorkflows{Head: "abc"}) {
		t.Fatal("SetLentPushWorkflows on an unknown key reported a record")
	}

	st.Observe(key, ReturnedToContributor, "check-failing:coverage")
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	want := LentPushWorkflows{Head: "abc", Note: "needs-workflow-files: .github/workflows/ci.yml", At: now}
	if !st.SetLentPushWorkflows(key, want) {
		t.Fatal("SetLentPushWorkflows on a known key reported no record")
	}
	if !st.Dirty() {
		t.Fatal("storing the report did not mark the store dirty")
	}
	check := func(where string, got LentPushWorkflows) {
		if got.Head != want.Head || got.Note != want.Note || !got.At.Equal(want.At) {
			t.Fatalf("%s: LentPushWorkflows = %+v, want %+v", where, got, want)
		}
	}
	r, _ := st.Get(key)
	check("after SetLentPushWorkflows", r.LentPushWorkflows)
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}

	re := NewStore(path, nil)
	if err := re.Load(); err != nil {
		t.Fatal(err)
	}
	r, _ = re.Get(key)
	check("after Load", r.LentPushWorkflows)

	if !st.SetLentPushWorkflows(key, LentPushWorkflows{}) {
		t.Fatal("clearing the report reported no record")
	}
	if r, _ = st.Get(key); r.LentPushWorkflows != (LentPushWorkflows{}) {
		t.Fatalf("cleared LentPushWorkflows = %+v, want the zero value", r.LentPushWorkflows)
	}
}

// With no report held, nothing is written: the field is omitzero, so a PR
// never reported persists exactly the bytes it did before.
func TestLentPushWorkflowsOmitZero(t *testing.T) {
	data, err := json.Marshal(Record{Stage: ReturnedToContributor})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "lent_push_workflows") {
		t.Errorf("zero record writes lent_push_workflows: %s", data)
	}
}
