package stageengine

import (
	"context"
	"testing"

	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#26482 (seen on buzzsaw#322): a PR parked at 085 on a
// reviewer's decision whose head then conflicted with its base was never
// offered for the rebase — the pending decision outranked the conflict, so
// the row sat at 085 with a "needs rebase" pill for hours while nothing
// moved. The conflict now outranks the park: a conflicting PR cannot merge
// whatever the person decides, so the rebase is owed now and the decision
// only gates the merge.

// A PR already parked at 085 on a recorded question moves to its fixing
// stage within one sweep of the same head becoming conflicting, stays there,
// and returns to 085 once a clean head asks again.
func TestConflictMovesAParkedDecisionToRework(t *testing.T) {
	asked := stageDetail{VerdictKnown: true, Verdict: ContributorLaneVerdict{
		Configured: true, Verdict: "requires_human", DecisionRequested: true,
		DecisionQuestion: "@clubanderson should this land before the freeze?"}}
	head := "687f4cb0affe"
	ref := Ref{Owner: "acme", Repo: "widgets", Number: 322, Kind: stagelabels.PRItem}
	facts := func(head, reason string, conflicting bool) Facts {
		f := FactsFromPRObservations([]stageObservation{{Owner: ref.Owner, Repo: ref.Repo, Number: ref.Number, Lane: stageLaneContributor,
			HeadSHA: head, Reason: reason, Author: "relay", AuthorKind: authorkind.Clanker, Detail: asked}})
		f.PR.Pass = &PRPassFacts{AuthorKind: authorkind.Clanker}
		f.PR.Conflicting = conflicting
		return f
	}
	writer := newFakeWriter()
	store := stagelabels.NewStore("", nil)
	r := New(Options{Store: store, Writer: writer})
	sweep := func(f Facts) Transition {
		t.Helper()
		tr, err := r.Reconcile(context.Background(), f)
		if err != nil {
			t.Fatal(err)
		}
		rec, _ := store.Get(f.Ref.Key())
		f.PR.Pass.Prior = &PriorStage{Stage: rec.Stage, Reason: rec.Reason, ActivityHead: f.PR.HeadSHA}
		f.Labels = writer.stageLabels(f.Ref)
		return tr
	}

	// Sweep 1: the green head parks at 085 on the question.
	if tr := sweep(facts(head, contributorLaneReasonNoVerdict, false)); tr.To != stagelabels.NeedsDecision || tr.Outcome.Suppressed {
		t.Fatalf("green head: %+v, want 085", tr)
	}
	// Sweep 2: the same head conflicts — the rebase is owed within one sweep.
	tr := sweep(facts(head, stagelabels.LaneReasonConflicting, true))
	if tr.To != stagelabels.ReturnedToContributor || tr.Outcome.Suppressed {
		t.Fatalf("conflicting head: %+v, want 072 in one sweep", tr)
	}
	if rec, _ := store.Get(ref.Key()); rec.Reason != stagelabels.LaneReasonConflicting {
		t.Fatalf("conflicting head reason = %q, want %q", rec.Reason, stagelabels.LaneReasonConflicting)
	}
	// Sweep 3: still conflicting — no flap back to 085.
	if tr := sweep(facts(head, stagelabels.LaneReasonConflicting, true)); tr.Outcome.Changed() {
		t.Fatalf("second conflicting sweep moved the stage: %+v", tr)
	}
	// Sweep 4: a clean new head whose own verdict asks again returns to 085.
	if tr := sweep(facts("14104331affe", contributorLaneReasonNoVerdict, false)); tr.To != stagelabels.NeedsDecision {
		t.Fatalf("clean head: %+v, want 085 again", tr)
	}
}

// The same-head 085 preserve releases a conflicting head read the way the
// automerge pass shapes the observation: the lane's conflict finding in
// LaneReason, the reviewer's decision token in Reason.
func TestPreserveNeedsDecisionOnSameHeadConflictReleases(t *testing.T) {
	head := "687f4cb"
	detail := stageDetail{VerdictKnown: true, Verdict: ContributorLaneVerdict{
		Configured: true, Verdict: "requires_human", DecisionRequested: true, DecisionQuestion: "@clubanderson pin-only merge?"}}
	prev := stagelabels.Record{Stage: stagelabels.NeedsDecision, Reason: StageReasonDecisionRequested, ActivityHead: head}
	returned := stageVerdict{Stage: stagelabels.ReturnedToContributor, Rank: stageRankOwned}

	for _, tc := range []struct {
		name string
		obs  stageObservation
	}{
		{"lane reason", stageObservation{Lane: stageLaneContributor, HeadSHA: head, Reason: "conflicting", AuthorKind: authorkind.Clanker, Detail: detail}},
		{"not-mergeable lane reason", stageObservation{Lane: stageLaneContributor, HeadSHA: head, Reason: "not-mergeable", AuthorKind: authorkind.Clanker, Detail: detail}},
		{"verdict reason over a conflicting lane reason", stageObservation{Lane: stageLaneContributor, HeadSHA: head, Reason: StageReasonDecisionRequested, LaneReason: "conflicting", AuthorKind: authorkind.Clanker, Detail: detail}},
		{"needs-rebase label", stageObservation{Lane: stageLaneContributor, HeadSHA: head, Reason: StageReasonDecisionRequested, Labels: []string{"needs-rebase"}, AuthorKind: authorkind.Clanker, Detail: detail}},
		{"human author", stageObservation{Lane: stageLaneContributor, HeadSHA: head, Reason: StageReasonDecisionRequested, LaneReason: "conflicting", AuthorKind: authorkind.Human, Detail: detail}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, ok := PreserveNeedsDecisionOnSameHead(prev, true, tc.obs, returned); ok {
				t.Fatalf("conflicting head kept the park: %+v", got)
			}
		})
	}

	// A head whose only defect is not its base keeps the park: the answer
	// may make that work moot (hivecommons/hive#14607).
	redCI := stageObservation{Lane: stageLaneContributor, HeadSHA: head, Reason: "check-failing:unit", AuthorKind: authorkind.Clanker, Detail: detail}
	if got, ok := PreserveNeedsDecisionOnSameHead(prev, true, redCI, returned); !ok || got.Stage != stagelabels.NeedsDecision || got.Reason != prev.Reason {
		t.Fatalf("red CI released the park: %+v, %v", got, ok)
	}
}
