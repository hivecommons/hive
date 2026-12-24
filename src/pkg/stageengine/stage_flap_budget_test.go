package stageengine

import (
	"context"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/stallfallback"
)

// projectbluefin/server#878: the sweep records its opinion before the
// reconciler runs. The flap guard then refused the move, so the label never
// changed, but every refused pass still added stage moves to the record, and
// they used up the stall budget: a person was asked about a loop that never
// happened.
func TestSuppressedReversalSpendsNoStallBudget(t *testing.T) {
	now := time.Date(2026, 12, 24, 8, 20, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	store := stagelabels.NewStore("", clock)
	writer := newFakeWriter()
	stage, reason := stagelabels.ReviewPending, "required-check-pending:changes"
	r := New(Options{Store: store, Writer: writer, Now: clock,
		PR: DeriverFunc(stagelabels.PRItem, func(Facts) Decision {
			return Decision{Stage: stage, Reason: reason}
		}),
	})
	f := Facts{Ref: Ref{Owner: "acme", Repo: "widgets", Number: 42, Kind: stagelabels.PRItem}, Open: true, PR: &PRFacts{HeadSHA: "head", Pass: &PRPassFacts{}}}
	key := f.Ref.Key()
	store.ObserveHead(key, "head", stagelabels.Reviewed, "repo-auto-merge-disabled")
	writer.labels[key] = []string{stagelabels.Reviewed.Label()}

	// One real move: 060 to 050, written to the label.
	now = now.Add(time.Minute)
	if tr, err := r.Reconcile(context.Background(), f); err != nil || tr.Outcome.Suppressed || writer.Writes != 1 {
		t.Fatalf("first move: %+v, %v, writes=%d", tr, err, writer.Writes)
	}
	// A new comment clears the dampener, as it does on a live pull request.
	store.NoteActivity(key, stagelabels.Activity{Head: "head", Comments: 1})

	// Two passes want to go straight back to 060. Both are refused.
	stage, reason = stagelabels.Reviewed, "repo-auto-merge-disabled"
	for pass := 1; pass <= 2; pass++ {
		now = now.Add(time.Minute)
		store.ObserveHead(key, "head", stage, reason)
		tr, err := r.Reconcile(context.Background(), f)
		if err != nil || !tr.Outcome.Suppressed || writer.Writes != 1 {
			t.Fatalf("pass %d: %+v, %v, writes=%d", pass, tr, err, writer.Writes)
		}
	}
	rec, _ := store.Get(key)
	if got := stallfallback.Cycles(rec.History, "repo-auto-merge-disabled", "head"); got != 0 {
		t.Errorf("two refused moves used %d of the stall budget, want 0", got)
	}
	if rec.Stage != stagelabels.ReviewPending || len(rec.History) != 2 {
		t.Errorf("the label is 050-review-pending, but the record says %s with %d history entries, want 2 entries", rec.Stage, len(rec.History))
	}
}
