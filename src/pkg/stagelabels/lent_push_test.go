package stagelabels

import (
	"path/filepath"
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
