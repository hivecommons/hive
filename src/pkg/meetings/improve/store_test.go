package improve

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestStorePersistsAndReloads(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), FileName)
	st, err := NewStore(path, StoreOptions{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	st.RecordTurn(Signal{Intent: IntentQuestion, Question: "  How do I deploy?  ", Outcome: OutcomeGap})
	st.RecordTurn(Signal{At: now.Add(-time.Hour), Intent: IntentQuestion, Question: "second", Repeated: true})
	st.AddFiled(Filed{Ref: Ref{Repo: "o/r", Number: 7}, Theme: "x", Title: "betty-improve: x", FiledAt: now})
	if err := st.Flush(); err != nil {
		t.Fatal(err)
	}
	again, err := NewStore(path, StoreOptions{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if again.SignalCount() != 2 {
		t.Fatalf("signals = %d", again.SignalCount())
	}
	sigs := again.SignalsSince(now.Add(-2 * time.Hour))
	if len(sigs) != 2 || sigs[1].Question != "how do i deploy" {
		t.Fatalf("reloaded signals %+v", sigs)
	}
	if f := again.Filed(); len(f) != 1 || f[0].Ref.Number != 7 || f[0].Status() != StateOpen {
		t.Fatalf("reloaded filed %+v", f)
	}
}

func TestStoreMissingAndCorruptFiles(t *testing.T) {
	dir := t.TempDir()
	st, err := NewStore(filepath.Join(dir, "missing.json"), StoreOptions{})
	if err != nil || st == nil {
		t.Fatalf("missing file: %v", err)
	}
	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStore(bad, StoreOptions{}); err == nil {
		t.Fatal("corrupt store must be an error, not silently empty")
	}
}

func TestStorePrunesAndBounds(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	st, err := NewStore("", StoreOptions{MaxSignals: 3, Retention: 24 * time.Hour, MaxFiled: 2,
		Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		st.RecordTurn(Signal{At: now.Add(time.Duration(i) * time.Minute), Intent: IntentChat})
	}
	if st.SignalCount() != 3 {
		t.Fatalf("signal cap: %d", st.SignalCount())
	}
	st.RecordTurn(Signal{At: now.Add(-48 * time.Hour), Intent: IntentChat})
	if st.SignalCount() != 3 {
		t.Fatalf("retention drop: %d", st.SignalCount())
	}
	for i := 0; i < 4; i++ {
		st.AddFiled(Filed{Ref: Ref{Repo: "o/r", Number: i + 1}, FiledAt: now})
	}
	if n := len(st.Filed()); n != 2 {
		t.Fatalf("filed cap: %d", n)
	}
	st.UpdateFiled(Filed{Ref: Ref{Repo: "o/r", Number: 4}, Theme: "t", FiledAt: now})
	if got := st.Filed()[1]; got.Theme != "t" {
		t.Fatalf("UpdateFiled did not replace by Ref: %+v", got)
	}
}

func TestStoreRecordTurnDefaults(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	st, _ := NewStore("", StoreOptions{Now: func() time.Time { return now }})
	st.RecordTurn(Signal{Question: "x"})
	sigs := st.SignalsSince(now.Add(-time.Minute))
	if len(sigs) != 1 || !sigs[0].At.Equal(now) || sigs[0].Outcome != OutcomeAnswered {
		t.Fatalf("defaults: %+v", sigs)
	}
}

func TestStoreLoadsOldVersionFile(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), FileName)
	data, _ := json.Marshal(storeFile{Version: fileVersion, Signals: []Signal{{At: now, Intent: IntentChat}}})
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := NewStore(path, StoreOptions{Now: func() time.Time { return now }})
	if err != nil || st.SignalCount() != 1 {
		t.Fatalf("load: %v %d", err, st.SignalCount())
	}
}
