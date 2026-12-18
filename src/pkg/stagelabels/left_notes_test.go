package stagelabels

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The marks that retire a left stage's notes once per visit
// (projectbluefin/server#653) persist, and an 085 visit is recognised from
// the entry comment or, for an older record, from the stage history.
func TestLeftStageNoteMarks(t *testing.T) {
	now := time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	st := NewStore(filepath.Join(t.TempDir(), "s.json"), clock)
	key := Key("projectbluefin/server", 653)

	st.MarkHuman071NoteRetired(key, true)
	if _, ok := st.Get(key); ok {
		t.Fatal("a mark created a record")
	}

	st.Observe(key, NeedsAuthor, "conflicting")
	if r, _ := st.Get(key); r.VisitedNeedsDecision() {
		t.Fatalf("071 only reads as an 085 visit: %+v", r)
	}
	st.Observe(key, NeedsDecision, "reviewer-verdict:requires_human")
	st.Observe(key, ReadyForHumanMerge, "reviewer-verdict:requires_human:human-approved@maint1")
	st.MarkHuman071NoteRetired(key, true)
	st.MarkDecisionCommentRetired(key, true)
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	again := NewStore(st.path, clock)
	if err := again.Load(); err != nil {
		t.Fatal(err)
	}
	r, ok := again.Get(key)
	if !ok || !r.Human071NoteRetired || !r.DecisionCommentRetired {
		t.Fatalf("marks not persisted: %+v", r)
	}
	if !r.VisitedNeedsDecision() {
		t.Fatalf("085 hop in the history not read as a visit: %+v", r.History)
	}

	again.MarkHuman071NoteRetired(key, false)
	again.MarkDecisionCommentRetired(key, false)
	if r, _ := again.Get(key); r.Human071NoteRetired || r.DecisionCommentRetired {
		t.Fatalf("marks not cleared: %+v", r)
	}

	if !(Record{EntryCommentedStage: NeedsDecision}).VisitedNeedsDecision() {
		t.Fatal("an 085 entry comment is an 085 visit")
	}
}

func TestSupersededDecisionComment(t *testing.T) {
	at := time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)
	got := SupersededDecisionComment(ReadyForHumanMerge, at)
	for _, want := range []string{DecisionCommentMarker, DecisionSupersededMarker, "`" + NeedsDecision.Label() + "`", "now at `" + ReadyForHumanMerge.Label() + "`", "no longer pending", "Updated 2026-12-01 03:00 UTC"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "Needs a decision") {
		t.Errorf("superseded comment still asks for a decision:\n%s", got)
	}
	if got := SupersededDecisionComment(None, at); strings.Contains(got, "now at") {
		t.Errorf("no stage named for None:\n%s", got)
	}
}
