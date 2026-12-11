package stageengine

import (
	"log/slog"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

func debounceReconciler(window time.Duration, now *time.Time) *reconciler {
	return &reconciler{opts: Options{
		Now:                func() time.Time { return *now },
		Logger:             slog.Default(),
		StageLabelDebounce: func() time.Duration { return window },
	}}
}

func debounceFacts(labels ...string) Facts {
	return Facts{Ref: Ref{Owner: "acme", Repo: "widget", Number: 7, Kind: stagelabels.PRItem}, Labels: labels}
}

// A bounce away from the labelled stage and back inside the window writes
// nothing (hivecommons/hive#22942).
func TestStageLabelDebounceSwallowsABounce(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	r := debounceReconciler(10*time.Minute, &now)
	f := debounceFacts(stagelabels.Fixing.Label())

	if !r.holdStageMove(f, Decision{Stage: stagelabels.ReviewPending}) {
		t.Fatal("a fresh move must be held")
	}
	now = now.Add(7 * time.Minute)
	if r.holdStageMove(f, Decision{Stage: stagelabels.Fixing}) {
		t.Fatal("back at the labelled stage there is nothing to hold")
	}
	// The bounce was forgotten: a new move starts its own window.
	now = now.Add(time.Minute)
	if !r.holdStageMove(f, Decision{Stage: stagelabels.ReviewPending}) {
		t.Fatal("a new move after the bounce must be held again")
	}
}

// A move that holds for the window is written.
func TestStageLabelDebounceWritesAStableMove(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	r := debounceReconciler(10*time.Minute, &now)
	f := debounceFacts(stagelabels.Fixing.Label())
	if !r.holdStageMove(f, Decision{Stage: stagelabels.ReviewPending}) {
		t.Fatal("a fresh move must be held")
	}
	now = now.Add(5 * time.Minute)
	if !r.holdStageMove(f, Decision{Stage: stagelabels.ReviewPending}) {
		t.Fatal("a move younger than the window must stay held")
	}
	now = now.Add(5 * time.Minute)
	if r.holdStageMove(f, Decision{Stage: stagelabels.ReviewPending}) {
		t.Fatal("a move stable for the window must be written")
	}
}

// A move to a third stage restarts the window.
func TestStageLabelDebounceRestartsOnANewTarget(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	r := debounceReconciler(10*time.Minute, &now)
	f := debounceFacts(stagelabels.ReviewPending.Label())
	r.holdStageMove(f, Decision{Stage: stagelabels.Fixing})
	now = now.Add(8 * time.Minute)
	if !r.holdStageMove(f, Decision{Stage: stagelabels.NeedsDecision}) {
		t.Fatal("a new target must start its own window")
	}
	now = now.Add(8 * time.Minute)
	if !r.holdStageMove(f, Decision{Stage: stagelabels.NeedsDecision}) {
		t.Fatal("the new target's window started at its own first sight")
	}
}

func TestStageLabelDebounceNeverHolds(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	labelled := debounceFacts(stagelabels.Fixing.Label())
	unlabelled := debounceFacts()
	issue := labelled
	issue.Ref.Kind = stagelabels.IssueItem

	for name, tc := range map[string]struct {
		window time.Duration
		f      Facts
		d      Decision
	}{
		"off":           {0, labelled, Decision{Stage: stagelabels.ReviewPending}},
		"terminal":      {10 * time.Minute, labelled, Decision{Stage: stagelabels.None, Terminal: true}},
		"merge queue":   {10 * time.Minute, labelled, Decision{Stage: stagelabels.MergeQueue}},
		"first label":   {10 * time.Minute, unlabelled, Decision{Stage: stagelabels.ReviewPending}},
		"issue":         {10 * time.Minute, issue, Decision{Stage: stagelabels.ReviewPending}},
		"no stage move": {10 * time.Minute, labelled, Decision{Stage: stagelabels.Fixing}},
	} {
		r := debounceReconciler(tc.window, &now)
		if r.holdStageMove(tc.f, tc.d) {
			t.Errorf("%s: the move was held", name)
		}
	}
}
