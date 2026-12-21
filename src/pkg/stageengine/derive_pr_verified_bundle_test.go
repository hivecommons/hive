package stageengine

import (
	"testing"

	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#25460: the hive's own review finished (every configured
// perspective posted for the head) with an aggregate changes_requested, but
// review-verdicts.json's aggregate still read as awaiting, so the PR stayed
// at 050 with review-gate:awaiting-review-approval and nothing routed it to
// its author's fixing stage. A complete changes_requested verified bundle is
// a decision, not a pending wait: it advances to the head's fixing stage with
// the changes-requested reason.
func TestClassifyStageCompleteChangesRequestedBundleAdvances(t *testing.T) {
	const head = "25460head"
	awaiting := prstage.AutoMergeReasonReviewGatePrefix + prstage.ReviewGateOutcomeAwaiting
	// The artifact's aggregate lagged: it still reads approve-without-
	// eligibility (the gate's awaiting outcome), while the verified bundle
	// is complete and asks for changes.
	lagging := func(kind authorkind.Kind, head, bundleHead string, complete bool, bundleVerdict string) stageObservation {
		return stageObservation{
			Lane: stageLaneContributor, Display: "acme/widget", Owner: "acme", Repo: "widget", Number: 25460,
			HeadSHA: head, Reason: awaiting, AuthorKind: kind,
			Detail: stageDetail{
				Verdict: ContributorLaneVerdict{
					Configured: true, Verdict: "approve",
					VerifiedBundleHead: bundleHead, VerifiedBundleComplete: complete, VerifiedBundleVerdict: bundleVerdict,
				},
				VerdictKnown: true,
			},
		}
	}

	for _, tc := range []struct {
		name string
		kind authorkind.Kind
		want stagelabels.Stage
	}{
		{name: "a clanker's PR goes back to its relay (072)", kind: authorkind.Clanker, want: stagelabels.ReturnedToContributor},
		{name: "the hive's own PR is fixed (070)", kind: authorkind.Hive, want: stagelabels.Fixing},
		{name: "a person's PR is the author's (071)", kind: authorkind.Human, want: stagelabels.NeedsAuthor},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassifyStage(lagging(tc.kind, head, head, true, "changes_requested"))
			if got.Stage != tc.want || got.Reason != stagelabels.LaneReasonChangesRequested || got.Rank != stageRankOwned || got.Human {
				t.Fatalf("ClassifyStage=%+v want owned %v reason %q human=false", got, tc.want, stagelabels.LaneReasonChangesRequested)
			}
		})
	}

	// Without the complete bundle every case keeps today's routing: the 050
	// review wait names the gate, never a fix.
	for _, tc := range []struct {
		name          string
		head          string
		bundleHead    string
		complete      bool
		bundleVerdict string
	}{
		{name: "partial coverage (< configured perspectives)", head: head, bundleHead: head, complete: false, bundleVerdict: "changes_requested"},
		{name: "a new head resets the advance", head: "newhead", bundleHead: head, complete: true, bundleVerdict: "changes_requested"},
		{name: "a complete approve keeps the wait", head: head, bundleHead: head, complete: true, bundleVerdict: "approve"},
		{name: "no bundle verdict", head: head, bundleHead: head, complete: true, bundleVerdict: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassifyStage(lagging(authorkind.Clanker, tc.head, tc.bundleHead, tc.complete, tc.bundleVerdict))
			if got.Stage != stagelabels.ReviewPending || got.Reason != "" || got.Human {
				t.Fatalf("ClassifyStage=%+v want 050 review-pending with no reason", got)
			}
		})
	}

	// A trusted human's approval of the head still outranks the swarm's
	// change request: the head follows the merge path, not the author's.
	approved := lagging(authorkind.Clanker, head, head, true, "changes_requested")
	approved.Detail.HumanApprover, approved.Detail.HumanApprovalHead = "maintainer", head
	if got := ClassifyStage(approved); got.Stage == stagelabels.ReturnedToContributor {
		t.Fatalf("a trusted human approval on the head sent it back to its author: %+v", got)
	}
}

// A requires_human aggregate keeps its needs-decision routing: a sibling
// perspective's change request (or partial coverage) never hides the
// security / risk question a person owes.
func TestClassifyStageBundleRequiresHumanKeepsNeedsDecision(t *testing.T) {
	obs := stageObservation{
		Lane: stageLaneContributor, Display: "acme/widget", Owner: "acme", Repo: "widget", Number: 7,
		HeadSHA: "sha", Reason: contributorLaneReasonNoVerdict, AuthorKind: authorkind.Clanker,
		Detail: stageDetail{
			Verdict: ContributorLaneVerdict{
				Configured: true, Verdict: "requires_human",
				VerifiedBundleHead: "sha", VerifiedBundleComplete: true, VerifiedBundleVerdict: "requires_human",
			},
			VerdictKnown: true,
		},
	}
	got := ClassifyStage(obs)
	if got.Stage != stagelabels.NeedsDecision || !got.Human {
		t.Fatalf("requires_human bundle classified as %+v, want 085 needs-decision", got)
	}
}

// The bundle reading survives the Facts round trip, so the deriver that
// writes the stage label agrees with the pass that decided it (#25460's
// record/label disagreement came from the two paths diverging).
func TestVerifiedBundleFactsRoundTrip(t *testing.T) {
	obs := stageObservation{
		Lane: stageLaneContributor, Display: "acme/widget", Owner: "acme", Repo: "widget", Number: 25460,
		HeadSHA: "sha", Reason: prstage.AutoMergeReasonReviewGatePrefix + prstage.ReviewGateOutcomeAwaiting,
		AuthorKind: authorkind.Clanker,
		Detail: stageDetail{
			Verdict: ContributorLaneVerdict{
				Configured: true, Verdict: "approve",
				VerifiedBundleHead: "sha", VerifiedBundleComplete: true, VerifiedBundleVerdict: "changes_requested",
			},
			VerdictKnown: true,
		},
	}
	f := FactsFromPRObservations([]stageObservation{obs})
	if f.PR.Review.BundleHead != "sha" || !f.PR.Review.BundleComplete || f.PR.Review.BundleVerdict != "changes_requested" {
		t.Fatalf("ReviewFacts bundle = %+v", f.PR.Review)
	}
	back := ObservationsFromPRFacts(f)
	if len(back) != 1 || back[0].Detail.Verdict.VerifiedBundleHead != "sha" ||
		!back[0].Detail.Verdict.VerifiedBundleComplete || back[0].Detail.Verdict.VerifiedBundleVerdict != "changes_requested" {
		t.Fatalf("round-tripped observations = %+v", back)
	}
	d := DerivePR(f)
	if d.Stage != stagelabels.ReturnedToContributor || d.Reason != stagelabels.LaneReasonChangesRequested {
		t.Fatalf("DerivePR = %s %q, want 072 %q", d.Stage, d.Reason, stagelabels.LaneReasonChangesRequested)
	}
}
