package stagelabels

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// The workflow follow-up journal (hivecommons/hive#28727) is durable state
// beside the stage labels: the model-state visit is the key follow-ups
// deduplicate on, the journal flushes before any forge write, and the
// journalled label changes keep a follow-up's own writes from reading as a
// fresh action source on the next pass. These tests hold that contract
// inside the package that persists it.

const wfTestKey = "acme/widgets#77"

func wfTestNow() time.Time {
	return time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
}

// The first observation of a state starts visit 1, the same state on the
// same workflow declaration is the same visit, and only a new state on that
// declaration is a change that starts the next one.
func TestObserveWorkflowStateCountsVisitsPerState(t *testing.T) {
	st := NewStore("", nil)
	now := wfTestNow()

	prev, _ := st.Get(wfTestKey)
	visit, changed, _ := st.ObserveWorkflowState(wfTestKey, "triage", "h1", "review", prev, now)
	if visit != 1 || changed {
		t.Fatalf("first observation: visit %d changed %v, want 1 and false", visit, changed)
	}
	rec, ok := st.Get(wfTestKey)
	if !ok || rec.Workflow != "triage" || rec.WorkflowHash != "h1" || rec.WorkflowState != "review" || rec.WorkflowVisit != 1 {
		t.Fatalf("first observation: record %+v present %v", rec, ok)
	}
	if !rec.LastSeen.Equal(now) {
		t.Errorf("LastSeen %v, want %v", rec.LastSeen, now)
	}

	prev, _ = st.Get(wfTestKey)
	later := now.Add(time.Minute)
	visit, changed, _ = st.ObserveWorkflowState(wfTestKey, "triage", "h1", "review", prev, later)
	if visit != 1 || changed {
		t.Errorf("repeat observation: visit %d changed %v, want 1 and false", visit, changed)
	}
	rec, _ = st.Get(wfTestKey)
	if !rec.LastSeen.Equal(later) {
		t.Errorf("LastSeen %v, want %v", rec.LastSeen, later)
	}

	prev, _ = st.Get(wfTestKey)
	visit, changed, _ = st.ObserveWorkflowState(wfTestKey, "triage", "h1", "merged", prev, later.Add(time.Second))
	if visit != 2 || !changed {
		t.Errorf("state change: visit %d changed %v, want 2 and true", visit, changed)
	}
	rec, _ = st.Get(wfTestKey)
	if rec.WorkflowState != "merged" || rec.WorkflowVisit != 2 {
		t.Errorf("state change: record %+v", rec)
	}
}

// An out-of-order clock must not drag LastSeen backwards: the record keeps
// the latest time it was seen at.
func TestObserveWorkflowStateKeepsLaterLastSeen(t *testing.T) {
	st := NewStore("", nil)
	now := wfTestNow()
	prev, _ := st.Get(wfTestKey)
	st.ObserveWorkflowState(wfTestKey, "triage", "h1", "review", prev, now)
	prev, _ = st.Get(wfTestKey)
	st.ObserveWorkflowState(wfTestKey, "triage", "h1", "review", prev, now.Add(-time.Hour))
	rec, _ := st.Get(wfTestKey)
	if !rec.LastSeen.Equal(now) {
		t.Errorf("LastSeen %v, want the later %v", rec.LastSeen, now)
	}
}

// A nil store observes nothing, and an empty state is not a state visit:
// neither may create or advance a record.
func TestObserveWorkflowStateNilStoreAndEmptyState(t *testing.T) {
	var dead *Store
	if visit, changed, _ := dead.ObserveWorkflowState(wfTestKey, "triage", "h1", "review", Record{}, time.Time{}); visit != 0 || changed {
		t.Errorf("nil store: visit %d changed %v, want 0 and false", visit, changed)
	}
	st := NewStore("", nil)
	if visit, changed, _ := st.ObserveWorkflowState(wfTestKey, "triage", "h1", "", Record{}, time.Time{}); visit != 0 || changed {
		t.Errorf("empty state: visit %d changed %v, want 0 and false", visit, changed)
	}
	if _, ok := st.Get(wfTestKey); ok {
		t.Errorf("empty state created a record")
	}
}

