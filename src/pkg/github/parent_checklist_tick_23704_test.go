package github

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// runChecklistSweepAt is runChecklistSweep with the parent's updated_at set,
// as the enumeration carries it.
func runChecklistSweepAt(t *testing.T, fake *issueStageServer, body string, updated time.Time) {
	t.Helper()
	c := issueStageTestClient(t, fake.srv, true)
	store := stagelabels.NewStore("", stageNow)
	store.Observe(stagelabels.Key("acme/widgets", 7), stagelabels.Actionable, "actionable")
	parent := parentInput(&IssueChildren{Total: 3, Completed: 2}, stagelabels.Actionable.Label())
	parent.Body = body
	parent.UpdatedAt = updated
	result := &ActionableResult{}
	result.Issues = IssueResultFromItems([]Issue{parent})
	syncSeeded(t, fake, c, result, store, stageNow())
}

// A checklist added to the parent after its child completed is ticked on the
// next sweep even though the completed count did not move, and an unchanged
// parent then costs no edit (hivecommons/hive#23704).
func TestSyncIssueStageLabels_TicksAChecklistAddedAfterTheChildClosed(t *testing.T) {
	resetParentReopenCacheForTest(t)
	t1 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Hour)

	before := "The spec, with no child checklist yet."
	fake := newChecklistParentServer(t, before)
	runChecklistSweepAt(t, fake, before, t1)
	fake.mu.Lock()
	edits := fake.bodyEdits
	fake.mu.Unlock()
	if edits != 0 {
		t.Fatalf("a parent with no checklist was edited (edits=%d)", edits)
	}

	after := "The spec.\n\n- [ ] #3 first\n- [ ] #5 third"
	fake.mu.Lock()
	fake.bodies[7] = after
	fake.mu.Unlock()
	runChecklistSweepAt(t, fake, after, t2)
	fake.mu.Lock()
	got, edits := fake.bodies[7], fake.bodyEdits
	fake.mu.Unlock()
	want := "The spec.\n\n- [x] #3 first\n- [ ] #5 third\n\n" + checklistTickedPrefix + " #3 -->"
	if edits != 1 || got != want {
		t.Fatalf("after the checklist was added: edits=%d body=%q, want one edit to %q", edits, got, want)
	}

	runChecklistSweepAt(t, fake, got, t2)
	fake.mu.Lock()
	edits = fake.bodyEdits
	fake.mu.Unlock()
	if edits != 1 {
		t.Fatalf("an unchanged parent was edited again (edits=%d)", edits)
	}
}

// A box a person unticks after the hive ticked it stays unticked even when
// the untick moves the parent's updated_at.
func TestSyncIssueStageLabels_ChecklistKeepsManualUntickAcrossEdits(t *testing.T) {
	resetParentReopenCacheForTest(t)
	t1 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	body := "- [ ] #3 first\n- [ ] #5 third\n\n" + checklistTickedPrefix + " #3 -->"
	fake := newChecklistParentServer(t, body)
	runChecklistSweepAt(t, fake, body, t1)
	runChecklistSweepAt(t, fake, body, t1.Add(time.Minute))
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.bodyEdits != 0 || fake.bodies[7] != body {
		t.Fatalf("manually unticked box was re-ticked: edits=%d body=%q", fake.bodyEdits, fake.bodies[7])
	}
}
