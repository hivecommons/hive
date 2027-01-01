package stageengine

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The reconciler hands a workflow's time conditions the hive's own stage
// record (hivecommons/hive#28728): the time the item entered its state
// survives a restart of the hive and a label a person takes off and puts
// back, and an item with no record has an unknown clock.
func TestReconcilerClockComesFromTheStageRecord(t *testing.T) {
	ctx := context.Background()
	entered := time.Date(2027, 1, 4, 9, 0, 0, 0, time.UTC)
	now := entered
	path := filepath.Join(t.TempDir(), "stages.json")
	store := stagelabels.NewStore(path, func() time.Time { return now })
	ref := Ref{Owner: "acme", Repo: "widget", Number: 7, Kind: stagelabels.IssueItem}

	var seen Facts
	capture := DeriverFunc(stagelabels.IssueItem, func(f Facts) Decision {
		seen = f
		return Decision{Stage: stagelabels.Actionable, Reason: "actionable"}
	})
	reconcile := func(s *stagelabels.Store, labels []string) {
		t.Helper()
		r := New(Options{Mode: ModeEnforce, Writer: newFakeWriter(), Store: s, Issue: capture, Now: func() time.Time { return now }})
		if _, err := r.Reconcile(ctx, Facts{Ref: ref, Open: true, Labels: labels}); err != nil {
			t.Fatal(err)
		}
	}

	reconcile(store, nil)
	if !seen.Clock.EnteredAt.IsZero() {
		t.Fatalf("an item with no record has a known entry time: %+v", seen.Clock)
	}
	if !seen.Clock.Now.Equal(now) {
		t.Fatalf("clock now = %v, want %v", seen.Clock.Now, now)
	}

	now = entered.Add(30 * time.Hour)
	reconcile(store, nil) // the stage label was taken off
	reconcile(store, []string{stagelabels.Actionable.Label()})
	if !seen.Clock.EnteredAt.Equal(entered) {
		t.Fatalf("a label taken off and put back restarted the clock: entered %v, want %v", seen.Clock.EnteredAt, entered)
	}

	if err := store.Save(); err != nil {
		t.Fatal(err)
	}
	restarted := stagelabels.NewStore(path, func() time.Time { return now })
	if err := restarted.Load(); err != nil {
		t.Fatal(err)
	}
	now = entered.Add(48 * time.Hour)
	reconcile(restarted, []string{stagelabels.Actionable.Label()})
	if !seen.Clock.EnteredAt.Equal(entered) {
		t.Fatalf("a restart of the hive restarted the clock: entered %v, want %v", seen.Clock.EnteredAt, entered)
	}
}