// A re-declared workflow (new hash) starts a fresh visit even in the same
// state: it is not a state change, and the previous declaration's journal
// must not survive into it.
func TestObserveWorkflowStateNewDeclarationClearsJournal(t *testing.T) {
	st := NewStore("", nil)
	now := wfTestNow()
	prev, _ := st.Get(wfTestKey)
	st.ObserveWorkflowState(wfTestKey, "triage", "h1", "review", prev, now)
	if _, err := st.BeginWorkflowFollowUps(wfTestKey, []WorkflowFollowUp{{Key: "triage@h1#1:0:comment", Event: "on-review", Action: "comment", Params: map[string]string{"body": "hi"}, At: now}}); err != nil {
		t.Fatalf("begin follow-up: %v", err)
	}

	prev, _ = st.Get(wfTestKey)
	visit, changed, _ := st.ObserveWorkflowState(wfTestKey, "triage", "h2", "review", prev, now.Add(time.Minute))
	if changed {
		t.Errorf("new declaration reported a state change")
	}
	rec, _ := st.Get(wfTestKey)
	if visit != 2 || rec.WorkflowVisit != 2 || rec.WorkflowHash != "h2" {
		t.Errorf("new declaration: visit %d record %+v", visit, rec)
	}
	if len(rec.FollowUps) != 0 {
		t.Errorf("new declaration kept %d journalled follow-ups", len(rec.FollowUps))
	}
}

// Follow-ups are only admitted on a state visit: no store, no record, and a
// record the stage pass created without a workflow state are all refused.
func TestBeginWorkflowFollowUpsNeedsStateVisit(t *testing.T) {
	var dead *Store
	if _, err := dead.BeginWorkflowFollowUps(wfTestKey, nil); err == nil {
		t.Errorf("nil store: no error")
	}
	st := NewStore("", nil)
	if _, err := st.BeginWorkflowFollowUps(wfTestKey, nil); err == nil {
		t.Errorf("missing record: no error")
	}
	st.Observe(wfTestKey, ReviewPending, "ci")
	if _, err := st.BeginWorkflowFollowUps(wfTestKey, nil); err == nil {
		t.Errorf("record without workflow state: no error")
	}
}

// The journal admits each declaration once per visit: a replay of the same
// batch (a restart, a duplicate event) starts nothing, and the journal is
// durable across a reload of the store file.
func TestBeginWorkflowFollowUpsJournalsDeduplicatesAndPersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), StateFile)
	st := NewStore(path, nil)
	now := wfTestNow()

	prev, _ := st.Get(wfTestKey)
	st.ObserveWorkflowState(wfTestKey, "triage", "h1", "review", prev, now)

	first := []WorkflowFollowUp{
		{Key: "k1", Event: "on-review", Action: "add-label", Params: map[string]string{"label": "needs-human"}, At: now},
		{Key: "k2", Event: "on-review", Action: "comment", Params: map[string]string{"body": "hello"}},
	}
	started, err := st.BeginWorkflowFollowUps(wfTestKey, first)
	if err != nil {
		t.Fatalf("first batch: %v", err)
	}
	if !reflect.DeepEqual(started, []bool{true, true}) {
		t.Fatalf("first batch started %v, want [true true]", started)
	}

	replay := []WorkflowFollowUp{
		{Key: "k1", Event: "on-review", Action: "add-label", Params: map[string]string{"label": "needs-human"}},
		{Key: "k2", Event: "on-review", Action: "comment"},
		{Key: "k3", Event: "on-review", Action: "assign", Params: map[string]string{"user": "danathar"}},
	}
	started, err = st.BeginWorkflowFollowUps(wfTestKey, replay)
	if err != nil {
		t.Fatalf("replay batch: %v", err)
	}
	if !reflect.DeepEqual(started, []bool{false, false, true}) {
		t.Fatalf("replay batch started %v, want [false false true]", started)
	}
	rec, ok := st.Get(wfTestKey)
	if !ok || len(rec.FollowUps) != 3 {
		t.Fatalf("journal holds %d follow-ups, want 3", len(rec.FollowUps))
	}

	reloaded := NewStore(path, nil)
	if err := reloaded.Load(); err != nil {
		t.Fatalf("reload: %v", err)
	}
	again, _ := reloaded.Get(wfTestKey)
	if len(again.FollowUps) != 3 {
		t.Fatalf("reloaded journal holds %d follow-ups, want 3", len(again.FollowUps))
	}
	started, err = reloaded.BeginWorkflowFollowUps(wfTestKey, replay)
	if err != nil {
		t.Fatalf("reloaded replay: %v", err)
	}
	if !reflect.DeepEqual(started, []bool{false, false, false}) {
		t.Fatalf("reloaded replay started %v, want all false", started)
	}
}

