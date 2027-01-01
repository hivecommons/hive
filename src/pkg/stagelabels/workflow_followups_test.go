package stagelabels

import (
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
	visit, changed := st.ObserveWorkflowState(wfTestKey, "triage", "h1", "review", prev, now)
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
	visit, changed = st.ObserveWorkflowState(wfTestKey, "triage", "h1", "review", prev, later)
	if visit != 1 || changed {
		t.Errorf("repeat observation: visit %d changed %v, want 1 and false", visit, changed)
	}
	rec, _ = st.Get(wfTestKey)
	if !rec.LastSeen.Equal(later) {
		t.Errorf("LastSeen %v, want %v", rec.LastSeen, later)
	}

	prev, _ = st.Get(wfTestKey)
	visit, changed = st.ObserveWorkflowState(wfTestKey, "triage", "h1", "merged", prev, later.Add(time.Second))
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
	if visit, changed := dead.ObserveWorkflowState(wfTestKey, "triage", "h1", "review", Record{}, time.Time{}); visit != 0 || changed {
		t.Errorf("nil store: visit %d changed %v, want 0 and false", visit, changed)
	}
	st := NewStore("", nil)
	if visit, changed := st.ObserveWorkflowState(wfTestKey, "triage", "h1", "", Record{}, time.Time{}); visit != 0 || changed {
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
	visit, changed := st.ObserveWorkflowState(wfTestKey, "triage", "h2", "review", prev, now.Add(time.Minute))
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

// Only the journal may explain a label change: an empty journal attributes
// nothing, the journalled mutations match the labels the next pass saw
// (case-insensitively, presence and absence both), and an assign explains
// any state it produced.
func TestWorkflowActionCauseMatchesJournalledEffects(t *testing.T) {
	var dead *Store
	if dead.WorkflowActionCause(wfTestKey, nil) {
		t.Errorf("nil store reported an action cause")
	}
	st := NewStore("", nil)
	now := wfTestNow()
	if st.WorkflowActionCause(wfTestKey, nil) {
		t.Errorf("missing record reported an action cause")
	}
	prev, _ := st.Get(wfTestKey)
	st.ObserveWorkflowState(wfTestKey, "triage", "h1", "review", prev, now)
	if st.WorkflowActionCause(wfTestKey, []string{"needs-human"}) {
		t.Errorf("empty journal reported an action cause")
	}

	if err := st.NoteWorkflowFollowUpChange(wfTestKey, "add-label", map[string]string{"label": "Needs-Human"}); err != nil {
		t.Fatalf("add-label: %v", err)
	}
	if !st.WorkflowActionCause(wfTestKey, []string{"NEEDS-HUMAN"}) {
		t.Errorf("journalled add-label not attributed to the action")
	}
	if st.WorkflowActionCause(wfTestKey, []string{"other-label"}) {
		t.Errorf("labels without the journalled label attributed to the action")
	}

	if err := st.NoteWorkflowFollowUpChange(wfTestKey, "remove-label", map[string]string{"label": "needs-human"}); err != nil {
		t.Fatalf("remove-label: %v", err)
	}
	if !st.WorkflowActionCause(wfTestKey, nil) {
		t.Errorf("journalled remove-label not attributed to the action")
	}
	if st.WorkflowActionCause(wfTestKey, []string{"needs-human"}) {
		t.Errorf("label the action removed still attributed to it")
	}

	if err := st.NoteWorkflowFollowUpChange(wfTestKey, "assign", nil); err != nil {
		t.Fatalf("assign: %v", err)
	}
	if !st.WorkflowActionCause(wfTestKey, []string{"anything"}) {
		t.Errorf("assign effect not attributed to the action")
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
	if !reloaded.WorkflowActionCause(wfTestKey, []string{"needs-human"}) {
		t.Errorf("reloaded journal no longer explains the labels")
	}
}
