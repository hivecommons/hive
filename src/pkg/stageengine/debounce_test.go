package stageengine

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/authorkind"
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
		"off":                 {0, labelled, Decision{Stage: stagelabels.ReviewPending}},
		"terminal":            {10 * time.Minute, labelled, Decision{Stage: stagelabels.None, Terminal: true}},
		"merge queue":         {10 * time.Minute, labelled, Decision{Stage: stagelabels.MergeQueue}},
		"leaving merge queue": {10 * time.Minute, debounceFacts(stagelabels.MergeQueue.Label()), Decision{Stage: stagelabels.ReviewPending}},
		"leaving 080":         {10 * time.Minute, debounceFacts(stagelabels.AwaitingMergeAdmission.Label()), Decision{Stage: stagelabels.ReviewPending}},
		"leaving 095":         {10 * time.Minute, debounceFacts(stagelabels.PreMergeSoak.Label()), Decision{Stage: stagelabels.ReviewPending}},
		"first label":         {10 * time.Minute, unlabelled, Decision{Stage: stagelabels.ReviewPending}},
		"issue stage on a PR": {10 * time.Minute, debounceFacts(stagelabels.CoveredByPR.Label()), Decision{Stage: stagelabels.ReviewPending}},
		"issue":               {10 * time.Minute, issue, Decision{Stage: stagelabels.ReviewPending}},
		"no stage move":       {10 * time.Minute, labelled, Decision{Stage: stagelabels.Fixing}},
	} {
		r := debounceReconciler(tc.window, &now)
		if r.holdStageMove(tc.f, tc.d) {
			t.Errorf("%s: the move was held", name)
		}
	}
}

// debounceReconcileRig drives a Reconcile with a decision the test sets.
func debounceReconcileRig(t *testing.T, window time.Duration, now *time.Time, w StageWriter, store *stagelabels.Store, desired *Decision) Reconciler {
	t.Helper()
	return New(Options{
		Mode:               ModeEnforce,
		Store:              store,
		Writer:             w,
		PR:                 DeriverFunc(stagelabels.PRItem, func(Facts) Decision { return *desired }),
		Now:                func() time.Time { return *now },
		Logger:             slog.New(slog.NewTextHandler(&strings.Builder{}, nil)),
		StageLabelDebounce: func() time.Duration { return window },
	})
}

// A held pass moves the store at once and still writes every non-stage
// label; only the stage label waits (hivecommons/hive#22942).
func TestReconcileDebounceWritesNonStageLabelsAndKeepsTheStage(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	w := newFakeWriter()
	store := stagelabels.NewStore("", nil)
	desired := Decision{Stage: stagelabels.ReviewPending, Role: stagelabels.RoleTrusted,
		Kind: authorkind.Clanker, Stalled: true, DCO: stagelabels.DCOYes, MergeCommit: stagelabels.MergeCommitWanted}
	r := debounceReconcileRig(t, 10*time.Minute, &now, w, store, &desired)
	f := Facts{
		Ref:    Ref{Owner: "acme", Repo: "widget", Number: 7, Kind: stagelabels.PRItem},
		Open:   true,
		Labels: []string{stagelabels.Fixing.Label(), stagelabels.RoleTrusted.Label()},
	}
	w.labels[f.Ref.Key()] = append([]string(nil), f.Labels...)
	store.Observe(f.Ref.Key(), stagelabels.Fixing, "previous stage")

	tr, err := r.Reconcile(ctx, f)
	if err != nil {
		t.Fatal(err)
	}
	if !tr.Outcome.Debounced {
		t.Fatalf("outcome = %+v, want a debounced pass", tr.Outcome)
	}
	if tr.Outcome.Stage != stagelabels.Fixing {
		t.Fatalf("written stage = %s, want the stage still on the label (070)", tr.Outcome.Stage)
	}
	if tr.To != stagelabels.ReviewPending {
		t.Fatalf("transition = %s→%s, want the record at 050", tr.From, tr.To)
	}
	if rec, ok := store.Get(f.Ref.Key()); !ok || rec.Stage != stagelabels.ReviewPending {
		t.Fatalf("record = %+v, want the store moved to 050 at once", rec)
	}
	labels := w.labels[f.Ref.Key()]
	for _, want := range []string{stagelabels.Fixing.Label(), stagelabels.RoleTrusted.Label(), "author/clanker", stagelabels.StalledLabel, stagelabels.DCOLabel, stagelabels.MergeCommitLabel} {
		if !slices.Contains(labels, want) {
			t.Fatalf("labels = %v, missing %q", labels, want)
		}
	}
	if slices.Contains(labels, stagelabels.ReviewPending.Label()) {
		t.Fatalf("labels = %v, the stage move was written during the hold", labels)
	}

	// Past the window the same move is written, stage and all.
	now = now.Add(10 * time.Minute)
	tr, err = r.Reconcile(ctx, f)
	if err != nil {
		t.Fatal(err)
	}
	if tr.Outcome.Debounced {
		t.Fatalf("outcome = %+v, the move held past its window", tr.Outcome)
	}
	labels = w.labels[f.Ref.Key()]
	if !slices.Contains(labels, stagelabels.ReviewPending.Label()) || slices.Contains(labels, stagelabels.Fixing.Label()) {
		t.Fatalf("labels = %v, want the held stage move written", labels)
	}
	if tr.Outcome.Stage != stagelabels.ReviewPending {
		t.Fatalf("written stage = %s, want 050", tr.Outcome.Stage)
	}
}

// A move away from a stage whose label says the hive approved the head is
// never held: the regression must land on GitHub at once.
func TestReconcileDebounceNeverHoldsApprovalLoss(t *testing.T) {
	for _, tc := range []struct {
		name string
		from stagelabels.Stage
	}{
		{"merge queue", stagelabels.MergeQueue},
		{"pre-merge soak", stagelabels.PreMergeSoak},
		{"awaiting merge admission", stagelabels.AwaitingMergeAdmission},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
			w := newFakeWriter()
			store := stagelabels.NewStore("", nil)
			desired := Decision{Stage: stagelabels.ReviewPending}
			r := debounceReconcileRig(t, time.Hour, &now, w, store, &desired)
			f := Facts{
				Ref:    Ref{Owner: "acme", Repo: "widget", Number: 7, Kind: stagelabels.PRItem},
				Open:   true,
				Labels: []string{tc.from.Label()},
			}
			w.labels[f.Ref.Key()] = append([]string(nil), f.Labels...)
			store.Observe(f.Ref.Key(), tc.from, "approved")
			tr, err := r.Reconcile(context.Background(), f)
			if err != nil {
				t.Fatal(err)
			}
			if tr.Outcome.Debounced {
				t.Fatalf("outcome = %+v, an approval loss was held", tr.Outcome)
			}
			if labels := w.labels[f.Ref.Key()]; !slices.Contains(labels, stagelabels.ReviewPending.Label()) || slices.Contains(labels, tc.from.Label()) {
				t.Fatalf("labels = %v, want the regression written at once", labels)
			}
		})
	}
}