// A single-declaration batch reports whether that declaration started, so a
// duplicate event and a restart both read as "already done".
func TestBeginWorkflowFollowUpReportsStartedOnce(t *testing.T) {
	st := NewStore("", nil)
	now := wfTestNow()
	prev, _ := st.Get(wfTestKey)
	st.ObserveWorkflowState(wfTestKey, "triage", "h1", "review", prev, now)

	started, err := st.BeginWorkflowFollowUps(wfTestKey, []WorkflowFollowUp{{Key: "k1", Event: "on-review", Action: "comment", At: now}})
	if err != nil || len(started) != 1 || !started[0] {
		t.Fatalf("first start: started %v err %v", started, err)
	}
	started, err = st.BeginWorkflowFollowUps(wfTestKey, []WorkflowFollowUp{{Key: "k1", Event: "on-review", Action: "comment", At: now}})
	if err != nil || len(started) != 1 || started[0] {
		t.Fatalf("replay start: started %v err %v, want [false] and nil", started, err)
	}
	rec, _ := st.Get(wfTestKey)
	if len(rec.FollowUps) != 1 {
		t.Fatalf("journal holds %d follow-ups, want 1", len(rec.FollowUps))
	}
}

// If the pre-write journal flush fails, no action starts. Its in-memory
// entries must read as failed so a later pass retries rather than skipping
// them as an admitted batch (#28727).
func TestBeginWorkflowFollowUpsSaveFailureMarksEntriesForRetry(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blocker, []byte("block the store parent"), 0o600); err != nil {
		t.Fatal(err)
	}
	st := NewStore(filepath.Join(blocker, StateFile), nil)
	now := wfTestNow()
	prev, _ := st.Get(wfTestKey)
	st.ObserveWorkflowState(wfTestKey, "triage", "h1", "review", prev, now)

	started, err := st.BeginWorkflowFollowUps(wfTestKey, []WorkflowFollowUp{{Key: "k1", Event: "on-review", Action: "comment", At: now}})
	if err == nil {
		t.Fatal("journal flush with a file as its parent directory succeeded")
	}
	if started != nil {
		t.Fatalf("failed journal flush started %v, want nil", started)
	}
	rec, _ := st.Get(wfTestKey)
	if len(rec.FollowUps) != 1 || !rec.FollowUps[0].Failed || rec.FollowUps[0].Error == "" {
		t.Fatalf("journal %+v, want the unflushed entry marked failed with its error", rec.FollowUps)
	}
}

// The journal must not alias the caller's params: the values journalled are
// the ones at flush time, whatever the caller does with its map afterwards.
func TestBeginWorkflowFollowUpsClonesParams(t *testing.T) {
	st := NewStore("", nil)
	now := wfTestNow()
	prev, _ := st.Get(wfTestKey)
	st.ObserveWorkflowState(wfTestKey, "triage", "h1", "review", prev, now)

	params := map[string]string{"label": "needs-human"}
	if _, err := st.BeginWorkflowFollowUps(wfTestKey, []WorkflowFollowUp{{Key: "k1", Event: "on-review", Action: "add-label", Params: params, At: now}}); err != nil {
		t.Fatalf("begin: %v", err)
	}
	params["label"] = "mutated-after-the-journal-flush"
	rec, _ := st.Get(wfTestKey)
	if len(rec.FollowUps) != 1 || rec.FollowUps[0].Params["label"] != "needs-human" {
		t.Fatalf("journal params %v, want the values at flush time", rec.FollowUps)
	}
}

