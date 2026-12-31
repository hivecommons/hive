package autobalance

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The Flow panel's change log (hivecommons/hive#28692, plan step 2): what
// Apply moved, kept for undo.

func flowChangeAt(id string, agents ...string) FlowChangeEntry {
	e := FlowChangeEntry{ID: id, At: flowNow, Who: "owner", Why: "138 items are in work, the target is at most 110."}
	for _, a := range agents {
		e.Changes = append(e.Changes, Change{Agent: a, Mode: "busy", From: "1h", To: "2h"})
	}
	return e
}

func TestFlowChangeLogRecordsListsAndUndoes(t *testing.T) {
	l := OpenFlowChangeLog("")
	l.Record(flowChangeAt("one", "strategist"))
	l.Record(flowChangeAt("two", "strategist", "scanner"))

	// Newest first, oldest past the window left out.
	got := l.Since(flowNow.Add(-time.Hour))
	if len(got) != 2 || got[0].ID != "two" || got[1].ID != "one" {
		t.Fatalf("Since = %+v, want two then one, newest first", got)
	}
	if older := l.Since(flowNow.Add(time.Minute)); len(older) != 0 {
		t.Errorf("Since(now+) = %d entries, want none", len(older))
	}

	if e, ok := l.Entry("two"); !ok || e.Undone || len(e.Changes) != 2 {
		t.Fatalf("Entry(two) = %+v, %v", e, ok)
	}
	if _, ok := l.Entry("nope"); ok {
		t.Error("Entry(nope) found")
	}

	if !l.MarkUndone("one", "owner", flowNow) {
		t.Fatal("MarkUndone(one) reported nothing")
	}
	e, _ := l.Entry("one")
	if !e.Undone || e.UndoneBy != "owner" || e.UndoneAt != flowNow {
		t.Errorf("after MarkUndone: %+v", e)
	}
	if l.MarkUndone("nope", "owner", flowNow) {
		t.Error("MarkUndone(nope) reported a change")
	}

	// An undone entry stays in the list: it is history, not work to undo.
	got = l.Since(flowNow.Add(-time.Hour))
	if len(got) != 2 || !got[1].Undone || got[0].Undone {
		t.Errorf("Since after undo = %+v", got)
	}
}

func TestFlowChangeLogKeepsWhatFits(t *testing.T) {
	l := OpenFlowChangeLog("")
	for i := 0; i < flowChangeMax+10; i++ {
		l.Record(flowChangeAt(itoa(i), "strategist"))
	}
	got := l.Since(flowNow.Add(-time.Hour))
	if len(got) != flowChangeMax {
		t.Fatalf("Since = %d entries, want the cap %d", len(got), flowChangeMax)
	}
	if got[0].ID != itoa(flowChangeMax+9) || got[len(got)-1].ID != itoa(10) {
		t.Errorf("kept the wrong ends: %s..%s", got[len(got)-1].ID, got[0].ID)
	}
}

func TestFlowChangeLogPersistsAndReloads(t *testing.T) {
	dir := t.TempDir()
	l := OpenFlowChangeLog(dir)
	l.Record(flowChangeAt("one", "strategist"))
	l.MarkUndone("one", "owner", flowNow)

	again := OpenFlowChangeLog(filepath.Join(dir, "nested"))
	if got := again.Since(flowNow.Add(-time.Hour)); len(got) != 0 {
		t.Fatalf("a directory that was never written holds %d entries", len(got))
	}
	if _, err := os.Stat(filepath.Join(dir, flowChangeFile)); err != nil {
		t.Fatalf("the log file was not written: %v", err)
	}
	reread := OpenFlowChangeLog(dir)
	e, ok := reread.Entry("one")
	if !ok || !e.Undone || e.Who != "owner" || len(e.Changes) != 1 || e.Changes[0].To != "2h" {
		t.Fatalf("reread = %+v, %v", e, ok)
	}
}

func TestFlowChangeLogPrunesOldEntries(t *testing.T) {
	l := OpenFlowChangeLog("")
	old := flowChangeAt("old", "strategist")
	old.At = flowNow.Add(-FlowChangeRetention - time.Hour)
	l.Record(old)
	if _, ok := l.Entry("old"); !ok {
		t.Fatal("the first entry is kept whatever its age")
	}
	// A new entry drops the ones past the retention: nobody can usefully undo
	// a change from a month before.
	l.Record(flowChangeAt("new", "strategist"))
	if _, ok := l.Entry("old"); ok {
		t.Error("an entry past the retention is kept")
	}
	if _, ok := l.Entry("new"); !ok {
		t.Error("the new entry was dropped")
	}
}

func TestFlowAdviceIDNamesThePlan(t *testing.T) {
	one := []Change{{Agent: "strategist", Mode: "busy", From: "1h", To: "2h"}}
	same := []Change{{Agent: "strategist", Mode: "busy", From: "1h", To: "2h"}}
	other := []Change{{Agent: "strategist", Mode: "busy", From: "1h", To: "3h"}}
	more := append(append([]Change{}, one...), Change{Agent: "scanner", Mode: "busy", From: "1h", To: "2h"})
	if FlowAdviceID(one) != FlowAdviceID(same) {
		t.Error("the same plan changed id")
	}
	ids := map[string]bool{FlowAdviceID(one): true, FlowAdviceID(other): true, FlowAdviceID(more): true, FlowAdviceID(nil): true}
	if len(ids) != 4 {
		t.Errorf("different plans share an id: %v", ids)
	}
}