// An admitted entry is journalled pending — journalled but not completed —
// and every completion note clears the mark: ran, held and failed each
// complete the entry. A crash between the journal flush and the forge write
// therefore leaves an entry a restarted process retries, not one it reads
// as already ran (#28727).
func TestBeginWorkflowFollowUpsMarksEntriesPending(t *testing.T) {
	path := filepath.Join(t.TempDir(), StateFile)
	st := NewStore(path, nil)
	now := wfTestNow()
	prev, _ := st.Get(wfTestKey)
	st.ObserveWorkflowState(wfTestKey, "triage", "h1", "review", prev, now)
	if _, err := st.BeginWorkflowFollowUps(wfTestKey, []WorkflowFollowUp{
		{Key: "k1", Event: "on-review", Action: "comment", At: now},
		{Key: "k2", Event: "on-review", Action: "add-label", At: now},
		{Key: "k3", Event: "on-review", Action: "assign", At: now},
	}); err != nil {
		t.Fatalf("begin: %v", err)
	}
	rec, _ := st.Get(wfTestKey)
	for _, e := range rec.FollowUps {
		if !e.Pending {
			t.Fatalf("journal entry %+v admitted without its pending mark", e)
		}
	}

	// The mark is durable: a restarted process still sees the batch as one
	// that never completed.
	reloaded := NewStore(path, nil)
	if err := reloaded.Load(); err != nil {
		t.Fatalf("reload: %v", err)
	}
	again, _ := reloaded.Get(wfTestKey)
	if len(again.FollowUps) != 3 {
		t.Fatalf("reloaded journal holds %d follow-ups, want 3", len(again.FollowUps))
	}
	for _, e := range again.FollowUps {
		if !e.Pending {
			t.Fatalf("reloaded entry %+v lost its pending mark", e)
		}
	}

	if err := reloaded.NoteWorkflowFollowUpRan(wfTestKey, "k1"); err != nil {
		t.Fatalf("ran: %v", err)
	}
	if err := reloaded.NoteWorkflowFollowUpHeld(wfTestKey, "k2"); err != nil {
		t.Fatalf("held: %v", err)
	}
	if err := reloaded.NoteWorkflowFollowUpFailed(wfTestKey, "k3", errors.New("transient forge error")); err != nil {
		t.Fatalf("failed: %v", err)
	}
	after, _ := reloaded.Get(wfTestKey)
	for _, e := range after.FollowUps {
		if e.Pending {
			t.Fatalf("completed entry still pending: %+v", e)
		}
	}
	if !after.FollowUps[2].Failed || after.FollowUps[2].Error != "transient forge error" {
		t.Fatalf("failed entry %+v, want its error kept for the retry", after.FollowUps[2])
	}
}

// Label effects fold onto one entry per label (case-insensitively), an
// assign marks a state change, and an action with no state footprint
// changes nothing.
func TestNoteWorkflowFollowUpChangeRecordsEffects(t *testing.T) {
	st := NewStore("", nil)
	now := wfTestNow()
	prev, _ := st.Get(wfTestKey)
	st.ObserveWorkflowState(wfTestKey, "triage", "h1", "review", prev, now)

	if err := st.NoteWorkflowFollowUpChange(wfTestKey, "add-label", map[string]string{"label": "Needs-Human"}); err != nil {
		t.Fatalf("add-label: %v", err)
	}
	if err := st.NoteWorkflowFollowUpChange(wfTestKey, "comment", nil); err != nil {
		t.Fatalf("comment: %v", err)
	}
	rec, _ := st.Get(wfTestKey)
	if len(rec.LabelChanges) != 1 || !rec.LabelChanges[0].Present || rec.LabelChanges[0].Label != "Needs-Human" {
		t.Fatalf("label changes %+v, want one present Needs-Human", rec.LabelChanges)
	}
	if rec.FollowUpStateChange {
		t.Fatalf("comment marked a state change")
	}

	if err := st.NoteWorkflowFollowUpChange(wfTestKey, "remove-label", map[string]string{"label": "needs-human"}); err != nil {
		t.Fatalf("remove-label: %v", err)
	}
	rec, _ = st.Get(wfTestKey)
	if len(rec.LabelChanges) != 1 || rec.LabelChanges[0].Present {
		t.Fatalf("label changes %+v, want one absent needs-human", rec.LabelChanges)
	}

	if err := st.NoteWorkflowFollowUpChange(wfTestKey, "assign", nil); err != nil {
		t.Fatalf("assign: %v", err)
	}
	rec, _ = st.Get(wfTestKey)
	if !rec.FollowUpStateChange {
		t.Fatalf("assign did not mark a state change")
	}
}

// A nil store records nothing, and a key with no record is an error rather
// than a silent no-op journal entry.
func TestNoteWorkflowFollowUpChangeNilStoreAndMissingKey(t *testing.T) {
	var dead *Store
	if err := dead.NoteWorkflowFollowUpChange(wfTestKey, "add-label", nil); err != nil {
		t.Errorf("nil store: %v", err)
	}
	st := NewStore("", nil)
	if err := st.NoteWorkflowFollowUpChange(wfTestKey, "add-label", nil); err == nil {
		t.Errorf("missing record: no error")
	}
}

// A held action is marked on its journal entry, so the durable record tells
// an action the write-back gate kept below the level from one that ran; the
// mark survives a reload and a missing record is an error, not a silent
// no-op.
func TestNoteWorkflowFollowUpHeldMarksTheEntry(t *testing.T) {
	path := filepath.Join(t.TempDir(), StateFile)
	st := NewStore(path, nil)
	now := wfTestNow()
	prev, _ := st.Get(wfTestKey)
	st.ObserveWorkflowState(wfTestKey, "triage", "h1", "review", prev, now)
	if _, err := st.BeginWorkflowFollowUps(wfTestKey, []WorkflowFollowUp{
		{Key: "k1", Event: "on-review", Action: "comment", At: now},
		{Key: "k2", Event: "on-review", Action: "add-label", Params: map[string]string{"label": "needs-human"}, At: now},
	}); err != nil {
		t.Fatalf("begin: %v", err)
	}

	var dead *Store
	if err := dead.NoteWorkflowFollowUpHeld(wfTestKey, "k1"); err != nil {
		t.Errorf("nil store: %v", err)
	}
	fresh := NewStore("", nil)
	if err := fresh.NoteWorkflowFollowUpHeld(wfTestKey, "k1"); err == nil {
		t.Errorf("missing record: no error")
	}

	if err := st.NoteWorkflowFollowUpHeld(wfTestKey, "k1"); err != nil {
		t.Fatalf("held: %v", err)
	}
	rec, _ := st.Get(wfTestKey)
	if len(rec.FollowUps) != 2 || !rec.FollowUps[0].Held || rec.FollowUps[1].Held {
		t.Fatalf("journal %+v, want only k1 held", rec.FollowUps)
	}

	reloaded := NewStore(path, nil)
	if err := reloaded.Load(); err != nil {
		t.Fatalf("reload: %v", err)
	}
	again, _ := reloaded.Get(wfTestKey)
	if len(again.FollowUps) != 2 || !again.FollowUps[0].Held {
		t.Fatalf("reloaded journal %+v, want k1 still held", again.FollowUps)
	}
}

// A stageless model state derives Stage None, and the stage pass strips the
// record to its remnant on every pass. The workflow journal keyed to the
// state visit survives that strip, a repeat observation in the same state
// changes nothing, and the transition out still reports a change (#28727).
func TestObserveWorkflowStateKeepsJournalAcrossStagelessPass(t *testing.T) {
	path := filepath.Join(t.TempDir(), StateFile)
	st := NewStore(path, nil)
	now := wfTestNow()
	prev, _ := st.Get(wfTestKey)
	st.ObserveWorkflowState(wfTestKey, "triage", "h1", "review", prev, now)
	if _, err := st.BeginWorkflowFollowUps(wfTestKey, []WorkflowFollowUp{
		{Key: "k1", Event: "on-review", Action: "comment", At: now},
	}); err != nil {
		t.Fatalf("begin: %v", err)
	}

	// The next pass: the snapshot is taken, then the stage pass derives
	// Stage None and strips the record to its remnant, then the workflow
	// observation runs.
	snapshot, _ := st.Get(wfTestKey)
	if tr := st.ObserveProgressHead(wfTestKey, "head", None, "stageless", true); tr.Changed {
		t.Fatalf("stageless pass reported a stage change: %+v", tr)
	}
	rec, ok := st.Get(wfTestKey)
	if !ok || rec.Stage != None || rec.WorkflowState != "review" || rec.WorkflowVisit != 1 || len(rec.FollowUps) != 1 {
		t.Fatalf("stageless strip lost the journal: record %+v present %v", rec, ok)
	}
	visit, changed, _ := st.ObserveWorkflowState(wfTestKey, "triage", "h1", "review", snapshot, now.Add(time.Minute))
	if visit != 1 || changed {
		t.Fatalf("repeat stageless observation: visit %d changed %v, want 1 and false", visit, changed)
	}
	rec, ok = st.Get(wfTestKey)
	if !ok || rec.WorkflowState != "review" || len(rec.FollowUps) != 1 {
		t.Fatalf("repeat stageless observation lost the journal: record %+v present %v", rec, ok)
	}

	// The transition out of the stageless state still fires follow-ups.
	snapshot, _ = st.Get(wfTestKey)
	st.ObserveProgressHead(wfTestKey, "head", None, "stageless", true)
	visit, changed, _ = st.ObserveWorkflowState(wfTestKey, "triage", "h1", "merged", snapshot, now.Add(2*time.Minute))
	if visit != 2 || !changed {
		t.Fatalf("exit from stageless state: visit %d changed %v, want 2 and true", visit, changed)
	}
	rec, _ = st.Get(wfTestKey)
	if rec.WorkflowState != "merged" || len(rec.FollowUps) != 0 {
		t.Fatalf("state change from stageless: record %+v", rec)
	}
}

// Forget is the one path that still drops the record outright. A workflow
// observation racing it restores the journal from the pre-pass snapshot
// rather than writing the deletion back, so the in-flight booking — and
// with it the audit trail — survives (#28727).
func TestObserveWorkflowStateRestoresJournalFromSnapshot(t *testing.T) {
	st := NewStore("", nil)
	now := wfTestNow()
	prev, _ := st.Get(wfTestKey)
	st.ObserveWorkflowState(wfTestKey, "triage", "h1", "review", prev, now)
	if _, err := st.BeginWorkflowFollowUps(wfTestKey, []WorkflowFollowUp{
		{Key: "k1", Event: "on-review", Action: "comment", At: now},
	}); err != nil {
		t.Fatalf("begin: %v", err)
	}

	snapshot, _ := st.Get(wfTestKey)
	st.Forget(wfTestKey)
	if _, ok := st.Get(wfTestKey); ok {
		t.Fatalf("forget kept the record: the fixture must exercise the drop")
	}
	visit, changed, _ := st.ObserveWorkflowState(wfTestKey, "triage", "h1", "review", snapshot, now.Add(time.Minute))
	if visit != 1 || changed {
		t.Fatalf("observation after forget: visit %d changed %v, want 1 and false", visit, changed)
	}
	rec, ok := st.Get(wfTestKey)
	if !ok || rec.WorkflowState != "review" || rec.WorkflowVisit != 1 || len(rec.FollowUps) != 1 {
		t.Fatalf("journal lost to the drop: record %+v present %v", rec, ok)
	}
}

// The sweeps' reconciler and the out-of-cycle stage-facts reconciler share
// the store but not per-Ref locks. The second observer of one transition
// must see the first one's advance: it reports no change, keeps the journal
// the first flushed, and cannot re-admit the same keys (#28727).
func TestObserveWorkflowStateSecondObserverSeesFirstAdvance(t *testing.T) {
	st := NewStore("", nil)
	now := wfTestNow()
	prev, _ := st.Get(wfTestKey)
	st.ObserveWorkflowState(wfTestKey, "triage", "h1", "review", prev, now)

	// Both reconcilers fetched their pre-pass snapshot at "review".
	snapshot, _ := st.Get(wfTestKey)
	// The sweep advances to "merged" and flushes its journal.
	visit, changed, _ := st.ObserveWorkflowState(wfTestKey, "triage", "h1", "merged", snapshot, now.Add(time.Minute))
	if visit != 2 || !changed {
		t.Fatalf("sweep advance: visit %d changed %v, want 2 and true", visit, changed)
	}
	if _, err := st.BeginWorkflowFollowUps(wfTestKey, []WorkflowFollowUp{
		{Key: "triage@h1#2:0:comment", Event: "on-merged", Action: "comment", At: now},
	}); err != nil {
		t.Fatalf("begin: %v", err)
	}
	// The stage-facts reconciler races in with the same snapshot.
	visit, changed, _ = st.ObserveWorkflowState(wfTestKey, "triage", "h1", "merged", snapshot, now.Add(2*time.Minute))
	if visit != 2 || changed {
		t.Fatalf("racing observer: visit %d changed %v, want 2 and false", visit, changed)
	}
	rec, _ := st.Get(wfTestKey)
	if len(rec.FollowUps) != 1 || rec.FollowUps[0].Key != "triage@h1#2:0:comment" {
		t.Fatalf("racing observer reset the journal: %+v", rec.FollowUps)
	}
	// The keys it would re-admit are duplicates now, not fresh entries.
	started, err := st.BeginWorkflowFollowUps(wfTestKey, []WorkflowFollowUp{
		{Key: "triage@h1#2:0:comment", Event: "on-merged", Action: "comment", At: now},
	})
	if err != nil || len(started) != 1 || started[0] {
		t.Fatalf("racing observer re-admitted its keys: started %v err %v", started, err)
	}
}

// A stale observer may arrive after another reconciler has already moved
// beyond its snapshot. It must transition from the store's newer state and
// visit, not rewind the journal and match an edge from its stale snapshot.
func TestObserveWorkflowStateStaleObserverUsesAheadBase(t *testing.T) {
	st := NewStore("", nil)
	now := wfTestNow()
	prev, _ := st.Get(wfTestKey)
	st.ObserveWorkflowState(wfTestKey, "triage", "h1", "review", prev, now)
	snapshot, _ := st.Get(wfTestKey)

	visit, changed, _ := st.ObserveWorkflowState(wfTestKey, "triage", "h1", "approved", snapshot, now.Add(time.Minute))
	if visit != 2 || !changed {
		t.Fatalf("first observer: visit %d changed %v, want 2 and true", visit, changed)
	}
	visit, changed, base := st.ObserveWorkflowState(wfTestKey, "triage", "h1", "merged", snapshot, now.Add(2*time.Minute))
	if visit != 3 || !changed || base.WorkflowState != "approved" {
		t.Fatalf("stale observer: visit %d changed %v base %q, want 3, true and approved", visit, changed, base.WorkflowState)
	}
	rec, _ := st.Get(wfTestKey)
	if rec.WorkflowState != "merged" || rec.WorkflowVisit != 3 {
		t.Fatalf("stale observer rewound the record: %+v", rec)
	}
}

// A failed action is marked on its journal entry with its error, the mark
// survives a reload, and the retry that ran clears it; a missing record is
// an error, not a silent no-op (#28727).
func TestNoteWorkflowFollowUpFailedAndRan(t *testing.T) {
	path := filepath.Join(t.TempDir(), StateFile)
	st := NewStore(path, nil)
	now := wfTestNow()
	prev, _ := st.Get(wfTestKey)
	st.ObserveWorkflowState(wfTestKey, "triage", "h1", "review", prev, now)
	if _, err := st.BeginWorkflowFollowUps(wfTestKey, []WorkflowFollowUp{
		{Key: "k1", Event: "on-review", Action: "comment", At: now},
		{Key: "k2", Event: "on-review", Action: "add-label", Params: map[string]string{"label": "needs-human"}, At: now},
	}); err != nil {
		t.Fatalf("begin: %v", err)
	}

	var dead *Store
	if err := dead.NoteWorkflowFollowUpFailed(wfTestKey, "k1", errors.New("boom")); err != nil {
		t.Errorf("nil store: %v", err)
	}
	if err := dead.NoteWorkflowFollowUpRan(wfTestKey, "k1"); err != nil {
		t.Errorf("nil store: %v", err)
	}
	fresh := NewStore("", nil)
	if err := fresh.NoteWorkflowFollowUpFailed(wfTestKey, "k1", errors.New("boom")); err == nil {
		t.Errorf("missing record: no error")
	}
	if err := fresh.NoteWorkflowFollowUpRan(wfTestKey, "k1"); err == nil {
		t.Errorf("missing record: no error")
	}

	if err := st.NoteWorkflowFollowUpFailed(wfTestKey, "k1", errors.New("transient forge error")); err != nil {
		t.Fatalf("failed: %v", err)
	}
	rec, _ := st.Get(wfTestKey)
	if len(rec.FollowUps) != 2 || !rec.FollowUps[0].Failed || rec.FollowUps[0].Error != "transient forge error" || rec.FollowUps[1].Failed {
		t.Fatalf("journal %+v, want only k1 failed with its error", rec.FollowUps)
	}

	reloaded := NewStore(path, nil)
	if err := reloaded.Load(); err != nil {
		t.Fatalf("reload: %v", err)
	}
	again, _ := reloaded.Get(wfTestKey)
	if len(again.FollowUps) != 2 || !again.FollowUps[0].Failed || again.FollowUps[0].Error != "transient forge error" {
		t.Fatalf("reloaded journal %+v, want k1 still failed", again.FollowUps)
	}

	if err := reloaded.NoteWorkflowFollowUpRan(wfTestKey, "k1"); err != nil {
		t.Fatalf("ran: %v", err)
	}
	after, _ := reloaded.Get(wfTestKey)
	if len(after.FollowUps) != 2 || after.FollowUps[0].Failed || after.FollowUps[0].Error != "" {
		t.Fatalf("journal %+v, want k1's failure cleared", after.FollowUps)
	}
}

// The whole journal — visit, follow-ups, label changes and the state-change
// mark — is persisted state: a restarted process reads the same record and
// draws the same conclusions from it.
func TestWorkflowFollowUpJournalSurvivesReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), StateFile)
	st := NewStore(path, nil)
	now := wfTestNow()
	prev, _ := st.Get(wfTestKey)
	st.ObserveWorkflowState(wfTestKey, "triage", "h1", "review", prev, now)
	if _, err := st.BeginWorkflowFollowUps(wfTestKey, []WorkflowFollowUp{{Key: "k1", Event: "on-review", Action: "add-label", Params: map[string]string{"label": "needs-human"}, At: now}}); err != nil {
		t.Fatalf("begin: %v", err)
	}
	if err := st.NoteWorkflowFollowUpChange(wfTestKey, "add-label", map[string]string{"label": "needs-human"}); err != nil {
		t.Fatalf("add-label: %v", err)
	}
	if err := st.NoteWorkflowFollowUpChange(wfTestKey, "assign", nil); err != nil {
		t.Fatalf("assign: %v", err)
	}

	reloaded := NewStore(path, nil)
	if err := reloaded.Load(); err != nil {
		t.Fatalf("reload: %v", err)
	}
	rec, ok := reloaded.Get(wfTestKey)
	if !ok || rec.Workflow != "triage" || rec.WorkflowState != "review" || rec.WorkflowVisit != 1 {
		t.Fatalf("reloaded visit record %+v present %v", rec, ok)
	}
	if len(rec.FollowUps) != 1 || rec.FollowUps[0].Key != "k1" || rec.FollowUps[0].Params["label"] != "needs-human" {
		t.Fatalf("reloaded journal %+v", rec.FollowUps)
	}
	if len(rec.LabelChanges) != 1 || !rec.LabelChanges[0].Present {
		t.Fatalf("reloaded label changes %+v", rec.LabelChanges)
	}
	if !rec.FollowUpStateChange {
		t.Fatalf("reloaded record lost the state-change mark")
	}
}
